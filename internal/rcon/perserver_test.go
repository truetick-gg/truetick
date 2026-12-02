package rcon

import (
	"bytes"
	"encoding/hex"
	"errors"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// testKey is a fixed node key (bytes 0x00..0x1f), testSalt and otherSalt two
// fixed port-assignment salts (bytes 0x00..0x0f and 0x10..0x1f). The expected
// passwords below were computed OUTSIDE this code, with two tools, and agree:
//
//	python:  hmac.new(bytes(range(32)), b"mchost-rcon-v2:26600:000102030405060708090a0b0c0d0e0f", hashlib.sha256).hexdigest()[:32]
//	openssl: printf 'mchost-rcon-v2:26600:000102…0f' | openssl dgst -sha256 -mac HMAC -macopt hexkey:000102…1f
var testKey = func() []byte {
	k := make([]byte, 32)
	for i := range k {
		k[i] = byte(i)
	}
	return k
}()

var (
	testSalt  = seq(0x00, 16)
	otherSalt = seq(0x10, 16)
)

func seq(from byte, n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = from + byte(i)
	}
	return b
}

// Two servers on one node get two different passwords, and neither is the
// node key nor the node-wide legacy password — so a tenant who reads their own
// RCON_PASSWORD learns nothing that opens a neighbour's RCON (api-01). The
// third row is the port-reuse case: the SAME port under a new assignment (a
// fresh salt) gets a new password, so the tenant who held the port before
// learns nothing about whoever holds it next.
func TestServerPasswordVectors(t *testing.T) {
	cases := []struct {
		port int
		salt []byte
		want string
	}{
		{26600, testSalt, "aef67d02b55a24b74d1d7c47b2c11fa4"},
		{26601, testSalt, "f070fe8acbdc42a3411df514e1ace498"},
		{26600, otherSalt, "61e4e107db4bd67f2f6460486e7a9648"},
	}
	legacy := "change-me"
	seen := map[string]int{}
	for i, tc := range cases {
		got := ServerPassword(testKey, tc.port, tc.salt)
		if got != tc.want {
			t.Errorf("ServerPassword(key, %d, %x) = %q, want %q", tc.port, tc.salt, got, tc.want)
		}
		if got == hex.EncodeToString(testKey) || got == legacy {
			t.Errorf("port %d: password %q equals a node-wide secret", tc.port, got)
		}
		if prev, dup := seen[got]; dup {
			t.Errorf("assignments %d and %d share password %q", prev, i, got)
		}
		seen[got] = i
	}
}

// No key, no derivation: a password computed from an empty key would be the
// same public value on every node.
func TestServerPasswordRefusesEmptyKey(t *testing.T) {
	if got := ServerPassword(nil, 26600, testSalt); got != "" {
		t.Fatalf("ServerPassword(nil, 26600, salt) = %q, want \"\"", got)
	}
}

// No salt, no derivation either: without the per-assignment salt the password
// would be a function of the port alone, and a port is reused — the next server
// on it would inherit the previous tenant's password (api-01, fix round 1).
func TestServerPasswordRefusesEmptySalt(t *testing.T) {
	if got := ServerPassword(testKey, 26600, nil); got != "" {
		t.Fatalf("ServerPassword(key, 26600, nil) = %q, want \"\"", got)
	}
}

// authServer is a fake RCON server that accepts any number of connections and
// records, in order, every password offered to it. It answers an auth packet
// the way Paper and Pumpkin do: the request id when the password matches, -1
// when it does not — after which Pumpkin closes the connection
// (crates/pumpkin/src/net/rcon/mod.rs at the sha we run), so we close too.
type authServer struct {
	addr string

	mu      sync.Mutex
	offered []string
	conns   int
}

// newAuthServer listens on a free loopback port and accepts the password
// acceptFor returns for that port (the port is what a per-server password is
// derived from, so it has to be known before the server can check one).
// silent makes the server read the auth packet and hang up without answering.
func newAuthServer(t *testing.T, acceptFor func(port int) string, silent bool) *authServer {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	accept := acceptFor(ln.Addr().(*net.TCPAddr).Port)
	s := &authServer{addr: ln.Addr().String()}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			s.mu.Lock()
			s.conns++
			s.mu.Unlock()
			go s.serve(c, accept, silent)
		}
	}()
	return s
}

func (s *authServer) serve(c net.Conn, accept string, silent bool) {
	defer c.Close()
	for {
		id, typ, body, err := readPacket(c)
		if err != nil {
			return
		}
		switch typ {
		case 3: // auth
			s.mu.Lock()
			s.offered = append(s.offered, body)
			s.mu.Unlock()
			if silent {
				return
			}
			if body != accept {
				writePacket(c, -1, 2, "")
				return
			}
			writePacket(c, id, 2, "")
		case 2: // exec
			writePacket(c, id, 0, "ok:"+body)
		}
	}
}

func (s *authServer) passwords() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.offered...)
}

func (s *authServer) connections() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.conns
}

func legacyOnly(int) string { return "legacy-node-pw" }

// assignedServer starts a fake RCON server whose port has a per-server
// assignment recorded under a fresh data root (salt testSalt), and returns it
// with the credentials of a node that owns that root. accept picks the password
// the server takes, given the one derived for its assignment.
func assignedServer(t *testing.T, accept func(derived string) string, silent bool) (*authServer, Credentials) {
	t.Helper()
	root := t.TempDir()
	srv := newAuthServer(t, func(port int) string {
		if err := AssignSalt(root, port, "srv", testSalt); err != nil {
			t.Fatalf("assign salt: %v", err)
		}
		return accept(ServerPassword(testKey, port, testSalt))
	}, silent)
	return srv, Credentials{Key: testKey, DataRoot: root, Legacy: "legacy-node-pw"}
}

func acceptLegacy(string) string { return "legacy-node-pw" }

// A container created before per-server passwords still carries the node-wide
// password until EnsureCurrent recreates it on its next start — and its port
// may already have a salt by then (EnsureCurrent records one before the
// recreate, which can fail). The platform must keep reaching it meanwhile:
// derived first, then the legacy password.
func TestDialFallsBackToLegacy(t *testing.T) {
	srv, creds := assignedServer(t, acceptLegacy, false)
	c, err := DialServer(srv.addr, creds, time.Second)
	if err != nil {
		t.Fatalf("DialServer to a legacy container: %v", err)
	}
	defer c.Close()
	if out, err := c.Exec("list"); err != nil || out != "ok:list" {
		t.Fatalf("exec after fallback = %q, %v", out, err)
	}
	got := srv.passwords()
	if len(got) != 2 || got[1] != "legacy-node-pw" || got[0] == "legacy-node-pw" {
		t.Fatalf("passwords offered = %q, want the derived one, then the legacy one", got)
	}
}

// A container created after the change accepts its own derived password on the
// first try, and the legacy password is never sent to it.
func TestDialServerUsesDerivedPasswordFirst(t *testing.T) {
	var derived string
	srv, creds := assignedServer(t, func(d string) string {
		derived = d
		return derived
	}, false)
	c, err := DialServer(srv.addr, creds, time.Second)
	if err != nil {
		t.Fatalf("DialServer to a per-server-password container: %v", err)
	}
	c.Close()
	if got := srv.passwords(); len(got) != 1 || got[0] != derived {
		t.Fatalf("passwords offered = %q, want only the derived %q", got, derived)
	}
}

// A server that accepts neither the derived nor the legacy password stays
// closed, and the error says the password was rejected.
func TestDialRejectsWrongPassword(t *testing.T) {
	srv, creds := assignedServer(t, func(string) string { return "someone-elses-password" }, false)
	_, err := DialServer(srv.addr, creds, time.Second)
	if !errors.Is(err, ErrAuthFailed) {
		t.Fatalf("DialServer err = %v, want ErrAuthFailed", err)
	}
	if got := srv.passwords(); len(got) != 2 {
		t.Fatalf("passwords offered = %q, want exactly derived + legacy", got)
	}
}

// Without a node key there is nothing to derive from: the node-wide password is
// the only one tried (and is exactly what such a node's containers are given).
func TestDialServerWithoutKeyUsesLegacyOnly(t *testing.T) {
	srv := newAuthServer(t, legacyOnly, false)
	c, err := DialServer(srv.addr, Credentials{Legacy: "legacy-node-pw"}, time.Second)
	if err != nil {
		t.Fatalf("DialServer without a key: %v", err)
	}
	c.Close()
	if got := srv.passwords(); len(got) != 1 || got[0] != "legacy-node-pw" {
		t.Fatalf("passwords offered = %q, want only the legacy one", got)
	}
}

// Only a REJECTED password falls back. A server that hangs up without answering
// is down or broken, not a legacy container — retrying with the legacy password
// would only double the wait on every dial to it.
func TestDialServerDoesNotRetryWhenAuthIsNotAnswered(t *testing.T) {
	srv, creds := assignedServer(t, acceptLegacy, true)
	_, err := DialServer(srv.addr, creds, time.Second)
	if err == nil || errors.Is(err, ErrAuthFailed) {
		t.Fatalf("DialServer err = %v, want a transport error (not ErrAuthFailed)", err)
	}
	if n := srv.connections(); n != 1 {
		t.Fatalf("connections = %d, want 1 (no legacy retry after a transport error)", n)
	}
}

// A port with no usable assignment salt — none recorded, or a file that is not
// a salt — has no per-server password the platform could know: whatever runs
// there was created before per-server passwords (its next start records a salt
// and recreates it). The legacy password is the only one that can open it, so
// it is the only one sent.
func TestDialServerWithoutSaltUsesLegacyOnly(t *testing.T) {
	for _, tc := range []struct {
		name string
		salt []byte // written verbatim as the port's salt file; nil = no file
	}{
		{"no salt recorded", nil},
		{"damaged salt file", []byte("not-a-salt\n")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			srv := newAuthServer(t, func(port int) string {
				if tc.salt != nil {
					path := SaltPath(root, port)
					if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(path, tc.salt, 0o600); err != nil {
						t.Fatal(err)
					}
				}
				return "legacy-node-pw"
			}, false)
			c, err := DialServer(srv.addr, Credentials{Key: testKey, DataRoot: root, Legacy: "legacy-node-pw"}, time.Second)
			if err != nil {
				t.Fatalf("DialServer to a port without a salt: %v", err)
			}
			c.Close()
			if got := srv.passwords(); len(got) != 1 || got[0] != "legacy-node-pw" {
				t.Fatalf("passwords offered = %q, want only the legacy one", got)
			}
		})
	}
}

// The salt of a port assignment lives beside the node key, in <dataRoot>/.rcon,
// outside every server's bind-mounted <dataRoot>/<id>: the salt as hex and the
// id of the server it was drawn for, in a 0600 file of a 0700 directory.
func TestSaltFileLivesBesideTheKey(t *testing.T) {
	root := t.TempDir()
	path := SaltPath(root, 26600)
	if want := filepath.Join(root, ".rcon", "port-26600"); path != want {
		t.Fatalf("SaltPath = %q, want %q", path, want)
	}
	if filepath.Dir(path) != filepath.Dir(KeyPath(root)) {
		t.Fatalf("salt dir %q is not the key dir %q", filepath.Dir(path), filepath.Dir(KeyPath(root)))
	}
	if err := AssignSalt(root, 26600, "a", testSalt); err != nil {
		t.Fatalf("AssignSalt: %v", err)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != "000102030405060708090a0b0c0d0e0f a\n" {
		t.Fatalf("salt file = %q, want the salt as hex, then the server it was drawn for", b)
	}
	if runtime.GOOS != "windows" {
		fi, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm() != 0o600 {
			t.Fatalf("salt file mode = %v, want 0600", fi.Mode().Perm())
		}
		di, err := os.Stat(filepath.Dir(path))
		if err != nil {
			t.Fatal(err)
		}
		if di.Mode().Perm() != 0o700 {
			t.Fatalf("salt dir mode = %v, want 0700", di.Mode().Perm())
		}
	}
}

// A new assignment of a port replaces the salt the previous assignment left.
// This is what makes a reused port's password new: the tenant who held the port
// before knows only the password of the old salt.
func TestAssignSaltReplacesThePreviousAssignment(t *testing.T) {
	root := t.TempDir()
	if err := AssignSalt(root, 26600, "x", testSalt); err != nil {
		t.Fatalf("first assignment: %v", err)
	}
	if err := AssignSalt(root, 26600, "y", otherSalt); err != nil {
		t.Fatalf("second assignment: %v", err)
	}
	got, err := ReadSalt(root, 26600)
	if err != nil {
		t.Fatalf("ReadSalt: %v", err)
	}
	if !bytes.Equal(got, otherSalt) {
		t.Fatalf("salt after reassignment = %x, want the new one %x", got, otherSalt)
	}
	if ServerPassword(testKey, 26600, got) == ServerPassword(testKey, 26600, testSalt) {
		t.Fatal("the reassigned port kept its previous tenant's password")
	}
}

// A salt of the wrong size is a caller bug and is never written: the reader
// would take the file for a damaged one.
func TestAssignSaltRejectsWrongSize(t *testing.T) {
	root := t.TempDir()
	if err := AssignSalt(root, 26600, "a", []byte{1, 2, 3}); err == nil {
		t.Fatal("AssignSalt wrote a 3-byte salt")
	}
	if _, err := os.Stat(SaltPath(root, 26600)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("salt file after a refused write: %v, want none", err)
	}
}

// ReadSalt tells "no assignment recorded" (os.ErrNotExist) apart from a file
// that is not a salt (ErrSaltDamaged).
func TestReadSaltErrors(t *testing.T) {
	root := t.TempDir()
	if _, err := ReadSalt(root, 26600); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("ReadSalt of a port without a salt: %v, want os.ErrNotExist", err)
	}
	path := SaltPath(root, 26600)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, content := range []string{"", "zz\n", hex.EncodeToString(testSalt)[:30] + "\n", hex.EncodeToString(testKey) + "\n"} {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := ReadSalt(root, 26600); !errors.Is(err, ErrSaltDamaged) {
			t.Errorf("ReadSalt of %q: %v, want ErrSaltDamaged", content, err)
		}
	}
}

// EnsureSalt records a salt for a port that has none — a container created
// before per-server passwords, on its first start after the release — and keeps
// it from then on: a salt that changed on every start would recreate the
// container on every start, and would cut the platform's RCON to it whenever
// the container outlived the salt.
func TestEnsureSaltCreatesOnceThenKeeps(t *testing.T) {
	root := t.TempDir()
	draws := 0
	fresh := func() ([]byte, error) {
		draws++
		if draws == 1 {
			return testSalt, nil
		}
		return otherSalt, nil
	}
	first, err := EnsureSalt(root, 26600, "a", fresh)
	if err != nil {
		t.Fatalf("first EnsureSalt: %v", err)
	}
	second, err := EnsureSalt(root, 26600, "a", fresh)
	if err != nil {
		t.Fatalf("second EnsureSalt: %v", err)
	}
	if !bytes.Equal(first, testSalt) || !bytes.Equal(second, testSalt) {
		t.Fatalf("EnsureSalt = %x then %x, want %x both times", first, second, testSalt)
	}
	if draws != 1 {
		t.Fatalf("fresh salts drawn = %d, want 1 (an existing salt is kept)", draws)
	}
}

// A salt file that is not a salt does not block the server's start: EnsureSalt
// replaces it with a fresh one, and the server simply gets a new password.
func TestEnsureSaltReplacesADamagedFile(t *testing.T) {
	root := t.TempDir()
	path := SaltPath(root, 26600)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("paper-global.yml contents\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := EnsureSalt(root, 26600, "a", func() ([]byte, error) { return otherSalt, nil })
	if err != nil {
		t.Fatalf("EnsureSalt over a damaged file: %v", err)
	}
	if !bytes.Equal(got, otherSalt) {
		t.Fatalf("EnsureSalt = %x, want the fresh %x", got, otherSalt)
	}
	if back, err := ReadSalt(root, 26600); err != nil || !bytes.Equal(back, otherSalt) {
		t.Fatalf("ReadSalt after the repair = %x, %v; want %x", back, err, otherSalt)
	}
}

// Two starts racing on a port without a salt end up with ONE salt: the one
// that landed first. Otherwise a container could be created with a password
// derived from a salt the other caller then overwrote.
func TestEnsureSaltRacersAgree(t *testing.T) {
	root := t.TempDir()
	const racers = 8
	var wg sync.WaitGroup
	got := make([][]byte, racers)
	errs := make([]error, racers)
	for i := 0; i < racers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			got[i], errs[i] = EnsureSalt(root, 26600, "a", NewSalt)
		}(i)
	}
	wg.Wait()
	onDisk, err := ReadSalt(root, 26600)
	if err != nil {
		t.Fatalf("ReadSalt: %v", err)
	}
	for i := range got {
		if errs[i] != nil {
			t.Fatalf("racer %d: %v", i, errs[i])
		}
		if !bytes.Equal(got[i], onDisk) {
			t.Fatalf("racer %d got salt %x, the file holds %x", i, got[i], onDisk)
		}
	}
}

// A salt is only ever handed to the server it was drawn for (delta review,
// rcon-stale-salt-reuse). A port can reach a new server without Provision — the
// old image during a rollback window hands a freed port out without recording
// a salt — and the new holder's first start must then draw a salt of its own:
// the previous holder's tenant read the password of the old one.
func TestEnsureSaltForAnotherServerDrawsANewSalt(t *testing.T) {
	root := t.TempDir()
	if err := AssignSalt(root, 26600, "x", testSalt); err != nil {
		t.Fatalf("AssignSalt: %v", err)
	}
	got, err := EnsureSalt(root, 26600, "y", func() ([]byte, error) { return otherSalt, nil })
	if err != nil {
		t.Fatalf("EnsureSalt for y: %v", err)
	}
	if !bytes.Equal(got, otherSalt) {
		t.Fatalf("EnsureSalt for y = %x, want the fresh %x", got, otherSalt)
	}
	if ServerPassword(testKey, 26600, got) == ServerPassword(testKey, 26600, testSalt) {
		t.Fatal("y got the RCON password of x's salt")
	}
	// The dialer reads the port's salt, so the file has to hold y's now.
	b, err := os.ReadFile(SaltPath(root, 26600))
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != "101112131415161718191a1b1c1d1e1f y\n" {
		t.Fatalf("salt file = %q, want y's fresh salt, named for y", b)
	}
}

// A salt file that names no server — a bare hex salt, as the first cut of
// per-server passwords wrote it — cannot show whose assignment it was: it is
// replaced by a fresh salt named for the server now starting on the port.
func TestEnsureSaltReplacesASaltThatNamesNoServer(t *testing.T) {
	root := t.TempDir()
	path := SaltPath(root, 26600)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("000102030405060708090a0b0c0d0e0f\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := EnsureSalt(root, 26600, "y", func() ([]byte, error) { return otherSalt, nil })
	if err != nil {
		t.Fatalf("EnsureSalt over a salt that names no server: %v", err)
	}
	if !bytes.Equal(got, otherSalt) {
		t.Fatalf("EnsureSalt = %x, want the fresh %x", got, otherSalt)
	}
	if b, _ := os.ReadFile(path); string(b) != "101112131415161718191a1b1c1d1e1f y\n" {
		t.Fatalf("salt file = %q, want y's fresh salt, named for y", b)
	}
}

// The dialer reads only the salt: the server id beside it changes nothing about
// the password it derives, and a salt file that names no server still opens the
// container it was made for until that container's next start.
func TestReadSaltIgnoresTheServerID(t *testing.T) {
	root := t.TempDir()
	path := SaltPath(root, 26600)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, content := range []string{
		"000102030405060708090a0b0c0d0e0f x\n",
		"000102030405060708090a0b0c0d0e0f\n",
	} {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		got, err := ReadSalt(root, 26600)
		if err != nil || !bytes.Equal(got, testSalt) {
			t.Errorf("ReadSalt of %q = %x, %v; want %x", content, got, err, testSalt)
		}
	}
}

// Racers starting the new holder of a port agree on ONE fresh salt, the one on
// disk — none keeps the previous holder's, and none returns a salt another
// racer then overwrote (a container created with it could not be dialed).
func TestEnsureSaltRacersForANewServerAgree(t *testing.T) {
	root := t.TempDir()
	if err := AssignSalt(root, 26600, "x", testSalt); err != nil {
		t.Fatalf("AssignSalt: %v", err)
	}
	const racers = 8
	var wg sync.WaitGroup
	got := make([][]byte, racers)
	errs := make([]error, racers)
	for i := 0; i < racers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			got[i], errs[i] = EnsureSalt(root, 26600, "y", NewSalt)
		}(i)
	}
	wg.Wait()
	onDisk, err := ReadSalt(root, 26600)
	if err != nil {
		t.Fatalf("ReadSalt: %v", err)
	}
	if bytes.Equal(onDisk, testSalt) {
		t.Fatal("the port kept x's salt")
	}
	for i := range got {
		if errs[i] != nil {
			t.Fatalf("racer %d: %v", i, errs[i])
		}
		if !bytes.Equal(got[i], onDisk) {
			t.Fatalf("racer %d got salt %x, the file holds %x", i, got[i], onDisk)
		}
	}
}

// saltMu orders only this process's starts. Another PROCESS can record the
// port's salt between EnsureSalt's read (no file) and its hard link, which
// then fails because the file exists. What that process recorded is kept only
// if it was drawn for the server now starting. One drawn for another server,
// or one that names none, is replaced like any other stranger's salt. Keeping
// it would start this server with a password the other server's tenant can
// derive. The fresh seam runs after the read and before the link, so writing
// the competing record there is exactly that race.
func TestEnsureSaltAfterAnotherProcessRecordedTheSalt(t *testing.T) {
	for _, tc := range []struct {
		name     string
		theirs   string // what the other process recorded on the port
		want     []byte // the salt EnsureSalt must hand to y
		wantFile string // the salt file afterwards: what the dialer reads
	}{
		{"drawn for another server", "000102030405060708090a0b0c0d0e0f other\n", otherSalt, "101112131415161718191a1b1c1d1e1f y\n"},
		{"names no server", "000102030405060708090a0b0c0d0e0f\n", otherSalt, "101112131415161718191a1b1c1d1e1f y\n"},
		{"drawn for this server", "000102030405060708090a0b0c0d0e0f y\n", testSalt, "000102030405060708090a0b0c0d0e0f y\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			path := SaltPath(root, 26600)
			fresh := func() ([]byte, error) {
				// The other process, after our read found no file and before
				// our link. installFile, not AssignSalt: saltMu is held here.
				if err := installFile(path, tc.theirs, true); err != nil {
					return nil, err
				}
				return otherSalt, nil
			}
			got, err := EnsureSalt(root, 26600, "y", fresh)
			if err != nil {
				t.Fatalf("EnsureSalt(y): %v", err)
			}
			if !bytes.Equal(got, tc.want) {
				t.Errorf("EnsureSalt(y) = %x, want %x", got, tc.want)
			}
			b, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if string(b) != tc.wantFile {
				t.Errorf("salt file = %q, want %q", b, tc.wantFile)
			}
		})
	}
}

// A server id is whatever passed the API's gates — files.ValidateServerID and a
// lower-case check — so spaces and newlines can be in it. It is kept verbatim
// and matched exactly: an odd id must not lose its salt on every start (a new
// password, so a recreate, per start).
func TestEnsureSaltKeepsTheSaltOfAnOddServerID(t *testing.T) {
	for _, id := range []string{"two words", "trailing ", "two\nlines", "trailing\n"} {
		root := t.TempDir()
		first, err := EnsureSalt(root, 26600, id, NewSalt)
		if err != nil {
			t.Fatalf("%q: first EnsureSalt: %v", id, err)
		}
		second, err := EnsureSalt(root, 26600, id, NewSalt)
		if err != nil {
			t.Fatalf("%q: second EnsureSalt: %v", id, err)
		}
		if !bytes.Equal(first, second) {
			t.Errorf("%q: salt changed between two starts (%x, then %x)", id, first, second)
		}
	}
}

// A salt is drawn for some server or not at all: an empty id would match every
// salt file that names no server — exactly the file that must not be trusted.
func TestSaltsRefuseAnEmptyServerID(t *testing.T) {
	root := t.TempDir()
	if err := AssignSalt(root, 26600, "", testSalt); err == nil {
		t.Error("AssignSalt recorded a salt for an empty server id")
	}
	if _, err := EnsureSalt(root, 26600, "", NewSalt); err == nil {
		t.Error("EnsureSalt handed out a salt for an empty server id")
	}
	if _, err := os.Stat(SaltPath(root, 26600)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("salt file after the refusals: %v, want none", err)
	}
}

// Deleting a server forgets every salt drawn for it on the node — found by the
// id each file records, because the callers that delete a server know only its
// id, and a server re-provisioned onto another port leaves a salt naming it on
// the old one. Nothing else is touched: a salt drawn for another server (the
// port a deleted row names may already be that server's; removing its salt
// would cut the platform's RCON to it until its next start), a salt that names
// no server, a damaged file — EnsureSalt never hands any of those to a server
// it was not drawn for.
func TestForgetSaltsRemovesOnlyTheServersOwnSalts(t *testing.T) {
	root := t.TempDir()
	for port, id := range map[int]string{26600: "x", 26601: "x", 26602: "y"} {
		if err := AssignSalt(root, port, id, testSalt); err != nil {
			t.Fatalf("AssignSalt(%d, %s): %v", port, id, err)
		}
	}
	legacy, damaged := "000102030405060708090a0b0c0d0e0f\n", "not-a-salt x\n"
	if err := os.WriteFile(SaltPath(root, 26603), []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(SaltPath(root, 26604), []byte(damaged), 0o600); err != nil {
		t.Fatal(err)
	}

	n, err := ForgetSalts(root, "x")
	if err != nil || n != 2 {
		t.Fatalf("ForgetSalts(x) = %d, %v; want 2, nil", n, err)
	}
	for _, port := range []int{26600, 26601} {
		if _, err := os.Stat(SaltPath(root, port)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("x's salt on port %d after ForgetSalts(x): %v, want none", port, err)
		}
	}
	if b, _ := os.ReadFile(SaltPath(root, 26602)); string(b) != "000102030405060708090a0b0c0d0e0f y\n" {
		t.Errorf("y's salt after ForgetSalts(x) = %q, want it kept", b)
	}
	if b, _ := os.ReadFile(SaltPath(root, 26603)); string(b) != legacy {
		t.Errorf("salt that names no server after ForgetSalts(x) = %q, want it kept", b)
	}
	if b, _ := os.ReadFile(SaltPath(root, 26604)); string(b) != damaged {
		t.Errorf("damaged salt file after ForgetSalts(x) = %q, want it kept", b)
	}

	if n, err := ForgetSalts(root, "x"); err != nil || n != 0 {
		t.Fatalf("second ForgetSalts(x) = %d, %v; want 0, nil", n, err)
	}
	if n, err := ForgetSalts(t.TempDir(), "x"); err != nil || n != 0 {
		t.Fatalf("ForgetSalts on a node without .rcon = %d, %v; want 0, nil", n, err)
	}
	if _, err := ForgetSalts(root, ""); err == nil {
		t.Fatal("ForgetSalts accepted an empty server id")
	}
}

// NewSalt draws 16 random bytes; two draws never agree in practice.
func TestNewSaltIsFreshEveryTime(t *testing.T) {
	a, err := NewSalt()
	if err != nil {
		t.Fatal(err)
	}
	b, err := NewSalt()
	if err != nil {
		t.Fatal(err)
	}
	if len(a) != 16 || len(b) != 16 {
		t.Fatalf("salt sizes = %d, %d; want 16", len(a), len(b))
	}
	if bytes.Equal(a, b) {
		t.Fatalf("two draws returned the same salt %x", a)
	}
}

// The node key is created once, persisted, and the SAME key comes back on every
// later start — every running container's password depends on it.
func TestLoadOrCreateKeyCreatesOnceAndPersists(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".rcon", "key")
	k1, err := LoadOrCreateKey(path)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if len(k1) != 32 {
		t.Fatalf("key length = %d, want 32 bytes", len(k1))
	}
	k2, err := LoadOrCreateKey(path)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	if hex.EncodeToString(k1) != hex.EncodeToString(k2) {
		t.Fatal("reload returned a different key: every running server's RCON password would change")
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(b)) != hex.EncodeToString(k1) {
		t.Fatalf("key file = %q, want the key as hex", b)
	}
	if runtime.GOOS != "windows" {
		fi, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm() != 0o600 {
			t.Fatalf("key file mode = %v, want 0600", fi.Mode().Perm())
		}
	}
}

// A damaged key file is an error here, never silently replaced: a new key would
// orphan the password of every container already created on this node, so
// replacing it is the caller's explicit, alerted decision (cmd/controlplane's
// loadRconKey), not a side effect of loading.
func TestLoadOrCreateKeyRefusesCorruptFile(t *testing.T) {
	path := keyInStateDir(t)
	if err := os.WriteFile(path, []byte("not-a-key\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadOrCreateKey(path); err == nil {
		t.Fatal("LoadOrCreateKey accepted a corrupt key file")
	}
	b, _ := os.ReadFile(path)
	if string(b) != "not-a-key\n" {
		t.Fatalf("corrupt key file was overwritten: %q", b)
	}
}

// A damaged key is reported as ErrKeyDamaged, so a caller can tell it from an
// I/O error (an unreadable disk must stay fatal) and decide what to do with it.
func TestLoadOrCreateKeyDamagedIsErrKeyDamaged(t *testing.T) {
	path := keyInStateDir(t)
	if err := os.WriteFile(path, []byte("not-a-key\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadOrCreateKey(path); !errors.Is(err, ErrKeyDamaged) {
		t.Fatalf("LoadOrCreateKey of a damaged file: %v, want ErrKeyDamaged", err)
	}
}

// keyInStateDir returns where a node keeps its key, <root>/.rcon/key, with the
// directory made as this package makes it (0700), so a damaged key is judged as
// a key and not refused for the directory it sits in (see statedir_test.go for
// that). A t.TempDir() is 0755 on Linux, which is not a state dir.
func keyInStateDir(t *testing.T) string {
	t.Helper()
	path := KeyPath(t.TempDir())
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}
