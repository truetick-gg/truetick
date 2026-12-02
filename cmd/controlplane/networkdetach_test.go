package main

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"mchost/internal/registry"
	"mchost/internal/store"
)

// fakeNetworkDetacher is a minimal networkDetacher whose SetServerNetwork
// result is entirely test-controlled — the point of the interface seam
// (networkdetach.go) is to make detachNetworkMember's branches testable
// without a live registry.Cache/Postgres.
type fakeNetworkDetacher struct {
	err   error
	calls int
}

func (f *fakeNetworkDetacher) SetServerNetwork(_ context.Context, _, _ string, _ bool) (store.Server, error) {
	f.calls++
	return store.Server{}, f.err
}

// fakeAuditInserter records every InsertAudit call.
type fakeAuditInserter struct {
	entries []store.AuditEntry
}

func (f *fakeAuditInserter) InsertAudit(_ context.Context, e store.AuditEntry) error {
	f.entries = append(f.entries, e)
	return nil
}

// A clean SetServerNetwork success must write the audit row with the right
// action/fields.
func TestDetachNetworkMemberWritesAuditOnCleanSuccess(t *testing.T) {
	det := &fakeNetworkDetacher{}
	aud := &fakeAuditInserter{}
	err := detachNetworkMember(context.Background(), det, aud, "s1", "acct-1", "net-1", "na-2")
	if err != nil {
		t.Fatalf("detachNetworkMember: %v", err)
	}
	if len(aud.entries) != 1 {
		t.Fatalf("audit entries = %d, want 1", len(aud.entries))
	}
	e := aud.entries[0]
	if e.ServerID != "s1" || e.AccountID != "acct-1" || e.Action != store.ActionNetworkDetachOnMove {
		t.Fatalf("audit entry = %+v, want ServerID=s1 AccountID=acct-1 Action=%s", e, store.ActionNetworkDetachOnMove)
	}
}

// TestDetachNetworkMemberWritesAuditWhenVerifyReadFails is task-14 review
// fix-round 1's Important finding, pinned directly at this function: when
// cache.SetServerNetwork's write landed but its own verify-read failed
// (registry.ErrNetworkFlipUnverified — by construction NOT "maybe", see that
// sentinel's doc comment), the detach genuinely happened. This must still
// write the audit row — the whole point of the review finding — and must
// NOT propagate an error, because doing so would report a confirmed-
// successful write as "detach failed" to whichever caller stalls a drain or
// fails a move on a non-nil return.
func TestDetachNetworkMemberWritesAuditWhenVerifyReadFails(t *testing.T) {
	det := &fakeNetworkDetacher{err: fmt.Errorf("%w: s1: read timeout", registry.ErrNetworkFlipUnverified)}
	aud := &fakeAuditInserter{}
	err := detachNetworkMember(context.Background(), det, aud, "s1", "acct-1", "net-1", "na-2")
	if err != nil {
		t.Fatalf("detachNetworkMember must NOT surface ErrNetworkFlipUnverified as a failure (the write landed) — got %v", err)
	}
	if len(aud.entries) != 1 {
		t.Fatalf("audit entries = %d, want exactly 1 — the detach committed and must be auditable even though the verify-read failed", len(aud.entries))
	}
	if aud.entries[0].ServerID != "s1" || aud.entries[0].Action != store.ActionNetworkDetachOnMove {
		t.Fatalf("audit entry = %+v, want ServerID=s1 Action=%s", aud.entries[0], store.ActionNetworkDetachOnMove)
	}
}

// A genuine write failure (NOT wrapping ErrNetworkFlipUnverified — the
// store's own SetServerNetwork call never landed) must propagate the error
// and must NOT write an audit row: nothing happened, so there is nothing
// honest to audit.
func TestDetachNetworkMemberSkipsAuditOnGenuineFailure(t *testing.T) {
	boom := errors.New("connection refused")
	det := &fakeNetworkDetacher{err: boom}
	aud := &fakeAuditInserter{}
	err := detachNetworkMember(context.Background(), det, aud, "s1", "acct-1", "net-1", "na-2")
	if !errors.Is(err, boom) {
		t.Fatalf("detachNetworkMember err = %v, want it to wrap the genuine write failure", err)
	}
	if len(aud.entries) != 0 {
		t.Fatalf("audit entries = %v, want none — the write never landed, nothing to audit", aud.entries)
	}
}
