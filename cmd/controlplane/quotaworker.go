package main

import (
	"mchost/internal/cluster"
	"mchost/internal/quota"
	"mchost/internal/registry"
)

// newQuotaWorker builds the per-server disk-quota sweep (ADR-0020 §3) over the
// registry cache and the cluster router.
//
// Both halves of enforcement go through the router, to the node that holds the
// server: the measurement (router.DirSizeMB) and the stop (router.Hibernate).
// Until 2026-09 only the measurement did. The stop was the control node's own
// lifecycle controller, which reaches only its own Docker daemon, so for every
// server on an agent node the sweep measured correctly, flagged the server,
// and then failed to stop it. Nothing retried, and the server kept writing to
// a disk shared with other customers (moss-smp, eu-4, 2026-09-13: 22 hours, 25.7
// -> 43.5 GB, while the panel said "Server stopped"). Servers on this node
// still route through localNode to that same controller, so there is one path.
//
// Extracted from main() so the binding is reachable from a test
// (quotawiring_test.go). Every quota.Worker test binds a fake Hibernator, so a
// wrong binding here is invisible to them all.
//
// The flag and the usage go through the cache (write-through) so the
// start/bake gate and the panel see them without a staleness window.
//
// The stop is marked in stops, the billing-stop set main's transition notices
// read (billingnotify.go), the way the meter and the flat biller mark theirs.
// A quota stop is an enforcement stop too: while the flag stands the wake gate
// refuses every join (ErrOverQuota), so the idle-sleep DM, "it wakes on the
// next join", would be false (final review 2026-09-23, B10-B11). The mark
// covers a server on this node, whose OnTransition fires inside the stop; an
// agent node's servers never get that DM. No quota-specific notice exists
// yet: the owner learns of the stop from the panel.
func newQuotaWorker(cache *registry.Cache, router *cluster.Router, stops *billingStops, cfg config) *quota.Worker {
	return quota.New(quotaStoreAdapter{cache: cache}, stops.hibernator(router), router.DirSizeMB,
		cfg.diskTiers(), cfg.DataPlane.MaxServerDiskMB, cfg.QuotaSweepInterval.Duration)
}
