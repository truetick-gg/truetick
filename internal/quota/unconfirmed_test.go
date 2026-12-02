package quota

import (
	"context"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// timedOutRouter is the router as the sweep sees a stop on an agent node that
// outlasts the call: the call gives up with DeadlineExceeded (the control node
// allows it 30 s, cluster remoteNode.HibernateID) while the agent goes on and
// finishes the stop — clustersvc NodeServer.Hibernate runs it on its own
// budget (final review 2026-09-23, B10).
type timedOutRouter struct{ attempts []string }

func (r *timedOutRouter) Hibernate(_ context.Context, id string) error {
	r.attempts = append(r.attempts, id)
	return status.Error(codes.DeadlineExceeded, "context deadline exceeded")
}

// A stop the call stopped waiting for is not a failed stop: the node may well
// finish it, and the next sweep sees whether it did. The admin timeline must
// not say "stop failed" for a server that went down a few seconds later.
func TestQuotaTripEventTellsATimedOutStopFromAFailedOne(t *testing.T) {
	st := &fakeStore{servers: []ServerView{{ID: "s1", AccountID: "acc1", State: "running"}}}
	events := &fakeEvents{}
	router := &timedOutRouter{}
	w := New(st, router, func(context.Context, string) (int64, bool, error) { return 5000, true, nil }, nil, 1024, time.Minute)
	w.Events = events

	w.tick(context.Background())
	if v := st.flags["s1"]; !v {
		t.Fatalf("the over-cap server must be flagged: %+v", st.flags)
	}
	if len(events.evs) != 1 {
		t.Fatalf("want one quota.stop event, got %+v", events.evs)
	}
	d := events.evs[0].Detail
	if strings.Contains(d, "stop failed") || !strings.Contains(d, "stop not confirmed") || !strings.Contains(d, "DeadlineExceeded") {
		t.Fatalf("event detail = %q, want the stop recorded as not confirmed (with the timeout), not as failed", d)
	}

	// The node finished the stop: the next sweep finds the server stopped and
	// neither stops it again nor records anything.
	st.servers = []ServerView{{ID: "s1", AccountID: "acc1", State: "hibernated", QuotaExceeded: true}}
	w.tick(context.Background())
	if len(router.attempts) != 1 || len(events.evs) != 1 {
		t.Fatalf("after the node finished the stop: attempts %v, events %+v; want no second stop and no second event", router.attempts, events.evs)
	}
}
