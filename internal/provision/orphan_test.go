package provision

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"mchost/internal/lifecycle"
	"mchost/internal/store"
)

// orphanNow pins the Provisioner clock for the quarantine tests, so the name a
// leftover is moved aside to is known in advance.
var orphanNow = time.Date(2026, 9, 24, 12, 34, 56, 0, time.UTC)

const orphanStamp = "20260924T123456Z"

// createdEngine is the part of lifecycle's fake engine these tests read back
// (Created) or steer (SetCreateFails: the next n container creates fail).
type createdEngine interface {
	Created(name string) (lifecycle.ContainerSpec, bool)
	SetCreateFails(n int)
}

// orphanFixture is a provisioner over fresh data and backup roots, with its
// clock pinned to orphanNow and the log captured.
func orphanFixture(t *testing.T) (p *Provisioner, eng createdEngine, dataRoot, backupRoot string, logs *bytes.Buffer) {
	t.Helper()
	fake := lifecycle.NewFakeEngine()
	eng = fake
	dataRoot, backupRoot = t.TempDir(), t.TempDir()
	p = New(fake, NewPortAllocator(25600, 25699), Config{
		Image: "itzg/minecraft-server", DefaultVersion: "1.21.4", RconPassword: "rc",
		CpusPerServer: 1, RconPortOffset: 1000, DataRoot: dataRoot, BackupRoot: backupRoot,
	}, nil)
	p.now = func() time.Time { return orphanNow }
	logs = &bytes.Buffer{}
	old := log.Writer()
	log.SetOutput(logs)
	t.Cleanup(func() { log.SetOutput(old) })
	return p, eng, dataRoot, backupRoot, logs
}

// plantWorld writes what a previous tenant's server leaves behind: a world and
// a plugin.
func plantWorld(t *testing.T, dir string) {
	t.Helper()
	for rel, body := range map[string]string{
		"world/level.dat":        "someone else's world",
		"plugins/Essentials.jar": "someone else's plugin",
	} {
		p := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func freshSrv(id string) store.Server {
	return store.Server{ID: id, Container: "mc_" + id, Type: "PAPER", Version: "1.21.4", RamMB: 2048}
}

func mustRead(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(b)
}

func assertAbsent(t *testing.T, path, why string) {
	t.Helper()
	if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("%s must not exist (%s), Lstat err = %v", path, why, err)
	}
}

// The bug (prod audit 2026-09-23): a server created under an id whose directory
// was left on the node booted on that directory — someone else's world,
// plugins and configs. A fresh create must move the leftover aside, whole, and
// start from an empty directory.
func TestProvisionFreshMovesAnOrphanedDataDirAside(t *testing.T) {
	p, eng, dataRoot, _, logs := orphanFixture(t)
	plantWorld(t, filepath.Join(dataRoot, "s1"))

	if _, err := p.ProvisionFresh(context.Background(), freshSrv("s1"), nil); err != nil {
		t.Fatalf("ProvisionFresh: %v", err)
	}

	dataDir := filepath.Join(dataRoot, "s1")
	assertAbsent(t, filepath.Join(dataDir, "world"), "the new server must not boot on the previous tenant's world")
	assertAbsent(t, filepath.Join(dataDir, "plugins"), "the new server must not load the previous tenant's plugins")
	if fi, err := os.Stat(dataDir); err != nil || !fi.IsDir() {
		t.Fatalf("the new server's data dir must exist as a directory: %v", err)
	}

	aside := filepath.Join(dataRoot, ".orphans", "s1-"+orphanStamp)
	if got := mustRead(t, filepath.Join(aside, "world", "level.dat")); got != "someone else's world" {
		t.Fatalf("moved-aside world = %q, want the leftover's bytes intact", got)
	}
	if got := mustRead(t, filepath.Join(aside, "plugins", "Essentials.jar")); got != "someone else's plugin" {
		t.Fatalf("moved-aside plugin = %q, want the leftover's bytes intact", got)
	}
	if runtime.GOOS != "windows" { // NTFS has no Unix permission bits to read back
		fi, err := os.Stat(filepath.Join(dataRoot, ".orphans"))
		if err != nil {
			t.Fatal(err)
		}
		if perm := fi.Mode().Perm(); perm != 0o700 {
			t.Fatalf(".orphans perm = %v, want 0700 (customer data from another tenant sits in it)", perm)
		}
	}

	wantAlert := "ALERT orphan data dir moved aside: s1 -> " + aside
	if !strings.Contains(logs.String(), wantAlert) {
		t.Fatalf("log must carry %q, got:\n%s", wantAlert, logs.String())
	}
	spec, ok := eng.Created("mc_s1")
	if !ok {
		t.Fatal("the container must still be created once the leftover is out of the way")
	}
	if spec.DataDir != dataDir {
		t.Fatalf("container DataDir = %q, want %q", spec.DataDir, dataDir)
	}
}

// An empty directory carries nothing of anyone's: it is reused as is, with no
// quarantine and no ALERT.
func TestProvisionFreshReusesAnEmptyDataDir(t *testing.T) {
	p, eng, dataRoot, _, logs := orphanFixture(t)
	dataDir := filepath.Join(dataRoot, "s1")
	if err := os.Mkdir(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(dataDir)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := p.ProvisionFresh(context.Background(), freshSrv("s1"), nil); err != nil {
		t.Fatalf("ProvisionFresh: %v", err)
	}

	after, err := os.Stat(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(before, after) {
		t.Fatal("an empty data dir must be reused, not replaced")
	}
	assertAbsent(t, filepath.Join(dataRoot, ".orphans"), "nothing was moved aside")
	if strings.Contains(logs.String(), "ALERT") {
		t.Fatalf("an empty dir is not an incident, got:\n%s", logs.String())
	}
	if _, ok := eng.Created("mc_s1"); !ok {
		t.Fatal("container not created")
	}
}

// A regular file where the data dir belongs is not something to move aside and
// build over: the create is refused, the file is left exactly where it is for
// an operator, and nothing — no port, no container — is taken.
func TestProvisionFreshRefusesAFileAtTheDataDirPath(t *testing.T) {
	p, eng, dataRoot, _, logs := orphanFixture(t)
	path := filepath.Join(dataRoot, "s1")
	if err := os.WriteFile(path, []byte("not a dir"), 0o644); err != nil {
		t.Fatal(err)
	}

	_, err := p.ProvisionFresh(context.Background(), freshSrv("s1"), nil)
	if !errors.Is(err, ErrFreshPathNotDir) {
		t.Fatalf("err = %v, want ErrFreshPathNotDir", err)
	}
	if got := mustRead(t, path); got != "not a dir" {
		t.Fatalf("the file must be left untouched, got %q", got)
	}
	assertAbsent(t, filepath.Join(dataRoot, ".orphans"), "a refusal moves nothing")
	if _, ok := eng.Created("mc_s1"); ok {
		t.Fatal("no container may be created when the create is refused")
	}
	if port, err := p.ports.Allocate(nil); err != nil || port != 25600 {
		t.Fatalf("a refused create must hold no port reservation: next Allocate = %d, %v; want 25600", port, err)
	}
	if !strings.Contains(logs.String(), "ALERT ") || !strings.Contains(logs.String(), path) {
		t.Fatalf("the refusal must be an ALERT naming %s, got:\n%s", path, logs.String())
	}
}

// Re-provision (a lost container) and a move's target go through plain
// Provision: the directory there IS the server's own — the one it ran on, or
// the one the move just imported — and must be used exactly as it is, never
// moved aside.
func TestProvisionKeepsAnExistingDataDirOnReprovision(t *testing.T) {
	p, eng, dataRoot, _, logs := orphanFixture(t)
	dataDir := filepath.Join(dataRoot, "s1")
	plantWorld(t, dataDir)

	if _, err := p.Provision(context.Background(), freshSrv("s1"), nil); err != nil {
		t.Fatalf("Provision: %v", err)
	}

	if got := mustRead(t, filepath.Join(dataDir, "world", "level.dat")); got != "someone else's world" {
		t.Fatalf("re-provision must keep the server's own world, got %q", got)
	}
	assertAbsent(t, filepath.Join(dataRoot, ".orphans"), "plain Provision never quarantines")
	if strings.Contains(logs.String(), "ALERT") {
		t.Fatalf("plain Provision must not alert, got:\n%s", logs.String())
	}
	if _, ok := eng.Created("mc_s1"); !ok {
		t.Fatal("container not created")
	}
}

// An earlier quarantine that happens to carry the same name (same id, same
// second) is never overwritten or merged into: the new leftover gets a name of
// its own.
func TestProvisionFreshNeverOverwritesAnEarlierQuarantine(t *testing.T) {
	p, _, dataRoot, _, logs := orphanFixture(t)
	earlier := filepath.Join(dataRoot, ".orphans", "s1-"+orphanStamp)
	if err := os.MkdirAll(earlier, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(earlier, "marker"), []byte("earlier quarantine"), 0o644); err != nil {
		t.Fatal(err)
	}
	plantWorld(t, filepath.Join(dataRoot, "s1"))

	if _, err := p.ProvisionFresh(context.Background(), freshSrv("s1"), nil); err != nil {
		t.Fatalf("ProvisionFresh: %v", err)
	}

	if got := mustRead(t, filepath.Join(earlier, "marker")); got != "earlier quarantine" {
		t.Fatalf("the earlier quarantine was disturbed: %q", got)
	}
	assertAbsent(t, filepath.Join(earlier, "world"), "the new leftover must not be merged into the earlier quarantine")
	second := earlier + "-2"
	if got := mustRead(t, filepath.Join(second, "world", "level.dat")); got != "someone else's world" {
		t.Fatalf("the new leftover must land in %s, got %q", second, got)
	}
	if !strings.Contains(logs.String(), "ALERT orphan data dir moved aside: s1 -> "+second) {
		t.Fatalf("the ALERT must name where the leftover really went, got:\n%s", logs.String())
	}
}

// When .orphans itself is not a plain directory, nothing can be moved aside
// safely: the create is refused and the leftover stays where it is.
func TestProvisionFreshRefusesWhenOrphansIsNotADirectory(t *testing.T) {
	p, eng, dataRoot, _, logs := orphanFixture(t)
	if err := os.WriteFile(filepath.Join(dataRoot, ".orphans"), []byte("stray"), 0o644); err != nil {
		t.Fatal(err)
	}
	plantWorld(t, filepath.Join(dataRoot, "s1"))

	_, err := p.ProvisionFresh(context.Background(), freshSrv("s1"), nil)
	if !errors.Is(err, ErrFreshPathNotDir) {
		t.Fatalf("err = %v, want ErrFreshPathNotDir", err)
	}
	if got := mustRead(t, filepath.Join(dataRoot, "s1", "world", "level.dat")); got != "someone else's world" {
		t.Fatalf("the leftover must stay in place on a refusal, got %q", got)
	}
	if _, ok := eng.Created("mc_s1"); ok {
		t.Fatal("no container may be created when the create is refused")
	}
	if !strings.Contains(logs.String(), "ALERT ") {
		t.Fatalf("the refusal must be an ALERT, got:\n%s", logs.String())
	}
}

// Defense in depth behind the API's own id checks: an id that is not one path
// component, or that names the platform's own dot-prefixed state beside the
// data (.rcon's node key, .orphans itself), is refused before anything is
// looked at — the quarantine renames whole directories.
func TestProvisionFreshRefusesAnIDThatIsNotAServerID(t *testing.T) {
	p, eng, dataRoot, _, _ := orphanFixture(t)
	rconDir := filepath.Join(dataRoot, ".rcon")
	if err := os.MkdirAll(rconDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rconDir, "key"), []byte("node key"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"", ".", "..", "../s1", "a/b", ".rcon", ".orphans"} {
		if _, err := p.ProvisionFresh(context.Background(), freshSrv(id), nil); err == nil {
			t.Fatalf("id %q: want a refusal", id)
		}
		if _, ok := eng.Created("mc_" + id); ok {
			t.Fatalf("id %q: no container may be created for an invalid id", id)
		}
	}
	if got := mustRead(t, filepath.Join(rconDir, "key")); got != "node key" {
		t.Fatalf(".rcon/key must be untouched, got %q", got)
	}
	assertAbsent(t, filepath.Join(dataRoot, ".orphans"), "no id here is a server's, so nothing is moved aside")
}

// A link where the new server's data dir belongs — pointing at another
// tenant's dir, say — must never be followed, moved or built over: the create
// is refused, the link and what it points at are left exactly as they are.
func TestProvisionFreshRefusesALinkAtTheDataDirPath(t *testing.T) {
	p, eng, dataRoot, _, logs := orphanFixture(t)
	victim := filepath.Join(dataRoot, "victim")
	plantWorld(t, victim)
	link := filepath.Join(dataRoot, "s1")
	makeDirLink(t, link, victim)

	_, err := p.ProvisionFresh(context.Background(), freshSrv("s1"), nil)
	if !errors.Is(err, ErrFreshPathNotDir) {
		t.Fatalf("err = %v, want ErrFreshPathNotDir", err)
	}
	fi, err := os.Lstat(link)
	if err != nil {
		t.Fatalf("the link must still be in place: %v", err)
	}
	if fi.Mode().Type() == fs.ModeDir {
		t.Fatalf("%s was replaced by a plain directory", link)
	}
	if got := mustRead(t, filepath.Join(victim, "world", "level.dat")); got != "someone else's world" {
		t.Fatalf("the link's target must be untouched, got %q", got)
	}
	assertAbsent(t, filepath.Join(dataRoot, ".orphans"), "a refusal moves nothing")
	if _, ok := eng.Created("mc_s1"); ok {
		t.Fatal("no container may be created when the create is refused")
	}
	if !strings.Contains(logs.String(), "ALERT ") || !strings.Contains(logs.String(), link) {
		t.Fatalf("the refusal must be an ALERT naming %s, got:\n%s", link, logs.String())
	}
}

// A backup dir left under the new id is the same leak one step removed: the
// backup sweep adopts every archive it finds in <backupRoot>/<id> into that
// server's backup list (api.AdoptOrphanBackups), which would hand the new
// owner the previous one's restore points — restorable and downloadable. The
// free-tier reaper leaves exactly such a dir behind on purpose
// (DeprovisionKeepBackup), and a failed move leaves one on its target.
func TestProvisionFreshMovesAnOrphanedBackupDirAside(t *testing.T) {
	p, _, _, backupRoot, logs := orphanFixture(t)
	old := filepath.Join(backupRoot, "s1")
	if err := os.MkdirAll(old, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(old, "b-old.tar.gz"), []byte("someone else's backup"), 0o644); err != nil {
		t.Fatal(err)
	}

	if _, err := p.ProvisionFresh(context.Background(), freshSrv("s1"), nil); err != nil {
		t.Fatalf("ProvisionFresh: %v", err)
	}

	assertAbsent(t, filepath.Join(old, "b-old.tar.gz"), "the sweep would adopt it as the new server's backup")
	aside := filepath.Join(backupRoot, ".orphans", "s1-"+orphanStamp)
	if got := mustRead(t, filepath.Join(aside, "b-old.tar.gz")); got != "someone else's backup" {
		t.Fatalf("moved-aside archive = %q, want the leftover's bytes intact", got)
	}
	wantAlert := "ALERT orphan backup dir moved aside: s1 -> " + aside
	if !strings.Contains(logs.String(), wantAlert) {
		t.Fatalf("log must carry %q, got:\n%s", wantAlert, logs.String())
	}
}

// Re-provision never touches the backup dir: those archives are the server's
// own restore points.
func TestProvisionKeepsTheBackupDirOnReprovision(t *testing.T) {
	p, _, _, backupRoot, _ := orphanFixture(t)
	own := filepath.Join(backupRoot, "s1")
	if err := os.MkdirAll(own, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(own, "b1.tar.gz"), []byte("own backup"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Provision(context.Background(), freshSrv("s1"), nil); err != nil {
		t.Fatalf("Provision: %v", err)
	}
	if got := mustRead(t, filepath.Join(own, "b1.tar.gz")); got != "own backup" {
		t.Fatalf("re-provision must keep the server's own backups, got %q", got)
	}
	assertAbsent(t, filepath.Join(backupRoot, ".orphans"), "plain Provision never quarantines")
}

// A file where the new server's backup dir belongs refuses the create like one
// at its data dir: it is left in place for an operator.
func TestProvisionFreshRefusesAFileAtTheBackupDirPath(t *testing.T) {
	p, eng, _, backupRoot, logs := orphanFixture(t)
	path := filepath.Join(backupRoot, "s1")
	if err := os.WriteFile(path, []byte("not a dir"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := p.ProvisionFresh(context.Background(), freshSrv("s1"), nil)
	if !errors.Is(err, ErrFreshPathNotDir) {
		t.Fatalf("err = %v, want ErrFreshPathNotDir", err)
	}
	if got := mustRead(t, path); got != "not a dir" {
		t.Fatalf("the file must be left untouched, got %q", got)
	}
	if _, ok := eng.Created("mc_s1"); ok {
		t.Fatal("no container may be created when the create is refused")
	}
	if !strings.Contains(logs.String(), "ALERT ") || !strings.Contains(logs.String(), path) {
		t.Fatalf("the refusal must be an ALERT naming %s, got:\n%s", path, logs.String())
	}
}

// A refusal on the backup side must not follow a data dir already moved
// aside: that is half a quarantine — the new id is refused, and a leftover
// that was sitting at <dataRoot>/<id> has been renamed under .orphans for a
// create that never happened. Every check, on both roots, runs before the
// first rename (orphan-guard review, M-1).
func TestProvisionFreshRefusalOnTheBackupPathLeavesTheDataDirInPlace(t *testing.T) {
	p, eng, dataRoot, backupRoot, _ := orphanFixture(t)
	plantWorld(t, filepath.Join(dataRoot, "s1"))
	if err := os.WriteFile(filepath.Join(backupRoot, "s1"), []byte("not a dir"), 0o644); err != nil {
		t.Fatal(err)
	}

	_, err := p.ProvisionFresh(context.Background(), freshSrv("s1"), nil)
	if !errors.Is(err, ErrFreshPathNotDir) {
		t.Fatalf("err = %v, want ErrFreshPathNotDir", err)
	}
	if got := mustRead(t, filepath.Join(dataRoot, "s1", "world", "level.dat")); got != "someone else's world" {
		t.Fatalf("the data dir must stay where it was on a refusal, got %q", got)
	}
	assertAbsent(t, filepath.Join(dataRoot, ".orphans"), "a refused create moves nothing, on either root")
	if _, ok := eng.Created("mc_s1"); ok {
		t.Fatal("no container may be created when the create is refused")
	}
}

// The same for .orphans itself: when the backup root's .orphans is not a
// directory, the backup leftover cannot be moved aside — so neither may the
// data leftover be.
func TestProvisionFreshRefusalOnTheBackupOrphansDirLeavesBothLeftoversInPlace(t *testing.T) {
	p, eng, dataRoot, backupRoot, _ := orphanFixture(t)
	plantWorld(t, filepath.Join(dataRoot, "s1"))
	oldBackup := filepath.Join(backupRoot, "s1", "b-old.tar.gz")
	if err := os.MkdirAll(filepath.Dir(oldBackup), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(oldBackup, []byte("someone else's backup"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(backupRoot, ".orphans"), []byte("stray"), 0o644); err != nil {
		t.Fatal(err)
	}

	_, err := p.ProvisionFresh(context.Background(), freshSrv("s1"), nil)
	if !errors.Is(err, ErrFreshPathNotDir) {
		t.Fatalf("err = %v, want ErrFreshPathNotDir", err)
	}
	if got := mustRead(t, filepath.Join(dataRoot, "s1", "world", "level.dat")); got != "someone else's world" {
		t.Fatalf("the data leftover must stay where it was on a refusal, got %q", got)
	}
	if got := mustRead(t, oldBackup); got != "someone else's backup" {
		t.Fatalf("the backup leftover must stay where it was on a refusal, got %q", got)
	}
	assertAbsent(t, filepath.Join(dataRoot, ".orphans"), "a refused create moves nothing, on either root")
	if _, ok := eng.Created("mc_s1"); ok {
		t.Fatal("no container may be created when the create is refused")
	}
}

// A fresh create that fails after the claim — here the container create —
// has already seeded <dataRoot>/<id>. CreateServer's rollback deletes only the
// row, so those seeds stayed, and the next create of the same id found a
// non-empty dir and raised a real ALERT over data that was nobody's
// (orphan-guard review, M-2). The claim guaranteed the dir held nothing of
// anyone's, so the failed create takes it back — and only it: a leftover the
// claim moved aside stays exactly where it went.
func TestProvisionFreshFailureRemovesTheDataDirItSeeded(t *testing.T) {
	p, eng, dataRoot, _, logs := orphanFixture(t)
	plantWorld(t, filepath.Join(dataRoot, "s1"))
	eng.SetCreateFails(1)

	if _, err := p.ProvisionFresh(context.Background(), freshSrv("s1"), nil); err == nil {
		t.Fatal("want the container create's failure")
	}
	assertAbsent(t, filepath.Join(dataRoot, "s1"), "a failed fresh create must not leave what it seeded behind")
	aside := filepath.Join(dataRoot, ".orphans", "s1-"+orphanStamp)
	if got := mustRead(t, filepath.Join(aside, "world", "level.dat")); got != "someone else's world" {
		t.Fatalf("the leftover moved aside before the failure must be untouched, got %q", got)
	}

	// The retry finds nothing under the id: no ALERT, no second quarantine.
	logs.Reset()
	if _, err := p.ProvisionFresh(context.Background(), freshSrv("s1"), nil); err != nil {
		t.Fatalf("retry: %v", err)
	}
	if strings.Contains(logs.String(), "ALERT") {
		t.Fatalf("the retry of a failed create must not alert over its own seeds, got:\n%s", logs.String())
	}
	assertAbsent(t, aside+"-2", "nothing was left for the retry to move aside")
}

// na-1 keeps the live cluster CA and certificates in <dataRoot>/cluster — an
// undotted resident of the data root (files.dataRootResidents). The id checks
// here refused only multi-part and dot-prefixed ids, so a fresh create named
// "cluster" that reached the node would have moved the CA dir aside as an
// "orphan" (orphan-guard review, M-6). The node applies the same id rule the
// API does (files.ValidateServerID), residents included, case folded; so does
// the move's target clear, which would delete it outright.
func TestProvisionFreshAndClearNeverTouchTheClusterCADir(t *testing.T) {
	p, eng, dataRoot, _, _ := orphanFixture(t)
	ca := filepath.Join(dataRoot, "cluster", "ca.pem")
	if err := os.MkdirAll(filepath.Dir(ca), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ca, []byte("cluster CA"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"cluster", "Cluster"} {
		if _, err := p.ProvisionFresh(context.Background(), freshSrv(id), nil); err == nil {
			t.Fatalf("ProvisionFresh(%q): want a refusal", id)
		}
		if _, ok := eng.Created("mc_" + id); ok {
			t.Fatalf("ProvisionFresh(%q) created a container", id)
		}
		if err := p.Clear(context.Background(), freshSrv(id)); err == nil {
			t.Fatalf("Clear(%q): want a refusal", id)
		}
	}
	if got := mustRead(t, ca); got != "cluster CA" {
		t.Fatalf("the cluster CA was touched: %q", got)
	}
	assertAbsent(t, filepath.Join(dataRoot, ".orphans"), "the CA dir is not an orphan")
}

// plantKeptBackup is what the free-tier reaper leaves on the node: the backup
// it took right before the deprovision, in the server's backup dir.
func plantKeptBackup(t *testing.T, backupRoot, id, body string) string {
	t.Helper()
	dir := filepath.Join(backupRoot, id)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "b-reap.tar.gz"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

// The free-tier reaper keeps a deprovisioned server's backup dir for the
// nightly offsite mirror (DeprovisionKeepBackup). Left at <backupRoot>/<id>, it
// was mirrored to R2 worlds/<id> every night for good: once the id was created
// again on another node, both nodes wrote that key, and the reaped owner's
// world overwrote the new owner's off-box copy — which an offsite restore of the
// new server would then have restored. The reap now sets the dir aside under
// .orphans, which the mirror uploads once to orphans/<name>, and a later create
// of the id on this node finds nothing under it.
func TestDeprovisionKeepBackupSetsTheBackupDirAside(t *testing.T) {
	p, _, dataRoot, backupRoot, logs := orphanFixture(t)
	plantWorld(t, filepath.Join(dataRoot, "s1"))
	kept := plantKeptBackup(t, backupRoot, "s1", "the reaped owner's last backup")

	if err := p.DeprovisionKeepBackup(context.Background(), freshSrv("s1")); err != nil {
		t.Fatalf("DeprovisionKeepBackup: %v", err)
	}

	assertAbsent(t, kept, "the nightly mirror would keep writing worlds/s1 from it")
	aside := filepath.Join(backupRoot, OrphansDir, "s1-reaped-"+orphanStamp)
	if got := mustRead(t, filepath.Join(aside, "b-reap.tar.gz")); got != "the reaped owner's last backup" {
		t.Fatalf("kept archive = %q, want it intact under %s", got, aside)
	}
	assertAbsent(t, filepath.Join(dataRoot, "s1"), "the data dir goes, as before")
	if strings.Contains(logs.String(), "ALERT") {
		t.Fatalf("a reap is routine, not an ALERT:\n%s", logs.String())
	}
	if !strings.Contains(logs.String(), aside) {
		t.Fatalf("the log must say where the kept backup went (%s), got:\n%s", aside, logs.String())
	}

	// The id is created again on this node: nothing under it to move aside.
	logs.Reset()
	if _, err := p.ProvisionFresh(context.Background(), freshSrv("s1"), nil); err != nil {
		t.Fatalf("ProvisionFresh: %v", err)
	}
	if strings.Contains(logs.String(), "ALERT") {
		t.Fatalf("the create must find nothing to move aside, got:\n%s", logs.String())
	}
	entries, err := os.ReadDir(filepath.Join(backupRoot, OrphansDir))
	if err != nil || len(entries) != 1 || entries[0].Name() != filepath.Base(aside) {
		t.Fatalf("backup .orphans = %v (%v), want the reaped backup alone", entries, err)
	}
	assertAbsent(t, filepath.Join(dataRoot, OrphansDir), "nothing of the reaped server's was left in the data root")
}

// An id reaped again within the same second keeps both backups: the earlier
// one is never overwritten or merged into.
func TestDeprovisionKeepBackupNeverOverwritesAnEarlierKeptBackup(t *testing.T) {
	p, _, _, backupRoot, _ := orphanFixture(t)
	earlier := filepath.Join(backupRoot, OrphansDir, "s1-reaped-"+orphanStamp)
	if err := os.MkdirAll(earlier, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(earlier, "b-reap.tar.gz"), []byte("the first owner's backup"), 0o644); err != nil {
		t.Fatal(err)
	}
	plantKeptBackup(t, backupRoot, "s1", "the second owner's backup")

	if err := p.DeprovisionKeepBackup(context.Background(), freshSrv("s1")); err != nil {
		t.Fatalf("DeprovisionKeepBackup: %v", err)
	}

	if got := mustRead(t, filepath.Join(earlier, "b-reap.tar.gz")); got != "the first owner's backup" {
		t.Fatalf("the earlier kept backup was overwritten: %q", got)
	}
	if got := mustRead(t, filepath.Join(earlier+"-2", "b-reap.tar.gz")); got != "the second owner's backup" {
		t.Fatalf("the second kept backup must land in %s-2, got %q", earlier, got)
	}
}

// Anything but a plain directory at the kept path is left where it is, with an
// ALERT: moving a link or a file aside would hide the one thing an operator
// has to look at.
func TestDeprovisionKeepBackupLeavesANonDirectoryInPlace(t *testing.T) {
	p, _, _, backupRoot, logs := orphanFixture(t)
	path := filepath.Join(backupRoot, "s1")
	if err := os.WriteFile(path, []byte("not a directory"), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := p.DeprovisionKeepBackup(context.Background(), freshSrv("s1")); err == nil {
		t.Fatal("want an error for a kept path that is not a directory")
	}

	if got := mustRead(t, path); got != "not a directory" {
		t.Fatalf("the file at the kept path was touched: %q", got)
	}
	assertAbsent(t, filepath.Join(backupRoot, OrphansDir), "nothing may be moved aside")
	if !strings.Contains(logs.String(), "ALERT ") || !strings.Contains(logs.String(), path) {
		t.Fatalf("the refusal must be an ALERT naming %s, got:\n%s", path, logs.String())
	}
}
