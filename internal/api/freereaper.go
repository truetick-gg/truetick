package api

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sort"
	"strings"
	"time"

	"mchost/internal/backup"
	"mchost/internal/email"
	"mchost/internal/store"
)

// freeReapWarnAfter is how long a HIBERNATED free server may sit idle before
// it gets the once-only "about to be reaped" warning email (free-tier public
// funnel spec, Task B5).
const freeReapWarnAfter = 27 * 24 * time.Hour

// freeReapAfter is how long idle before a HIBERNATED free server is actually
// reaped (backed up + deprovisioned), freeing its slot back to the waitlist
// (Task B4's notifyNextWaitlisted).
const freeReapAfter = 30 * 24 * time.Hour

// freeReapWarnLead is the least time between the warning email and the reap:
// 72 hours, the gap between the two thresholds above. The reap waits this
// long after the warning however late the warning went out (freeReapDue).
const freeReapWarnLead = freeReapAfter - freeReapWarnAfter

// freeReapWarnSlack is how far short of freeReapWarnAfter into its idle
// stretch a reap_warned_at stamp may be and still count as that stretch's
// warning (warnedThisStretch). The stamp is Postgres' now() taken after the
// send, the idle clock is read in this process, and an hour absorbs skew
// between the two. A stamp that raced onto a new stretch (the server woke
// while its warning was being sent) is minutes into it, far short.
const freeReapWarnSlack = time.Hour

// freeReapUnwarnedAlertAfter is how far past freeReapAfter a free server may
// sit with no warning for its idle stretch before the sweep pages the
// operator (reportUnwarned). Such a server can never be reaped, so it keeps
// its free slot and the waitlist waits behind it. A failed send is retried
// every pass, so three days of passes means something is broken, like the
// mailer, not one bad send.
const freeReapUnwarnedAlertAfter = 3 * 24 * time.Hour

// reapPolicy is one plan family's idle-removal rule: which hibernated servers
// it covers, when their owner is warned, and when they go. The free tier's
// (freeReapPolicy, this file) and the paid plans' (paidReapPolicy,
// idlereaper.go) share the warn-once marker, the backup-then-deprovision reap
// and every race guard below; only the numbers, the email and the words of
// the log lines and pages differ.
type reapPolicy struct {
	warnAfter time.Duration // idle this long: the one warning email
	after     time.Duration // idle this long, and warned warnLead earlier: the reap
	// idleSince is when the server's current idle stretch began; nil means
	// effectiveLastActive.
	idleSince func(store.Server) time.Time
	// warnsPerPass caps the warnings one pass sends (0: no cap); the rest go
	// out on the next passes. Warnings share the mail plan's daily limit
	// with sign-up and password mail.
	warnsPerPass int
	// covers reports whether the rule applies to a server's plan. The state
	// (hibernated only) is checked alongside it everywhere.
	covers func(store.Server) bool
	// exempt, when set, keeps a covered server out of the sweep altogether
	// (asked at the list read and again under the lock). It must answer true
	// when it cannot tell: a server is never removed on a guess.
	exempt func(ctx context.Context, s *Service, srv store.Server) bool
	// warnContent builds the warning email.
	warnContent func(serverName string, idleDays int, deadline time.Time, serverURL string) (subject, text, html string)
	sweepLog    string // log prefix of the sweep and the reap: "ReapUnusedFreeServers"
	warnLog     string // log prefix of the warning: "warnFreeServerReap"
	noun        string // what a candidate is called in logs and pages: "free server"
	reaper      string // who did it, in pages: "free-tier reaper"
	// unwarnedCost finishes reportUnwarned's sentence about servers it cannot
	// warn: what staying unremoved costs ("" when nothing waits on them).
	unwarnedCost string
	// unwarnedSubject and unwarnedPage are the operator page about them.
	unwarnedSubject string
	unwarnedPage    string
	// afterReap, when set, runs once a reap removed the server's row, with
	// the node the row named at the lock.
	afterReap func(ctx context.Context, s *Service, rowNode string)
}

// warnLead is the least time between the warning email and the reap.
func (p reapPolicy) warnLead() time.Duration { return p.after - p.warnAfter }

// since is when srv's current idle stretch began under p.
func (p reapPolicy) since(srv store.Server) time.Time {
	if p.idleSince != nil {
		return p.idleSince(srv)
	}
	return effectiveLastActive(srv)
}

// freeReapPolicy is the free tier's rule (free-tier public funnel spec, Task
// B5): the numbers above, and the slot a removal frees goes to the waitlist.
var freeReapPolicy = reapPolicy{
	warnAfter:       freeReapWarnAfter,
	after:           freeReapAfter,
	covers:          func(srv store.Server) bool { return srv.Plan == "free" },
	warnContent:     email.FreeReapWarnContent,
	sweepLog:        "ReapUnusedFreeServers",
	warnLog:         "warnFreeServerReap",
	noun:            "free server",
	reaper:          "free-tier reaper",
	unwarnedCost:    " and each keeps its slot",
	unwarnedSubject: "Free servers the reaper cannot warn are keeping their slots",
	unwarnedPage:    "so until one can be sent the waitlist waits for these slots",
	// Free-tier waitlist re-offer (Task B4): mirrors DeleteServer's own hook,
	// in the region of the node the row named at the lock.
	afterReap: func(ctx context.Context, s *Service, rowNode string) {
		s.notifyNextWaitlisted(ctx, s.regionForNode(rowNode))
	},
}

// ReapUnusedFreeServers is the free-tier public funnel's Task B5 daily sweep:
// warn, then reap, HIBERNATED free-plan servers that have sat idle for a
// long time, so their scarce slot returns to the waitlist instead of
// clogging on an abandoned server.
//
// A server is reaped only when it has been idle freeReapAfter AND the warning
// for this idle stretch went out at least freeReapWarnLead earlier
// (freeReapDue; warnedThisStretch says which stamp is this stretch's). Idle
// alone used to be enough: the daily ticker restarts on every deploy, so a
// server whose first sweep after day 27 came after day 30 was backed up and
// removed with no email at all. That sweep now warns it, and the reap comes
// no earlier than 72 hours later. The warn path stamps reap_warned_at only
// after a successful send, so a server whose warning cannot be sent -- the
// send fails, or no mailer is configured -- stays unwarned and is never
// reaped; a failed send is retried by the next sweep. Such servers keep their
// slots, so each pass names them in one log line and pages the operator once
// one is freeReapUnwarnedAlertAfter past freeReapAfter (reportUnwarned).
//
// "Idle" is measured from last_active_at (already bumped to now() by
// SetServerState whenever the server actually starts running --
// registry.Cache.SetState -> store.SetServerState, called only from the
// lifecycle controller on a real successful start, i.e. real play, not a
// guess -- migration 0001), falling back to created_at for a server that
// has never been woken (last_active_at is still nil then). No new "last
// active" column was needed for this (Step 0 investigation, Task B5); a
// nullable reap_warned_at WAS added (migration 0041) as the warn marker (one
// warning per idle stretch, see warnedThisStretch), since no existing marker
// fit without repurposing the Discord-bot notifications outbox's unrelated
// semantics.
//
// Only plan=="free" servers are ever considered, and only while
// state=="hibernated" -- a currently running/starting/stopping/installing
// server is never touched, matching the honesty invariant that this is a
// slot-reclaim mechanism for abandoned servers, never an interruption of a
// live one.
//
// One candidate's failure (backup or deprovision) is logged and does not
// abort the sweep: every other candidate is still processed. Nil-safe: a
// service with no reaper store wired (SetFreeReaperStore never called) is a
// complete no-op, mirroring SweepFreeWaitlist's nil-waitlist no-op.
func (s *Service) ReapUnusedFreeServers(ctx context.Context) {
	s.sweepIdle(ctx, freeReapPolicy)
}

// sweepIdle is one pass of a reapPolicy over every server: warn the covered
// hibernated ones idle p.warnAfter, reap the ones idle p.after and warned
// p.warnLead() earlier, and report the ones it cannot warn. A nil reaper
// store makes it a no-op.
func (s *Service) sweepIdle(ctx context.Context, p reapPolicy) {
	if s.reaperStore == nil {
		return
	}
	servers, err := s.cache.ListServers(ctx)
	if err != nil {
		log.Printf("%s: list servers: %v", p.sweepLog, err)
		return
	}
	now := s.now()
	var unwarned []store.Server // idle past p.after, and this pass could not warn them
	warned := 0
	for _, srv := range servers {
		if !p.covers(srv) || srv.State != "hibernated" {
			continue
		}
		reap, warn := p.reapDue(srv, now), p.warnDue(srv, now)
		if !reap && !warn {
			continue
		}
		if p.exempt != nil && p.exempt(ctx, s, srv) {
			continue
		}
		switch {
		case reap:
			s.reapIdleServer(ctx, p, srv)
		case warn:
			if p.warnsPerPass > 0 && warned >= p.warnsPerPass {
				continue // the next pass warns it; its 7-day lead starts then
			}
			err := s.warnIdleServer(ctx, p, srv, now)
			if err == nil {
				warned++ // counts sends, so dead addresses can't use up the cap every pass
			} else if now.Sub(p.since(srv)) >= p.after {
				unwarned = append(unwarned, srv)
			}
		}
	}
	s.reportUnwarned(p, unwarned, now)
}

// reportUnwarned makes the servers this pass could not warn visible. Each is
// idle past freeReapAfter and has no warning for its idle stretch, so it
// cannot be reaped and keeps its free slot, and the waitlist waits behind it.
// One log line per pass names them all. Once any is freeReapUnwarnedAlertAfter
// past freeReapAfter, the operator is paged too, once per pass while that
// lasts.
func (s *Service) reportUnwarned(p reapPolicy, unwarned []store.Server, now time.Time) {
	if len(unwarned) == 0 {
		return
	}
	sort.Slice(unwarned, func(i, j int) bool { return unwarned[i].ID < unwarned[j].ID })
	names := make([]string, len(unwarned))
	page := false
	for i, srv := range unwarned {
		idle := now.Sub(p.since(srv))
		names[i] = fmt.Sprintf("%s (%d days idle)", srv.ID, int(idle/(24*time.Hour)))
		page = page || idle >= p.after+freeReapUnwarnedAlertAfter
	}
	summary := fmt.Sprintf("%d %s(s) idle %d+ days have no reap warning for this idle stretch, so none of them can be reaped%s: %s",
		len(unwarned), p.noun, int(p.after/(24*time.Hour)), p.unwarnedCost, strings.Join(names, ", "))
	log.Printf("%s: %s", p.sweepLog, summary)
	if page {
		s.opsAlert(p.unwarnedSubject,
			summary+fmt.Sprintf(". A %s is removed only %d hours after its warning email, %s. Check the mailer (SMTP_*) and the %s lines in the control-plane log.", p.noun, int(p.warnLead().Hours()), p.unwarnedPage, p.warnLog))
	}
}

// opsAlert pages the operator through the ops channel main.go hands the
// Service. There is one such hook today, SetRenameAlert, which main wires to
// opsNotify (the ALERT_DISCORD_WEBHOOK channel, sent on its own goroutine),
// so this uses it rather than a second setter main.go would also have to
// wire. nil sends nothing.
func (s *Service) opsAlert(subject, body string) {
	if s.renameAlert != nil {
		s.renameAlert(subject, body)
	}
}

// freeReapDue reports whether srv may be reaped at now: idle at least
// freeReapAfter, and warned for this idle stretch (warnedThisStretch) at
// least freeReapWarnLead ago. The sweep and reapFreeServer's in-lock
// re-check both call this, so they apply the identical condition.
func freeReapDue(srv store.Server, now time.Time) bool { return freeReapPolicy.reapDue(srv, now) }

// reapDue is freeReapDue for any policy: idle at least p.after, and warned for
// this idle stretch at least p.warnLead() ago.
func (p reapPolicy) reapDue(srv store.Server, now time.Time) bool {
	return now.Sub(p.since(srv)) >= p.after &&
		p.warnedThisStretch(srv) && now.Sub(*srv.ReapWarnedAt) >= p.warnLead()
}

// freeWarnDue reports whether srv needs its reap warning at now: a hibernated
// free server idle at least freeReapWarnAfter with no warning for this idle
// stretch yet. The sweep decides with it from its list read, and
// warnFreeServerReap asks again on a fresh read right before sending.
func freeWarnDue(srv store.Server, now time.Time) bool { return freeReapPolicy.warnDue(srv, now) }

// warnDue is freeWarnDue for any policy.
func (p reapPolicy) warnDue(srv store.Server, now time.Time) bool {
	return p.covers(srv) && srv.State == "hibernated" &&
		now.Sub(p.since(srv)) >= p.warnAfter && !p.warnedThisStretch(srv)
}

// warnedThisStretch reports whether srv's reap_warned_at is the warning for
// its current idle stretch. SetServerState clears the stamp on the same
// transition to running that restarts the idle clock, but a stamp does not
// always belong to the current stretch: a warning being sent while the server
// wakes is stamped after the wake, onto the new stretch. So a stamp counts
// only when it was written freeReapWarnAfter into its stretch (less
// freeReapWarnSlack), which is when the sweep warns. A raced stamp does not
// count; the new stretch gets its own warning at day 27, which overwrites it.
func warnedThisStretch(srv store.Server) bool { return freeReapPolicy.warnedThisStretch(srv) }

// warnedThisStretch is the package-level warnedThisStretch for any policy: the
// stamp counts when it was written p.warnAfter into its stretch, less the slack.
func (p reapPolicy) warnedThisStretch(srv store.Server) bool {
	return srv.ReapWarnedAt != nil &&
		srv.ReapWarnedAt.Sub(p.since(srv)) >= p.warnAfter-freeReapWarnSlack
}

// effectiveLastActive is the timestamp ReapUnusedFreeServers measures idle
// time from: last_active_at, falling back to created_at for a server that
// has never been woken (last_active_at is nil until the first real start;
// migration 0001). Shared by the outer sweep's list-read decision and
// reapFreeServer's in-lock re-check so both use identical idle math.
func effectiveLastActive(srv store.Server) time.Time {
	if srv.LastActiveAt != nil {
		return *srv.LastActiveAt
	}
	return srv.CreatedAt
}

// warnFreeServerReap sends the "about to be reaped" email and records
// reap_warned_at so a later sweep doesn't send it again for this idle
// stretch. It re-reads the row first: the sweep decided from its list read,
// and a wake since then restarted the idle clock, so a warning now would
// tell a server someone is playing on that it will be removed.
// A mailer or store failure here is logged and returned for the sweep's
// summary (reportUnwarned), never propagated further, so it can never abort
// ReapUnusedFreeServers's loop over the remaining candidates. nil means the
// warning went out and was recorded, or the server no longer needs one.
func (s *Service) warnFreeServerReap(ctx context.Context, listed store.Server, now time.Time) error {
	return s.warnIdleServer(ctx, freeReapPolicy, listed, now)
}

// warnIdleServer is warnFreeServerReap for any policy. The exemption is asked
// again on the fresh read, like the rest of the condition.
func (s *Service) warnIdleServer(ctx context.Context, p reapPolicy, listed store.Server, now time.Time) error {
	srv, ok := s.cache.GetServer(ctx, listed.ID)
	if !ok || !p.warnDue(srv, now) || (p.exempt != nil && p.exempt(ctx, s, srv)) {
		return nil // woken, deleted, re-planned, exempted or warned since the list read
	}
	if s.mailer == nil {
		log.Printf("%s: %q: no mailer configured, so no warning goes out and the server will not be reaped", p.warnLog, srv.ID)
		return errors.New("no mailer configured")
	}
	u, err := s.auth.GetUserByAccount(ctx, srv.AccountID)
	if err != nil {
		log.Printf("%s: resolve email for account %q (server %q): %v", p.warnLog, srv.AccountID, srv.ID, err)
		return err
	}
	// The earliest the reap can happen: reap_warned_at is stamped after this
	// send, and freeReapDue waits freeReapWarnLead after it. A warning goes
	// out only at freeReapWarnAfter+ idle, so this is never before lastActive
	// + freeReapAfter, and a warning that goes out late (idle past
	// freeReapAfter) names a date three days out, not one already past.
	deadline := now.Add(p.warnLead())
	serverURL := s.publicBaseURL + "/dashboard/servers/" + srv.ID
	idleDays := int(now.Sub(p.since(srv)).Hours() / 24)
	subject, text, html := p.warnContent(srv.Hostname, idleDays, deadline, serverURL)
	if err := s.mailer.Send(u.Email, subject, text, html); err != nil {
		log.Printf("%s: send to %q (server %q): %v", p.warnLog, u.Email, srv.ID, err)
		return err // not actually warned — leave unwarned so a later sweep retries
	}
	if _, err := s.reaperStore.SetServerReapWarned(ctx, srv.ID); err != nil {
		log.Printf("%s: mark warned %q: %v", p.warnLog, srv.ID, err)
		return err
	}
	return nil
}

// reapFreeServer backs up the server's world data (CreateAndRecordBackup --
// the same local-snapshot-plus-central-DB-row path the manual "Create
// backup" button and the scheduled-backup worker use; the daily offsite
// cron then mirrors that local snapshot to R2, same as any other backup) and
// only THEN deprovisions (preserving the backup — DeprovisionKeepBackup, NOT
// plain Deprovision) and deletes the row -- backup-then-delete, never the
// reverse, so a reap can never destroy data that wasn't first captured. The
// backup is taken via router.CreateBackup and then MUST survive the
// deprovision that follows in the same call: DeprovisionKeepBackup removes
// the container and the data dir but deliberately keeps the backup dir on
// disk, so the just-taken snapshot is still there for the nightly
// offsite-mirror cron to copy to R2 (plain Deprovision would wipe that
// directory in the same call, destroying the backup before it could ever be
// mirrored — a data-loss bug fixed here). The node sets the kept dir aside
// to <BackupRoot>/.orphans/<id>-reaped-<stamp>, which the mirror uploads
// once to R2 orphans/<name>: left at <BackupRoot>/<id>, it overwrote R2
// worlds/<id> every night, including the copy of a later server under the
// same id on another node (provision.Provisioner.DeprovisionKeepBackup).
//
// A backup failure aborts THIS server's reap only (logged; deprovision is
// skipped entirely) -- data safety: never delete un-backed-up data. The
// whole critical section runs under the per-server lock (mirrors
// DeleteServer) and re-checks BOTH the server is still a hibernated free
// server AND the reap is still due (freeReapDue: idle >= freeReapAfter and
// warned for this idle stretch >= freeReapWarnLead ago) right before acting,
// so a wake (which bumps last_active_at and clears reap_warned_at) and
// re-hibernation racing the sweep can't be clobbered by a stale decision
// made back in ReapUnusedFreeServers's list read (a server can be
// state=="hibernated" again by the time the lock is acquired while no longer
// actually idle long enough, or no longer warned).
//
// It also holds the per-server guard (s.ops, the one backups, restores,
// renames and world changes take) for the whole reap. When another operation
// on this server is already running, the deprovision would delete /data under
// it, so the server is skipped this pass and the next pass tries again.
// Holding the guard also keeps a new one from starting under the deprovision.
func (s *Service) reapFreeServer(ctx context.Context, srv store.Server) {
	s.reapIdleServer(ctx, freeReapPolicy, srv)
}

// reapIdleServer is reapFreeServer for any policy: the same backup, guard,
// lock and re-check, with p's condition and p's words.
func (s *Service) reapIdleServer(ctx context.Context, p reapPolicy, srv store.Server) {
	release, ok := s.ops.TryAcquire(srv.ID)
	if !ok {
		log.Printf("%s: reap %q: skipped, another operation holds its guard; the next pass tries again", p.sweepLog, srv.ID)
		return
	}
	defer release()
	reaped, deprovisioned := false, false
	var deprovErr error
	var held []string // DNS names of the holds the row delete cascades away
	var hostname string
	var idleDays int
	rowNode, node := srv.NodeID, srv.NodeID
	err := s.ctl.WithServerLock(srv.ID, func() error {
		cur, ok := s.cache.GetServer(ctx, srv.ID)
		if !ok || !p.covers(cur) || cur.State != "hibernated" {
			return nil // raced with a wake/plan-change/delete since the list read — skip quietly
		}
		if !p.reapDue(cur, s.now()) {
			return nil // woken and re-hibernated since the list read — no longer idle enough or no longer warned, skip quietly
		}
		if p.exempt != nil && p.exempt(ctx, s, cur) {
			return nil // exempted since the list read — skip quietly
		}
		// A node move in flight: the deprovision below would remove the
		// source under the copy (DeleteServer refuses the same way). The
		// next pass tries again.
		if s.moves != nil && s.moves.Moving(srv.ID) {
			log.Printf("%s: reap %q: skipped, a node move is in flight; the next pass tries again", p.sweepLog, srv.ID)
			return nil
		}
		// A Velocity proxy a network still depends on (its anchor, or one with
		// backends on its node) is never removed: deleting the anchor row
		// cascades the whole network away (DeleteServer's same guard,
		// proxyBlocksRemoval). An error answering counts as blocked.
		if cur.Type == "VELOCITY" && s.networks != nil {
			if blocked, reason, herr := s.proxyBlocksRemoval(ctx, cur); herr != nil || blocked {
				log.Printf("%s: reap %q: skipped, a network depends on this proxy: %s %v", p.sweepLog, srv.ID, reason, herr)
				return nil
			}
		}
		// Re-read at the lock: a move since the list read changes both. The
		// row's node is the slot's region, as DeleteServer takes it; the
		// backup and the deprovision go where the routing entry points, and
		// in a routing/row split the two differ (reapNode names both).
		rowNode = cur.NodeID
		node = reapNode(cur, s.cache)
		if _, err := CreateAndRecordBackup(ctx, s.router, s.backupStore, s.backupRetention, s.AutoBackupCap, srv.ID, backup.KindReaped, ""); err != nil {
			return fmt.Errorf("backup: %w", err)
		}
		// Best-effort, as before: the row goes whatever it answers. Its answer
		// is kept for the operator: the pages below are the only places a
		// half-done reap is said.
		deprovErr = s.router.DeprovisionKeepBackup(ctx, srv.ID)
		deprovisioned = true
		held = heldNameRecords(cur)
		hostname = cur.Hostname
		idleDays = int(s.now().Sub(p.since(cur)).Hours() / 24)
		if err := s.cache.DeleteServer(ctx, srv.ID); err != nil {
			return fmt.Errorf("delete row: %w", err)
		}
		// Under the lock, as DeleteServer writes its own line (before a create
		// of the same name can take it), on the owner's account so the restore
		// runbook can tell whose the kept copy is. Its own action, not
		// server.delete: the R2 cleanup (scripts/ops/r2-stale-classify.sh)
		// deletes a server.delete's offsite copy, but must keep a reaped one's
		// until its orphans/ copy exists.
		s.RecordSystemAuditForAccount(ctx, srv.ID, cur.AccountID, "server.reap", fmt.Sprintf("removed by the %s after %d days asleep; final backup kept", p.reaper, idleDays))
		reaped = true
		return nil
	})
	// Where a node-side leftover of this server would be, and what to do with
	// the kept backup if it is still under the id: DeleteServer removes
	// <backupRoot>/<id> with everything in it, and a new server under the id
	// on another node would share its offsite key. Said in both pages.
	keepBackup := fmt.Sprintf("if <backupRoot>/%s on %s still holds archives, move it by hand to <backupRoot>/.orphans/%s-reaped-<UTC stamp> first — that is the copy the reap email promises is kept, and DeleteServer removes <backupRoot>/%s with everything in it", srv.ID, node, srv.ID, srv.ID)
	if err != nil && deprovisioned {
		// Half done: the deprovision was asked for, but the row still lists
		// the server. Nothing was freed, so no slot is offered (orphan-guard
		// review 3, M-5). The page claims only what the code knows (review 4,
		// I-3; review 5, I-1 and M-2).
		nodeSide := fmt.Sprintf("node %s answered the deprovision without an error, so its container and data should be gone and the backup it took set aside to .orphans/%s-reaped-* in that node's backup root (the agent does not report a failed set-aside: its log has it); if so, the row's backup rows name archives no longer under the id, and restore and download fail", node, srv.ID)
		if deprovErr != nil {
			nodeSide = fmt.Sprintf("the deprovision on node %s failed (%v), so it may not have run: container mc_%s, its data dir and its backups may all still be there, under the id", node, deprovErr, srv.ID)
		}
		log.Printf("ALERT %s: reap %q on %s: its row was not deleted: %v (deprovision: %v)", p.sweepLog, srv.ID, node, err, deprovErr)
		s.opsAlert(fmt.Sprintf("A reaped %s's row was not deleted", p.noun),
			fmt.Sprintf("The %s took a backup of %s and asked for its deprovision, but deleting its row failed: %v. On the node side: %s. To finish: %s; then delete it through the API — DeleteServer as the owner — not SQL: the routing cache still holds the server, and on the control node the reconciler re-provisions a row that has no container; DeleteServer removes whatever it recreated.", p.reaper, srv.ID, err, nodeSide, keepBackup))
		return
	}
	if err != nil {
		log.Printf("%s: reap %q: %v (not deprovisioned)", p.sweepLog, srv.ID, err)
		return
	}
	if !reaped {
		return // the re-check refused: nothing was freed, so there is no slot to offer
	}
	if deprovErr != nil {
		// The other half-done reap: the row is gone, the node side may not
		// be. Its container, world and kept backup may still sit under the id
		// — the backup going to worlds/<id> every night, the key a new server
		// under the id on another node would write too (review 5, M-3).
		log.Printf("ALERT %s: reap %q on %s: its row is deleted, but its deprovision failed: %v", p.sweepLog, srv.ID, node, deprovErr)
		s.opsAlert(fmt.Sprintf("A reaped %s may still be on its node", p.noun),
			fmt.Sprintf("The %s took a backup of %s and deleted its row, but its deprovision on node %s failed (%v), so container mc_%s, its data dir and its backups may still be there under the id. On %s: %s; then remove container mc_%s and <dataRoot>/%s.", p.reaper, srv.ID, node, deprovErr, srv.ID, node, keepBackup, srv.ID, srv.ID))
	}
	log.Printf("%s: reaped %q on %s after %d days asleep (backup kept, row deleted)", p.sweepLog, srv.ID, node, idleDays)
	// What DeleteServer does after its row is gone: the server's DNS record
	// and its held names' records (nothing else ever removes those), and the
	// per-server collaborator state.
	if s.regionlessEnabled && s.dns != nil {
		for _, name := range append([]string{hostname}, held...) {
			if name == "" {
				continue
			}
			if err := s.dns.DeleteA(ctx, name); err != nil {
				log.Printf("%s: DNS delete %q failed — an orphaned record (the server's own is swept by ReconcileDNS, a held name's must go by hand): %v", p.sweepLog, name, err)
			}
		}
	}
	if s.onServerDeleted != nil {
		s.onServerDeleted(srv.ID)
	}
	// Only reached once the row is actually gone.
	if p.afterReap != nil {
		p.afterReap(ctx, s, rowNode)
	}
}

// reapNode names the node a reap's backup and deprovision go to: the routing
// entry's (cache.ResolveByID, what cluster.Router routes by), which is the
// row's unless a move's flip split them — then both, so the operator looks in
// the right place.
func reapNode(cur store.Server, cache Cache) string {
	b, ok := cache.ResolveByID(cur.ID)
	switch {
	case !ok:
		return cur.NodeID + " (no routing entry)"
	case b.NodeID != cur.NodeID:
		return fmt.Sprintf("%s (routing; its row says %s)", b.NodeID, cur.NodeID)
	default:
		return b.NodeID
	}
}
