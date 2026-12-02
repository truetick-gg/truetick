package provision

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mchost/internal/serverprops"
	"mchost/internal/store"
)

// chownCall records one chownFile invocation plus the state the target was in
// at that moment, so a test can pin ordering (chown must land on the temp file
// before the rename, never on the live path afterwards).
type chownCall struct {
	path string
	uid  int
	gid  int
}

// fakeOwnership swaps every ownership seam for the duration of a test and
// returns the recorded chown calls. owners maps an ABSOLUTE path to the (uid,
// gid) that ownership lookup should report; paths absent from the map report
// ok=false.
//
// It swaps the jail's root-relative seams (jailOwnerOf/jailLchown) the jailed
// data-dir writers use, plus the legacy absolute-path chownFile seam that
// writePumpkinConfigSeed — the one writer not yet jailed — still calls (until
// B03 moves it onto the jail). The jail seams
// are translated back to absolute paths via root.Name() (the data dir), so a
// test keeps asserting on absolute paths whichever writer it exercises — they
// all land in one recorded call list against one owners map. (B02 removed the
// statOwner seam this helper used to swap: nothing reads ownership by path any
// more.)
func fakeOwnership(t *testing.T, owners map[string][2]int, chownErr error) *[]chownCall {
	t.Helper()
	origChown := chownFile
	origJailOwner, origJailLchown := jailOwnerOf, jailLchown
	t.Cleanup(func() {
		chownFile = origChown
		jailOwnerOf, jailLchown = origJailOwner, origJailLchown
	})

	var calls []chownCall
	lookup := func(abs string) (int, int, bool) {
		o, ok := owners[abs]
		if !ok {
			return 0, 0, false
		}
		return o[0], o[1], true
	}
	chownFile = func(path string, uid, gid int) error {
		calls = append(calls, chownCall{path: path, uid: uid, gid: gid})
		return chownErr
	}
	jailOwnerOf = func(root *os.Root, name string) (int, int, bool) {
		return lookup(filepath.Join(root.Name(), name))
	}
	jailLchown = func(root *os.Root, name string, uid, gid int) error {
		calls = append(calls, chownCall{path: filepath.Join(root.Name(), name), uid: uid, gid: gid})
		return chownErr
	}
	return &calls
}

func TestAcceptsTransfersWrittenFresh(t *testing.T) {
	dir := t.TempDir()
	srv := store.Server{Type: "PAPER", Version: "1.21.4"}
	if err := writeAcceptsTransfers(srv, dir); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(dir, "server.properties"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "accepts-transfers=true") {
		t.Fatalf("missing key: %s", b)
	}
}

// The server itself rewrites server.properties with the vanilla default
// (accepts-transfers=false) on every run — enforcement must flip it back and
// keep every other line byte-identical.
func TestAcceptsTransfersFlipsFalsePreservesRest(t *testing.T) {
	dir := t.TempDir()
	orig := "#Minecraft server properties\nmotd=hi\naccepts-transfers=false\nonline-mode=true\n"
	if err := os.WriteFile(filepath.Join(dir, "server.properties"), []byte(orig), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := writeAcceptsTransfers(store.Server{Type: "PURPUR", Version: "1.20.6"}, dir); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(filepath.Join(dir, "server.properties"))
	want := "#Minecraft server properties\nmotd=hi\naccepts-transfers=true\nonline-mode=true\n"
	if string(got) != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
}

func TestAcceptsTransfersSkipsIneligible(t *testing.T) {
	for _, srv := range []store.Server{
		{Type: "FORGE", Version: "1.21.4"},
		{Type: "PAPER", Version: "1.20.4"},
		{Type: "FABRIC", Version: "LATEST"},
	} {
		dir := t.TempDir()
		if err := writeAcceptsTransfers(srv, dir); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(filepath.Join(dir, "server.properties")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s/%s: file must not be created", srv.Type, srv.Version)
		}
	}
}

// Every wake re-enforces the flag (see writeAcceptsTransfers doc comment), so
// the steady-state boot must be a pure read with no write attempt at all —
// otherwise every wake pays a truncate-then-write window for nothing. Pin
// this by making the file read-only: a rewrite attempt would fail on it,
// so a nil return here proves the writer took the skip path.
func TestAcceptsTransfersSkipsWriteWhenAlreadyCorrect(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "server.properties")
	content := "#Minecraft server properties\nmotd=hi\naccepts-transfers=true\nonline-mode=true\n"
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o444); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(path, 0o644) })

	if err := writeAcceptsTransfers(store.Server{Type: "PURPUR", Version: "1.20.6"}, dir); err != nil {
		t.Fatalf("expected skip-if-unchanged to avoid writing the read-only file, got: %v", err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != content {
		t.Fatalf("content changed despite skip path:\ngot:\n%s\nwant:\n%s", got, content)
	}
}

// The write goes through a temp file + rename, and rename replaces the inode —
// so the new file is owned by whoever runs the control-plane/agent (root in our
// containers), not by the game container's uid. That silently strips the game
// server of write access to its own server.properties: Paper degrades to
// "Can not write to file server.properties, skipping", and itzg's set-properties
// step dies outright with AccessDeniedException on the next settings change, so
// the container exits 1 before Java ever starts. Incident 2026-07-20: elmsmp
// (paying) could not boot after its owner toggled the whitelist; the file had
// been root-owned since 2026-07-16. Enforcement must therefore hand the
// replacement file back to the original owner before the rename.
func TestAcceptsTransfersPreservesFileOwner(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "server.properties")
	if err := os.WriteFile(path, []byte("motd=hi\naccepts-transfers=false\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// The game container runs as uid/gid 1000; the writer runs as root.
	calls := fakeOwnership(t, map[string][2]int{path: {1000, 1000}}, nil)

	if err := writeAcceptsTransfers(store.Server{Type: "PAPER", Version: "1.21.11"}, dir); err != nil {
		t.Fatal(err)
	}

	if len(*calls) != 1 {
		t.Fatalf("want exactly one chown, got %d: %+v", len(*calls), *calls)
	}
	got := (*calls)[0]
	if got.uid != 1000 || got.gid != 1000 {
		t.Errorf("chown to %d:%d, want 1000:1000 (the owner of the file being replaced)", got.uid, got.gid)
	}
	if got.path == path {
		t.Errorf("chown targeted the live path %q — it must target the temp file, before the rename", got.path)
	}
	if !strings.HasPrefix(got.path, path) {
		t.Errorf("chown path %q is not the same-dir temp file for %q", got.path, path)
	}
}

// A server whose properties file does not exist yet gets one created by us.
// There is no previous owner to inherit, so the data dir decides: itzg owns it
// as the game uid, and a root-owned file dropped into it reproduces the same
// AccessDenied class on the very first settings change.
func TestAcceptsTransfersFreshFileInheritsDataDirOwner(t *testing.T) {
	dir := t.TempDir()
	calls := fakeOwnership(t, map[string][2]int{dir: {1000, 1000}}, nil)

	if err := writeAcceptsTransfers(store.Server{Type: "PAPER", Version: "1.21.11"}, dir); err != nil {
		t.Fatal(err)
	}

	if len(*calls) != 1 {
		t.Fatalf("want exactly one chown, got %d: %+v", len(*calls), *calls)
	}
	if got := (*calls)[0]; got.uid != 1000 || got.gid != 1000 {
		t.Errorf("chown to %d:%d, want 1000:1000 (the data dir owner)", got.uid, got.gid)
	}
}

// Renaming a file we could not hand back to its owner is exactly the bug, so a
// failed chown must abandon the write rather than publish a root-owned file:
// the old content stays, no temp file is left behind, and the caller hears
// about it (provision wraps this error) instead of the breakage surfacing days
// later as a container that will not boot.
func TestAcceptsTransfersAbortsWriteWhenChownFails(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "server.properties")
	orig := "motd=hi\naccepts-transfers=false\n"
	if err := os.WriteFile(path, []byte(orig), 0o644); err != nil {
		t.Fatal(err)
	}
	fakeOwnership(t, map[string][2]int{path: {1000, 1000}}, errors.New("operation not permitted"))

	err := writeAcceptsTransfers(store.Server{Type: "PAPER", Version: "1.21.11"}, dir)
	if err == nil {
		t.Fatal("want an error when the replacement file cannot be chowned back")
	}

	got, readErr := os.ReadFile(path)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if string(got) != orig {
		t.Errorf("original content was replaced despite the failed chown:\ngot:\n%s\nwant:\n%s", got, orig)
	}
	entries, readErr := os.ReadDir(dir)
	if readErr != nil {
		t.Fatal(readErr)
	}
	for _, e := range entries {
		if e.Name() != "server.properties" {
			t.Errorf("leftover temp file after aborted write: %s", e.Name())
		}
	}
}

// A SIGKILL mid-write must never leave a truncated/empty server.properties
// (deploy restarts kill in-flight wakes routinely). Enforce this by writing
// through a same-dir temp file + rename: after a normal write, no temp file
// should remain and the target content must be exactly right.
func TestAcceptsTransfersWriteIsAtomicViaRename(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "server.properties")
	orig := "#Minecraft server properties\nmotd=hi\naccepts-transfers=false\nonline-mode=true\n"
	if err := os.WriteFile(path, []byte(orig), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := writeAcceptsTransfers(store.Server{Type: "PURPUR", Version: "1.20.6"}, dir); err != nil {
		t.Fatal(err)
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Name() != "server.properties" {
			t.Fatalf("leftover temp file in dir after write: %s", e.Name())
		}
	}
	got, _ := os.ReadFile(path)
	want := "#Minecraft server properties\nmotd=hi\naccepts-transfers=true\nonline-mode=true\n"
	if string(got) != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
}

// writeAcceptsTransfers' whole enforce-each-boot technique rests on ONE
// unstated fact: the itzg image HAS an ACCEPTS_TRANSFERS env
// (files/property-definitions.json maps it), and mc-image-helper's
// SetPropertiesCommand only overwrites a property whose env var is actually
// set (`if (envValue != null)`) — so our pre-start write survives precisely
// because we never set that variable.
//
// Until now that was a comment. online-mode is what happens when the same
// argument stops holding and nobody notices: it IS in serverprops, so BuildEnv
// emitted it, itzg overwrote the file from it, and the network render lost
// silently for the entire life of the branch. The day someone adds
// accepts-transfers to the editable set — a reasonable-looking one-line change
// — the transfers mechanism loses the same way, with the same silence: Limbo's
// Transfer landing just stops working (spec 2026-07-14-wake-limbo-design §5).
//
// This is the cheap instrument that turns the comment into a checked claim.
func TestAcceptsTransfersHasNoEnvOfOurs(t *testing.T) {
	if p, ok := serverprops.Lookup("accepts-transfers"); ok {
		t.Fatalf("accepts-transfers is now an editable property (env %q), so BuildEnv can emit it and itzg will overwrite the file from it — writeAcceptsTransfers no longer works. Either force the value in BuildEnv the way networkOwnsOnlineMode does, or drop the property.", p.Env)
	}
	for _, k := range serverprops.EnvKeys() {
		if k == "ACCEPTS_TRANSFERS" {
			t.Fatal("ACCEPTS_TRANSFERS reached the emitted env-key set — writeAcceptsTransfers' pre-start write is now overwritten inside the container")
		}
	}

	// The behavioural half: even handed the property outright, BuildEnv must
	// emit nothing for it. This is what would go red on the one-line addition
	// above, in the layer that actually decides.
	srv := store.Server{
		ID: "s1", Type: "PAPER", Version: "1.21.1", RamMB: 2048,
		Properties: map[string]string{"accepts-transfers": "false"},
	}
	if !acceptsTransfersEligible(srv) {
		t.Fatal("fixture must be a server the enforce-each-boot write applies to")
	}
	env, err := BuildEnv(srv, nil, Config{RconPassword: "x", DefaultVersion: "1.21.1"}, false, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if v, ok := env["ACCEPTS_TRANSFERS"]; ok {
		t.Fatalf("BuildEnv emitted ACCEPTS_TRANSFERS=%q — itzg's in-container pass now wins over our server.properties write, exactly as it did for online-mode", v)
	}
}
