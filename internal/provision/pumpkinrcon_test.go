package provision

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mchost/internal/lifecycle"
	"mchost/internal/store"
)

// pumpkin.go writes and reads nothing but through the jail: the whole file is
// scanned the way jail_guard_test.go scans the files B01 migrated, so a bare
// os path call (or one of this package's symlink-following helpers) added to
// any Pumpkin writer later fails here on every OS.
func TestPumpkinConfigWritersStayInTheJail(t *testing.T) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "pumpkin.go", nil, 0)
	if err != nil {
		t.Fatalf("parse pumpkin.go: %v", err)
	}
	osName := osImportName(f)
	for _, decl := range f.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Body == nil {
			continue
		}
		for _, v := range bannedPathOpsIn(fn.Body, osName) {
			t.Errorf("pumpkin.go: %s calls %s on a data-dir path — it must go through the jail (jailfs.go), or a tenant symlink escapes the data dir (sec-01)", fn.Name.Name, v)
		}
	}
}

// restampRconPassword edits exactly one line — the password key of the
// [networking.rcon] table — and nothing else. Every case below is a literal
// input and a literal expected output.
func TestRestampRconPassword(t *testing.T) {
	const pw = "9f7c8aa406fe5834607d0fb2ba430696"
	cases := []struct {
		name    string
		in      string
		want    string
		changed bool
	}{
		{
			name:    "the seed as we wrote it before per-server passwords",
			in:      "white_list = false\n\n[networking.rcon]\nenabled = true\naddress = \"0.0.0.0:25575\"\npassword = \"legacy-node-pw\"\n\n[world]\nautosave_ticks = 6000\n",
			want:    "white_list = false\n\n[networking.rcon]\nenabled = true\naddress = \"0.0.0.0:25575\"\npassword = \"" + pw + "\"\n\n[world]\nautosave_ticks = 6000\n",
			changed: true,
		},
		{
			name:    "rewritten by Pumpkin: logging sub-table follows, other tables untouched",
			in:      "[networking.query]\nenabled = false\n\n[networking.rcon]\nenabled = true\naddress = \"0.0.0.0:25575\"\npassword = 'legacy-node-pw'\nmax_connections = 10\n\n[networking.rcon.logging]\nwrong_password = true\n",
			want:    "[networking.query]\nenabled = false\n\n[networking.rcon]\nenabled = true\naddress = \"0.0.0.0:25575\"\npassword = '" + pw + "'\nmax_connections = 10\n\n[networking.rcon.logging]\nwrong_password = true\n",
			changed: true,
		},
		{
			name:    "a password key in another table is not ours",
			in:      "[networking.proxy]\npassword = \"keep-me\"\n\n[networking.rcon]\nenabled = true\npassword = \"old\"\n",
			want:    "[networking.proxy]\npassword = \"keep-me\"\n\n[networking.rcon]\nenabled = true\npassword = \"" + pw + "\"\n",
			changed: true,
		},
		{
			name:    "only the quoted value changes: indentation, spacing, CRLF and a trailing comment survive",
			in:      "[ networking.rcon ] # remote console\r\n  password=\"old\" # set by the platform\r\nenabled = true\r\n",
			want:    "[ networking.rcon ] # remote console\r\n  password=\"" + pw + "\" # set by the platform\r\nenabled = true\r\n",
			changed: true,
		},
		{
			name:    "already the server's own password: no change",
			in:      "[networking.rcon]\npassword = \"" + pw + "\"\n",
			want:    "[networking.rcon]\npassword = \"" + pw + "\"\n",
			changed: false,
		},
		{
			name:    "no rcon table (the community's own file): untouched",
			in:      "# edited by the community\n",
			want:    "# edited by the community\n",
			changed: false,
		},
		{
			name:    "rcon table without a password line: untouched",
			in:      "[networking.rcon]\nenabled = false\n",
			want:    "[networking.rcon]\nenabled = false\n",
			changed: false,
		},
		{
			name:    "a multi-line string cannot be replaced in place: untouched",
			in:      "[networking.rcon]\npassword = \"\"\"\nold\"\"\"\n",
			want:    "[networking.rcon]\npassword = \"\"\"\nold\"\"\"\n",
			changed: false,
		},
		{
			name:    "an unterminated string is not something to guess about: untouched",
			in:      "[networking.rcon]\npassword = \"old\n",
			want:    "[networking.rcon]\npassword = \"old\n",
			changed: false,
		},
		{
			name:    "the same key under an array-of-tables header is not the rcon table",
			in:      "[networking.rcon]\nenabled = true\n[[networking.rcon.users]]\npassword = \"x\"\n",
			want:    "[networking.rcon]\nenabled = true\n[[networking.rcon.users]]\npassword = \"x\"\n",
			changed: false,
		},
	}
	// A value that would need escaping is never written: every derived password
	// is hex, so anything else means a caller bug, not a config to rewrite.
	quoted := "[networking.rcon]\npassword = \"old\"\n"
	if got, changed := restampRconPassword([]byte(quoted), `a"b`); changed || string(got) != quoted {
		t.Errorf("a password needing escaping was written: %q (changed=%v)", got, changed)
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, changed := restampRconPassword([]byte(tc.in), pw)
			if string(got) != tc.want {
				t.Errorf("content:\n got %q\nwant %q", got, tc.want)
			}
			if changed != tc.changed {
				t.Errorf("changed = %v, want %v", changed, tc.changed)
			}
		})
	}
}

// pumpkinProv is a provisioner whose node has an RCON key and a PUMPKIN image
// profile. RconPortOffset 1000 puts the first server's RCON on host port 26600,
// whose password for rconTestKey under the pinned salt (pinRconSalt) is
// aef67d02b55a24b74d1d7c47b2c11fa4 (computed outside this code, see rconTestKey).
func pumpkinProv(t *testing.T, eng lifecycle.Engine, root string, key []byte) *Provisioner {
	t.Helper()
	cfg := rconCfg(root, key)
	cfg.Profiles = func(serverType string) (ImageProfile, bool) {
		if serverType != "PUMPKIN" {
			return ImageProfile{}, false
		}
		return ImageProfile{Image: "ghcr.io/pumpkin-mc/pumpkin:sha-deadbee", GamePort: 25565, DataMount: "/pumpkin", DefaultMemoryMB: 4096}, true
	}
	return New(eng, NewPortAllocator(25600, 25699), cfg, nil)
}

// stubJailChown swaps the jail's ownership seams (jailfs.go) for a test: the
// Pumpkin writers hand their files to uid 2613 through jailLchown now, not
// through the absolute-path chownFile, and a test process can do neither (a
// non-root CI runner cannot give a file away; Windows cannot chown at all).
// Nothing is really chowned and every owner lookup reports "unknown". record,
// when non-nil, sees each chown under the absolute path it lands on — a temp
// file writeOwnedAtomic creates is reported as the file it is renamed into,
// because chowning that temp IS chowning the file (same inode after rename).
func stubJailChown(t *testing.T, record func(path string, uid, gid int)) {
	t.Helper()
	origLchown, origOwnerOf := jailLchown, jailOwnerOf
	t.Cleanup(func() { jailLchown, jailOwnerOf = origLchown, origOwnerOf })
	jailOwnerOf = func(*os.Root, string) (int, int, bool) { return 0, 0, false }
	jailLchown = func(root *os.Root, name string, uid, gid int) error {
		if record != nil {
			// Strip the jail's temp suffix so a chown of the temp file reports as
			// the final name (same inode after rename). Cut at ".mchost" so this
			// survives either temp scheme: B01's "<name>.mchosttmp-<hex>" and
			// B02's "<name>.mchost-<hex>.tmp" both reduce to <name>, and a
			// direct write (createOwned) has no suffix to cut.
			final, _, _ := strings.Cut(name, ".mchost")
			record(filepath.Join(root.Name(), final), uid, gid)
		}
		return nil
	}
}

// noPumpkinChown turns the fixed-uid handoff off (as on a Windows dev box), so a
// content-focused test does not depend on the host OS or on being root.
func noPumpkinChown(t *testing.T) {
	t.Helper()
	orig := chownSupported
	chownSupported = func() bool { return false }
	t.Cleanup(func() { chownSupported = orig })
}

// A new Pumpkin server's pumpkin.toml carries the server's OWN RCON password —
// the derived one for its RCON host port — never the node-wide one (api-01).
func TestPumpkinTomlUsesDerivedPassword(t *testing.T) {
	noPumpkinChown(t)
	pinRconSalt(t)
	root := t.TempDir()
	p := pumpkinProv(t, lifecycle.NewFakeEngine(), root, rconTestKey())
	if _, err := p.Provision(context.Background(), store.Server{ID: "pk", Container: "mc_pk", Type: "PUMPKIN", RamMB: 4096}, nil); err != nil {
		t.Fatalf("provision: %v", err)
	}
	b, err := os.ReadFile(filepath.Join(root, "pk", "pumpkin.toml"))
	if err != nil {
		t.Fatalf("read seed: %v", err)
	}
	if !strings.Contains(string(b), `password = "aef67d02b55a24b74d1d7c47b2c11fa4"`) {
		t.Fatalf("seed does not carry the server's own RCON password:\n%s", b)
	}
	if strings.Contains(string(b), legacyNodePassword) {
		t.Fatalf("seed carries the node-wide RCON password:\n%s", b)
	}
}

// The two Pumpkin servers that exist already were seeded with the node-wide
// password, and pumpkin.toml is seed-once, so a restart alone would never move
// them off it. EnsureCurrent (every start and wake) re-stamps the one line.
// The same step heals a server whose RCON port — and so password — changed.
func TestEnsureCurrentRestampsPumpkinRconPassword(t *testing.T) {
	noPumpkinChown(t)
	pinRconSalt(t)
	root := t.TempDir()
	eng := lifecycle.NewFakeEngine()
	srv := store.Server{ID: "pk", Container: "mc_pk", Type: "PUMPKIN", RamMB: 4096, State: "hibernated"}

	legacy := pumpkinProv(t, eng, root, nil)
	addr, err := legacy.Provision(context.Background(), srv, nil)
	if err != nil {
		t.Fatalf("provision: %v", err)
	}
	srv.Addr = addr
	path := filepath.Join(root, "pk", "pumpkin.toml")
	before, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(before), `password = "`+legacyNodePassword+`"`) {
		t.Fatalf("setup: legacy seed = %q (err %v)", before, err)
	}

	keyed := pumpkinProv(t, eng, root, rconTestKey())
	if err := keyed.EnsureCurrent(context.Background(), srv); err != nil {
		t.Fatalf("EnsureCurrent: %v", err)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	want := strings.Replace(string(before), `password = "`+legacyNodePassword+`"`, `password = "aef67d02b55a24b74d1d7c47b2c11fa4"`, 1)
	if string(after) != want {
		t.Fatalf("pumpkin.toml after EnsureCurrent:\n got %q\nwant %q", after, want)
	}
}

// A node without a key changes nothing in an existing pumpkin.toml — today's
// behaviour, byte for byte.
func TestEnsureCurrentWithoutKeyLeavesPumpkinTomlAlone(t *testing.T) {
	noPumpkinChown(t)
	root := t.TempDir()
	eng := lifecycle.NewFakeEngine()
	srv := store.Server{ID: "pk", Container: "mc_pk", Type: "PUMPKIN", RamMB: 4096, State: "hibernated"}
	p := pumpkinProv(t, eng, root, nil)
	addr, err := p.Provision(context.Background(), srv, nil)
	if err != nil {
		t.Fatal(err)
	}
	srv.Addr = addr
	path := filepath.Join(root, "pk", "pumpkin.toml")
	custom := "[networking.rcon]\nenabled = true\npassword = \"their-own\"\n"
	if err := os.WriteFile(path, []byte(custom), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := p.EnsureCurrent(context.Background(), srv); err != nil {
		t.Fatalf("EnsureCurrent: %v", err)
	}
	if b, _ := os.ReadFile(path); string(b) != custom {
		t.Fatalf("pumpkin.toml changed on a node without a key: %q", b)
	}
}

// The re-stamped file is handed to Pumpkin's uid, like the seed: a root-owned
// config is one the game process cannot rewrite on boot.
func TestPumpkinRestampHandsFileToGameUID(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "pumpkin.toml")
	if err := os.WriteFile(path, []byte("[networking.rcon]\npassword = \"old\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	calls := fakeOwnership(t, map[string][2]int{}, nil)
	orig := chownSupported
	chownSupported = func() bool { return true }
	t.Cleanup(func() { chownSupported = orig })

	if err := syncPumpkinRconPassword(store.Server{ID: "pk", Type: "PUMPKIN"}, "9f7c8aa406fe5834607d0fb2ba430696", dir); err != nil {
		t.Fatalf("sync: %v", err)
	}
	if len(*calls) == 0 {
		t.Fatal("re-stamped pumpkin.toml was not handed to the game uid")
	}
	for _, c := range *calls {
		if c.uid != pumpkinUID || c.gid != pumpkinGID {
			t.Fatalf("chown %s to %d:%d, want %d:%d", c.path, c.uid, c.gid, pumpkinUID, pumpkinGID)
		}
		if !strings.HasPrefix(filepath.Base(c.path), "pumpkin.toml") {
			t.Fatalf("chown of %s, want only pumpkin.toml (or its same-dir temp)", c.path)
		}
	}
}

// Nothing to sync is not an error: another type, no data dir on this node, or
// no pumpkin.toml (Pumpkin then runs on its own defaults, as before).
func TestSyncPumpkinRconPasswordNoOps(t *testing.T) {
	dir := t.TempDir()
	if err := syncPumpkinRconPassword(store.Server{ID: "s1", Type: "PAPER"}, "pw", dir); err != nil {
		t.Fatalf("PAPER: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "pumpkin.toml")); !os.IsNotExist(err) {
		t.Fatal("wrote pumpkin.toml for a PAPER server")
	}
	if err := syncPumpkinRconPassword(store.Server{ID: "pk", Type: "PUMPKIN"}, "pw", filepath.Join(dir, "gone")); err != nil {
		t.Fatalf("missing data dir: %v", err)
	}
	if err := syncPumpkinRconPassword(store.Server{ID: "pk", Type: "PUMPKIN"}, "pw", dir); err != nil {
		t.Fatalf("missing pumpkin.toml: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "pumpkin.toml")); !os.IsNotExist(err) {
		t.Fatal("sync created pumpkin.toml; seeding is Provision's job")
	}
}
