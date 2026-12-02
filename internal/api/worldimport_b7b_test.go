package api

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"mchost/internal/backup"
	"mchost/internal/cluster"
	"mchost/internal/lifecycle"
	"mchost/internal/store"
)

// R-N4 B7b (ADR-0102 §5): a world import runs in two phases. The world-import
// route stages the upload on the server's node; CommitWorldImport then runs
// like a restore — the server's files are snapshotted first ("Before world
// import", 72 hours) and only then are the staged files swapped in.

// importOpRouter is the world-op fixture's router with a staged import: the
// commit swaps the staged worlds in for the ones on disk, the discard drops
// them. Both are recorded in order with the snapshot.
type importOpRouter struct {
	*worldOpRouter
	staged    map[string]bool // worlds the staged archive brings; nil once committed or discarded
	commitErr error
	onDiscard func() // runs as the staged files are dropped
	// nodes records the node each commit and discard was addressed to.
	nodes []string
}

func (r *importOpRouter) CommitWorldImport(_ context.Context, nodeID, _ string) error {
	r.note("commit")
	r.nodes = append(r.nodes, nodeID)
	if r.commitErr != nil {
		return r.commitErr
	}
	r.worlds, r.staged = r.staged, nil
	return nil
}

func (r *importOpRouter) DiscardWorldImport(_ context.Context, nodeID, _ string) error {
	r.note("discard")
	r.nodes = append(r.nodes, nodeID)
	if r.onDiscard != nil {
		r.onDiscard()
	}
	r.staged = nil
	return nil
}

// ListFiles lists the worlds on disk: what ActivateImportedWorld reads.
func (r *importOpRouter) ListFiles(context.Context, string, string) ([]cluster.FileEntry, error) {
	var out []cluster.FileEntry
	for w := range r.worlds {
		out = append(out, cluster.FileEntry{Name: w, IsDir: true})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// newImportFixture is the snapshot fixture (s1 of account a on node n1,
// stopped, level-name unset → "world", 30 GB of backup space) with "world" on
// disk and an archive bringing "The Harpy Express" staged on n1.
func newImportFixture(rows []backup.Backup) (snapshotFixture, *importOpRouter) {
	f := newSnapshotFixture(rows)
	srv := f.fc.m["s1"]
	srv.NodeID, srv.CreatedAt = "n1", time.Date(2026, 9, 1, 12, 0, 0, 0, time.UTC)
	f.fc.m["s1"] = srv
	f.routeRow = srv
	wr := &worldOpRouter{snapshotRouter: f.r, worlds: map[string]bool{"world": true}}
	ir := &importOpRouter{worldOpRouter: wr, staged: map[string]bool{"The Harpy Express": true}}
	f.svc.router = ir
	return f, ir
}

// commitImport is the route's second phase for an upload staged on node "n1":
// it claims the guard, as the route does before the upload, and hands it
// over. The context carries no caller — the route's does not. The row is the
// one the route read before the upload.
func (f snapshotFixture) commitImport(t *testing.T) (ImportedWorlds, error) {
	t.Helper()
	release, ok := f.svc.BackupOpTryAcquire("s1")
	if !ok {
		t.Fatal("the guard is busy before the import")
	}
	return f.svc.CommitWorldImport(context.Background(), release, f.routeRow, "n1")
}

func TestWorldImportTakesASafetySnapshotFirst(t *testing.T) {
	f, ir := newImportFixture(rowsOf(backup.KindAuto, 2*gib))
	before := time.Now()
	got, err := f.commitImport(t)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"snapshot", "commit"}; !reflect.DeepEqual(f.r.calls, want) {
		t.Fatalf("calls = %v, want %v — the files are saved before they are replaced", f.r.calls, want)
	}
	if len(f.r.unlocked) != 0 {
		t.Fatalf("%v ran outside the lifecycle lock — a wake could boot the server between them", f.r.unlocked)
	}
	snap := f.snapshotRow()
	if snap == nil || snap.Kind != backup.KindPreop || snap.Reason != backup.ReasonWorldImport || f.r.snapKind != backup.KindPreop {
		t.Fatalf("snapshot row = %+v (node asked for %q), want kind preop, reason world-import", snap, f.r.snapKind)
	}
	if snap.ExpiresAt == nil || snap.ExpiresAt.Before(before.Add(backup.PreopTTL)) {
		t.Fatalf("snapshot expires %v, want 72 hours from now", snap.ExpiresAt)
	}
	// The archive's sole world, not the one level-name named, is made active.
	if got.Activated != "The Harpy Express" || got.Active != "The Harpy Express" || !reflect.DeepEqual(got.Found, []string{"The Harpy Express"}) {
		t.Fatalf("report = %+v, want The Harpy Express activated", got)
	}
	if lvl := f.fc.m["s1"].Properties["level-name"]; lvl != "The Harpy Express" {
		t.Fatalf("level-name = %q", lvl)
	}
	if !ir.worlds["The Harpy Express"] {
		t.Fatal("the staged files were not swapped in")
	}
	if f.svc.BackupOpBusy("s1") {
		t.Fatal("the guard stayed held after the import")
	}
}

// No snapshot, no import: the files stay, the staged ones are dropped, and the
// refusal is in the activity log — once, under the server's account.
func TestWorldImportNotDoneWhenTheSnapshotFails(t *testing.T) {
	for _, createErr := range []error{errors.New("node disk full"), status.Error(codes.FailedPrecondition, "container running")} {
		f, ir := newImportFixture(rowsOf(backup.KindAuto, 2*gib))
		f.r.createErr = createErr
		// The staged files are dropped before the guard is let go: another
		// import staged under a free guard must not be dropped with them.
		heldAtDiscard := false
		ir.onDiscard = func() { heldAtDiscard = f.svc.BackupOpBusy("s1") }
		if st := status.Convert(ignoreReport(f.commitImport(t))); st.Code() != codes.FailedPrecondition || st.Message() != worldImportSnapshotFailedText {
			t.Fatalf("%v: got %v %q, want %q", createErr, st.Code(), st.Message(), worldImportSnapshotFailedText)
		}
		f.waitGuardFree(t) // the staged files are dropped behind the answer
		if want := []string{"snapshot", "discard"}; !reflect.DeepEqual(f.r.calls, want) {
			t.Fatalf("%v: calls = %v, want %v — nothing replaced, the staged files dropped", createErr, f.r.calls, want)
		}
		if !ir.worlds["world"] || ir.staged != nil {
			t.Fatalf("%v: on disk %v, staged %v", createErr, ir.worlds, ir.staged)
		}
		if len(f.as.inserted) != 1 || f.as.inserted[0].Action != "world.import_refused" || f.as.inserted[0].AccountID != "a" {
			t.Fatalf("%v: activity log = %+v, want one world.import_refused row for account a", createErr, f.as.inserted)
		}
		if f.svc.BackupOpBusy("s1") {
			t.Fatalf("%v: the guard stayed held", createErr)
		}
		if !heldAtDiscard {
			t.Fatalf("%v: the staged files were dropped after the guard was let go", createErr)
		}
	}
}

// ignoreReport drops the import report, keeping the error.
func ignoreReport(_ ImportedWorlds, err error) error { return err }

// A player's join can wake the server while the owner uploads (the route
// holds no lifecycle lock for the upload). The import answers at once: it does
// not wait for the lock — which a boot holds through its whole readiness loop
// — and then say "started" over a snapshot that never begins (B7b review, I1).
// The staged files are dropped, on the node they were staged on.
func TestWorldImportRefusesAServerWokenDuringTheUpload(t *testing.T) {
	for _, state := range []string{"starting", "running", "stopping"} {
		f, ir := newImportFixture(rowsOf(backup.KindAuto, 2*gib))
		f.svc.backupHandoffWait = time.Millisecond // a wait for the lock would answer "still running"
		srv := f.fc.m["s1"]
		srv.State = state
		f.fc.m["s1"] = srv
		f.ctl.onLock = func() { t.Errorf("%s: the import waited for the lifecycle lock", state) }
		if st := status.Convert(ignoreReport(f.commitImport(t))); st.Code() != codes.FailedPrecondition || st.Message() != WorldImportStoppedFirstText {
			t.Fatalf("%s: got %v %q, want %q", state, st.Code(), st.Message(), WorldImportStoppedFirstText)
		}
		f.waitGuardFree(t)
		if want := []string{"discard"}; !reflect.DeepEqual(f.r.calls, want) || !reflect.DeepEqual(ir.nodes, []string{"n1"}) {
			t.Fatalf("%s: calls = %v on %v, want %v on n1", state, f.r.calls, ir.nodes, want)
		}
		if ir.staged != nil {
			t.Fatalf("%s: staged %v", state, ir.staged)
		}
	}
}

// The answer does not wait for the discard either: on an agent it queues for
// the server's lock behind the very boot that refused the import. The guard
// stays held until the staged files are gone — another import of this server
// meanwhile is refused — and is let go after (B7b delta review, I-A).
func TestWorldImportAnswersBeforeItsDiscard(t *testing.T) {
	f, ir := newImportFixture(rowsOf(backup.KindAuto, 2*gib))
	srv := f.fc.m["s1"]
	srv.State = "starting"
	f.fc.m["s1"] = srv
	gate, reached := make(chan struct{}), make(chan struct{})
	ir.onDiscard = func() { close(reached); <-gate }
	answered := make(chan error, 1)
	go func() { answered <- ignoreReport(f.commitImport(t)) }()
	select {
	case err := <-answered:
		if status.Code(err) != codes.FailedPrecondition {
			t.Fatalf("got %v, want the refusal", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the answer waited for the discard")
	}
	<-reached
	if !f.svc.BackupOpBusy("s1") {
		t.Fatal("the guard was let go before the staged files were dropped")
	}
	close(gate)
	f.waitGuardFree(t)
}

// A server deleted during the upload, and one deleted and made again under its
// name — by its account or another — is not the server the upload was for:
// nothing is imported, and the staged files are dropped on the node they
// landed on (B7b delta review, I-B; review M1).
func TestWorldImportForAServerDeletedDuringTheUpload(t *testing.T) {
	for name, change := range map[string]func(f snapshotFixture){
		"deleted": func(f snapshotFixture) { delete(f.fc.m, "s1") },
		"made again by another account": func(f snapshotFixture) {
			srv := f.fc.m["s1"]
			srv.AccountID = "b"
			f.fc.m["s1"] = srv
		},
		"made again by its account": func(f snapshotFixture) {
			srv := f.fc.m["s1"]
			srv.CreatedAt = srv.CreatedAt.Add(time.Hour)
			f.fc.m["s1"] = srv
		},
	} {
		f, ir := newImportFixture(rowsOf(backup.KindAuto, 2*gib))
		change(f)
		if st := status.Convert(ignoreReport(f.commitImport(t))); st.Code() != codes.NotFound {
			t.Fatalf("%s: got %v %q, want NotFound", name, st.Code(), st.Message())
		}
		f.waitGuardFree(t)
		if want := []string{"discard"}; !reflect.DeepEqual(f.r.calls, want) || !reflect.DeepEqual(ir.nodes, []string{"n1"}) {
			t.Fatalf("%s: calls = %v on %v, want %v on n1", name, f.r.calls, ir.nodes, want)
		}
		if !ir.worlds["world"] || f.snapshotRow() != nil {
			t.Fatalf("%s: on disk %v, snapshot %+v — nothing may be imported", name, ir.worlds, f.snapshotRow())
		}
		// No activity-log line: it would land on a dead id, or on another
		// owner's server (B7b delta review 2, minor 2).
		if len(f.as.inserted) != 0 {
			t.Fatalf("%s: activity log = %+v, want nothing", name, f.as.inserted)
		}
	}
}

// A server moved off the node the upload landed on is answered before any
// snapshot — one on the new node would be kept 72 hours for nothing and count
// against the retry's backup space (B7b delta review, minor 3).
func TestWorldImportForAServerMovedDuringTheUpload(t *testing.T) {
	f, ir := newImportFixture(rowsOf(backup.KindAuto, 2*gib))
	srv := f.fc.m["s1"]
	srv.NodeID = "n2"
	f.fc.m["s1"] = srv
	f.ctl.onLock = func() { t.Error("the import waited for the lifecycle lock") }
	if st := status.Convert(ignoreReport(f.commitImport(t))); st.Code() != codes.FailedPrecondition || st.Message() != worldImportGoneText {
		t.Fatalf("got %v %q, want %q", st.Code(), st.Message(), worldImportGoneText)
	}
	f.waitGuardFree(t)
	if want := []string{"discard"}; !reflect.DeepEqual(f.r.calls, want) || !reflect.DeepEqual(ir.nodes, []string{"n1"}) {
		t.Fatalf("calls = %v on %v, want %v on n1", f.r.calls, ir.nodes, want)
	}
	if f.snapshotRow() != nil {
		t.Fatal("a snapshot was taken for an import that could not happen")
	}
}

// A row that cannot be read is not a deleted server: the answer says the
// server could not be checked, and nothing waits for the lock (B7b delta
// review 2, minor 2).
func TestWorldImportWhenTheServerCannotBeRead(t *testing.T) {
	f, ir := newImportFixture(rowsOf(backup.KindAuto, 2*gib))
	f.svc.SetNameStore(unreadableRows{})
	f.ctl.onLock = func() { t.Error("the import waited for the lifecycle lock") }
	if st := status.Convert(ignoreReport(f.commitImport(t))); st.Code() != codes.Unavailable || st.Message() != worldImportRowUnreadText {
		t.Fatalf("got %v %q, want Unavailable %q", st.Code(), st.Message(), worldImportRowUnreadText)
	}
	f.waitGuardFree(t)
	if want := []string{"discard"}; !reflect.DeepEqual(f.r.calls, want) || !reflect.DeepEqual(ir.nodes, []string{"n1"}) {
		t.Fatalf("calls = %v on %v, want %v on n1", f.r.calls, ir.nodes, want)
	}
}

// unreadableRows is a name store whose reads of the servers table fail.
type unreadableRows struct{ NameStore }

func (unreadableRows) FindServer(context.Context, string) (store.Server, bool, error) {
	return store.Server{}, false, errors.New("conn busy")
}

// The check under the lock stays the authority: a wake, a move, or a server
// made again under the name that lands between the answer's check and the
// lock is refused there. The log says the import failed — except for a server
// that is not the one the upload was for: that log is another owner's (B7b
// delta review 2, minor 2).
func TestWorldImportChecksTheServerAgainUnderTheLock(t *testing.T) {
	for name, c := range map[string]struct {
		change  func(*store.Server)
		code    codes.Code
		audited bool
	}{
		"woken":      {func(s *store.Server) { s.State = "running" }, codes.FailedPrecondition, true},
		"moved":      {func(s *store.Server) { s.NodeID = "n2" }, codes.FailedPrecondition, true},
		"made again": {func(s *store.Server) { s.AccountID = "b" }, codes.NotFound, false},
		"deleted":    {nil, codes.NotFound, false},
	} {
		f, ir := newImportFixture(rowsOf(backup.KindAuto, 2*gib))
		f.ctl.onLock = func() {
			if c.change == nil {
				delete(f.fc.m, "s1")
				return
			}
			srv := f.fc.m["s1"]
			c.change(&srv)
			f.fc.m["s1"] = srv
		}
		if st := status.Convert(ignoreReport(f.commitImport(t))); st.Code() != c.code {
			t.Fatalf("%s: got %v %q, want %v", name, st.Code(), st.Message(), c.code)
		}
		f.waitGuardFree(t)
		if want := []string{"discard"}; !reflect.DeepEqual(f.r.calls, want) {
			t.Fatalf("%s: calls = %v, want %v", name, f.r.calls, want)
		}
		if ir.staged != nil || f.as.hasAction("s1", "world.import_failed") != c.audited {
			t.Fatalf("%s: staged %v; activity log %+v, want world.import_failed %v", name, ir.staged, f.as.inserted, c.audited)
		}
	}
}

// A refusal under the lock is answered before its discard too — on an agent
// the discard can wait minutes for the server's lock, and past the handoff the
// answer would be "still running" for an import already refused (B7b delta
// review 2, minor 1). The guard stays held until the discard is done.
func TestWorldImportAnswersARefusalUnderTheLockBeforeItsDiscard(t *testing.T) {
	f, ir := newImportFixture(rowsOf(backup.KindAuto, 2*gib))
	f.svc.backupHandoffWait = 5 * time.Second
	f.ctl.onLock = func() {
		srv := f.fc.m["s1"]
		srv.State = "running"
		f.fc.m["s1"] = srv
	}
	gate, reached := make(chan struct{}), make(chan struct{})
	ir.onDiscard = func() { close(reached); <-gate }
	answered := make(chan error, 1)
	go func() { answered <- ignoreReport(f.commitImport(t)) }()
	select {
	case err := <-answered:
		if st := status.Convert(err); st.Code() != codes.FailedPrecondition || st.Message() != WorldImportStoppedFirstText {
			t.Fatalf("got %v %q, want %q", st.Code(), st.Message(), WorldImportStoppedFirstText)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("the answer waited for the discard")
	}
	<-reached
	if !f.svc.BackupOpBusy("s1") {
		t.Fatal("the guard was let go before the staged files were dropped")
	}
	close(gate)
	f.waitGuardFree(t)
}

// The node's refusals of the swap reach the owner as sentences, the staged
// files are dropped — on the node they were staged on — and the activity log
// says the import failed. A swap that removed the old files but could not put
// the staged ones in their place keeps them — they are the import (B7b review,
// M6) — and the answer sends the owner to the snapshot.
func TestWorldImportCommitRefusals(t *testing.T) {
	discarded := []string{"snapshot", "commit", "discard"}
	kept := []string{"snapshot", "commit"}
	for name, c := range map[string]struct {
		err   error
		code  codes.Code
		msg   string
		calls []string
	}{
		"agent: container running":     {status.Error(codes.FailedPrecondition, "commit world import s1: container mc_s1 is running — stop the server first"), codes.FailedPrecondition, WorldImportStoppedFirstText, discarded},
		"agent: nothing staged":        {status.Error(codes.NotFound, "commit world import: no staged world import for s1"), codes.FailedPrecondition, worldImportGoneText, discarded},
		"this node: nothing staged":    {fmt.Errorf("%w for s1", backup.ErrNoStagedImport), codes.FailedPrecondition, worldImportGoneText, discarded},
		"moved during the upload":      {fmt.Errorf("cluster: CommitWorldImport s1: staged on n1, the server is on n2: %w", cluster.ErrStagedElsewhere), codes.FailedPrecondition, worldImportGoneText, discarded},
		"moving":                       {fmt.Errorf("cluster: CommitWorldImport s1: %w", lifecycle.ErrServerMoving), codes.FailedPrecondition, lifecycle.ErrServerMovingBusyText, discarded},
		"agent: unreachable":           {status.Error(codes.Unavailable, "connection refused"), codes.Unavailable, "node unavailable", discarded},
		"this node: host-side failure": {errors.New("rename /srv/mc/s1.import: permission denied"), codes.Internal, "internal error", discarded},
		"agent: half-way swap":         {status.Error(codes.DataLoss, "commit world import: the old files were removed but the new ones could not be moved into place: device busy"), codes.Internal, worldImportSwapIncompleteText, kept},
		"this node: half-way swap":     {fmt.Errorf("%w: device busy", backup.ErrSwapIncomplete), codes.Internal, worldImportSwapIncompleteText, kept},
	} {
		f, ir := newImportFixture(rowsOf(backup.KindAuto, 2*gib))
		ir.commitErr = c.err
		if st := status.Convert(ignoreReport(f.commitImport(t))); st.Code() != c.code || st.Message() != c.msg {
			t.Fatalf("%s: got %v %q, want %v %q", name, st.Code(), st.Message(), c.code, c.msg)
		}
		// The staged files are dropped behind the answer, under the guard.
		f.waitGuardFree(t)
		if !reflect.DeepEqual(f.r.calls, c.calls) {
			t.Fatalf("%s: calls = %v, want %v", name, f.r.calls, c.calls)
		}
		for _, n := range ir.nodes {
			if n != "n1" {
				t.Fatalf("%s: a call went to %q, want the node the upload was staged on (n1)", name, n)
			}
		}
		if !f.as.hasAction("s1", "world.import_failed") || f.as.hasAction("s1", "world.import") {
			t.Fatalf("%s: activity log = %+v, want world.import_failed only", name, f.as.inserted)
		}
		if f.svc.BackupOpBusy("s1") {
			t.Fatalf("%s: the guard stayed held", name)
		}
	}
}

// A server with no data directory on its node has nothing to save: the import
// goes ahead, and the log says there was no snapshot.
func TestWorldImportWithoutASnapshotWhenTheServerHasNoFiles(t *testing.T) {
	f, _ := newImportFixture(rowsOf(backup.KindAuto, 2*gib))
	f.r.createErr = fmt.Errorf("%w: s1", backup.ErrNoData)
	if _, err := f.commitImport(t); err != nil {
		t.Fatal(err)
	}
	if want := []string{"snapshot", "commit"}; !reflect.DeepEqual(f.r.calls, want) {
		t.Fatalf("calls = %v, want %v", f.r.calls, want)
	}
	if !f.as.hasAction("s1", "world.import_without_snapshot") || !f.as.hasAction("s1", "world.import") {
		t.Fatalf("activity log = %+v, want world.import_without_snapshot and world.import", f.as.inserted)
	}
}

// An import whose snapshot outlasts the handoff answers "still running" — no
// report, which is not settled yet — keeps the guard until it ends, and then
// finishes: files swapped, world activated, in the log.
func TestWorldImportStillRunningFinishesOnItsOwn(t *testing.T) {
	f, ir := newImportFixture(rowsOf(backup.KindAuto, 2*gib))
	let, reached := f.holdSnapshot()
	defer let()
	got, err := f.commitImport(t)
	if st := status.Convert(err); st.Code() != codes.DeadlineExceeded || st.Message() != worldImportStillRunningText {
		t.Fatalf("got %v %q, want %q", st.Code(), st.Message(), worldImportStillRunningText)
	}
	if !reflect.DeepEqual(got, ImportedWorlds{}) {
		t.Fatalf("report %+v before the import finished", got)
	}
	reached()
	if !f.svc.BackupOpBusy("s1") {
		t.Fatal("the guard was let go while the import still ran")
	}
	let()
	f.waitGuardFree(t)
	if want := []string{"snapshot", "commit"}; !reflect.DeepEqual(f.r.calls, want) {
		t.Fatalf("calls = %v, want %v", f.r.calls, want)
	}
	if !ir.worlds["The Harpy Express"] || !f.as.hasAction("s1", "world.import") {
		t.Fatalf("on disk %v; activity log %+v", ir.worlds, f.as.inserted)
	}
	if lvl := f.fc.m["s1"].Properties["level-name"]; lvl != "The Harpy Express" {
		t.Fatalf("level-name = %q", lvl)
	}
}

// The activation decides on the row as it is after the swap: a level-name
// pointed at the archive's world during the snapshot leaves nothing to switch.
func TestWorldImportActivatesOnTheRowAfterTheSwap(t *testing.T) {
	f, _ := newImportFixture(rowsOf(backup.KindAuto, 2*gib))
	f.r.onCreate = func() {
		_, _ = f.fc.PatchServerProperties(context.Background(), "s1", map[string]string{"level-name": "The Harpy Express"}, nil, nil)
	}
	got, err := f.commitImport(t)
	if err != nil {
		t.Fatal(err)
	}
	if got.Activated != "" || got.Active != "The Harpy Express" {
		t.Fatalf("report = %+v, want nothing switched — the server already boots The Harpy Express", got)
	}
	// Every finished import is in the log, with the world the server boots —
	// not only one that switched it.
	for _, e := range f.as.inserted {
		if e.Action == "world.import" && e.Detail != "The Harpy Express" {
			t.Fatalf("world.import detail = %q, want the world the server boots", e.Detail)
		}
	}
	if !f.as.hasAction("s1", "world.import") {
		t.Fatal("an import that switched nothing is not in the activity log")
	}
}

// The activation reads the row as it is after the swap: a Settings save made
// during the upload or the snapshot survives, and level-name is all it writes.
func TestWorldImportKeepsASaveMadeDuringTheSnapshot(t *testing.T) {
	f, _ := newImportFixture(rowsOf(backup.KindAuto, 2*gib))
	f.r.onCreate = func() {
		_, _ = f.fc.PatchServerProperties(context.Background(), "s1", map[string]string{"difficulty": "hard"}, nil, nil)
	}
	if _, err := f.commitImport(t); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"difficulty": "hard", "level-name": "The Harpy Express"}
	if got := f.fc.m["s1"].Properties; !reflect.DeepEqual(got, want) {
		t.Fatalf("properties = %v, want %v", got, want)
	}
}

// The route asks before it reads the upload: a snapshot that would not fit is
// refused with the numbers, and one that fits is not.
func TestWorldImportPreflight(t *testing.T) {
	f, _ := newImportFixture(rowsOf(backup.KindManual, 3*gib, 25*gib)) // 28 + 3 > 30
	st := status.Convert(f.svc.WorldImportPreflight(context.Background(), f.fc.m["s1"]))
	if st.Code() != codes.FailedPrecondition || !strings.Contains(st.Message(), "before importing a world") || !strings.Contains(st.Message(), "use 28.0 GB of the 30.0 GB") {
		t.Fatalf("got %v %q, want the budget refusal with the numbers", st.Code(), st.Message())
	}
	f, _ = newImportFixture(rowsOf(backup.KindAuto, 2*gib))
	if err := f.svc.WorldImportPreflight(context.Background(), f.fc.m["s1"]); err != nil {
		t.Fatalf("a snapshot that fits: %v", err)
	}
	if len(f.r.calls) != 0 {
		t.Fatalf("the preflight touched the node: %v", f.r.calls)
	}
}
