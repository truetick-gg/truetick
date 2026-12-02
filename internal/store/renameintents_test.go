package store

import (
	"context"
	"errors"
	"testing"
)

// ADR-0083, Task 16b: a rename's intent is written before its node step and
// outlives a control-plane restart. The SAME pair written twice is one
// intent (a retry of the pair is not a conflict); anything else that would
// share either name is.
func TestRenameIntentSamePairIsOneIntent(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	if err := s.InsertRenameIntent(ctx, "maple", "quince", "eu-5", "acc-1"); err != nil {
		t.Fatalf("first insert: %v", err)
	}
	if err := s.InsertRenameIntent(ctx, "maple", "quince", "eu-5", "acc-1"); err != nil {
		t.Fatalf("same pair again: %v, want success", err)
	}
	got, err := s.ListRenameIntents(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].OldID != "maple" || got[0].NewID != "quince" || got[0].NodeID != "eu-5" || got[0].AccountID != "acc-1" || got[0].StartedAt.IsZero() {
		t.Fatalf("intents = %+v, want exactly maple -> quince on eu-5 for acc-1 with a start time", got)
	}
}

// The same pair written again records the node of the attempt that wrote it:
// the settler reverses on that node, so it must be where the node step ran.
func TestRenameIntentSamePairTakesTheLatestNode(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	if err := s.InsertRenameIntent(ctx, "maple", "quince", "eu-4", "acc-1"); err != nil {
		t.Fatal(err)
	}
	if err := s.InsertRenameIntent(ctx, "maple", "quince", "eu-5", "acc-1"); err != nil {
		t.Fatalf("same pair, another node: %v", err)
	}
	got, err := s.ListRenameIntents(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].NodeID != "eu-5" {
		t.Fatalf("intents = %+v, want one on eu-5", got)
	}
}

func TestRenameIntentConflicts(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	if err := s.InsertRenameIntent(ctx, "maple", "quince", "eu-5", "acc-1"); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ name, old, new string }{
		{"the same old id to another name", "maple", "waffle"},
		{"another old id to the same name", "crepe", "quince"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if err := s.InsertRenameIntent(ctx, c.old, c.new, "eu-5", "acc-1"); !errors.Is(err, ErrRenameIntentConflict) {
				t.Fatalf("err = %v, want ErrRenameIntentConflict", err)
			}
		})
	}
	got, err := s.ListRenameIntents(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].OldID != "maple" || got[0].NewID != "quince" {
		t.Fatalf("intents = %+v — a refused insert changed the table", got)
	}
}

// The delete names the PAIR: a retried delete of a finished rename must never
// remove the intent of a newer rename of the same server.
func TestRenameIntentListAndDelete(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	for _, in := range [][4]string{{"maple", "quince", "eu-5", "acc-1"}, {"alpha", "beta", "na-1", "acc-2"}} {
		if err := s.InsertRenameIntent(ctx, in[0], in[1], in[2], in[3]); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.ListRenameIntents(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("intents = %+v, want 2", got)
	}

	if err := s.DeleteRenameIntent(ctx, "maple", "waffle"); err != nil {
		t.Fatalf("delete of another pair: %v", err)
	}
	if got, _ := s.ListRenameIntents(ctx); len(got) != 2 {
		t.Fatalf("intents = %+v — a delete for maple -> waffle removed maple -> quince", got)
	}
	if err := s.DeleteRenameIntent(ctx, "maple", "quince"); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteRenameIntent(ctx, "maple", "quince"); err != nil {
		t.Fatalf("delete of an absent intent: %v, want nil (idempotent)", err)
	}
	got, err = s.ListRenameIntents(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].OldID != "alpha" || got[0].NewID != "beta" || got[0].NodeID != "na-1" || got[0].AccountID != "acc-2" {
		t.Fatalf("intents = %+v, want only alpha -> beta", got)
	}
}

// FindServer tells an absent row from a failed read: the held-rename settler
// must never act on "absent" when the database simply did not answer
// (Task 16b fix round 1, I1).
func TestFindServerTellsAbsentFromError(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	createTestServer(t, s, "alpha")
	srv, ok, err := s.FindServer(ctx, "alpha")
	if err != nil || !ok || srv.ID != "alpha" {
		t.Fatalf("FindServer(alpha) = %+v, %v, %v — want the row", srv, ok, err)
	}
	if _, ok, err := s.FindServer(ctx, "ghost"); err != nil || ok {
		t.Fatalf("FindServer(ghost) = %v, %v — want absent with no error", ok, err)
	}
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if _, ok, err := s.FindServer(cctx, "alpha"); err == nil || ok {
		t.Fatalf("FindServer on a dead context = %v, %v — want an error, not 'absent'", ok, err)
	}
}
