package api

import (
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"mchost/internal/cluster"
	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

func TestStatPathReturnsMeasuredCounts(t *testing.T) {
	ctx := ownerCtx("a")
	fc := &fakeCache{m: map[string]store.Server{"s1": {ID: "s1", AccountID: "a"}}}
	fr := &filesRouter{statRes: cluster.StatResult{Files: 12, Dirs: 3, Bytes: 4096}}
	svc := filesSvc(fc, fr)

	r, err := svc.StatPath(ctx, &pb.StatPathRequest{Id: "s1", Path: "plugins"})
	if err != nil {
		t.Fatalf("StatPath: %v", err)
	}
	if fr.statPath != "plugins" {
		t.Errorf("router saw path %q, want %q", fr.statPath, "plugins")
	}
	if r.Files != 12 || r.Dirs != 3 || r.Bytes != 4096 || r.Truncated {
		t.Errorf("StatPath = %+v, want {12 3 4096 false}", r)
	}
}

func TestStatPathTruncatedSurvives(t *testing.T) {
	ctx := ownerCtx("a")
	fc := &fakeCache{m: map[string]store.Server{"s1": {ID: "s1", AccountID: "a"}}}
	fr := &filesRouter{statRes: cluster.StatResult{Files: 100000, Truncated: true}}
	svc := filesSvc(fc, fr)

	r, err := svc.StatPath(ctx, &pb.StatPathRequest{Id: "s1", Path: ""})
	if err != nil {
		t.Fatalf("StatPath: %v", err)
	}
	if !r.Truncated {
		t.Fatal("Truncated dropped on the way out — the panel would print an exact count nobody finished measuring")
	}
}

func TestStatPathForeignServerIsNotFound(t *testing.T) {
	ctx := ownerCtx("b") // not the owner
	fc := &fakeCache{m: map[string]store.Server{"s1": {ID: "s1", AccountID: "a"}}}
	fr := &filesRouter{}
	svc := filesSvc(fc, fr)

	if _, err := svc.StatPath(ctx, &pb.StatPathRequest{Id: "s1"}); status.Code(err) != codes.NotFound {
		t.Fatalf("cross-tenant StatPath = %v, want NotFound", err)
	}
	// statCalls (not statPath) is what makes this assertion observable: Path is
	// left at its zero value "" above, so a leaked call would set statPath to ""
	// too — indistinguishable from "never called". statCalls counts invocations
	// regardless of arguments, so it fires even on a leaked zero-value call.
	if fr.statCalls != 0 {
		t.Fatalf("router was called %d time(s) for a server the caller does not own, want 0", fr.statCalls)
	}
}

func TestListFilesCarriesModTime(t *testing.T) {
	ctx := ownerCtx("a")
	when := time.Unix(1_700_000_000, 0)
	fc := &fakeCache{m: map[string]store.Server{"s1": {ID: "s1", AccountID: "a"}}}
	svc := filesSvc(fc, &filesRouter{entries: []cluster.FileEntry{
		{Name: "a.txt", Size: 3, ModTime: when},
		{Name: "b.txt", Size: 4}, // unknown mod time
	}})
	r, err := svc.ListFiles(ctx, &pb.ListFilesRequest{Id: "s1"})
	if err != nil {
		t.Fatalf("ListFiles: %v", err)
	}
	if r.Entries[0].ModTime != when.Unix() {
		t.Errorf("entry 0 mod_time = %d, want %d", r.Entries[0].ModTime, when.Unix())
	}
	if r.Entries[1].ModTime != 0 {
		t.Errorf("unknown mod time serialized as %d, want 0", r.Entries[1].ModTime)
	}
}

// The wire contract is "0 = unknown, otherwise a positive instant", and
// cluster.timeFromUnix already enforces it on the way in by treating every
// sec <= 0 as unknown. This end enforces the same domain, so a pre-1970 stamp
// cannot render as a real date on a control-node server and as "—" on an
// agent-node one.
func TestListFilesRejectsNonPositiveModTime(t *testing.T) {
	ctx := ownerCtx("a")
	fc := &fakeCache{m: map[string]store.Server{"s1": {ID: "s1", AccountID: "a"}}}
	svc := filesSvc(fc, &filesRouter{entries: []cluster.FileEntry{
		{Name: "old.txt", Size: 3, ModTime: time.Unix(-100, 0)},
		{Name: "epoch.txt", Size: 4, ModTime: time.Unix(0, 0)},
	}})
	r, err := svc.ListFiles(ctx, &pb.ListFilesRequest{Id: "s1"})
	if err != nil {
		t.Fatalf("ListFiles: %v", err)
	}
	for i, e := range r.Entries {
		if e.ModTime != 0 {
			t.Errorf("entry %d (%s) mod_time = %d, want 0 — the other side reads any sec <= 0 as unknown",
				i, e.Name, e.ModTime)
		}
	}
}

// An agent too old to serve StatPath answers Unimplemented. That must reach the
// owner as a readable refusal, never as a zero count that looks like an empty
// folder right before a recursive delete. This case is shared by every file RPC
// through fileErr, so it is the one path in this layer that must be pinned.
func TestStatPathOnOldAgentIsFailedPrecondition(t *testing.T) {
	ctx := ownerCtx("a")
	fc := &fakeCache{m: map[string]store.Server{"s1": {ID: "s1", AccountID: "a"}}}
	fr := &filesRouter{statErr: status.Error(codes.Unimplemented, "old agent")}
	svc := filesSvc(fc, fr)

	r, err := svc.StatPath(ctx, &pb.StatPathRequest{Id: "s1", Path: "world"})
	if err == nil {
		t.Fatalf("StatPath against an agent that cannot measure returned %+v and no error", r)
	}
	if got := status.Code(err); got != codes.FailedPrecondition {
		t.Fatalf("StatPath on Unimplemented = %v (%v), want FailedPrecondition", got, err)
	}
}
