package store

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestAssistantThreadLifecycle(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	th := AssistantThread{ID: "t1", ServerID: "srv", AccountID: "acc", UserID: "u1", Provider: "anthropic", Model: "claude-opus-5-5"}
	if err := s.CreateAssistantThread(ctx, th); err != nil {
		t.Fatal(err)
	}
	got, ok, err := s.LatestOpenAssistantThread(ctx, "srv", "u1")
	if err != nil || !ok || got.ID != "t1" {
		t.Fatalf("latest = %+v ok=%v err=%v, want t1", got, ok, err)
	}
	// Another user on the same server has no thread: threads are per (server, user).
	if _, ok, _ := s.LatestOpenAssistantThread(ctx, "srv", "u2"); ok {
		t.Fatal("u2 must not see u1's thread")
	}
	if err := s.CloseAssistantThread(ctx, "t1", "u1"); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := s.LatestOpenAssistantThread(ctx, "srv", "u1"); ok {
		t.Fatal("closed thread must not be returned as open")
	}
	// The admin support view reads a thread by id, closed or not, and sees
	// when it was closed and escalated.
	if err := s.MarkAssistantThreadEscalated(ctx, "t1"); err != nil {
		t.Fatal(err)
	}
	got, ok, err = s.GetAssistantThread(ctx, "t1")
	if err != nil || !ok || got.ClosedAt == nil || got.EscalatedAt == nil || got.UserID != "u1" {
		t.Fatalf("get = %+v ok=%v err=%v", got, ok, err)
	}
	if _, ok, err := s.GetAssistantThread(ctx, "missing"); ok || err != nil {
		t.Fatalf("missing thread: ok=%v err=%v, want not found", ok, err)
	}
}

// Two writers racing for the same seq: the second gets ErrAssistantSeqTaken,
// never a silently interleaved history (Review Focus 2).
func TestAssistantMessageSeqIsExclusive(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	_ = s.CreateAssistantThread(ctx, AssistantThread{ID: "t1", ServerID: "srv", AccountID: "acc", UserID: "u1", Provider: "anthropic", Model: "m"})
	m := AssistantMessage{ThreadID: "t1", Seq: 0, Role: "user", Raw: `{"role":"user","content":"hi"}`, Display: []byte(`[]`)}
	if err := s.AppendAssistantMessage(ctx, m); err != nil {
		t.Fatal(err)
	}
	if err := s.AppendAssistantMessage(ctx, m); !errors.Is(err, ErrAssistantSeqTaken) {
		t.Fatalf("second append at seq 0 = %v, want ErrAssistantSeqTaken", err)
	}
	msgs, err := s.ListAssistantMessages(ctx, "t1")
	if err != nil || len(msgs) != 1 || msgs[0].Raw != m.Raw {
		t.Fatalf("messages = %+v err=%v, want the one raw message byte-for-byte", msgs, err)
	}
}

func TestAssistantUsageAccumulatesPerMonth(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	if err := s.AddAssistantUsage(ctx, "acc", "2026-09", 100, 10, 0, 50, 1200, 1); err != nil {
		t.Fatal(err)
	}
	if err := s.AddAssistantUsage(ctx, "acc", "2026-09", 100, 10, 0, 50, 800, 0); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.AssistantMonthCost(ctx, "acc", "2026-09"); got != 2000 {
		t.Fatalf("cost = %d, want 2000", got)
	}
	if got, _ := s.AssistantMonthCost(ctx, "acc", "2026-10"); got != 0 {
		t.Fatalf("next month = %d, want 0 (a new month is a fresh row)", got)
	}
}

func TestAssistantPlatformMonthCostSumsAccounts(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	for _, u := range []struct {
		acc, month string
		cost       int64
	}{{"acc-a", "2026-10", 1200}, {"acc-b", "2026-10", 800}, {"acc-a", "2026-09", 5000}} {
		if err := s.AddAssistantUsage(ctx, u.acc, u.month, 0, 0, 0, 0, u.cost, 1); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := s.AssistantPlatformMonthCost(ctx, "2026-10"); err != nil || got != 2000 {
		t.Fatalf("platform cost = %d err=%v, want 2000 (both accounts, this month only)", got, err)
	}
	if got, err := s.AssistantPlatformMonthCost(ctx, "2026-11"); err != nil || got != 0 {
		t.Fatalf("empty month = %d err=%v, want 0", got, err)
	}
}

func TestAssistantRetentionDeletesIdleThreadsWithMessages(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	_ = s.CreateAssistantThread(ctx, AssistantThread{ID: "old", ServerID: "srv", AccountID: "acc", UserID: "u1", Provider: "anthropic", Model: "m"})
	_ = s.AppendAssistantMessage(ctx, AssistantMessage{ThreadID: "old", Seq: 0, Role: "user", Raw: "{}", Display: []byte("[]")})
	n, err := s.DeleteAssistantThreadsIdleSince(ctx, time.Now().Add(time.Minute))
	if err != nil || n != 1 {
		t.Fatalf("deleted = %d err=%v, want 1", n, err)
	}
	if msgs, _ := s.ListAssistantMessages(ctx, "old"); len(msgs) != 0 {
		t.Fatal("messages must go with their thread (ON DELETE CASCADE)")
	}
}

func TestAssistantThreadDeleteIsOwnUserOnly(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	_ = s.CreateAssistantThread(ctx, AssistantThread{ID: "t1", ServerID: "srv", AccountID: "acc", UserID: "u1", Provider: "anthropic", Model: "m"})
	_ = s.DeleteAssistantThread(ctx, "t1", "u2")
	if _, ok, _ := s.LatestOpenAssistantThread(ctx, "srv", "u1"); !ok {
		t.Fatal("another member deleted u1's thread")
	}
	_ = s.DeleteAssistantThread(ctx, "t1", "u1")
	if _, ok, _ := s.LatestOpenAssistantThread(ctx, "srv", "u1"); ok {
		t.Fatal("owner's own delete did not remove the thread")
	}
}

// S2 journal (migration 0083): the status machine the undo/approval flow
// relies on — a claim wins once, an expired card cannot be claimed, resolve
// only moves from the expected status, and renames carry actions along.
func TestAssistantActionLifecycle(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	if err := s.CreateAssistantThread(ctx, AssistantThread{ID: "t1", ServerID: "srv", AccountID: "acc", UserID: "u1", Provider: "p", Model: "m"}); err != nil {
		t.Fatal(err)
	}
	a := AssistantAction{ID: "a1", ThreadID: "t1", TurnID: "turn1", ServerID: "srv", AccountID: "acc", UserID: "u1", Tool: "set_properties",
		Status: "pending", Request: []byte(`{"properties":{"white-list":"false"}}`), Summary: "s", Diff: "d", Reason: "r", ExpiresAt: time.Now().Add(time.Hour)}
	if err := s.InsertAssistantAction(ctx, a); err != nil {
		t.Fatal(err)
	}
	got, ok, err := s.GetAssistantAction(ctx, "a1")
	if err != nil || !ok || got.Status != "pending" || got.Before != nil || string(got.Request) == "" {
		t.Fatalf("get = %+v ok=%v err=%v", got, ok, err)
	}
	won, err := s.ClaimAssistantAction(ctx, "a1", "pending", "applying")
	if err != nil || !won {
		t.Fatalf("first claim won=%v err=%v", won, err)
	}
	if won, _ := s.ClaimAssistantAction(ctx, "a1", "pending", "applying"); won {
		t.Fatal("a second claim of the same card won")
	}
	if ok, err := s.ResolveAssistantAction(ctx, "a1", "pending", "applied", nil, nil, "x", false, time.Time{}); err != nil || ok {
		t.Fatalf("resolve from the wrong status moved it: ok=%v err=%v", ok, err)
	}
	if ok, err := s.ResolveAssistantAction(ctx, "a1", "applying", "applied", []byte(`{"b":1}`), []byte(`{"a":1}`), "Saved.", true, time.Now().Add(7*24*time.Hour)); err != nil || !ok {
		t.Fatalf("resolve ok=%v err=%v", ok, err)
	}
	got, _, _ = s.GetAssistantAction(ctx, "a1")
	if got.Status != "applied" || string(got.Before) != `{"b": 1}` || got.Result != "Saved." || got.ResolvedAt == nil {
		t.Fatalf("after resolve: %+v before=%s", got, got.Before)
	}

	// An expired pending card cannot be claimed, and the janitor marks it.
	old := AssistantAction{ID: "a2", ThreadID: "t1", TurnID: "turn2", ServerID: "srv", AccountID: "acc", UserID: "u1", Tool: "power",
		Status: "pending", Request: []byte(`{}`), ExpiresAt: time.Now().Add(-time.Minute)}
	if err := s.InsertAssistantAction(ctx, old); err != nil {
		t.Fatal(err)
	}
	if won, _ := s.ClaimAssistantAction(ctx, "a2", "pending", "applying"); won {
		t.Fatal("an expired card was claimed")
	}
	if n, err := s.ExpireAssistantActions(ctx); err != nil || n != 1 {
		t.Fatalf("expire n=%d err=%v", n, err)
	}
	list, err := s.ListAssistantActions(ctx, "t1")
	if err != nil || len(list) != 2 || list[1].Status != "expired" {
		t.Fatalf("list = %+v err=%v", list, err)
	}

	// Deleting the thread takes its actions with it (retention).
	if err := s.DeleteAssistantThread(ctx, "t1", "u1"); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := s.GetAssistantAction(ctx, "a1"); ok {
		t.Fatal("an action outlived its thread")
	}
}

func TestAuditRowCarriesActorKind(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	mustServer(t, s, "default", "srv-audit")
	if err := s.InsertAudit(ctx, AuditEntry{ServerID: "srv-audit", AccountID: "default", UserID: "u1", Action: "settings.motd", ActorKind: "assistant"}); err != nil {
		t.Fatal(err)
	}
	if err := s.InsertAudit(ctx, AuditEntry{ServerID: "srv-audit", AccountID: "default", UserID: "u1", Action: "power.start"}); err != nil {
		t.Fatal(err)
	}
	rows, err := s.ListAudit(ctx, "srv-audit", 10)
	if err != nil || len(rows) != 2 {
		t.Fatalf("rows=%v err=%v", rows, err)
	}
	kinds := map[string]string{}
	for _, r := range rows {
		kinds[r.Action] = r.ActorKind
	}
	if kinds["settings.motd"] != "assistant" || kinds["power.start"] != "user" {
		t.Fatalf("actor kinds = %v", kinds)
	}
}

// The model's own action is "reported" at insert; an owner change un-reports
// it, and Take hands it over exactly once.
func TestAssistantActionReporting(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	_ = s.CreateAssistantThread(ctx, AssistantThread{ID: "t1", ServerID: "srv", AccountID: "acc", UserID: "u1", Provider: "p", Model: "m"})
	_ = s.InsertAssistantAction(ctx, AssistantAction{ID: "a1", ThreadID: "t1", TurnID: "x", ServerID: "srv", AccountID: "acc", UserID: "u1",
		Tool: "set_motd", Status: "applied", Request: []byte(`{}`), ExpiresAt: time.Now().Add(time.Hour)})
	if got, _ := s.TakeUnreportedAssistantActions(ctx, "srv", "u1"); len(got) != 0 {
		t.Fatalf("the model's own action was reported again: %+v", got)
	}
	if ok, _ := s.ResolveAssistantAction(ctx, "a1", "applied", "undone", nil, nil, "MOTD restored.", true, time.Time{}); !ok {
		t.Fatal("resolve")
	}
	got, err := s.TakeUnreportedAssistantActions(ctx, "srv", "u1")
	if err != nil || len(got) != 1 || got[0].Status != "undone" {
		t.Fatalf("take = %+v err=%v", got, err)
	}
	if again, _ := s.TakeUnreportedAssistantActions(ctx, "srv", "u1"); len(again) != 0 {
		t.Fatal("reported twice")
	}
}

// Final review I7: nothing stays "applying"/"undoing" forever.
func TestStuckAssistantActionsSettle(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	_ = s.CreateAssistantThread(ctx, AssistantThread{ID: "t1", ServerID: "srv", AccountID: "acc", UserID: "u1", Provider: "p", Model: "m"})
	for _, st := range []string{"applying", "undoing"} {
		_ = s.InsertAssistantAction(ctx, AssistantAction{ID: st, ThreadID: "t1", TurnID: "x", ServerID: "srv", AccountID: "acc", UserID: "u1",
			Tool: "set_motd", Status: st, Request: []byte(`{}`), ExpiresAt: time.Now().Add(time.Hour)})
	}
	if _, err := s.pool.Exec(ctx, `UPDATE assistant_actions SET created_at = now() - interval '20 minutes'`); err != nil {
		t.Fatal(err)
	}
	if n, err := s.SettleStuckAssistantActions(ctx); err != nil || n != 2 {
		t.Fatalf("settled %d err=%v", n, err)
	}
	a, _, _ := s.GetAssistantAction(ctx, "applying")
	b, _, _ := s.GetAssistantAction(ctx, "undoing")
	if a.Status != "failed" || b.Status != "applied" {
		t.Fatalf("statuses %s / %s", a.Status, b.Status)
	}
	if got, _ := s.ListUndoableAssistantActions(ctx, "srv", "u1"); len(got) != 0 {
		t.Fatalf("an action without a before is listed undoable: %+v", got)
	}
}
