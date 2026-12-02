package api

import (
	"strings"
	"time"

	"mchost/internal/store"
)

// uptimePct returns the percentage of [from,to] during which the server was in
// the "running" state, derived from server_events state transitions. running is
// seeded by runningAtStart (the state entering the window) and toggled by each
// state.* event: state.running => up, any other state.* => down. Clamped [0,100].
func uptimePct(events []store.ServerEvent, runningAtStart bool, from, to time.Time) float64 {
	total := to.Sub(from).Seconds()
	if total <= 0 {
		return 0
	}
	var upSecs float64
	running := runningAtStart
	cursor := from
	for _, e := range events {
		if !strings.HasPrefix(e.Kind, "state.") {
			continue
		}
		t := e.CreatedAt
		if t.Before(from) {
			t = from
		}
		if t.After(to) {
			t = to
		}
		if running {
			upSecs += t.Sub(cursor).Seconds()
		}
		cursor = t
		running = e.Kind == "state.running"
	}
	if running {
		upSecs += to.Sub(cursor).Seconds()
	}
	pct := upSecs / total * 100
	if pct < 0 {
		pct = 0
	}
	if pct > 100 {
		pct = 100
	}
	return pct
}
