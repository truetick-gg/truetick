package api

import (
	"context"
	"log"
	"time"

	"mchost/internal/domainverify"
	"mchost/internal/email"
	"mchost/internal/store"
)

// domainVerifyTimeout bounds a SINGLE domain's DNS check within
// ReconcileDomains — an internal safety bound (same idiom as
// backupOpTimeout/auditWriteTimeout), not a config knob: without it, one
// domain whose resolver call hangs (a real network partition, not
// resolve_timeout's SERVFAIL/DeadlineExceeded classification, which the
// resolver itself already turns into a fast error) could stall the whole
// fleet-wide pass. A hang here surfaces to domainverify.Verify as
// context.DeadlineExceeded, which classifies as "resolve_timeout" — our
// failure to see, never evidence about the customer's DNS.
const domainVerifyTimeout = 5 * time.Second

// domainFirstCheckTimeout bounds the detached check AddServerDomain kicks
// off right after a fresh domain row is inserted (domains.go): the customer
// is watching the panel, so a freshly pending domain gets one immediate
// look instead of waiting up to domainCheckInterval (default 6h, task 6
// review finding 3, see customDomainsConfig) for the ticker's next pass. Best-effort — the ticker
// is the backstop, so a slow or failed detached check changes nothing about
// correctness, only how soon the customer sees a result.
const domainFirstCheckTimeout = 5 * time.Second

// ReconcileDomains runs one full pass of the custom-domain re-verification
// sweep (spec 2026-09-08-custom-domains-design.md): promotes a `pending`
// domain to `verified` the moment the customer's DNS lands, demotes a
// `verified` domain to `failed` after domainFailuresBeforeDemote CONSECUTIVE
// checks that were not resolve_timeout, and recovers a `failed` domain back
// to `verified` the moment it resolves again — all in the same pass, so
// recovery needs no separate code path. Idempotent and safe on a ticker,
// same shape as ReconcileDNS.
//
// resolve_timeout is excluded from every part of this: it means WE failed to
// see the answer (a bad minute on our own resolver, or SERVFAIL — see
// domainverify's errCode doc), not that the customer's DNS changed, so a
// domain on that code this pass is left completely untouched — no promote,
// no demote, no counter change, no write. Demoting a working domain because
// our resolver had a bad minute is the worst outcome this loop can produce.
func (s *Service) ReconcileDomains(ctx context.Context) error {
	rows, err := s.cache.ListAllServerDomains(ctx)
	if err != nil {
		return err
	}
	if len(rows) == 0 {
		return nil
	}
	// server id -> node id, so each domain row below can be scoped to the
	// ONE node its own server actually lives on (C1, whole-branch review) —
	// never the whole fleet. An A record that matches some OTHER active
	// node is not proof this domain reaches THIS server; it is proof it
	// reaches a DIFFERENT one, which is exactly what let a domain keep
	// reporting "Working" forever after MigrateServer moved its server off
	// the node the customer's A record still points at.
	servers, err := s.cache.ListServers(ctx)
	if err != nil {
		return err
	}
	nodeOfServer := make(map[string]string, len(servers))
	for _, srv := range servers {
		nodeOfServer[srv.ID] = srv.NodeID
	}
	// node id -> public IP, ACTIVE nodes only (s.nodeRegistry) — snapshotted
	// ONCE for the whole pass, under nodeMu, released before any DNS call:
	// same idiom ReconcileDNS's own nodeIP map uses (dnsreconcile.go:27-34).
	ipOfNode := map[string]string{}
	s.nodeMu.RLock()
	for _, nodes := range s.nodeRegistry {
		for _, n := range nodes {
			ipOfNode[n.ID] = n.PublicIP
		}
	}
	s.nodeMu.RUnlock()

	for _, d := range rows {
		var ips []string
		if ip := ipOfNode[nodeOfServer[d.ServerID]]; ip != "" {
			ips = []string{ip}
		}
		s.recheckDomain(ctx, d, ips)
	}
	return nil
}

// activeNodePublicIP returns nodeID's public IP if it is currently ACTIVE in
// s.nodeRegistry (map[region][]store.Node, ACTIVE nodes only — see
// SetNodeRegistry), "" if the node is unknown or not active. Read under
// nodeMu, released before returning — callers must not hold it across a DNS
// call or any other blocking op.
//
// This is the ONE-node counterpart of ReconcileDomains' own bulk snapshot
// above: both walk the identical active-only view of s.nodeRegistry, never
// s.nodeByID (every node regardless of state). Shared by domainSetupFor
// (domains.go — the instruction shown to the customer) and kickDomainCheck
// below (the detached first-look check), so the verifier and the panel name
// the SAME single node's IP and can never drift apart on what counts as
// "this server's address" — we must never accept an address we did not tell
// the customer to use, nor refuse the one we did (C1, whole-branch review:
// this function's own prior doc claimed the verifier's IP set and the
// panel's instruction were already identical, which was true and WAS the
// bug — that shared set was the whole fleet's active IPs, so an A record on
// ANY active node verified, not just the one the panel actually named).
func (s *Service) activeNodePublicIP(nodeID string) string {
	ip := ""
	s.nodeMu.RLock()
	for _, nodes := range s.nodeRegistry {
		for _, n := range nodes {
			if n.ID == nodeID {
				ip = n.PublicIP
			}
		}
	}
	s.nodeMu.RUnlock()
	return ip
}

// recheckDomain runs one verification check for a single domain row and
// applies whatever state change (if any) the result implies. Shared by
// ReconcileDomains' sweep and AddServerDomain's detached first-look kick
// (domains.go) — both call this with a fresh, short-lived per-domain context
// and ips already scoped to d's own server's node (C1, whole-branch review —
// never the whole fleet; see ReconcileDomains and activeNodePublicIP above).
func (s *Service) recheckDomain(ctx context.Context, d store.ServerDomain, ips []string) {
	target := domainverify.Target{Hostname: PrimaryHostname(d.ServerID, s.domain), IPs: ips}
	if srv, ok := s.cache.GetServer(ctx, d.ServerID); ok {
		target.AlsoHostnames = store.HeldHostnames(srv)
	}
	cctx, cancel := context.WithTimeout(ctx, domainVerifyTimeout)
	defer cancel()
	ok, code := domainverify.Verify(cctx, s.domainResolver, d.Domain, target)

	if code == "resolve_timeout" {
		return // our failure to see — touches nothing (see ReconcileDomains doc)
	}

	switch {
	case ok:
		// pending -> verified (first DNS landing), failed -> verified
		// (automatic recovery), or verified -> verified (still resolving,
		// last_checked_at freshened) all land here: whatever the previous
		// state, "it resolves to us right now" always means DomainVerified
		// with no error, and always resets the failure streak.
		wasTransition := d.State != store.DomainVerified
		s.clearDomainFailures(d.Domain)
		if err := s.cache.SetServerDomainState(ctx, d.ServerID, d.Domain, store.DomainVerified, ""); err != nil {
			log.Printf("ReconcileDomains: promote %s (server %s): %v", d.Domain, d.ServerID, err)
			return
		}
		// Audit only an actual TRANSITION (pending/failed -> verified), not
		// every steady-state "still verified" write — the latter happens on
		// every tick for every healthy domain and would flood the timeline
		// with nothing anyone needs to see (review finding: promotion and
		// demotion, a platform-initiated change to a customer's public
		// address, previously wrote NO audit row at all).
		if wasTransition {
			s.RecordSystemAuditForAccount(ctx, d.ServerID, d.AccountID, "domain.verified", d.Domain)
		}

	case d.State != store.DomainVerified:
		// pending or already-failed and still not resolving: nothing to
		// demote FROM (it isn't verified), so no counter — just record what
		// we saw so the panel reflects a fresh check (spec: the customer is
		// watching).
		if err := s.cache.SetServerDomainState(ctx, d.ServerID, d.Domain, d.State, code); err != nil {
			log.Printf("ReconcileDomains: record %s (server %s): %v", d.Domain, d.ServerID, err)
		}

	default:
		// Verified and NOT resolving right now: count toward demotion.
		s.demoteOrRecordFailure(ctx, d, code)
	}
}

// demoteOrRecordFailure handles a VERIFIED domain that just failed a
// non-timeout check: bumps the in-memory consecutive-failure counter
// (domainFailures — see its doc on Service for why it is not a column), and
// either records the failure (still under threshold) or demotes to failed
// and sends the one-time letter (threshold reached).
func (s *Service) demoteOrRecordFailure(ctx context.Context, d store.ServerDomain, code string) {
	threshold := s.domainFailuresBeforeDemote
	if threshold <= 0 {
		// Unconfigured (SetCustomDomainConfig never called — every test that
		// doesn't, and any construction that predates config wiring). Zero
		// must never mean "demote on the very first failure": that is
		// exactly the outcome this whole feature exists to prevent. In
		// production config.go always applies a positive default (3).
		if err := s.cache.SetServerDomainState(ctx, d.ServerID, d.Domain, store.DomainVerified, code); err != nil {
			log.Printf("ReconcileDomains: record failure %s (server %s): %v", d.Domain, d.ServerID, err)
		}
		return
	}

	// seedFromEvidence: this is a VERIFIED row failing THIS check; if it
	// already carries a non-empty LastError (written by the steady-state
	// write on some EARLIER pass — possibly by a process that has since
	// restarted), that is persisted proof at least one failure already
	// happened before this process's in-memory counter started at zero. See
	// domainFailures' doc on Service for the full reasoning (task 6 review,
	// finding 3).
	n := s.bumpDomainFailures(d.Domain, d.LastError != "")
	if n < threshold {
		if err := s.cache.SetServerDomainState(ctx, d.ServerID, d.Domain, store.DomainVerified, code); err != nil {
			log.Printf("ReconcileDomains: record failure %s (server %s): %v", d.Domain, d.ServerID, err)
		}
		return
	}

	// N consecutive failures: demote, then mail the owner exactly once — for
	// THIS transition, not for every failing pass that follows. Once state
	// is DomainFailed, the "case d.State != store.DomainVerified" branch
	// above handles every later pass, which never re-enters here.
	s.clearDomainFailures(d.Domain)
	if err := s.cache.SetServerDomainState(ctx, d.ServerID, d.Domain, store.DomainFailed, code); err != nil {
		log.Printf("ReconcileDomains: demote %s (server %s): %v", d.Domain, d.ServerID, err)
		return // state didn't actually change — don't mail on an unconfirmed demotion
	}
	// Audit a platform-initiated change to the customer's public address
	// (review finding: this loop could unbind a domain with no record
	// anywhere that it happened). detail carries both the domain (a server
	// can hold up to maxDomainsPerServer of them, so the code alone would
	// not say WHICH one) and the machine code the reviewer asked for.
	s.RecordSystemAuditForAccount(ctx, d.ServerID, d.AccountID, "domain.failed", d.Domain+": "+code)
	s.sendDomainFailedLetter(ctx, d, code)
}

// bumpDomainFailures increments and returns domain's consecutive-failure
// streak. seedFromEvidence seeds the streak at 1 (instead of the zero value
// 0) the FIRST time this process sees domain fail — but ONLY when the
// caller says there is persisted evidence of an earlier failure (the row's
// LastError was already non-empty going into this check). It has no effect
// on any later bump for the same domain within this process's run: once
// domain has an entry in the map, this process's own tracking is already
// authoritative and evidence from before it started is no longer relevant.
// See domainFailures' doc on Service (task 6 review, finding 3) for why
// this exists at all.
func (s *Service) bumpDomainFailures(domain string, seedFromEvidence bool) int {
	s.domainFailuresMu.Lock()
	defer s.domainFailuresMu.Unlock()
	if s.domainFailures == nil {
		s.domainFailures = map[string]int{}
	}
	if _, ok := s.domainFailures[domain]; !ok && seedFromEvidence {
		s.domainFailures[domain] = 1
	}
	s.domainFailures[domain]++
	return s.domainFailures[domain]
}

// clearDomainFailures resets domain's streak to zero: a success, a fresh
// promotion, or a demotion (its counter's job is already done) all start
// the count over.
func (s *Service) clearDomainFailures(domain string) {
	s.domainFailuresMu.Lock()
	defer s.domainFailuresMu.Unlock()
	delete(s.domainFailures, domain)
}

// kickDomainCheck runs one verification check for a single freshly-added
// domain, detached from the AddServerDomain request that created it
// (domains.go calls this AFTER s.ctl.WithServerLock has already released —
// DNS resolution must never run while that lock is held). Uses
// context.Background() with its own short timeout rather than the request's
// ctx: the request (and its context) will typically have already returned
// to the caller by the time this goroutine's lookup completes, so a ctx
// derived from it could already be canceled. No panic recovery here,
// matching every other detached goroutine in this package (admin.go's
// AdminProvisionNode, backups.go's CreateBackup) — none of them wrap one
// either.
//
// accountID is threaded through explicitly (from srv.AccountID at the call
// site, domains.go) rather than left at its zero value: recheckDomain's
// promotion branch now writes an audit row carrying d.AccountID (task 6
// review, finding "audit on promotion/demotion") — a synthetic row built
// with an empty AccountID would silently write a wrong (blank) audit entry
// for exactly the fast, common path (a fresh domain that verifies on its
// very first look), while the SAME domain promoted later via the ticker's
// ListAllServerDomains read would correctly carry it.
//
// srv is the domain's just-created OWNING server, passed by value — the
// caller (AddServerDomain, domains.go) already has it in hand after
// s.ownServer, so this needs no separate lookup. Its NodeID is what scopes
// the A-record target to THIS ONE server (C1, whole-branch review): the
// fleet-wide activeNodeIPs this used to call would accept an A record on any
// active node, not just the one this server actually lives on.
func (s *Service) kickDomainCheck(srv store.Server, domain string) {
	ips := s.domainVerifyIPs(srv.NodeID)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), domainFirstCheckTimeout)
		defer cancel()
		s.recheckDomain(ctx, store.ServerDomain{Domain: domain, ServerID: srv.ID, AccountID: srv.AccountID, State: store.DomainPending}, ips)
	}()
}

// domainVerifyIPs is the single-node convenience over activeNodePublicIP:
// the []string{ip} (or nil) shape domainverify.Target.IPs expects, for a
// domain bound to nodeID. nil is the CORRECT outcome for an unknown or
// inactive node, not a degraded one — no bare A record can verify, but
// CNAME/SRV (which don't depend on node placement at all) still can, and a
// bare A record honestly fails instead of matching an address nobody told
// this customer to use.
func (s *Service) domainVerifyIPs(nodeID string) []string {
	if ip := s.activeNodePublicIP(nodeID); ip != "" {
		return []string{ip}
	}
	return nil
}

// sendDomainFailedLetter mails the domain's owner once, at the moment
// ReconcileDomains actually demotes it (verified -> failed). Fire-and-forget
// like warnFreeServerReap (freereaper.go): a lookup or send failure here is
// only logged, never propagated — it must not abort the sweep over the
// remaining domains, and a missed letter does not affect the demotion
// itself, which the caller already committed to the store before calling
// this.
func (s *Service) sendDomainFailedLetter(ctx context.Context, d store.ServerDomain, code string) {
	if s.mailer == nil {
		return
	}
	if s.domain == "" {
		// PrimaryHostname's bare-id fallback ("s1") is a valid INTERNAL
		// hostname for this deployment, not a name to hand a customer as if
		// it were a real address — same reasoning domainSetupFor's
		// CnameTarget guard uses (domains.go). A domain can only have
		// reached DomainVerified in the first place via a real working
		// A-record/CNAME/SRV check, so this is a dev/no-region-less-domain
		// edge case in practice, not a live-prod path (cfg.Domain is always
		// set in production, main.go).
		log.Printf("sendDomainFailedLetter: s.domain unset — skipping (domain %q, server %q)", d.Domain, d.ServerID)
		return
	}
	u, err := s.auth.GetUserByAccount(ctx, d.AccountID)
	if err != nil {
		log.Printf("sendDomainFailedLetter: resolve email for account %q (domain %q): %v", d.AccountID, d.Domain, err)
		return
	}
	fallback := PrimaryHostname(d.ServerID, s.domain)
	dashboardURL := s.publicBaseURL + "/dashboard/servers/" + d.ServerID
	subject, text, html := email.DomainFailedContent(d.Domain, code, fallback, dashboardURL)
	if err := s.mailer.Send(u.Email, subject, text, html); err != nil {
		log.Printf("sendDomainFailedLetter: send to %q (domain %q): %v", u.Email, d.Domain, err)
	}
}
