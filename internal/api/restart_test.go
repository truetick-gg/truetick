package api

import (
	"context"
	"strings"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/lifecycle"
	"mchost/internal/store"
)

// restartCtl records the order of lifecycle calls. After T8, RestartServer goes
// through router.RestartAsync (Task 6: the async submit variant) — so
// restartCtl is only used for WithServerLock + Capacity.
type restartCtl struct {
	calls      []string // "hibernate"/"ensure" in invocation order
	atCapacity bool
	snap       lifecycle.CapacitySnapshot
}

func (f *restartCtl) WithServerLock(_ string, fn func() error) error { return fn() }

func (f *restartCtl) EnsureRunning(_ context.Context, id string) (string, error) {
	f.calls = append(f.calls, "ensure")
	if f.atCapacity {
		return "", lifecycle.ErrNodeAtCapacity
	}
	return "127.0.0.1:25575", nil
}

func (f *restartCtl) StartAsync(_ context.Context, id string) error {
	f.calls = append(f.calls, "ensure")
	if f.atCapacity {
		return lifecycle.ErrNodeAtCapacity
	}
	return nil
}

func (f *restartCtl) Hibernate(_ context.Context, id string) error {
	f.calls = append(f.calls, "hibernate")
	return nil
}

func (f *restartCtl) CapacitySnapshot() lifecycle.CapacitySnapshot { return f.snap }

// restartRouter is a RouterPort that records restart submits and can simulate
// capacity failures. Overrides RestartAsync (not the blocking Restart) —
// RestartServer submits through RestartAsync (Task 6, async-stop-restart).
type restartRouter struct {
	fakeRouter
	atCapacity bool
	err        error // when set (and atCapacity is false), RestartAsync returns this error
}

func (r *restartRouter) RestartAsync(_ context.Context, id string) error {
	r.restarted = id
	if r.atCapacity {
		return lifecycle.ErrNodeAtCapacity
	}
	if r.err != nil {
		return r.err
	}
	return nil
}

func restartSvc(fc *fakeCache, ctl *restartCtl, rr RouterPort) *Service {
	return NewService(fc, ctl, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, nil, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, rr)
}

func TestRestartServer(t *testing.T) {
	ctx := ownerCtx("a")
	fc := &fakeCache{m: map[string]store.Server{
		"s1": {ID: "s1", Hostname: "h1", State: "running", AccountID: "a"},
		"s2": {ID: "s2", Hostname: "h2", State: "hibernated", AccountID: "a"},
	}}
	ctl := &restartCtl{}
	rr := &restartRouter{}
	svc := restartSvc(fc, ctl, rr)

	// unknown id -> NotFound
	if _, err := svc.RestartServer(ctx, &pb.RestartServerRequest{Id: "nope"}); status.Code(err) != codes.NotFound {
		t.Fatalf("missing: want NotFound, got %v", status.Code(err))
	}
	// not running -> FailedPrecondition
	if _, err := svc.RestartServer(ctx, &pb.RestartServerRequest{Id: "s2"}); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("hibernated: want FailedPrecondition, got %v", status.Code(err))
	}
	if rr.restarted != "" {
		t.Fatalf("rejected restart must not touch the router, got restarted=%q", rr.restarted)
	}
	// running -> router.RestartAsync, returns the server
	got, err := svc.RestartServer(ctx, &pb.RestartServerRequest{Id: "s1"})
	if err != nil || got.Id != "s1" {
		t.Fatalf("restart: %+v %v", got, err)
	}
	if rr.restarted != "s1" {
		t.Fatalf("router.restarted = %q, want s1", rr.restarted)
	}
	if rr.restartedBlocking != "" {
		t.Fatalf("blocking Restart must not be called, got restartedBlocking=%q", rr.restartedBlocking)
	}
}

func TestRestartServerAtCapacity(t *testing.T) {
	ctx := ownerCtx("a")
	fc := &fakeCache{m: map[string]store.Server{
		"s1": {ID: "s1", Hostname: "h1", State: "running", AccountID: "a"},
	}}
	ctl := &restartCtl{}
	rr := &restartRouter{atCapacity: true}
	svc := restartSvc(fc, ctl, rr)

	// the slot can be lost — surfaced as ResourceExhausted
	if _, err := svc.RestartServer(ctx, &pb.RestartServerRequest{Id: "s1"}); status.Code(err) != codes.ResourceExhausted {
		t.Fatalf("at capacity: want ResourceExhausted, got %v", status.Code(err))
	}
	if rr.restarted != "s1" {
		t.Fatalf("router.restarted = %q, want s1", rr.restarted)
	}
}

// RestartServer must map lifecycle.ErrFreeGrantExhausted — the free-plan
// monthly awake-seconds grant is used up — to FailedPrecondition (I1).
func TestRestartServerFreeGrantExhausted(t *testing.T) {
	ctx := ownerCtx("a")
	fc := &fakeCache{m: map[string]store.Server{
		"s1": {ID: "s1", Hostname: "h1", State: "running", AccountID: "a"},
	}}
	ctl := &restartCtl{}
	rr := &restartRouter{err: lifecycle.ErrFreeGrantExhausted}
	svc := restartSvc(fc, ctl, rr)

	_, err := svc.RestartServer(ctx, &pb.RestartServerRequest{Id: "s1"})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("free grant exhausted: want FailedPrecondition, got %v", status.Code(err))
	}
	if !strings.Contains(status.Convert(err).Message(), "free hours") {
		t.Fatalf("message = %q, want mention of free hours", status.Convert(err).Message())
	}
}

// RestartServer must map lifecycle.ErrFreePoolBusy — the free pool's own core
// budget is fully committed — to ResourceExhausted (I1).
func TestRestartServerFreePoolBusy(t *testing.T) {
	ctx := ownerCtx("a")
	fc := &fakeCache{m: map[string]store.Server{
		"s1": {ID: "s1", Hostname: "h1", State: "running", AccountID: "a"},
	}}
	ctl := &restartCtl{}
	rr := &restartRouter{err: lifecycle.ErrFreePoolBusy}
	svc := restartSvc(fc, ctl, rr)

	_, err := svc.RestartServer(ctx, &pb.RestartServerRequest{Id: "s1"})
	if status.Code(err) != codes.ResourceExhausted {
		t.Fatalf("free pool busy: want ResourceExhausted, got %v", status.Code(err))
	}
	if !strings.Contains(status.Convert(err).Message(), "free pool") {
		t.Fatalf("message = %q, want mention of free pool", status.Convert(err).Message())
	}
}

// RestartServer must map lifecycle.ErrSpendCapReached — the account's monthly
// spend cap has been hit — to FailedPrecondition (mirrors free-grant panel
// mapping).
func TestRestartServerSpendCapReached(t *testing.T) {
	ctx := ownerCtx("a")
	fc := &fakeCache{m: map[string]store.Server{
		"s1": {ID: "s1", Hostname: "h1", State: "running", AccountID: "a"},
	}}
	ctl := &restartCtl{}
	rr := &restartRouter{err: lifecycle.ErrSpendCapReached}
	svc := restartSvc(fc, ctl, rr)

	_, err := svc.RestartServer(ctx, &pb.RestartServerRequest{Id: "s1"})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("spend cap reached: want FailedPrecondition, got %v", status.Code(err))
	}
	if !strings.Contains(status.Convert(err).Message(), "spend cap") {
		t.Fatalf("message = %q, want mention of spend cap", status.Convert(err).Message())
	}
}
