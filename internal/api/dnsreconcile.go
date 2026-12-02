package api

import (
	"context"
	"log"
	"slices"

	"mchost/internal/clouddns"
	"mchost/internal/store"
)

// ReconcileDNS makes the Cloudflare zone match reality: every non-reserved server
// has a primary <id>.<domain> A-record pointing at its node's public IP, existing
// servers still on the legacy hostname are rewritten to the primary (their old
// name kept as an alias), and records this client owns that no live server backs
// are removed. Idempotent and safe to run on a ticker. No-op unless region-less
// addressing is fully configured (domain + both Cloudflare creds) — otherwise
// rewriting a server's hostname to <id>.<domain> would advertise an address with
// no backing DNS record.
func (s *Service) ReconcileDNS(ctx context.Context) error {
	if !s.regionlessEnabled {
		return nil
	}
	servers, err := s.cache.ListServers(ctx)
	if err != nil {
		return err
	}
	// nodeIP: node id -> public IP (snapshot taken under the lock; the DNS
	// calls below must never run while holding nodeMu).
	nodeIP := map[string]string{}
	s.nodeMu.RLock()
	for _, nodes := range s.nodeRegistry {
		for _, n := range nodes {
			nodeIP[n.ID] = n.PublicIP
		}
	}
	s.nodeMu.RUnlock()

	live := map[string]bool{} // primary names that must exist
	for _, srv := range servers {
		if IsReservedLabel(srv.ID) {
			continue
		}
		primary := PrimaryHostname(srv.ID, s.domain)
		live[primary] = true

		if srv.Hostname != primary {
			aliases := srv.HostnameAliases
			if srv.Hostname != "" && !slices.Contains(aliases, srv.Hostname) {
				aliases = append(append([]string{}, aliases...), srv.Hostname)
			}
			if _, err := s.cache.UpdateHostname(ctx, srv.ID, primary, aliases); err != nil {
				log.Printf("ReconcileDNS: rewrite hostname %s -> %s: %v", srv.Hostname, primary, err)
				continue
			}
		}
		// Former primaries this server still holds (ADR-0083) are live too, and
		// are written with the alias-pin comment: the sweep below deletes only
		// records carrying our marker, so a pin can never be swept — and a
		// rename's old primary, created with our marker, is converted to a pin
		// here even if the rename's own re-comment failed.
		held := store.HeldHostnames(srv)
		for _, h := range held {
			live[h] = true
		}
		ip := nodeIP[srv.NodeID]
		if ip == "" {
			continue // node IP unknown — nothing to point at yet
		}
		if err := s.dns.UpsertA(ctx, primary, ip); err != nil {
			log.Printf("ReconcileDNS: upsert %s -> %s: %v", primary, ip, err)
		}
		for _, h := range held {
			if err := s.dns.UpsertAWithComment(ctx, h, ip, clouddns.AliasPinComment); err != nil {
				log.Printf("ReconcileDNS: pin held name %s -> %s: %v", h, ip, err)
			}
		}
	}

	// Orphan sweep: delete ONLY records THIS control-plane wrote (tagged with our
	// own marker) that no live server still owns. The positive ownership marker is
	// the safety boundary — the "*" wildcard, ops subdomains, and any record we
	// never created carry no marker of ours and are therefore structurally
	// untouchable. The marker is domain-scoped, so a control-plane sharing this
	// zone (dev.truetick.gg under the truetick.gg zone) owns a different marker and
	// its records survive our sweep — without that scoping each would delete the
	// other's records, since neither knows the other's servers. A managed record's
	// Name is always a primary "<id>.<domain>", so live[rec.Name] is the full test.
	marker := s.dns.Marker()
	if marker == "" {
		return nil // client owns nothing (Noop) — never sweep on its behalf
	}
	records, err := s.dns.ListA(ctx)
	if err != nil {
		return nil // sweep is best-effort; ensure-exists above already ran
	}
	for _, rec := range records {
		if rec.Comment != marker {
			continue // not ours (foreign control-plane, legacy stamp, or unmanaged)
		}
		if live[rec.Name] {
			continue // a live server still owns it
		}
		if err := s.dns.DeleteA(ctx, rec.Name); err != nil {
			log.Printf("ReconcileDNS: sweep orphan %s: %v", rec.Name, err)
		}
	}
	return nil
}
