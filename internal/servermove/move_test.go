package servermove

import (
	"context"
	"errors"
	"fmt"
	"io"
	"reflect"
	"strings"
	"testing"
	"time"
)

// okDeps собирает Deps, у которых каждый шаг успешен и записывает своё имя в order.
func okDeps(order *[]string) Deps {
	mark := func(name string) { *order = append(*order, name) }
	return Deps{
		State:            func(context.Context, string) (string, error) { return "hibernated", nil },
		Hibernate:        func(context.Context, string) error { mark("hibernate"); return nil },
		CreateBackup:     func(context.Context, string) (string, error) { mark("snapshot"); return "bk1", nil },
		DownloadSnapshot: func(_ context.Context, _, _ string, w io.Writer) error { _, err := w.Write([]byte("x")); return err },
		DownloadBackup:   func(_ context.Context, _, _ string, w io.Writer) error { _, err := w.Write([]byte("x")); return err },
		ImportData: func(_ context.Context, _, _ string, r io.Reader) error {
			mark("import-data")
			_, err := io.Copy(io.Discard, r)
			return err
		},
		ListBackups: func(context.Context, string) ([]BackupRef, error) { return []BackupRef{{ID: "bk0"}}, nil },
		ImportBackup: func(_ context.Context, _, _, _ string, r io.Reader) error {
			mark("import-backup")
			_, err := io.Copy(io.Discard, r)
			return err
		},
		DetachNetworkMember: func(context.Context, string, string) error { mark("detach-network"); return nil },
		SetServerNode:       func(context.Context, string, string) error { mark("flip"); return nil },
		Provision:           func(context.Context, string) (string, error) { mark("provision"); return "10.0.0.2:25565", nil },
		SetAddr:             func(context.Context, string, string) error { mark("set-addr"); return nil },
		RepointDNS:          func(context.Context, string, string) error { mark("repoint-dns"); return nil },
		DeprovisionOn:       func(context.Context, string, string) error { mark("deprovision-source"); return nil },
		MarkMoved:           func(context.Context, string) error { mark("mark-moved"); return nil },
		DeleteBackup:        func(context.Context, string, string, string) error { mark("cleanup-transfer-snapshot"); return nil },
		Logf:                func(string, ...any) {},
		// Every test moves s1 from na-1 to na-2: that is where it lives now.
		NodeOf:      func(context.Context, string) (string, error) { return "na-1", nil },
		ClearTarget: func(_ context.Context, nodeID, _ string) error { mark("clear-target:" + nodeID); return nil },
	}
}

// failStep заставляет названный шаг вернуть ошибку, не меняя остальные.
func failStep(d *Deps, step string) {
	boom := errors.New("boom")
	switch step {
	case "snapshot":
		d.CreateBackup = func(context.Context, string) (string, error) { return "", boom }
	case "import-data":
		d.ImportData = func(context.Context, string, string, io.Reader) error { return boom }
	case "import-backup":
		d.ImportBackup = func(context.Context, string, string, string, io.Reader) error { return boom }
	case "detach-network":
		d.DetachNetworkMember = func(context.Context, string, string) error { return boom }
	case "flip":
		d.SetServerNode = func(context.Context, string, string) error { return boom }
	case "deprovision-source":
		d.DeprovisionOn = func(context.Context, string, string) error { return boom }
	case "clear-target":
		d.ClearTarget = func(context.Context, string, string) error { return boom }
	default:
		panic("unknown step " + step)
	}
}

func contains(xs []string, want string) bool {
	for _, x := range xs {
		if x == want {
			return true
		}
	}
	return false
}

// Порядок шагов — не косметика: флип ноды обязан произойти, когда данные уже
// лежат на обеих нодах, а уборка источника — строго после флипа.
func TestMoveStepOrder(t *testing.T) {
	var order []string
	d := okDeps(&order) // хелпер ниже: все шаги пишут своё имя в order
	if err := New(d, NewInflight()).Move(context.Background(), "s1", "na-1", "na-2"); err != nil {
		t.Fatalf("Move: %v", err)
	}
	want := []string{"clear-target:na-2", "hibernate", "snapshot", "import-data", "import-backup", "detach-network", "flip", "provision", "set-addr", "repoint-dns", "deprovision-source", "mark-moved"}
	if !reflect.DeepEqual(order, want) {
		t.Fatalf("step order\n got: %v\nwant: %v", order, want)
	}
}

// Сбой ДО флипа: источник обязан остаться нетронутым — сервер продолжает
// работать там, где работал.
func TestMoveFailureBeforeFlipLeavesSourceIntact(t *testing.T) {
	for _, failAt := range []string{"snapshot", "import-data", "import-backup", "detach-network", "flip"} {
		t.Run(failAt, func(t *testing.T) {
			var order []string
			d := okDeps(&order)
			failStep(&d, failAt)
			err := New(d, NewInflight()).Move(context.Background(), "s1", "na-1", "na-2")
			if err == nil {
				t.Fatal("want error")
			}
			if contains(order, "flip") {
				t.Fatal("node must NOT be flipped after a pre-flip failure")
			}
			if contains(order, "deprovision-source") {
				t.Fatal("source must NEVER be wiped after a pre-flip failure — that is the data-loss path")
			}
		})
	}
}

// Сбой ПОСЛЕ флипа: сервер уже валиден на цели, повторная уборка допустима,
// но данные цели трогать нельзя.
func TestMoveFailureAfterFlipKeepsServerOnTarget(t *testing.T) {
	var order []string
	var gotDeprovisionNode string
	d := okDeps(&order)
	d.DeprovisionOn = func(_ context.Context, nodeID, _ string) error {
		gotDeprovisionNode = nodeID
		return errors.New("boom")
	}
	err := New(d, NewInflight()).Move(context.Background(), "s1", "na-1", "na-2")
	if err == nil {
		t.Fatal("want error surfaced to the caller")
	}
	if !contains(order, "flip") || !contains(order, "provision") {
		t.Fatalf("flip and provision must have happened, got %v", order)
	}
	// task-6 review test-gap finding: the comment above promised "target data
	// must not be touched" but nothing asserted it. The only destructive
	// operation Deps exposes is DeprovisionOn; proving it is STILL addressed
	// at the SOURCE (na-1), even on this post-flip failure path, is the
	// concrete claim behind that promise — a regression that let it slip to
	// toNode would wipe the server the caller now depends on.
	if gotDeprovisionNode != "na-1" {
		t.Fatalf("even on a post-flip failure, cleanup must target the SOURCE (na-1) — got %q, which would wipe the target the server now lives on", gotDeprovisionNode)
	}
}

// Уборка источника адресуется ноде-источнику явно. Если сюда просочится
// вызов по serverID, будут снесены свежеприехавшие данные на цели.
func TestMoveDeprovisionsSourceNodeByName(t *testing.T) {
	var gotNode string
	var order []string
	d := okDeps(&order)
	d.DeprovisionOn = func(_ context.Context, nodeID, _ string) error { gotNode = nodeID; return nil }
	if err := New(d, NewInflight()).Move(context.Background(), "s1", "na-1", "na-2"); err != nil {
		t.Fatal(err)
	}
	if gotNode != "na-1" {
		t.Fatalf("source cleanup must target na-1, got %q", gotNode)
	}
}

// Флаг moving снимается на любом исходе, иначе сервер больше никогда не проснётся.
func TestMoveClearsInflightOnFailure(t *testing.T) {
	var order []string
	d := okDeps(&order)
	failStep(&d, "import-data")
	inf := NewInflight()
	_ = New(d, inf).Move(context.Background(), "s1", "na-1", "na-2")
	if inf.Moving("s1") {
		t.Fatal("a failed move must release the moving flag — otherwise the server is bricked")
	}
}

// Второй параллельный переезд того же сервера отбивается.
func TestMoveRefusesConcurrentMoveOfSameServer(t *testing.T) {
	var order []string
	d := okDeps(&order)
	inf := NewInflight()
	inf.Begin("s1")
	if err := New(d, inf).Move(context.Background(), "s1", "na-1", "na-2"); err == nil {
		t.Fatal("want refusal while another move of s1 is in flight")
	}
	// task-6 review test-gap finding: a refusal must mean NO step ran at all —
	// otherwise a bug that only refuses AFTER running the whole pipeline
	// (e.g. checking Begin's result too late) would still pass this test if it
	// only checked for a non-nil error.
	if len(order) != 0 {
		t.Fatalf("no step should run when the move is refused, got %v", order)
	}
}

// TestMoveNilInflightMessageIsHonest is task-6 review minor finding: a nil
// *Inflight refuses (Begin fails closed, see Inflight.Begin's doc comment),
// but the error text must not claim "already moving" — that would send an
// operator hunting for a phantom concurrent move that was never there; the
// real cause is a Mover wired without a concurrency gate at all.
func TestMoveNilInflightMessageIsHonest(t *testing.T) {
	var order []string
	d := okDeps(&order)
	err := New(d, nil).Move(context.Background(), "s1", "na-1", "na-2")
	if err == nil {
		t.Fatal("want error")
	}
	if strings.Contains(err.Error(), "already moving") {
		t.Fatalf("err = %q must not claim another move is in flight — the real cause is a nil inflight tracker", err)
	}
}

// TestMoveReleasesInflightOnSuccess is task-6 review test-gap finding: only
// the FAILURE path was covered (TestMoveClearsInflightOnFailure) — nothing
// proved the latch is released on the ordinary SUCCESS path too. A Mover that
// forgot to release on success would brick every future move/wake of the
// server after its very first (successful) move.
func TestMoveReleasesInflightOnSuccess(t *testing.T) {
	var order []string
	d := okDeps(&order)
	inf := NewInflight()
	if err := New(d, inf).Move(context.Background(), "s1", "na-1", "na-2"); err != nil {
		t.Fatalf("Move: %v", err)
	}
	if inf.Moving("s1") {
		t.Fatal("a successful move must release the moving flag")
	}
}

// TestMoveRefusesEqualFromAndToNode is task-6 review IMPORTANT finding 2:
// fromNode == toNode was never validated. Reachable not by a typo alone but
// by a legitimate retry: a post-flip failure (Provision/SetAddr/
// DeprovisionOn/MarkMoved) intentionally leaves the server flipped onto
// toNode (see Move's doc comment), so a caller that re-reads the server's
// current node from the DB before retrying would pass fromNode == toNode ==
// the new node. Without this guard the pipeline runs to completion and
// DeprovisionOn(ctx, fromNode=toNode, serverID) destroys the data AND backup
// directories of the server that now lives there — total data loss.
func TestMoveRefusesEqualFromAndToNode(t *testing.T) {
	var order []string
	d := okDeps(&order)
	err := New(d, NewInflight()).Move(context.Background(), "s1", "na-1", "na-1")
	if err == nil {
		t.Fatal("want error when fromNode == toNode")
	}
	if len(order) != 0 {
		t.Fatalf("no step should run, got %v", order)
	}
}

// TestMoveFailureBeforeFlipCleansUpTransferSnapshot is task-7-brief pitfall
// #3: the ephemeral transfer snapshot CreateBackup made on the SOURCE node
// has no central-DB row, so no prune would ever remove it, and on an agent
// node it sits in that node's backup directory where it could be mistaken
// for (and evict) a real customer archive under retention. A failure AFTER
// the snapshot exists but BEFORE the flip (streamData/streamBackups, OR the
// flip attempt itself — task-7 REVIEW IMPORTANT finding 2: SetServerNode
// failing is a THIRD pre-flip failure path that was missing this cleanup
// call, and failStep's "flip" case was unreachable by any test until this
// one) must clean it up rather than leave it to leak on the source — the
// happy path needs no equivalent call because a successful move's
// DeprovisionOn already removes the entire source backup directory,
// snapshot included.
//
// The delete is addressed to fromNode by name, never by the server's id: a
// flip that reported an error can have moved the routing to the target
// already, and an id-routed delete then went there, found nothing, called
// that success, and left the snapshot on the source (orphan-guard review 2).
func TestMoveFailureBeforeFlipCleansUpTransferSnapshot(t *testing.T) {
	for _, failAt := range []string{"import-data", "import-backup", "detach-network", "flip"} {
		t.Run(failAt, func(t *testing.T) {
			var order []string
			var gotNode, gotServerID, gotBackupID string
			d := okDeps(&order)
			d.DeleteBackup = func(_ context.Context, nodeID, serverID, backupID string) error {
				gotNode, gotServerID, gotBackupID = nodeID, serverID, backupID
				return nil
			}
			failStep(&d, failAt)
			err := New(d, NewInflight()).Move(context.Background(), "s1", "na-1", "na-2")
			if err == nil {
				t.Fatal("want error")
			}
			if gotNode != "na-1" || gotServerID != "s1" || gotBackupID != "bk1" {
				t.Fatalf("cleanup must delete the transfer snapshot (s1, bk1) on the source na-1, got (%q, %q) on %q", gotServerID, gotBackupID, gotNode)
			}
		})
	}
}

// TestMoveSuccessNeverCleansUpTransferSnapshot proves the happy path does
// NOT call DeleteBackup: DeprovisionOn(fromNode) already removes the whole
// source backup directory, so an extra delete call would be redundant, and
// asserting its ABSENCE catches a future change that fires cleanup
// unconditionally instead of only on the pre-flip failure paths.
func TestMoveSuccessNeverCleansUpTransferSnapshot(t *testing.T) {
	var order []string
	d := okDeps(&order)
	if err := New(d, NewInflight()).Move(context.Background(), "s1", "na-1", "na-2"); err != nil {
		t.Fatalf("Move: %v", err)
	}
	if contains(order, "cleanup-transfer-snapshot") {
		t.Fatal("a successful move must not call DeleteBackup — DeprovisionOn already removed the entire source backup directory")
	}
}

// TestMoveCleanupFailureDoesNotMaskOriginalError proves a failing best-effort
// cleanup surfaces the ORIGINAL pipeline error, not the cleanup's — an
// operator investigating a failed move needs to see why streamData/
// streamBackups failed, not an unrelated cleanup hiccup.
func TestMoveCleanupFailureDoesNotMaskOriginalError(t *testing.T) {
	var order []string
	d := okDeps(&order)
	d.DeleteBackup = func(context.Context, string, string, string) error { return errors.New("cleanup boom") }
	failStep(&d, "import-data")
	err := New(d, NewInflight()).Move(context.Background(), "s1", "na-1", "na-2")
	if err == nil {
		t.Fatal("want error")
	}
	if strings.Contains(err.Error(), "cleanup boom") {
		t.Fatalf("err = %q must surface the ORIGINAL pipeline failure, not the best-effort cleanup's", err)
	}
	if !strings.Contains(err.Error(), "boom") { // failStep's sentinel for the real failure
		t.Fatalf("err = %q must still contain the original failure", err)
	}
}

// TestMoveCleanupTransferSnapshotSurvivesCanceledCallerContext is task-7
// review IMPORTANT finding 3: the realistic trigger for a pre-flip failure
// is a caller-side deadline/cancellation partway through the multi-minute
// world/backup stream — MigrateServer hands Move the RPC's own request ctx,
// so cleanup must NOT inherit that cancellation, or it would fail instantly
// in exactly the case it exists to handle.
func TestMoveCleanupTransferSnapshotSurvivesCanceledCallerContext(t *testing.T) {
	var order []string
	d := okDeps(&order)
	var cleanupCtxErr error
	cleanupCalled := false
	d.DeleteBackup = func(ctx context.Context, _, _, _ string) error {
		cleanupCalled = true
		cleanupCtxErr = ctx.Err()
		return nil
	}
	failStep(&d, "import-data")
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // the caller's context is ALREADY dead — the realistic pre-flip-failure trigger
	if err := New(d, NewInflight()).Move(ctx, "s1", "na-1", "na-2"); err == nil {
		t.Fatal("want error")
	}
	if !cleanupCalled {
		t.Fatal("cleanup must still run even though the caller's context is already canceled")
	}
	if cleanupCtxErr != nil {
		t.Fatalf("cleanup's context must NOT inherit the caller's cancellation, got Err() = %v", cleanupCtxErr)
	}
}

// TestMoveFailureBeforeFlipCleanupNilDeleteBackupSafe proves a Deps without
// DeleteBackup wired (nil, the zero value) does not panic on a pre-flip
// failure — mirrors Logf's established nil-safety (Deps is documented as
// "every step is a bare function", but DeleteBackup is best-effort cleanup,
// not a required pipeline step).
func TestMoveFailureBeforeFlipCleanupNilDeleteBackupSafe(t *testing.T) {
	var order []string
	d := okDeps(&order)
	d.DeleteBackup = nil
	failStep(&d, "import-data")
	if err := New(d, NewInflight()).Move(context.Background(), "s1", "na-1", "na-2"); err == nil {
		t.Fatal("want error")
	}
}

// TestMoveRefusesEmptyArgs covers the other half of finding 2: an empty
// serverID/fromNode/toNode must also be refused before any step runs, rather
// than e.g. reaching DeprovisionOn(ctx, "", serverID) — a node lookup that
// could resolve to the wrong node depending on how the caller's router
// treats an empty node id.
func TestMoveRefusesEmptyArgs(t *testing.T) {
	cases := []struct {
		name, serverID, from, to string
	}{
		{"empty serverID", "", "na-1", "na-2"},
		{"empty fromNode", "s1", "", "na-2"},
		{"empty toNode", "s1", "na-1", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var order []string
			d := okDeps(&order)
			err := New(d, NewInflight()).Move(context.Background(), c.serverID, c.from, c.to)
			if err == nil {
				t.Fatal("want error")
			}
			if len(order) != 0 {
				t.Fatalf("no step should run, got %v", order)
			}
		})
	}
}

// TestPipeDownloadIntoUnblocksWhenImportReturnsWithoutDraining is task-6
// review IMPORTANT finding 5: pr was only closed when importFn returned a
// non-nil error. An importFn that violates the "drain to EOF" contract by
// returning nil early left the download goroutine permanently blocked in
// pw.Write with no reader left, wedging pipeDownloadInto on the unconditional
// <-dlErrCh forever — which means Move never returns, defer End() never
// fires, and the server is bricked (unwakeable) until the process restarts.
// The test bounds its own wait so a real deadlock fails loudly instead of
// hanging the test run.
func TestPipeDownloadIntoUnblocksWhenImportReturnsWithoutDraining(t *testing.T) {
	download := func(_ context.Context, w io.Writer) error {
		// A single Write of more bytes than importFn will ever read: io.Pipe
		// blocks this call until ALL of it is consumed by (possibly several)
		// reads — since importFn stops after 4 bytes, this Write stays pending
		// until pr is closed.
		_, err := w.Write([]byte("more-than-importFn-reads"))
		return err
	}
	badImport := func(_ context.Context, r io.Reader) error {
		buf := make([]byte, 4)
		_, _ = r.Read(buf) // reads a PREFIX, not to EOF — the contract violation
		return nil
	}

	done := make(chan error, 1)
	go func() { done <- pipeDownloadInto(context.Background(), download, badImport) }()

	select {
	case err := <-done:
		if err == nil {
			t.Fatal("want an error when importFn violates the drain-to-EOF contract, not silent success")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("pipeDownloadInto hung: an importFn that returns without draining to EOF must not block the pipeline forever")
	}
}

// TestPipeDownloadIntoBlamesDownloadNotImport is the minor finding paired
// with IMPORTANT 5: when download() genuinely fails, closing pw with that
// error makes importFn's own Read (e.g. inside io.Copy) return the SAME
// error, so a naive "check importErr first" order reports "import: ..." for
// a failure that originated entirely on the download side.
func TestPipeDownloadIntoBlamesDownloadNotImport(t *testing.T) {
	downloadBoom := errors.New("download boom")
	download := func(_ context.Context, w io.Writer) error {
		if _, err := w.Write([]byte("partial")); err != nil {
			return err
		}
		return downloadBoom
	}
	importFn := func(_ context.Context, r io.Reader) error {
		_, err := io.Copy(io.Discard, r) // propagates whatever pw was closed with
		return err
	}
	err := pipeDownloadInto(context.Background(), download, importFn)
	if err == nil {
		t.Fatal("want error")
	}
	if !errors.Is(err, downloadBoom) {
		t.Fatalf("err = %v, want it to wrap the download error (the root cause)", err)
	}
	if strings.HasPrefix(err.Error(), "import:") {
		t.Fatalf("err = %q must not blame import — download failed, import only propagated the symptom", err)
	}
}

// ── Post-Begin state re-check (whole-branch review, IMPORTANT 4) ────────────

// A move must re-read the server's state from the DB AFTER Inflight.Begin —
// the first instant further wakes are refused. The caller's own snapshot is
// several RPCs old by then (MigrateServer checks "hibernated" before Begin;
// the rebalance loop reads per-server blockers and then walks the world tree
// for a live DirSizeMB), and a player who wakes the server inside that
// window would otherwise be force-hibernated by an automatic rebalance —
// which spec §1 puts explicitly out of scope («Не двигаем бодрствующие
// серверы»).
func TestMoveAbortsWhenServerIsAwakeAtBegin(t *testing.T) {
	for _, state := range []string{"running", "starting", "stopping", "installing"} {
		t.Run(state, func(t *testing.T) {
			var order []string
			d := okDeps(&order)
			d.State = func(context.Context, string) (string, error) { return state, nil }
			err := New(d, NewInflight()).Move(context.Background(), "s1", "na-1", "na-2")
			if err == nil {
				t.Fatalf("state %q must abort the move", state)
			}
			if !strings.Contains(err.Error(), state) {
				t.Fatalf("error must name the state it saw, got %v", err)
			}
			if len(order) != 0 {
				t.Fatalf("no step may run — hibernating an awake server is the bug: %v", order)
			}
		})
	}
}

// The re-check must happen AFTER Begin, not before: before Begin a wake can
// still land and be accepted, so a check there proves nothing. This asserts
// the latch is already held when the state is read.
func TestMoveStateIsReadWithInflightHeld(t *testing.T) {
	var order []string
	d := okDeps(&order)
	inflight := NewInflight()
	var heldAtRead bool
	d.State = func(context.Context, string) (string, error) {
		heldAtRead = inflight.Moving("s1")
		return "hibernated", nil
	}
	if err := New(d, inflight).Move(context.Background(), "s1", "na-1", "na-2"); err != nil {
		t.Fatalf("Move: %v", err)
	}
	if !heldAtRead {
		t.Fatal("the state re-check ran before Inflight.Begin — wakes were still being accepted at that moment")
	}
}

// An unset State hook fails CLOSED: without it there is no way to tell
// whether a player just woke the server, and this gate exists precisely
// because the caller's snapshot cannot be trusted.
func TestMoveRefusesWithoutStateHook(t *testing.T) {
	var order []string
	d := okDeps(&order)
	d.State = nil
	err := New(d, NewInflight()).Move(context.Background(), "s1", "na-1", "na-2")
	if err == nil {
		t.Fatal("want error")
	}
	if len(order) != 0 {
		t.Fatalf("no step may run, got %v", order)
	}
}

// A state read that ERRORS is also a refusal, not a shrug: "we could not
// check" must never read as "it is asleep".
func TestMoveAbortsWhenStateReadFails(t *testing.T) {
	var order []string
	d := okDeps(&order)
	d.State = func(context.Context, string) (string, error) { return "", errors.New("db down") }
	if err := New(d, NewInflight()).Move(context.Background(), "s1", "na-1", "na-2"); err == nil {
		t.Fatal("want error")
	}
	if len(order) != 0 {
		t.Fatalf("no step may run, got %v", order)
	}
}

// A failed SetServerNode is NOT provably pre-flip (whole-branch review,
// IMPORTANT 5): registry.Cache.SetServerNode is a store write followed by a
// verification read, and when only the read fails the node assignment HAS
// already changed. The comment here used to assert the opposite ("the node
// assignment never actually changed"), which would send an operator looking
// for a server that is no longer where they think it is. The error must say
// the flip state is unknown and name what to check.
func TestMoveFlipErrorReportsUnknownState(t *testing.T) {
	var order []string
	d := okDeps(&order)
	failStep(&d, "flip")
	err := New(d, NewInflight()).Move(context.Background(), "s1", "na-1", "na-2")
	if err == nil {
		t.Fatal("want error")
	}
	for _, want := range []string{"flip state unknown", "node_id"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error must contain %q so an operator knows what to verify, got %v", want, err)
		}
	}
}

// Транспортный снапшот и клиентские бэкапы качаются РАЗНЫМИ хуками: у
// снапшота нет строки в БД (CreateTransferSnapshot ходит через
// backup.Manager.CreateFile), у бэкапов есть. Одна общая функция на обе ноги
// — это прод-инцидент 2026-07-30: миграция с control-ноды падала на
// "download: backup not found", потому что снапшот качали через
// store-зависимый путь.
func TestMoveDownloadsSnapshotAndCustomerBackupsThroughDifferentHooks(t *testing.T) {
	var order []string
	d := okDeps(&order)
	var snapshotIDs, backupIDs []string
	d.CreateBackup = func(context.Context, string) (string, error) { return "transfer-snap", nil }
	d.ListBackups = func(context.Context, string) ([]BackupRef, error) {
		return []BackupRef{{ID: "cust-bk-1"}, {ID: "cust-bk-2"}}, nil
	}
	d.DownloadSnapshot = func(_ context.Context, _, backupID string, w io.Writer) error {
		snapshotIDs = append(snapshotIDs, backupID)
		_, err := w.Write([]byte("snap"))
		return err
	}
	d.DownloadBackup = func(_ context.Context, _, backupID string, w io.Writer) error {
		backupIDs = append(backupIDs, backupID)
		_, err := w.Write([]byte("bk"))
		return err
	}
	if err := New(d, NewInflight()).Move(context.Background(), "s1", "na-1", "na-2"); err != nil {
		t.Fatalf("Move: %v", err)
	}
	if !reflect.DeepEqual(snapshotIDs, []string{"transfer-snap"}) {
		t.Fatalf("DownloadSnapshot must be called exactly once, with the transfer snapshot id, got %v", snapshotIDs)
	}
	if !reflect.DeepEqual(backupIDs, []string{"cust-bk-1", "cust-bk-2"}) {
		t.Fatalf("DownloadBackup must be called only for the customer archives ListBackups returned, got %v", backupIDs)
	}
}

// Незаданный DownloadSnapshot — отказ ДО того, как сервер погашен и снапшот
// снят: иначе кривая проводка оставляет клиенту остановленный сервер и
// осиротевший архив на диске.
func TestMoveRefusesWithoutSnapshotDownloadHook(t *testing.T) {
	var order []string
	d := okDeps(&order)
	d.DownloadSnapshot = nil
	err := New(d, NewInflight()).Move(context.Background(), "s1", "na-1", "na-2")
	if err == nil {
		t.Fatal("want error")
	}
	if !strings.Contains(err.Error(), "transfer-snapshot download hook") {
		t.Fatalf("error must name the missing hook, got %v", err)
	}
	if len(order) != 0 {
		t.Fatalf("nothing may run before the refusal — the server must not be hibernated or snapshotted, got %v", order)
	}
}

// Публичный адрес сервера — A-запись на IP его ноды (ADR-0046). Пайплайн
// обязан перенацелить её на ЦЕЛЕВУЮ ноду, адресуя её ЯВНО по nodeID, и сделать
// это ДО уборки источника: живой смок a11 na-1 → na-2 (2026-07-30) прошёл по
// данным и бэкапам, но игрок получал `This server is currently unavailable`,
// пока фоновый ReconcileDNS на своём 15-минутном тике не переписал запись.
func TestMoveRepointsDNSAtTheTargetNodeBeforeSourceCleanup(t *testing.T) {
	var order []string
	var gotServerID, gotNodeID string
	d := okDeps(&order)
	d.RepointDNS = func(_ context.Context, serverID, nodeID string) error {
		order = append(order, "repoint-dns")
		gotServerID, gotNodeID = serverID, nodeID
		return nil
	}
	if err := New(d, NewInflight()).Move(context.Background(), "s1", "na-1", "na-2"); err != nil {
		t.Fatalf("Move: %v", err)
	}
	if gotServerID != "s1" || gotNodeID != "na-2" {
		t.Fatalf("DNS must be repointed at the TARGET node, got serverID=%q nodeID=%q (want s1/na-2)", gotServerID, gotNodeID)
	}
	iDNS, iClean := indexOf(order, "repoint-dns"), indexOf(order, "deprovision-source")
	if iDNS < 0 {
		t.Fatalf("the move never touched DNS — the public address still points at the source node, got %v", order)
	}
	if iClean >= 0 && iDNS > iClean {
		t.Fatalf("DNS must be repointed BEFORE the source is destroyed, got %v", order)
	}
}

// Провал обновления DNS — не «мелочь на потом»: источник ещё цел, и остановка
// ЗДЕСЬ — самый мягкий из доступных исходов. Уборка источника выполниться не
// должна, а текст ошибки обязан прямо говорить, что запись НЕ обновлена.
func TestMoveDNSFailureStopsBeforeSourceIsDestroyed(t *testing.T) {
	var order []string
	d := okDeps(&order)
	d.RepointDNS = func(context.Context, string, string) error {
		order = append(order, "repoint-dns")
		return errors.New("cloudflare down")
	}
	err := New(d, NewInflight()).Move(context.Background(), "s1", "na-1", "na-2")
	if err == nil {
		t.Fatal("a failed DNS repoint must fail the move — the record would stay wrong with no safety net on a wildcard-covered target")
	}
	if contains(order, "deprovision-source") {
		t.Fatal("the source must NOT be destroyed when the public address still points at it")
	}
	for _, want := range []string{"DNS", "na-2"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error must contain %q so an operator knows the record was not updated, got %v", want, err)
		}
	}
}

// Незаданный RepointDNS — отказ ДО того, как сервер погашен: кривая проводка
// иначе доводит переезд до конца и оставляет клиента на адресе мёртвой ноды.
func TestMoveRefusesWithoutRepointDNSHook(t *testing.T) {
	var order []string
	d := okDeps(&order)
	d.RepointDNS = nil
	err := New(d, NewInflight()).Move(context.Background(), "s1", "na-1", "na-2")
	if err == nil {
		t.Fatal("want error")
	}
	if !strings.Contains(err.Error(), "DNS") {
		t.Fatalf("error must name the missing hook, got %v", err)
	}
	if len(order) != 0 {
		t.Fatalf("nothing may run before the refusal — the server must not be hibernated, got %v", order)
	}
}

// Отмена клиентского контекста между SetAddr и DNS дала бы половинчатый
// переезд по причине, не имеющей отношения к Cloudflare: сервер уже на цели, а
// запись всё ещё указывает на источник, который следующим шагом сносится. Шаг
// отвязан от отмены вызывающего — тот же приём, что и в
// cleanupTransferSnapshot.
func TestMoveRepointsDNSOnACanceledCallerContext(t *testing.T) {
	var order []string
	d := okDeps(&order)
	ctx, cancel := context.WithCancel(context.Background())
	// The client gives up right after the address is persisted — the realistic
	// trigger, since the whole pipeline runs on MigrateServer's request ctx.
	d.SetAddr = func(context.Context, string, string) error {
		order = append(order, "set-addr")
		cancel()
		return nil
	}
	var dnsCtxErr error
	var dnsHasDeadline bool
	d.RepointDNS = func(c context.Context, _, _ string) error {
		order = append(order, "repoint-dns")
		dnsCtxErr = c.Err()
		_, dnsHasDeadline = c.Deadline()
		return nil
	}
	if err := New(d, NewInflight()).Move(ctx, "s1", "na-1", "na-2"); err != nil {
		t.Fatalf("Move: %v", err)
	}
	if !contains(order, "repoint-dns") {
		t.Fatalf("the DNS step must still run after the caller walked away, got %v", order)
	}
	if dnsCtxErr != nil {
		t.Fatalf("the DNS step must NOT inherit the caller's cancellation, got Err() = %v", dnsCtxErr)
	}
	if !dnsHasDeadline {
		t.Fatal("a detached context must carry its own deadline — an unbounded DNS call would hang the move")
	}
}

// ── Network-member detach on node move (task 14) ─────────────────────────

// A server that is a member of a network must be detached — network
// membership does not follow a node move (the network's proxy is node-local
// and stays on fromNode; after task 11, network_port also lives on a
// (node_id, network_port) axis, so carrying a still-attached member's port
// onto toNode risks colliding with a backend that already exists there).
// DetachNetworkMember must run with the right serverID/toNode and, per
// Move's step-order invariant, strictly before the flip — never after.
func TestMoveDetachesNetworkMemberBeforeFlip(t *testing.T) {
	var order []string
	var gotServerID, gotToNode string
	d := okDeps(&order)
	d.DetachNetworkMember = func(_ context.Context, serverID, toNode string) error {
		order = append(order, "detach-network")
		gotServerID, gotToNode = serverID, toNode
		return nil
	}
	if err := New(d, NewInflight()).Move(context.Background(), "s1", "na-1", "na-2"); err != nil {
		t.Fatalf("Move: %v", err)
	}
	if gotServerID != "s1" || gotToNode != "na-2" {
		t.Fatalf("DetachNetworkMember called with serverID=%q toNode=%q, want s1/na-2", gotServerID, gotToNode)
	}
	iDetach, iFlip := indexOf(order, "detach-network"), indexOf(order, "flip")
	if iDetach < 0 {
		t.Fatalf("DetachNetworkMember was never called, got %v", order)
	}
	if iFlip < 0 || iDetach > iFlip {
		t.Fatalf("detach must run BEFORE the flip — between the two writes a server must never exist as (new node, old port), which is exactly what the (node_id, network_port) unique index (task 11) would reject; got order %v", order)
	}
}

// Unset DetachNetworkMember refuses before anything is touched, the same as
// State/DownloadSnapshot/RepointDNS: a move that cannot honestly detach a
// network member must not hibernate the server, let alone reach the flip
// that the detach exists to protect.
func TestMoveRefusesWithoutDetachNetworkMemberHook(t *testing.T) {
	var order []string
	d := okDeps(&order)
	d.DetachNetworkMember = nil
	err := New(d, NewInflight()).Move(context.Background(), "s1", "na-1", "na-2")
	if err == nil {
		t.Fatal("want error")
	}
	if !strings.Contains(err.Error(), "network") {
		t.Fatalf("error must name the missing hook, got %v", err)
	}
	if len(order) != 0 {
		t.Fatalf("nothing may run before the refusal — the server must not be hibernated, got %v", order)
	}
}

// A pre-flip failure at the detach step must leave the source untouched and
// clean up the already-created transfer snapshot, exactly like every other
// pre-flip failure (TestMoveFailureBeforeFlipLeavesSourceIntact/
// TestMoveFailureBeforeFlipCleansUpTransferSnapshot cover the mechanics via
// the failAt table); this test pins the one detach-specific claim those
// tables don't: the flip must never run when detach failed, because running
// it anyway is exactly the unique-index collision this whole step exists to
// prevent.
func TestMoveDetachFailureNeverReachesFlip(t *testing.T) {
	var order []string
	d := okDeps(&order)
	failStep(&d, "detach-network")
	err := New(d, NewInflight()).Move(context.Background(), "s1", "na-1", "na-2")
	if err == nil {
		t.Fatal("want error")
	}
	if contains(order, "flip") {
		t.Fatal("the flip must NEVER run after a failed detach")
	}
}

// indexOf возвращает позицию шага в журнале порядка или -1.
func indexOf(xs []string, want string) int {
	for i, x := range xs {
		if x == want {
			return i
		}
	}
	return -1
}

// ── Target leftovers (orphan data dirs, prod audit 2026-09-23) ─────────────

// countOf counts the entries of xs equal to want.
func countOf(xs []string, want string) int {
	n := 0
	for _, x := range xs {
		if x == want {
			n++
		}
	}
	return n
}

// A failed move leaves its copy on the target (prod: `play` on eu-1, `hollysmp`
// on eu-2, both from owner moves that failed streaming backups). The next move
// of that server to that node must not merge with it: the data import replaces
// the data dir wholesale, but backup archives are placed one by one beside
// whatever is already there — and the backup sweep would adopt a stale one (a
// backup deleted since) as a restore point. So the target is cleared first, by
// NAME, before the server itself is touched.
func TestMoveClearsTheTargetBeforeTouchingTheServer(t *testing.T) {
	var order []string
	d := okDeps(&order)
	var gotNode, gotServer string
	d.ClearTarget = func(_ context.Context, nodeID, serverID string) error {
		order = append(order, "clear-target:"+nodeID)
		gotNode, gotServer = nodeID, serverID
		return nil
	}
	if err := New(d, NewInflight()).Move(context.Background(), "s1", "na-1", "na-2"); err != nil {
		t.Fatalf("Move: %v", err)
	}
	if gotNode != "na-2" || gotServer != "s1" {
		t.Fatalf("ClearTarget(%q, %q), want (na-2, s1) — clearing the SOURCE would destroy the only copy", gotNode, gotServer)
	}
	if indexOf(order, "clear-target:na-2") != 0 {
		t.Fatalf("the target must be cleared before the server is touched, got %v", order)
	}
	if countOf(order, "clear-target:na-2") != 1 {
		t.Fatalf("a successful move clears the target once, at the start — after the flip it holds the server, got %v", order)
	}
}

// If the target cannot be cleared, the move stops right there: the server has
// not been hibernated or snapshotted, so the customer loses nothing, and the
// move is not run on top of a leftover.
func TestMoveClearTargetFailureRefusesBeforeTheServerIsTouched(t *testing.T) {
	var order []string
	d := okDeps(&order)
	failStep(&d, "clear-target")
	err := New(d, NewInflight()).Move(context.Background(), "s1", "na-1", "na-2")
	if err == nil {
		t.Fatal("want error")
	}
	if !strings.Contains(err.Error(), "na-2") {
		t.Fatalf("error must name the target it could not clear, got %v", err)
	}
	if len(order) != 0 {
		t.Fatalf("nothing may run after a failed clear — the server must not be hibernated, got %v", order)
	}
}

// Clearing the target is only safe while the server is NOT there. Callers pass
// fromNode from their own read, which can be stale: the rebalance loop's
// snapshot is several RPCs old, and an owner move of the same server can finish
// in between. Re-read after Begin (no other move can flip it from then on); a
// server that is not on fromNode refuses the move before anything runs — above
// all before ClearTarget, which would wipe it if it already lives on toNode.
func TestMoveRefusesWhenTheServerIsNotOnFromNode(t *testing.T) {
	var order []string
	d := okDeps(&order)
	d.NodeOf = func(context.Context, string) (string, error) { return "na-2", nil }
	err := New(d, NewInflight()).Move(context.Background(), "s1", "na-1", "na-2")
	if err == nil {
		t.Fatal("want a refusal: the server lives on na-2 already")
	}
	for _, want := range []string{"na-1", "na-2"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error must name both nodes, got %v", err)
		}
	}
	if len(order) != 0 {
		t.Fatalf("no step may run — ClearTarget here would wipe the live server, got %v", order)
	}
}

// "Could not read the node" is a refusal, never "assume fromNode".
func TestMoveAbortsWhenTheNodeReadFails(t *testing.T) {
	var order []string
	d := okDeps(&order)
	d.NodeOf = func(context.Context, string) (string, error) { return "", errors.New("db down") }
	if err := New(d, NewInflight()).Move(context.Background(), "s1", "na-1", "na-2"); err == nil {
		t.Fatal("want error")
	}
	if len(order) != 0 {
		t.Fatalf("no step may run, got %v", order)
	}
}

// The node re-read happens with the latch held: before Begin, another move of
// the same server could still flip it.
func TestMoveNodeIsReadWithInflightHeld(t *testing.T) {
	var order []string
	d := okDeps(&order)
	inflight := NewInflight()
	var heldAtRead bool
	d.NodeOf = func(context.Context, string) (string, error) {
		heldAtRead = inflight.Moving("s1")
		return "na-1", nil
	}
	if err := New(d, inflight).Move(context.Background(), "s1", "na-1", "na-2"); err != nil {
		t.Fatalf("Move: %v", err)
	}
	if !heldAtRead {
		t.Fatal("the node re-check ran before Inflight.Begin")
	}
}

// Both hooks fail closed, like State/DownloadSnapshot/RepointDNS: an unwired
// one refuses the move before anything is touched.
func TestMoveRefusesWithoutTargetHooks(t *testing.T) {
	for _, hook := range []string{"NodeOf", "ClearTarget"} {
		t.Run(hook, func(t *testing.T) {
			var order []string
			d := okDeps(&order)
			switch hook {
			case "NodeOf":
				d.NodeOf = nil
			case "ClearTarget":
				d.ClearTarget = nil
			}
			err := New(d, NewInflight()).Move(context.Background(), "s1", "na-1", "na-2")
			if err == nil {
				t.Fatal("want error")
			}
			if len(order) != 0 {
				t.Fatalf("nothing may run before the refusal, got %v", order)
			}
		})
	}
}

// A failure after the copy to the target began and before the flip takes back
// what the move put there — the half-copied world and backups a failed owner
// move used to leave behind for good. Not after a failed snapshot (nothing was
// copied yet), and never after a failed flip: its outcome is unknown, and if it
// landed the target is where the server now lives.
func TestMoveFailureBeforeFlipCleansUpTheTarget(t *testing.T) {
	cases := []struct {
		failAt  string
		cleared int // ClearTarget calls for na-2: the start, plus the cleanup
	}{
		{"snapshot", 1},
		{"import-data", 2},
		{"import-backup", 2},
		{"detach-network", 2},
		{"flip", 1},
	}
	for _, c := range cases {
		t.Run(c.failAt, func(t *testing.T) {
			var order []string
			d := okDeps(&order)
			failStep(&d, c.failAt)
			if err := New(d, NewInflight()).Move(context.Background(), "s1", "na-1", "na-2"); err == nil {
				t.Fatal("want error")
			}
			if got := countOf(order, "clear-target:na-2"); got != c.cleared {
				t.Fatalf("ClearTarget(na-2) ran %d times, want %d: %v", got, c.cleared, order)
			}
			if contains(order, "clear-target:na-1") {
				t.Fatalf("ClearTarget reached the SOURCE: %v", order)
			}
		})
	}
}

// Past the flip the server lives on the target: a post-flip failure never
// clears it.
func TestMoveFailureAfterFlipNeverClearsTheTarget(t *testing.T) {
	var order []string
	d := okDeps(&order)
	d.Provision = func(context.Context, string) (string, error) { return "", errors.New("boom") }
	if err := New(d, NewInflight()).Move(context.Background(), "s1", "na-1", "na-2"); err == nil {
		t.Fatal("want error")
	}
	if got := countOf(order, "clear-target:na-2"); got != 1 {
		t.Fatalf("ClearTarget(na-2) ran %d times, want only the one at the start: %v", got, order)
	}
}

// The cleanup runs detached from the caller's context (the realistic trigger
// for a pre-flip failure is the caller giving up mid-copy), and a cleanup that
// fails is logged, never returned in place of the move's own error.
func TestMoveTargetCleanupIsDetachedAndBestEffort(t *testing.T) {
	var order []string
	d := okDeps(&order)
	var calls int
	var cleanupCtxErr error
	d.ClearTarget = func(ctx context.Context, _, _ string) error {
		calls++
		if calls == 1 {
			return nil // the start-of-move clear
		}
		cleanupCtxErr = ctx.Err()
		return errors.New("cleanup boom")
	}
	var logged []string
	d.Logf = func(format string, args ...any) { logged = append(logged, fmt.Sprintf(format, args...)) }
	ctx, cancel := context.WithCancel(context.Background())
	d.ImportData = func(_ context.Context, _, _ string, r io.Reader) error {
		_, err := io.Copy(io.Discard, r)
		cancel() // the caller walks away mid-copy
		return err
	}
	failStep(&d, "import-backup")
	err := New(d, NewInflight()).Move(ctx, "s1", "na-1", "na-2")
	if err == nil {
		t.Fatal("want error")
	}
	if calls != 2 {
		t.Fatalf("ClearTarget calls = %d, want 2 (start + cleanup)", calls)
	}
	if cleanupCtxErr != nil {
		t.Fatalf("the cleanup must not inherit the caller's cancellation, got Err() = %v", cleanupCtxErr)
	}
	if strings.Contains(err.Error(), "cleanup boom") || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("err = %v, want the original failure, not the cleanup's", err)
	}
	var sawLeftover bool
	for _, l := range logged {
		if strings.Contains(l, "na-2") && strings.Contains(l, "cleanup boom") {
			sawLeftover = true
		}
	}
	if !sawLeftover {
		t.Fatalf("a failed cleanup must be logged with the node it left the copy on, got %v", logged)
	}
}

// A caller that gave up before the node flip gets a clean pre-flip refusal:
// the flip is never started, the target copy and the transfer snapshot are
// taken back, and the error says the server was not moved — not the "flip
// state unknown" of a flip that was started and failed.
func TestMoveCallerGoneBeforeTheFlipIsACleanPreFlipRefusal(t *testing.T) {
	var order []string
	d := okDeps(&order)
	ctx, cancel := context.WithCancel(context.Background())
	d.DetachNetworkMember = func(context.Context, string, string) error {
		order = append(order, "detach-network")
		cancel() // the caller walks away right before the flip
		return nil
	}
	err := New(d, NewInflight()).Move(ctx, "s1", "na-1", "na-2")
	if err == nil {
		t.Fatal("want a refusal")
	}
	if contains(order, "flip") {
		t.Fatalf("the flip must not be started for a caller that already gave up: %v", order)
	}
	if strings.Contains(err.Error(), "flip state unknown") || !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want the caller's cancellation, with nothing about the flip unknown — it never started", err)
	}
	if got := countOf(order, "clear-target:na-2"); got != 2 {
		t.Fatalf("the target copy must be taken back: ClearTarget(na-2) ran %d times, want 2 (start + cleanup): %v", got, order)
	}
	if !contains(order, "cleanup-transfer-snapshot") {
		t.Fatalf("the transfer snapshot must be cleaned up: %v", order)
	}
}

// Once started, the flip is not abandoned mid-statement. It ran on the
// caller's context, and a caller giving up during the write is how a flip
// reported an error yet committed (maple 2026-09-20), leaving the store
// and the routing cache on different nodes (orphan-guard review, I-1). It
// runs detached from the caller's cancellation, under a deadline of its own.
func TestMoveFlipIsNotAbandonedWhenTheCallerGivesUp(t *testing.T) {
	var order []string
	d := okDeps(&order)
	ctx, cancel := context.WithCancel(context.Background())
	var flipCtxErr error
	var flipHasDeadline bool
	d.SetServerNode = func(fctx context.Context, _, _ string) error {
		order = append(order, "flip")
		cancel() // the caller walks away while the write is in flight
		flipCtxErr = fctx.Err()
		_, flipHasDeadline = fctx.Deadline()
		return nil
	}
	_ = New(d, NewInflight()).Move(ctx, "s1", "na-1", "na-2")
	if !contains(order, "flip") {
		t.Fatalf("the flip must run: %v", order)
	}
	if flipCtxErr != nil {
		t.Fatalf("the flip's context must not inherit the caller's cancellation, got Err() = %v", flipCtxErr)
	}
	if !flipHasDeadline {
		t.Fatal("a detached flip must carry a deadline of its own — an unbounded write would hold the move forever")
	}
}

// Nor is what follows a landed flip. Detaching only the flip left the steps
// after it on the caller's context: a caller that gave up during the write
// made each of them fail at once with context canceled, and the server ended
// up flipped onto a node with no container, a stale addr and its public
// address still on the source (orphan-guard review 3, M-2). Once the flip has
// landed the server lives on the target, and the move is carried through
// whether or not anyone still waits for the answer.
func TestMoveStepsAfterTheFlipRunWhenTheCallerGivesUp(t *testing.T) {
	var order []string
	d := okDeps(&order)
	ctx, cancel := context.WithCancel(context.Background())
	d.SetServerNode = func(context.Context, string, string) error {
		order = append(order, "flip")
		cancel() // the caller walks away while the write is in flight
		return nil
	}
	ctxErr, hasDeadline := map[string]error{}, map[string]bool{}
	note := func(step string, c context.Context) error {
		order = append(order, step)
		ctxErr[step] = c.Err()
		_, hasDeadline[step] = c.Deadline()
		return c.Err()
	}
	d.Provision = func(c context.Context, _ string) (string, error) {
		return "10.0.0.2:25565", note("provision", c)
	}
	d.SetAddr = func(c context.Context, _, _ string) error { return note("set-addr", c) }
	d.RepointDNS = func(c context.Context, _, _ string) error { return note("repoint-dns", c) }
	d.DeprovisionOn = func(c context.Context, _, _ string) error { return note("deprovision-source", c) }
	d.MarkMoved = func(c context.Context, _ string) error { return note("mark-moved", c) }

	if err := New(d, NewInflight()).Move(ctx, "s1", "na-1", "na-2"); err != nil {
		t.Fatalf("a move whose flip landed must be carried through, got %v (steps: %v)", err, order)
	}
	for _, step := range []string{"provision", "set-addr", "repoint-dns", "deprovision-source", "mark-moved"} {
		if !contains(order, step) {
			t.Fatalf("%s did not run: %v", step, order)
		}
		if ctxErr[step] != nil {
			t.Fatalf("%s ran on the caller's cancelled context: %v", step, ctxErr[step])
		}
		if !hasDeadline[step] {
			t.Fatalf("%s runs detached and must carry a deadline of its own", step)
		}
	}
}
