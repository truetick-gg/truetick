package api

import (
	"context"
	"log"
	"strings"
	"time"

	"mchost/internal/store"
)

// NameStore is the namespace half of ADR-0083. *store.Store satisfies it.
// A hold is freed only through Cache.ReleaseNameHold (store.ReleaseNameHold
// underneath), which drops the name's aliases and the hold row in one
// transaction — there is deliberately no bare "delete hold" here (final
// review C1).
type NameStore interface {
	BackfillPrimaryNames(ctx context.Context) (int64, error)
	ListExpiredNameHolds(ctx context.Context) ([]store.NameHold, error)
	ListLiveNameHolds(ctx context.Context, serverID string) ([]store.NameHold, error)
	LookupName(ctx context.Context, name string) (serverID, kind string, expiresAt time.Time, err error)
	// WaitServerRowSettled blocks until no transaction key-locks the servers
	// row id (a rename's UPDATE of servers.id), then returns; an absent row
	// returns at once. RenameServer runs it for both ids before re-reading
	// whether an errored commit landed (Task 16 fix I4).
	WaitServerRowSettled(ctx context.Context, id string) error
	// The durable half of a held rename (Task 16b): an intent is written
	// before the node step and deleted, by pair, on a definitive outcome;
	// main lists them at boot and the settler picks up leftovers.
	InsertRenameIntent(ctx context.Context, oldID, newID, nodeID, accountID string) error
	DeleteRenameIntent(ctx context.Context, oldID, newID string) error
	ListRenameIntents(ctx context.Context) ([]store.RenameIntent, error)
	// FindServer reads a servers row and tells "absent" (false, nil) from a
	// failed read (err) — the settler never acts on a read that failed.
	FindServer(ctx context.Context, id string) (store.Server, bool, error)
}

// SetNameStore wires the namespace store. nil leaves renames unconfigured
// (RenameServer answers Internal) and makes SweepNameHolds a no-op.
func (s *Service) SetNameStore(n NameStore) { s.names = n }

// SweepNameHolds releases expired name holds (ADR-0083, spec §4, §7). For
// each expired hold: the DNS records of the names being released are deleted
// FIRST, then ONE store transaction (Cache.ReleaseNameHold) re-checks, under
// the server row's lock, that the hold is still an expired hold of that
// server, drops the aliases carrying the name and deletes the hold row; the
// cache re-indexes from the result and pushes the spec to the node. The
// server stops answering to the name in the same commit that frees it (final
// review C1: the alias drop and the row delete used to be two writes, and a
// rename landing between them left the name answering for the renamed server
// with no hold behind it — free for anyone to create).
//
// A hold is skipped untouched, DNS included, when its server is latched (a
// move or a rename is changing its names right now) or the cache cannot read
// it: a hold cannot outlive its server (ON DELETE CASCADE), so an unreadable
// server is a race with a rename (the hold now belongs to the new id, and the
// next sweep lists it there) or a read error.
//
// Controller ruling (Task 9), kept: a failed DNS delete keeps the hold AND
// the aliases (retried next sweep). ReconcileDNS never deletes pinned
// records, so once the hold is gone nothing would clean such a record up.
// DeleteA is idempotent (a missing record returns nil), so the retry is safe.
// The records go before the transaction, and the transaction may still refuse
// (the hold moved on in between); then whoever owns the name now writes its
// record back — the rename (a return into its own hold) or ReconcileDNS
// (primaries and live holds) — or the next sweep releases the still-expired
// hold under its new id.
//
// It also backfills any primary-name row a rollout window let a CreateServer
// skip.
func (s *Service) SweepNameHolds(ctx context.Context) error {
	if s.names == nil {
		return nil
	}
	if n, err := s.names.BackfillPrimaryNames(ctx); err != nil {
		log.Printf("SweepNameHolds: backfill primary names: %v", err)
	} else if n > 0 {
		log.Printf("SweepNameHolds: backfilled %d missing primary name(s)", n)
	}
	holds, err := s.names.ListExpiredNameHolds(ctx)
	if err != nil {
		return err
	}
	for _, h := range holds {
		if s.latched(h.ServerID) {
			log.Printf("SweepNameHolds: %s is mid-move or mid-rename — hold %q left for the next sweep", h.ServerID, h.Name)
			continue
		}
		srv, ok := s.cache.GetServer(ctx, h.ServerID)
		if !ok {
			log.Printf("SweepNameHolds: server %s of hold %q not readable (renamed since the listing, or a read error) — left for the next sweep", h.ServerID, h.Name)
			continue
		}
		_, drop := store.SplitAliasesByLabel(srv.HostnameAliases, h.Name)
		if dnsNames := releasedDNSNames(drop, h.Name, s.domain); s.dns != nil && s.regionlessEnabled && len(dnsNames) > 0 {
			failed := false
			for _, a := range dnsNames {
				if err := s.dns.DeleteA(ctx, a); err != nil {
					log.Printf("SweepNameHolds: delete record %s: %v — hold kept, retried next sweep", a, err)
					failed = true
				}
			}
			if failed {
				continue
			}
		}
		released, _, err := s.cache.ReleaseNameHold(ctx, h.Name, h.ServerID)
		switch {
		case err != nil:
			log.Printf("SweepNameHolds: release hold %q of %s: %v — retried next sweep", h.Name, h.ServerID, err)
		case !released:
			log.Printf("SweepNameHolds: hold %q is no longer an expired hold of %s — left as it is", h.Name, h.ServerID)
		}
	}
	return nil
}

// releasedDNSNames is the set of records a release deletes: the dropped
// aliases plus the released name's own <name>.<domain> record — which may
// have no alias left pointing at it, and is usually ALSO one of the dropped
// aliases. Lower-cased and deduplicated in first-seen order, so each record
// is deleted exactly once.
func releasedDNSNames(drop []string, name, domain string) []string {
	all := append([]string(nil), drop...)
	if domain != "" {
		all = append(all, name+"."+domain)
	}
	seen := map[string]bool{}
	var out []string
	for _, a := range all {
		a = strings.ToLower(a)
		if !seen[a] {
			seen[a] = true
			out = append(out, a)
		}
	}
	return out
}
