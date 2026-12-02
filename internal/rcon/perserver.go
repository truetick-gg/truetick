package rcon

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Per-server RCON passwords (finding api-01).
//
// Every game container used to get the node-wide dataPlane.rconPassword as its
// RCON_PASSWORD, so any tenant could learn the one password that opened every
// container's RCON on the node: it is in their own container's env, and itzg
// also writes it into their /data (server.properties, .rcon-cli.env).
//
// Each server's password is now HMAC-SHA256(node key, "mchost-rcon-v2:<RCON
// host port>:<salt>"). The node key is random and lives only in the
// control-plane or agent process and in <dataRoot>/.rcon/key (0600, outside
// every server's bind-mounted <dataRoot>/<id>). No container ever receives it.
// The key is deliberately NOT derived from dataPlane.rconPassword: that value
// has sat in every container's env and data dir, so anything computed from it
// is computable by every tenant.
//
// The per-server input is the ASSIGNMENT of an RCON host port, not the port
// alone: <salt> is 16 random bytes drawn each time a port is handed to a server
// (provision.Provision — create, re-provision, move-in) and kept beside the key
// in <dataRoot>/.rcon/port-<RCON host port> (AssignSalt). Ports are reused: a
// deleted server's row is gone, so its port is free again, and the allocator
// hands out the lowest free port, so the next server created on (or moved
// onto) the node usually gets it. The first cut of this change derived from the
// port alone, and the next holder of a port got the password the previous
// holder had read in its own env (review of B03, fix round 1; never deployed).
// With a fresh salt per assignment, knowing your own password says nothing
// about any other server's — including whoever holds your port after you.
//
// The salt file also names the server the salt was drawn for ("<salt as hex>
// <server id>"), because a port can reach a new server without Provision: the
// old image hands freed ports out without salts during a rollback window, and
// a drifted addr can put a server on a port it was never given. EnsureSalt
// hands a salt only to the server it names and draws a new one for anybody else
// (delta review, rcon-stale-salt-reuse), and ForgetSalts drops a deleted
// server's salts.
//
// Both ends read the salt from the same file, so dial sites still need nothing
// but the address: the provisioner records it when it assigns the port and
// reads it back whenever it builds the container (EnsureSalt, which also mints
// one for a container created before per-server passwords); the dialer reads it
// for the port it dials (DialServer), whichever server it names.
//
// This closes the shared-secret half of api-01. The containers still share a
// docker bridge; network isolation is roadmap item R-N1.

// derivationLabel domain-separates the RCON password from anything else the
// node key might ever be used for. Changing it changes every password.
const derivationLabel = "mchost-rcon-v2:"

// keyLen is the node key size: 32 random bytes, stored as 64 hex chars.
const keyLen = 32

// saltLen is the size of a port assignment's salt: 16 random bytes, stored as
// 32 hex chars.
const saltLen = 16

// ErrKeyDamaged is returned by LoadOrCreateKey when the key file exists but
// does not hold a key. It is distinct from an I/O error so that a caller can
// decide what a damaged key means for it (cmd/controlplane moves the file aside
// and creates a new key); an unreadable disk stays an ordinary error.
var ErrKeyDamaged = errors.New("rcon: key file is damaged")

// ErrSaltDamaged is returned by ReadSalt when a port's salt file exists but does
// not hold a salt.
var ErrSaltDamaged = errors.New("rcon: salt file is damaged")

// ServerPassword returns the RCON password of one RCON port assignment: the
// first 32 hex chars (128 bits) of HMAC-SHA256(key, "mchost-rcon-v2:<rconPort>:
// <salt as hex>"). An empty key or salt yields "", never a password that could
// be computed without the node's secret or that a later assignment of the same
// port would share.
func ServerPassword(key []byte, rconPort int, salt []byte) string {
	if len(key) == 0 || len(salt) == 0 {
		return ""
	}
	m := hmac.New(sha256.New, key)
	m.Write([]byte(derivationLabel + strconv.Itoa(rconPort) + ":" + hex.EncodeToString(salt)))
	return hex.EncodeToString(m.Sum(nil))[:32]
}

// Credentials are what a node needs to authenticate to its own servers' RCON.
type Credentials struct {
	// Key is the node RCON key (LoadOrCreateKey). Empty turns per-server
	// passwords off: containers get Legacy and only Legacy is tried.
	Key []byte
	// DataRoot is the node's data root (dataPlane.dataRoot), where the salt of
	// each RCON port assignment is kept (SaltPath). It must be the provisioner's
	// DataRoot, or the dialer finds no salt and can only try Legacy.
	DataRoot string
	// Legacy is the node-wide dataPlane.rconPassword. A container created before
	// per-server passwords keeps it until EnsureCurrent recreates the container
	// on its next start (RCON_PASSWORD is a managed env key), and the platform
	// has to keep reaching such a container until then.
	Legacy string
}

// DialServer connects to a server's RCON at addr ("127.0.0.1:<RCON host
// port>", as provision.RconAddr builds it) and authenticates with that server's
// own password: the one derived from the salt recorded for that port. Only when
// the server REJECTS it (ErrAuthFailed), which is what a container created
// before per-server passwords does, is the legacy node-wide password tried, on
// a fresh connection (Pumpkin closes the socket after a wrong password). A
// transport error (refused, timeout, hang-up) is returned as is: such a server
// is down, not legacy, and a second attempt would only double the wait.
//
// A port with no usable salt (none recorded, or a damaged file) gets the legacy
// password only: no container on it was given a password the platform could
// derive, so the legacy one is the only one that can open it.
func DialServer(addr string, c Credentials, timeout time.Duration) (*Conn, error) {
	if len(c.Key) == 0 {
		return Dial(addr, c.Legacy, timeout)
	}
	_, portStr, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, fmt.Errorf("rcon: addr %q: %w", addr, err)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil {
		return nil, fmt.Errorf("rcon: addr %q: bad port: %w", addr, err)
	}
	salt, err := ReadSalt(c.DataRoot, port)
	if err != nil {
		return Dial(addr, c.Legacy, timeout)
	}
	derived := ServerPassword(c.Key, port, salt)
	conn, err := Dial(addr, derived, timeout)
	if !errors.Is(err, ErrAuthFailed) || c.Legacy == "" || c.Legacy == derived {
		return conn, err
	}
	return Dial(addr, c.Legacy, timeout)
}

// KeyPath is where a node keeps its RCON key: beside the SFTP host key
// (<dataRoot>/.sftp/host_ed25519), outside every server's bind-mounted
// <dataRoot>/<id>. The port assignment salts live in the same directory
// (SaltPath). No new server dir can be ".rcon": files.ValidateServerID rejects
// a leading-dot id at the create and SFTP-auth gates, precisely so a tenant
// cannot make ".rcon" (or ".sftp") its own /data and read this key. One created
// through the raw API before that rule is refused here instead: the key is
// never read from or written to a .rcon that is not this node's state dir
// (prepareStateDir, ErrStateDir).
func KeyPath(dataRoot string) string {
	return filepath.Join(stateDir(dataRoot), "key")
}

// SaltPath is where the salt of the current assignment of RCON host port
// rconPort is kept: <dataRoot>/.rcon/port-<rconPort>, beside the node key.
func SaltPath(dataRoot string, rconPort int) string {
	return filepath.Join(stateDir(dataRoot), "port-"+strconv.Itoa(rconPort))
}

// stateDir is the directory that holds the node key and the port salts,
// <dataRoot>/.rcon (see prepareStateDir for what it has to be).
func stateDir(dataRoot string) string {
	return filepath.Join(dataRoot, ".rcon")
}

// saltPaths lists the salt files recorded on this node, one per RCON port
// that has one.
func saltPaths(dataRoot string) ([]string, error) {
	return filepath.Glob(filepath.Join(stateDir(dataRoot), "port-*"))
}

// SaltCount returns how many RCON port salts this node has recorded. A caller
// that has just created a new node key uses it to tell a fresh node (none)
// from one whose key went missing under existing salts — each of which now
// derives a password no running container carries.
func SaltCount(dataRoot string) int {
	paths, err := saltPaths(dataRoot)
	if err != nil {
		return 0
	}
	return len(paths)
}

// NewSalt draws the salt of a new port assignment: 16 bytes from crypto/rand.
func NewSalt() ([]byte, error) {
	s := make([]byte, saltLen)
	if _, err := rand.Read(s); err != nil {
		return nil, fmt.Errorf("rcon: draw salt: %w", err)
	}
	return s, nil
}

// errNoServerID refuses a salt drawn for no server: an empty id would match
// every salt file that names none, which is exactly the file EnsureSalt must
// not trust.
var errNoServerID = errors.New("rcon: a salt needs the id of the server it is drawn for")

// saltMu orders every read-then-write of a salt file in this process
// (AssignSalt, EnsureSalt, ForgetSalts). Without it two starts of the same
// server could each find a stale salt, each write a fresh one, and one of them
// would build its container from a salt the other then overwrote — a password
// the dialer can no longer derive. One process provisions a node's containers
// (control on the control node, the agent elsewhere), so this is the order that
// matters; the hard link in EnsureSalt still keeps two processes from both
// creating a missing salt.
var saltMu sync.Mutex

// saltRecord is the content of a salt file: the salt as hex, a space, the id of
// the server the salt was drawn for, and a newline.
func saltRecord(salt []byte, serverID string) string {
	return hex.EncodeToString(salt) + " " + serverID + "\n"
}

// readSaltRecord reads the salt file at path: the salt, and the id of the server
// it was drawn for — "" for a file that names none (a bare hex salt, as the
// first cut of per-server passwords wrote it). Only the newline saltRecord
// appends is cut from the id; the rest is kept verbatim, because a server id
// may contain spaces and newlines and is matched exactly. The error wraps
// os.ErrNotExist when there is no file, and is ErrSaltDamaged when the file
// does not start with a salt.
func readSaltRecord(path string) ([]byte, string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, "", fmt.Errorf("rcon: read salt: %w", err)
	}
	saltHex, serverID, _ := strings.Cut(strings.TrimSuffix(string(b), "\n"), " ")
	salt, err := hex.DecodeString(strings.TrimSpace(saltHex))
	if err != nil || len(salt) != saltLen {
		return nil, "", fmt.Errorf("%w: %s (want %d hex chars, a space and the server id)", ErrSaltDamaged, path, 2*saltLen)
	}
	return salt, serverID, nil
}

// AssignSalt records salt as the salt of a NEW assignment of rconPort, to
// server serverID, replacing whatever an earlier assignment of the port left
// behind. That replacement is the point: the previous holder of the port knows
// the password of the old salt only. The file (0600, directory 0700) is written
// under a temp name and renamed into place, so a crash never leaves half a
// salt.
func AssignSalt(dataRoot string, rconPort int, serverID string, salt []byte) error {
	if serverID == "" {
		return errNoServerID
	}
	if len(salt) != saltLen {
		return fmt.Errorf("rcon: salt is %d bytes, want %d", len(salt), saltLen)
	}
	saltMu.Lock()
	defer saltMu.Unlock()
	path := SaltPath(dataRoot, rconPort)
	if err := installFile(path, saltRecord(salt, serverID), true); err != nil {
		return fmt.Errorf("rcon: record salt %s: %w", path, err)
	}
	return nil
}

// ReadSalt returns the salt of rconPort's current assignment, whichever server
// it was drawn for: the dialer derives the password of whatever container holds
// the port now. The error wraps os.ErrNotExist when none is recorded, and is
// ErrSaltDamaged when the file holds something that is not a salt.
func ReadSalt(dataRoot string, rconPort int) ([]byte, error) {
	salt, _, err := readSaltRecord(SaltPath(dataRoot, rconPort))
	return salt, err
}

// EnsureSalt returns the salt of rconPort's current assignment to server
// serverID, drawing one from fresh (and recording it) whenever the port has no
// salt that was drawn for serverID:
//
//   - none at all: a container created before per-server passwords has no salt
//     until its first start after the release, and that start is when it moves
//     to a password of its own;
//   - one drawn for ANOTHER server, or one that names no server: the port
//     reached serverID without Provision starting a new assignment — the old
//     image hands freed ports out without salts during a rollback window, and
//     a drifted addr can put a server on a port it never was given — so the
//     previous holder's tenant may have read the password of that salt (delta
//     review, rcon-stale-salt-reuse). A rename (ADR-0083) changes the id, so a
//     renamed server gets a new password at its next start, which recreates
//     the container anyway;
//   - a damaged file, from which no password can be derived: replacing it means
//     a stray write cannot keep a server from starting.
//
// A salt drawn for serverID is never replaced: a salt that changed on every
// start would recreate the container on every start.
//
// The recorded id tells servers apart, not their incarnations: a deleted
// server's id can be taken again, and a salt it left on the same port would
// match the newcomer. That is why Deprovision forgets a server's salts
// (ForgetSalts) and Provision always draws a new one; the old image does
// neither, so the runbook's rollback removes the salts (docs/ops/deploy.md
// §rcon-per-server).
//
// A missing salt is created with a hard link, which fails if the file exists,
// so two processes starting a server on one port both end up with whichever
// salt landed first; saltMu orders the starts within one process.
func EnsureSalt(dataRoot string, rconPort int, serverID string, fresh func() ([]byte, error)) ([]byte, error) {
	if serverID == "" {
		return nil, errNoServerID
	}
	saltMu.Lock()
	defer saltMu.Unlock()
	path := SaltPath(dataRoot, rconPort)
	salt, holder, err := readSaltRecord(path)
	if err == nil && holder == serverID {
		return salt, nil
	}
	missing := errors.Is(err, os.ErrNotExist)
	if err != nil && !missing && !errors.Is(err, ErrSaltDamaged) {
		return nil, err
	}
	salt, err = fresh()
	if err != nil {
		return nil, err
	}
	if len(salt) != saltLen {
		return nil, fmt.Errorf("rcon: salt is %d bytes, want %d", len(salt), saltLen)
	}
	record := saltRecord(salt, serverID)
	err = installFile(path, record, !missing)
	if missing && errors.Is(err, os.ErrExist) {
		// Another process recorded a salt first. It is the port's salt if it was
		// drawn for this server; otherwise it is replaced like any other stranger.
		if theirs, holder, rerr := readSaltRecord(path); rerr == nil && holder == serverID {
			return theirs, nil
		}
		err = installFile(path, record, true)
	}
	if err != nil {
		return nil, fmt.Errorf("rcon: record salt %s: %w", path, err)
	}
	return salt, nil
}

// ForgetSalts removes every salt drawn for serverID on this node: the server is
// being deleted here, so nothing it was given is left under .rcon for whoever
// its port goes to next, however they get it. It finds them by the server id
// each salt file records, not by port — the callers that delete a server know
// only its id (no addr), and a server re-provisioned onto another port leaves a
// salt naming it on the old one until that port is assigned again.
//
// Nothing else is touched: a salt drawn for another server (the port a deleted
// row names may already be that server's, and removing its salt would cut the
// platform's RCON to it until its next start), a salt that names no server, a
// damaged file — EnsureSalt never hands any of those to a server it was not
// drawn for. It returns how many salts it removed.
func ForgetSalts(dataRoot, serverID string) (int, error) {
	if serverID == "" {
		return 0, errNoServerID
	}
	saltMu.Lock()
	defer saltMu.Unlock()
	if err := prepareStateDir(stateDir(dataRoot), false); errors.Is(err, os.ErrNotExist) {
		return 0, nil
	} else if err != nil {
		return 0, err
	}
	paths, err := saltPaths(dataRoot)
	if err != nil {
		return 0, err
	}
	removed := 0
	var errs []error
	for _, path := range paths {
		_, holder, err := readSaltRecord(path)
		switch {
		case errors.Is(err, os.ErrNotExist), errors.Is(err, ErrSaltDamaged):
			continue // gone meanwhile, or not a salt anyone can be handed
		case err != nil:
			errs = append(errs, err)
			continue
		case holder != serverID:
			continue // another server's, or one that names no server
		}
		if err := os.Remove(path); err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				errs = append(errs, fmt.Errorf("rcon: forget salt %s: %w", path, err))
			}
			continue
		}
		removed++
	}
	return removed, errors.Join(errs...)
}

// LoadOrCreateKey returns the node RCON key stored at path, creating it on first
// use (32 random bytes as hex; file 0600, parent directory 0700).
//
// The key has to survive restarts and redeploys: every container's RCON
// password is derived from it, so a NEW key leaves every running server
// unreachable over RCON until its next start recreates the container. That is
// why a damaged file is an error here (ErrKeyDamaged) and is never replaced by
// this function: replacing it is the caller's explicit decision.
//
// The file is written under a temp name and hard-linked into place, so a crash
// mid-write never leaves a truncated key behind, and two processes racing on a
// fresh node both end up with whichever key landed first.
//
// Nothing is read or written until the key's directory has passed
// prepareStateDir: a directory that is not this node's RCON state (a server's
// data dir, a symlink, one another user owns) is refused with ErrStateDir.
func LoadOrCreateKey(path string) ([]byte, error) {
	if err := prepareStateDir(filepath.Dir(path), true); err != nil {
		if errors.Is(err, ErrStateDir) {
			return nil, err
		}
		return nil, fmt.Errorf("rcon: key dir %s: %w", filepath.Dir(path), err)
	}
	b, err := os.ReadFile(path)
	if err == nil {
		return parseKey(path, b)
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("rcon: read key %s: %w", path, err)
	}
	key := make([]byte, keyLen)
	if _, err := rand.Read(key); err != nil {
		return nil, fmt.Errorf("rcon: generate key: %w", err)
	}
	if err := installFile(path, hex.EncodeToString(key)+"\n", false); err != nil {
		if !errors.Is(err, os.ErrExist) {
			return nil, fmt.Errorf("rcon: install key %s: %w", path, err)
		}
		// Another process created it first; its key is the node's key.
		b, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("rcon: read key %s: %w", path, err)
		}
		return parseKey(path, b)
	}
	return key, nil
}

func parseKey(path string, b []byte) ([]byte, error) {
	key, err := hex.DecodeString(strings.TrimSpace(string(b)))
	if err != nil || len(key) != keyLen {
		return nil, fmt.Errorf("%w: %s (want %d hex chars)", ErrKeyDamaged, path, 2*keyLen)
	}
	return key, nil
}

// installFile writes content to path through a temp file in the same directory
// (created 0600), synced before it takes the final name, so a crash never
// leaves a truncated file behind. The directory must pass prepareStateDir,
// which creates it 0700 if missing and refuses one that is not this node's RCON
// state (ErrStateDir). With replace the file is renamed over whatever path
// holds; otherwise it is hard-linked into place, and an existing path wins (the
// error wraps os.ErrExist).
func installFile(path, content string, replace bool) error {
	dir := filepath.Dir(path)
	if err := prepareStateDir(dir, true); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+"-*") // created 0600
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.WriteString(content); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if replace {
		return os.Rename(tmp.Name(), path)
	}
	return os.Link(tmp.Name(), path)
}
