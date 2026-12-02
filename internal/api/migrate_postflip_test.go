package api

import (
	"context"
	"errors"
	"strings"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/lifecycle"
	"mchost/internal/store"
)

// setNode overwrites server id's NodeID in the fake cache — the node flip a
// real mover performs mid-pipeline (registry.Cache.SetServerNode). Mirrors
// setState/setPlan (white-box — this file is `package api`). Takes fc.mu
// (fakeCache's doc comment) because MoveServerToNodeWithRoom's tests
// (ownermove_test.go) call this from flippingMover on a background
// goroutine, concurrently with the RPC's own GetServer read — every other
// caller of setNode runs single-threaded, where an uncontended lock is a
// no-op.
func setNode(t *testing.T, s *Service, id, nodeID string) {
	t.Helper()
	fc, ok := s.cache.(*fakeCache)
	if !ok {
		t.Fatalf("setNode: s.cache is %T, not *fakeCache", s.cache)
	}
	fc.mu.Lock()
	defer fc.mu.Unlock()
	srv, ok := fc.m[id]
	if !ok {
		t.Fatalf("setNode: server %q not seeded", id)
	}
	srv.NodeID = nodeID
	fc.m[id] = srv
}

// flippingMover fails AFTER performing the node flip — the shape of every
// post-flip failure the pipeline can produce (a failed DNS repoint, a failed
// source cleanup, a failed cooldown stamp).
func flippingMover(t *testing.T, s *Service, err error) moverFunc {
	t.Helper()
	return moverFunc(func(_ context.Context, id, _, to string) error {
		setNode(t, s, id, to)
		return err
	})
}

// Провал ПОСЛЕ флипа — это не «переезд не состоялся». Сервер уже на целевой
// ноде, а его публичный адрес может быть устаревшим — ровно тот случай, ради
// которого шаг RepointDNS и появился. Отдельное действие нужно потому, что
// текст admin.migrate_failed обещает владельцу доступность.
func TestMigrateServerRecordsIncompleteWhenTheFlipLanded(t *testing.T) {
	s := newTestService(t)
	s.SetMover(flippingMover(t, s, errors.New("repoint DNS: cloudflare unreachable")))
	_, err := s.MigrateServer(adminCtx(), &pb.MigrateServerRequest{ServerId: "s1", TargetNode: "na-2"})
	if status.Code(err) != codes.Internal {
		t.Fatalf("want Internal, got %v", err)
	}
	entries := auditOf(t, s).inserted
	if len(entries) != 1 || entries[0].Action != auditActionMigrateIncomplete {
		t.Fatalf("a post-flip failure must be recorded as %q, got %+v", auditActionMigrateIncomplete, entries)
	}
	assertOwnerFeedHidesTopology(t, s, "s1")
}

// Обратная половина: флип не состоялся — сервер остался на источнике, и
// прежнее действие (с обещанием доступности) снова истинно по построению.
func TestMigrateServerKeepsFailedWhenTheFlipDidNotLand(t *testing.T) {
	s := newTestService(t)
	s.SetMover(moverFunc(func(context.Context, string, string, string) error {
		return errors.New("stream data: disk full")
	}))
	if _, err := s.MigrateServer(adminCtx(), &pb.MigrateServerRequest{ServerId: "s1", TargetNode: "na-2"}); err == nil {
		t.Fatal("want error")
	}
	entries := auditOf(t, s).inserted
	if len(entries) != 1 || entries[0].Action != auditActionMigrateFailed {
		t.Fatalf("a pre-flip failure must stay %q, got %+v", auditActionMigrateFailed, entries)
	}
}

// Сервер не читается — «не знаем», и это отдельный исход, а не одно из двух
// утверждений: до флипа сервер на источнике, после — на цели, и ни «остался
// доступен», ни «переехал» не доказано. Раньше нечитаемость шла в
// пост-флип-случай — лог «flip LANDED … the server is on <target>», клиенту
// «moved to another machine», — а после пре-флип-сбоя переезд к этому моменту
// уже очистил цель: оператор пошёл бы искать сервер там, где его нет, и
// «убирать неочищенный источник» — единственную копию (ревью orphan-guard, M-7).
func TestMigrateServerReportsAnUnreadableNodeAsUnknown(t *testing.T) {
	s := newTestService(t)
	s.SetMover(moverFunc(func(_ context.Context, id, _, _ string) error {
		fc := s.cache.(*fakeCache)
		delete(fc.m, id) // the server's node can no longer be read at all
		return errors.New("reassign: flip state unknown")
	}))
	logs := captureLog(t)
	if _, err := s.MigrateServer(adminCtx(), &pb.MigrateServerRequest{ServerId: "s1", TargetNode: "na-2"}); err == nil {
		t.Fatal("want error")
	}
	entries := auditOf(t, s).inserted
	if len(entries) != 1 || entries[0].Action != auditActionMoveUnknown {
		t.Fatalf("an unreadable outcome must be recorded as %q — neither failed nor incomplete — got %+v", auditActionMoveUnknown, entries)
	}
	if strings.Contains(logs.String(), "flip LANDED") {
		t.Fatalf("an unreadable node must not be logged as a landed flip:\n%s", logs)
	}
	if !strings.Contains(logs.String(), "UNKNOWN") {
		t.Fatalf("the log must say the outcome is unknown:\n%s", logs)
	}
}

// After a failed move the routing cache and the store row can name different
// nodes: a flip whose write reported an error committed after the registry's
// re-read (orphan-guard review, I-1). Then the server runs where the routing
// sends it while node_id says otherwise, and reading node_id alone either
// claimed a landed flip — "the server is on <target>, clean the source" over
// the node that holds its only live copy — or promised the owner the server
// stayed put while the database had moved it. Landed needs both to name the
// target, not landed both the source; a split is unknown.
func TestMigrateServerReportsARoutingAndRowSplitAsUnknown(t *testing.T) {
	for _, tc := range []struct{ name, row, routed string }{
		{"row names the target, routing the source", "na-2", "na-1"},
		{"row names the source, routing the target", "na-1", "na-2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newTestService(t)
			fc := s.cache.(*fakeCache)
			s.SetMover(moverFunc(func(_ context.Context, id, _, _ string) error {
				setNode(t, s, id, tc.row)
				fc.mu.Lock()
				fc.routed = map[string]string{id: tc.routed}
				fc.mu.Unlock()
				return errors.New("reassign: flip state unknown")
			}))
			logs := captureLog(t)
			if _, err := s.MigrateServer(adminCtx(), &pb.MigrateServerRequest{ServerId: "s1", TargetNode: "na-2"}); err == nil {
				t.Fatal("want error")
			}
			entries := auditOf(t, s).inserted
			if len(entries) != 1 || entries[0].Action != auditActionMoveUnknown {
				t.Fatalf("a split between routing and the row must be recorded as %q, got %+v", auditActionMoveUnknown, entries)
			}
			if strings.Contains(logs.String(), "flip LANDED") {
				t.Fatalf("a split must not be logged as a landed flip:\n%s", logs)
			}
		})
	}
}

// moveFlipLanded's whole table: landed only when the row and the routing
// both name the target, not landed only when both name the source.
func TestMoveFlipLandedNeedsTheRowAndTheRoutingToAgree(t *testing.T) {
	for _, tc := range []struct {
		name, row, routed string
		gone              bool
		want              moveFlip
	}{
		{name: "both on the target", row: "na-2", routed: "na-2", want: flipLanded},
		{name: "both on the source", row: "na-1", routed: "na-1", want: flipNotLanded},
		{name: "row on the target, routing on the source", row: "na-2", routed: "na-1", want: flipUnknown},
		{name: "row on the source, routing on the target", row: "na-1", routed: "na-2", want: flipUnknown},
		{name: "both on a third node", row: "na-3", routed: "na-3", want: flipUnknown},
		{name: "unreadable", gone: true, want: flipUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newTestService(t)
			fc := s.cache.(*fakeCache)
			if tc.gone {
				delete(fc.m, "s1")
			} else {
				setNode(t, s, "s1", tc.row)
				fc.routed = map[string]string{"s1": tc.routed}
			}
			if got := s.moveFlipLanded(context.Background(), "s1", "na-1", "na-2"); got != tc.want {
				t.Fatalf("moveFlipLanded = %v, want %v", got, tc.want)
			}
		})
	}
}

// maple, 2026-09-20: the panel's fetch gave up mid-copy, the request
// context was cancelled, the move failed before the flip — and moveFlipLanded
// read node_id on that same dead context, got nothing, and counted it as
// landed: "flip LANDED … the server is on eu-5" while node_id was still eu-2.
// The read is now detached from the request, and so is the audit row (the
// store rejects a dead context — without that the failure left no row at all).
func TestMigrateServerAbandonedMidMoveRecordsTheTruePreFlipFailure(t *testing.T) {
	s := newTestService(t)
	s.cache.(*fakeCache).deadCtxFailsReads = true
	ctx, cancel := context.WithCancel(adminCtx())
	defer cancel()
	s.SetMover(moverFunc(func(context.Context, string, string, string) error {
		cancel() // the caller gave up while the backups were streaming
		return errors.New("stream backup: context canceled")
	}))
	logs := captureLog(t)
	if _, err := s.MigrateServer(ctx, &pb.MigrateServerRequest{ServerId: "s1", TargetNode: "na-2"}); err == nil {
		t.Fatal("want error")
	}
	if strings.Contains(logs.String(), "flip LANDED") {
		t.Fatalf("a pre-flip failure was logged as a landed flip:\n%s", logs)
	}
	entries := auditOf(t, s).inserted
	if len(entries) != 1 || entries[0].Action != auditActionMigrateFailed {
		t.Fatalf("want exactly one %q row — node_id still names the source — got %+v", auditActionMigrateFailed, entries)
	}
}

// The reactive rescue runs on StartServer's request context too; an
// unreadable outcome there leaves the same honest trace.
func TestReactiveMigrateReportsAnUnreadableNodeAsUnknown(t *testing.T) {
	s := newTestService(t)
	refuseOnce(t, s, "s1", lifecycle.ErrNodeAtCapacity)
	s.SetMover(moverFunc(func(_ context.Context, id, _, _ string) error {
		fc := s.cache.(*fakeCache)
		fc.mu.Lock()
		delete(fc.m, id)
		fc.mu.Unlock()
		return errors.New("reassign: flip state unknown")
	}))
	if _, err := s.StartServer(ownerCtx("acc-1"), &pb.StartServerRequest{Id: "s1"}); err == nil {
		t.Fatal("the original capacity refusal must still surface to the client")
	}
	entries := auditOf(t, s).inserted
	if len(entries) != 1 || entries[0].Action != auditActionMoveUnknown {
		t.Fatalf("want one %q row, got %+v", auditActionMoveUnknown, entries)
	}
}

// Правило 5 (никаких утверждений, которых нет в реальности) на клиентском
// тексте: пост-флип-случай не имеет права обещать доступность, потому что
// игроки в этот момент как раз получают "server is currently unavailable".
func TestOwnerAuditNeverPromisesAvailabilityAfterAFlippedMove(t *testing.T) {
	failed := ownerAuditDetail(auditActionMigrateFailed, "na-1 -> na-2: boom")
	incomplete := ownerAuditDetail(auditActionMigrateIncomplete, "na-1 -> na-2: boom")
	reactive := ownerAuditDetail(auditActionReactiveMigrateIncomplete, "na-1 -> na-2: boom")

	if failed == incomplete {
		t.Fatal("the post-flip case needs its own owner-facing text — sharing the pre-flip one is what made the claim false")
	}
	for _, s := range []string{incomplete, reactive} {
		if s == "" {
			t.Fatal("an unmapped action falls through to the raw detail and leaks node ids")
		}
		if strings.Contains(s, "stayed available") || strings.Contains(s, "still available") {
			t.Fatalf("post-flip text must not promise availability: %q", s)
		}
	}
}

// An unreadable outcome claims neither side: not the pre-flip "stayed where
// it was / stayed available", not the post-flip "moved to another machine" —
// either may be false, and the owner text must hold whichever happened
// (orphan-guard review, M-7).
func TestOwnerAuditForAnUnknownMoveOutcomeClaimsNeitherSide(t *testing.T) {
	unknown := ownerAuditDetail(auditActionMoveUnknown, "na-1 -> na-2: boom")
	if unknown == "" || strings.Contains(unknown, "na-") {
		t.Fatalf("the unknown outcome needs its own owner text, never the raw detail: %q", unknown)
	}
	for _, claim := range []string{"stayed", "still available", "nothing was lost", "moved to another"} {
		if strings.Contains(unknown, claim) {
			t.Fatalf("owner text for an unknown outcome claims %q: %q", claim, unknown)
		}
	}
}

// Реактивный путь глотал ошибку переезда целиком: клиент видел исходный отказ
// по ёмкости, а сервер уже был флипнут на цель с возможно неверной DNS-записью,
// и никто об этом не узнавал. Пост-флип-сбой обязан оставить след.
func TestReactiveMigrateRecordsIncompleteWhenTheFlipLanded(t *testing.T) {
	s := newTestService(t)
	refuseOnce(t, s, "s1", lifecycle.ErrNodeAtCapacity)
	s.SetMover(flippingMover(t, s, errors.New("repoint DNS: cloudflare unreachable")))

	if _, err := s.StartServer(ownerCtx("acc-1"), &pb.StartServerRequest{Id: "s1"}); err == nil {
		t.Fatal("the original capacity refusal must still surface to the client")
	}
	entries := auditOf(t, s).inserted
	if len(entries) != 1 || entries[0].Action != auditActionReactiveMigrateIncomplete {
		t.Fatalf("a post-flip failure on the reactive path must leave a trace, got %+v", entries)
	}
	if !strings.Contains(entries[0].Detail, "na-2") {
		t.Fatalf("the stored (admin-visible) detail must name the target node, got %q", entries[0].Detail)
	}
	assertOwnerFeedHidesTopology(t, s, "s1")
}

// А до флипа реактивный путь по-прежнему молчит: сервер не тронут, клиент
// получает тот же честный отказ по ёмкости, записывать нечего.
func TestReactiveMigrateStaysSilentBeforeTheFlip(t *testing.T) {
	s := newTestService(t)
	refuseOnce(t, s, "s1", lifecycle.ErrNodeAtCapacity)
	s.SetMover(moverFunc(func(context.Context, string, string, string) error {
		return errors.New("stream data: disk full")
	}))

	if _, err := s.StartServer(ownerCtx("acc-1"), &pb.StartServerRequest{Id: "s1"}); err == nil {
		t.Fatal("want the capacity refusal")
	}
	if entries := auditOf(t, s).inserted; len(entries) != 0 {
		t.Fatalf("an untouched server needs no audit entry, got %+v", entries)
	}
}

// A move whose flip landed runs to the end even when its caller gave up
// during it (servermove, orphan-guard review 3, M-2), so it can succeed into
// a dead request context. Its success row goes in detached, like the failure
// rows: on the request's context the store would reject the insert and the
// owner's feed would show no move at all (orphan-guard review 4, M-1). The
// fake store rejects an insert on a dead context the way pgx does, so the row
// being there is the proof it went in detached.
func TestMigrateServerRecordsASuccessThatOutlivedItsCaller(t *testing.T) {
	s := newTestService(t)
	ctx, cancel := context.WithCancel(adminCtx())
	defer cancel()
	s.SetMover(moverFunc(func(_ context.Context, id, _, to string) error {
		setNode(t, s, id, to)
		cancel() // the caller gave up; the mover carried the move through anyway
		return nil
	}))
	if _, err := s.MigrateServer(ctx, &pb.MigrateServerRequest{ServerId: "s1", TargetNode: "na-2"}); err != nil {
		t.Fatalf("MigrateServer: %v", err)
	}
	if got := countAuditAction(auditOf(t, s).inserted, auditActionMigrate); got != 1 {
		t.Fatalf("want one %q row, got %d in %+v", auditActionMigrate, got, auditOf(t, s).inserted)
	}
}

// countAuditAction counts rows of one action: other rows the same request
// writes (a power.start, say) may land or not by their own rules, and are not
// what these tests pin.
func countAuditAction(rows []store.AuditEntry, action string) int {
	n := 0
	for _, r := range rows {
		if r.Action == action {
			n++
		}
	}
	return n
}

// The reactive rescue's success row, the same way.
func TestReactiveMigrateRecordsASuccessThatOutlivedItsCaller(t *testing.T) {
	s := newTestService(t)
	refuseOnce(t, s, "s1", lifecycle.ErrNodeAtCapacity)
	ctx, cancel := context.WithCancel(ownerCtx("acc-1"))
	defer cancel()
	s.SetMover(moverFunc(func(_ context.Context, id, _, to string) error {
		setNode(t, s, id, to)
		cancel()
		return nil
	}))
	_, _ = s.StartServer(ctx, &pb.StartServerRequest{Id: "s1"})
	if got := countAuditAction(auditOf(t, s).inserted, auditActionReactiveMigrate); got != 1 {
		t.Fatalf("want one %q row, got %d in %+v", auditActionReactiveMigrate, got, auditOf(t, s).inserted)
	}
}
