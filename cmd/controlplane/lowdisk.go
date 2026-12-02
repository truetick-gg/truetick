package main

import (
	"fmt"
	"sync"
	"time"
)

// lowDiskCooldown is how long one low-disk page silences the next. The gate
// refuses on every wake attempt and a full node gets hammered — one prod
// incident logged 344 wake attempts in under three hours — so an unthrottled
// alert would bury the channel and get it muted, which is the same as having
// no alert at all.
const lowDiskCooldown = time.Hour

// newLowDiskAlerter returns a throttled handler for lifecycle's OnLowDisk hook.
// The node stays full until someone acts, so it re-pages once per cooldown
// rather than going quiet after the first one.
//
// now is injected so the throttle is testable without sleeping.
func newLowDiskAlerter(cooldown time.Duration, now func() time.Time, notify func(subject, body string)) func(freeMB, floorMB int64) {
	var mu sync.Mutex
	var last time.Time

	return func(freeMB, floorMB int64) {
		mu.Lock()
		t := now()
		if !last.IsZero() && t.Sub(last) < cooldown {
			mu.Unlock()
			return
		}
		last = t
		mu.Unlock()

		notify(
			"🟠 node low on disk — starts are being refused",
			fmt.Sprintf("Free disk is %d MB, below the %d MB floor.\n\n"+
				"Impact: this node is already refusing starts, wakes and bakes — customers see\n"+
				"\"node is low on disk\" and their sleeping servers will not come up on a join.\n\n"+
				"Check: `df -h /srv/mchost`, then the biggest offenders with\n"+
				"`du -sh /srv/mchost/data/* | sort -h | tail`. Backups and orphaned\n"+
				"<id>.import / <id>.restore staging dirs are the usual causes.",
				freeMB, floorMB))
	}
}
