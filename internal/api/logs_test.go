package api

import (
	"context"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

// logsRouter wraps fakeRouter and records calls to ServerLogs.
type logsRouter struct {
	fakeRouter
	lines   []string
	cursor  string
	missing bool
}

func (l *logsRouter) ServerLogs(_ context.Context, _ string, cursor string, _ int) ([]string, string, bool, error) {
	return l.lines, l.cursor, l.missing, nil
}

func logsSvc(fc *fakeCache, lr *logsRouter) *Service {
	return NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, nil, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, lr)
}

func TestSanitizeCursor(t *testing.T) {
	if got := sanitizeCursor(""); got != "" {
		t.Fatalf("empty = %q", got)
	}
	if got := sanitizeCursor("2026-06-28T12:00:01.000000002Z"); got == "" {
		t.Fatalf("valid RFC3339Nano should pass through")
	}
	if got := sanitizeCursor("garbage; rm -rf"); got != "" {
		t.Fatalf("garbage must become empty (first-load), got %q", got)
	}
}

func TestClampTail(t *testing.T) {
	if clampTail(0) != 500 || clampTail(-5) != 500 || clampTail(5000) != 500 || clampTail(100) != 100 {
		t.Fatalf("clampTail wrong")
	}
}

func TestGetServerLogsOwnership(t *testing.T) {
	ctx := ownerCtx("a")
	fc := &fakeCache{m: map[string]store.Server{
		"s1": {ID: "s1", AccountID: "a", State: "running"},
		"s2": {ID: "s2", AccountID: "other", State: "running"},
	}}
	lr := &logsRouter{lines: []string{"[INFO] Server started"}, cursor: "2026-06-28T00:00:00Z"}
	svc := logsSvc(fc, lr)

	// owner + running server -> success
	resp, err := svc.GetServerLogs(ctx, &pb.GetServerLogsRequest{Id: "s1", Tail: 100})
	if err != nil {
		t.Fatalf("owner: %v", err)
	}
	if len(resp.Lines) != 1 || resp.Lines[0] != "[INFO] Server started" {
		t.Fatalf("owner: lines = %v", resp.Lines)
	}

	// owner + stopped server -> should also succeed (docker logs work on stopped containers)
	fc.m["s3"] = store.Server{ID: "s3", AccountID: "a", State: "hibernated"}
	if _, err := svc.GetServerLogs(ctx, &pb.GetServerLogsRequest{Id: "s3", Tail: 50}); err != nil {
		t.Fatalf("stopped server should not be gated: %v", err)
	}

	// no caller (no x-account-id) -> PermissionDenied
	if _, err := svc.GetServerLogs(context.Background(), &pb.GetServerLogsRequest{Id: "s1"}); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("no caller: want PermissionDenied, got %v", status.Code(err))
	}

	// foreign account -> NotFound (existence masked)
	if _, err := svc.GetServerLogs(ownerCtx("other-tenant"), &pb.GetServerLogsRequest{Id: "s1"}); status.Code(err) != codes.NotFound {
		t.Fatalf("foreign account: want NotFound, got %v", status.Code(err))
	}

	// missing server -> NotFound
	if _, err := svc.GetServerLogs(ctx, &pb.GetServerLogsRequest{Id: "nope"}); status.Code(err) != codes.NotFound {
		t.Fatalf("missing server: want NotFound, got %v", status.Code(err))
	}
}
