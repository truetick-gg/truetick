package api

import (
	"math"
	"testing"
	"time"

	"mchost/internal/store"
)

func TestUptimePct(t *testing.T) {
	base := time.Date(2026, 7, 15, 0, 0, 0, 0, time.UTC)
	ev := func(kind string, min int) store.ServerEvent {
		return store.ServerEvent{Kind: kind, CreatedAt: base.Add(time.Duration(min) * time.Minute)}
	}
	from, to := base, base.Add(100*time.Minute)
	cases := []struct {
		name   string
		start  bool
		events []store.ServerEvent
		want   float64
	}{
		{"always running, no events", true, nil, 100},
		{"always down, no events", false, nil, 0},
		{"down then up at 50", false, []store.ServerEvent{ev("state.running", 50)}, 50},
		{"up, hibernate at 40, wake at 90", true, []store.ServerEvent{ev("state.hibernated", 40), ev("state.running", 90)}, 50},
	}
	for _, c := range cases {
		got := uptimePct(c.events, c.start, from, to)
		if math.Abs(got-c.want) > 0.01 {
			t.Errorf("%s: got %.2f, want %.2f", c.name, got, c.want)
		}
	}
}
