package main

import (
	"context"
	"fmt"
	"strings"

	"mchost/internal/api"
	"mchost/internal/clouddns"
	"mchost/internal/store"
)

// nodeIPLookup reads a node row for its public_ip. Satisfied by *store.Store;
// narrowed to one method so the move-DNS binding is testable without Postgres.
//
// Deliberately the STORE and not api.Service's node registry snapshot: the
// registry is rebuilt on a ticker (internal/nodereg) and indexes only ACTIVE
// nodes per region, so a node cordoned or registered between refreshes reads
// back as "IP unknown" — which, in the branch below, is the difference between
// keeping a record and deleting it. nodes.public_ip in Postgres is the same
// column ReconcileDNS ultimately reads, one hop closer to the truth.
type nodeIPLookup interface {
	GetNode(ctx context.Context, id string) (store.Node, error)
}

// serverAliasLookup reads a server row for its hostname_aliases. Narrowed to
// one method for the same reason nodeIPLookup is: the move-DNS binding stays
// testable without Postgres. Satisfied by *store.Store.
type serverAliasLookup interface {
	GetServer(ctx context.Context, id string) (store.Server, error)
}

// aliasPinComment marks the A-records this pipeline writes for LEGACY aliases.
// Deliberately NOT clouddns.Client.Marker(): ReconcileDNS's orphan sweep
// deletes marked records whose name is absent from its live set, and that set
// holds primary hostnames only (api.ReconcileDNS), so a marked alias pin would
// survive exactly one tick. Records without the marker are structurally
// untouchable to the sweep — which is what an alias needs, because ADR-0046
// says it lives forever and nothing else will ever rewrite it.
const aliasPinComment = clouddns.AliasPinComment

// newMoveDNSRepointer builds servermove.Deps.RepointDNS: after a server's node
// flip, make its public address <id>.<domain> resolve to the node it now lives
// on (ADR-0046 — the address is a plain Cloudflare A-record; the port is not
// in it, so only node ownership matters here).
//
// The two directions are NOT symmetric, and that asymmetry is the whole point
// of this function:
//
//   - Target HAS a public_ip (an agent node, e.g. na-2): write the explicit
//     A-record. This is the direction the 2026-07-30 live smoke exercised —
//     a11 na-1 -> na-2 moved its data, backups and container correctly and
//     still kicked joining players until ReconcileDNS's next tick.
//
//   - Target has NO public_ip (na-1 in production — the control box, covered by
//     the apex wildcard `*.truetick.gg`): DELETE the explicit record so the
//     wildcard answers again. Leaving it is not a smaller version of the same
//     bug, it is a permanent one: api.ReconcileDNS marks the name live and
//     THEN `continue`s on an empty node IP, so it neither rewrites the record
//     (it has no IP to write) nor sweeps it (the name is live) — nothing in the
//     system will ever correct it, while the source node this record still
//     points at is deprovisioned moments later. Deleting is gated on ownership
//     by deleteOwnRecord below; the DNS client's own delete is not.
//
// Writing the record anyway with an empty content is the trap in between: it
// looks like "we tried", and Cloudflare rejects an A-record with no address, so
// every move onto a wildcard-covered node would fail at this step.
//
// logf receives exactly one line per call describing what happened to the
// record, in both directions and in the inert cases — an operator reading a
// move's log must never have to guess whether DNS was touched.
//
// After the primary name is handled, this also pins every LEGACY alias
// (<slug>.<old node public_host>, see ADR-0046) at the new node — that alias
// resolves through the OLD node's per-node wildcard and is bound to it by
// construction, so a move that only repoints the primary name leaves it
// pointing at a node the server no longer lives on, silently.
func newMoveDNSRepointer(dns clouddns.Client, nodes nodeIPLookup, servers serverAliasLookup, domain string, enabled bool, logf func(format string, args ...any)) func(ctx context.Context, serverID, nodeID string) error {
	return func(ctx context.Context, serverID, nodeID string) error {
		// Region-less addressing off (no domain or no Cloudflare creds) means
		// this control-plane owns no per-server records at all: the address the
		// customer holds is the legacy per-node name, resolved by a per-node
		// wildcard. Touching the zone here — in either direction — would act on
		// records we do not manage. Same gate api.Service applies before its
		// own upserts.
		if !enabled {
			// Names the aliases too: this branch returns BEFORE the alias
			// pass below, so an operator reading only "no per-server record"
			// would under-read what was skipped. With region-less addressing
			// off this control-plane owns no records at all — including the
			// legacy pins — so the honest line says both.
			logf("servermove: DNS: region-less addressing is off — %s has no per-server record to update, and its legacy aliases are not repointed either", serverID)
			return nil
		}
		// Skip exactly what ReconcileDNS skips. A server whose id is a reserved
		// label predates that rule (CreateServer refuses them now), and pointing
		// e.g. api.<domain> at a game node would hijack a system subdomain —
		// which the next orphan sweep would then delete, since ReconcileDNS
		// never adds a reserved id to its live set.
		if api.IsReservedLabel(serverID) {
			logf("servermove: DNS: %q is a reserved label — leaving the zone alone (ReconcileDNS skips it too)", serverID)
			return nil
		}
		name := api.PrimaryHostname(serverID, domain)
		node, err := nodes.GetNode(ctx, nodeID)
		if err != nil {
			// Never guess. An unread node means an unknown IP, and "unknown"
			// must not fall through to the delete branch, which would drop a
			// correct record on a transient DB error.
			return fmt.Errorf("read node %s: %w", nodeID, err)
		}
		// The primary-name branches are UNCHANGED from before this task: same
		// calls, same errors, same log lines. Only the control flow moved from
		// two early returns to an if/else, so that on success — either
		// direction — execution falls through to the alias pass below instead
		// of returning.
		if node.PublicIP == "" {
			if err := deleteOwnRecord(ctx, dns, name, nodeID, logf); err != nil {
				return err
			}
		} else {
			if err := dns.UpsertA(ctx, name, node.PublicIP); err != nil {
				return fmt.Errorf("upsert %s -> %s: %w", name, node.PublicIP, err)
			}
			logf("servermove: DNS: %s now points at %s (node %s)", name, node.PublicIP, nodeID)
		}

		srv, err := servers.GetServer(ctx, serverID)
		if err != nil {
			return fmt.Errorf("read server %s for its aliases: %w", serverID, err)
		}
		if len(srv.HostnameAliases) == 0 {
			return nil
		}
		if node.PublicIP == "" {
			// The primary name fell back to a wildcard covering this node.
			// An alias cannot: its wildcard belongs to the node the server
			// just LEFT, so deleting our pin would restore a wrong answer and
			// keeping it would freeze a wrong answer. Neither is acceptable
			// silently, so this fails the step — the same fatal-step choice
			// the primary name already makes for a foreign record, and for the
			// same reason: a wrong game address must not be shrugged off.
			return fmt.Errorf("target node %s has no public_ip, so these legacy aliases cannot be repointed and still resolve to the node this server left: %s — repoint them by hand", nodeID, strings.Join(srv.HostnameAliases, ", "))
		}
		for _, alias := range srv.HostnameAliases {
			if err := dns.UpsertAWithComment(ctx, alias, node.PublicIP, aliasPinComment); err != nil {
				return fmt.Errorf("pin alias %s -> %s: %w", alias, node.PublicIP, err)
			}
			logf("servermove: DNS: legacy alias %s now points at %s (node %s)", alias, node.PublicIP, nodeID)
		}
		return nil
	}
}

// deleteOwnRecord removes the explicit A-record for name so the wildcard
// covering the (IP-less) target node resolves it again — but only after
// proving the record is THIS control-plane's to remove.
//
// The ownership check is not ceremony. `clouddns.Cloudflare.DeleteA` resolves
// by exact name and deletes whatever it finds: `findByName` builds its Record
// WITHOUT copying Comment (clouddns.go), so the delete path is blind to the
// ownership marker that `ReconcileDNS`'s orphan sweep treats as its safety
// boundary (`rec.Comment != marker { continue }`). This is the only
// unconditional record deletion in the control-plane, so the boundary has to
// be enforced here, by the caller, or it is not enforced at all. What DeleteA
// does give us for free is that it can never match `*.<domain>`: that record's
// name is a different string, so the wildcard is out of reach by construction —
// but "not the wildcard" is a much weaker guarantee than "ours".
//
// A foreign record fails the move rather than being skipped. Skipping would
// leave the customer's name resolving to whatever the other owner points it
// at — in the case that matters, still the node the move just emptied — and
// this step is fatal precisely so a wrong record cannot be shrugged off. The
// error names the comment we found so an operator can identify the owner.
//
// A record carrying an older, unscoped marker is treated as foreign too. That
// is safe in practice rather than by luck: a record only drifts to an
// out-of-date comment if nothing re-stamps it, and `ReconcileDNS` re-stamps
// (via UpsertA's PATCH-on-drift) every server whose node has an IP — which is
// every server that is NOT already on a wildcard-covered node, i.e. every
// server this branch can be reached for.
func deleteOwnRecord(ctx context.Context, dns clouddns.Client, name, nodeID string, logf func(format string, args ...any)) error {
	marker := dns.Marker()
	if marker == "" {
		// The client manages nothing (Noop). ReconcileDNS refuses to sweep on
		// its behalf for the same reason; deleting here would be worse, since
		// this call has no live-set to check against at all.
		logf("servermove: DNS: client owns no records — leaving %s untouched", name)
		return nil
	}
	records, err := dns.ListA(ctx)
	if err != nil {
		return fmt.Errorf("list zone records to check ownership of %s: %w", name, err)
	}
	var found *clouddns.Record
	for i := range records {
		if records[i].Name == name {
			found = &records[i]
			break
		}
	}
	if found == nil {
		logf("servermove: DNS: no explicit A-record %s to remove — node %s has no public_ip, so the wildcard already resolves it", name, nodeID)
		return nil
	}
	if found.Comment != marker {
		return fmt.Errorf("A-record %s exists but carries comment %q, not this control-plane's ownership marker %q — refusing to delete a record we do not own; it currently resolves to %q, which is no longer the node holding this server, so remove or repoint it by hand", name, found.Comment, marker, found.Content)
	}
	if err := dns.DeleteA(ctx, name); err != nil {
		return fmt.Errorf("delete %s: %w", name, err)
	}
	logf("servermove: DNS: removed the explicit A-record %s — node %s has no public_ip, so the wildcard resolves it again", name, nodeID)
	return nil
}
