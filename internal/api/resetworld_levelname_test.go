package api

import (
	"fmt"
	"strings"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

// A row stored before serverprops.Validate refused path-like level-names (B01)
// can still carry one. provision.ResetWorld refuses such a name, but that
// refusal came back as a bare codes.Internal "internal error", which the panel
// shows only as "Could not reset world". ResetServerWorld must refuse before it
// reaches the router, with FailedPrecondition and a message that names the
// level-name and where to fix it.
func TestResetServerWorldRefusesPathLikeLevelName(t *testing.T) {
	for _, lvl := range []string{"..", ".", "../victim", "sub/world", `a\b`} {
		t.Run(lvl, func(t *testing.T) {
			fc := &fakeCache{m: map[string]store.Server{
				"s1": {ID: "s1", AccountID: "a", State: "hibernated", Properties: map[string]string{"level-name": lvl}},
			}}
			rr := &resetWorldRouter{}
			svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, nil, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, rr)

			_, err := svc.ResetServerWorld(ownerCtx("a"), &pb.ResetServerWorldRequest{Id: "s1"})
			if status.Code(err) != codes.FailedPrecondition {
				t.Fatalf("want FailedPrecondition, got %v", err)
			}
			if rr.resetWorldID != "" {
				t.Fatalf("router ResetWorld was called for path-like level-name %q", lvl)
			}
			msg := status.Convert(err).Message()
			if !strings.Contains(msg, fmt.Sprintf("%q", lvl)) || !strings.Contains(msg, "Set active") {
				t.Fatalf("message must name the level-name and the fix (Set active on the Worlds tab), got %q", msg)
			}
		})
	}
}

// The pre-check must not refuse an ordinary stored level-name, nor a missing
// one (which every caller defaults to "world").
func TestResetServerWorldAcceptsPlainLevelName(t *testing.T) {
	for _, props := range []map[string]string{nil, {"level-name": "smp"}} {
		fc := &fakeCache{m: map[string]store.Server{
			"s1": {ID: "s1", AccountID: "a", State: "hibernated", Properties: props},
		}}
		rr := &resetWorldRouter{}
		svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, nil, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, rr)

		if _, err := svc.ResetServerWorld(ownerCtx("a"), &pb.ResetServerWorldRequest{Id: "s1"}); err != nil {
			t.Fatalf("props %v: reset refused: %v", props, err)
		}
		if rr.resetWorldID != "s1" {
			t.Fatalf("props %v: router ResetWorld not called", props)
		}
	}
}
