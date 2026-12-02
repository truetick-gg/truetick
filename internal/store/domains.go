package store

import (
	"context"
	"errors"
	"time"

	"mchost/internal/store/sqlc"
)

// ErrDomainTaken is returned by AddServerDomain when the domain is already
// claimed by some server (fleet-wide, not just within the caller's account).
var ErrDomainTaken = errors.New("domain already claimed")

// Domain verification states (server_domains.state, migration 0076).
const (
	DomainPending  = "pending"
	DomainVerified = "verified"
	DomainFailed   = "failed"
)

// ServerDomain is the domain model for a customer-owned custom domain
// pointed at one of our servers. LastError is a machine code
// (not_pointing_at_us, nxdomain, resolve_timeout, ...), never a human
// sentence -- the panel does the translation.
type ServerDomain struct {
	Domain        string
	ServerID      string
	AccountID     string
	State         string
	LastError     string
	LastCheckedAt *time.Time
	VerifiedAt    *time.Time
	CreatedAt     time.Time
}

func toServerDomain(r sqlc.ServerDomain) ServerDomain {
	out := ServerDomain{
		Domain:    r.Domain,
		ServerID:  r.ServerID,
		AccountID: r.AccountID,
		State:     r.State,
		LastError: r.LastError,
		CreatedAt: r.CreatedAt.Time,
	}
	if r.LastCheckedAt.Valid {
		t := r.LastCheckedAt.Time
		out.LastCheckedAt = &t
	}
	if r.VerifiedAt.Valid {
		t := r.VerifiedAt.Time
		out.VerifiedAt = &t
	}
	return out
}

// AddServerDomain claims a domain for a server. The PRIMARY KEY on domain is
// what makes the claim exclusive across the whole fleet; a violation means
// somebody already holds this name, which is a 409-shaped answer for the
// caller, not an internal error.
func (s *Store) AddServerDomain(ctx context.Context, d ServerDomain) (ServerDomain, error) {
	r, err := s.q.AddServerDomain(ctx, sqlc.AddServerDomainParams{
		Domain: d.Domain, ServerID: d.ServerID, AccountID: d.AccountID, State: d.State,
	})
	if err != nil {
		if isUniqueViolation(err) {
			return ServerDomain{}, ErrDomainTaken
		}
		return ServerDomain{}, err
	}
	return toServerDomain(r), nil
}

// ListServerDomains returns the domains claimed for one server, oldest first.
func (s *Store) ListServerDomains(ctx context.Context, serverID string) ([]ServerDomain, error) {
	rows, err := s.q.ListServerDomains(ctx, serverID)
	if err != nil {
		return nil, err
	}
	out := make([]ServerDomain, len(rows))
	for i, r := range rows {
		out[i] = toServerDomain(r)
	}
	return out, nil
}

// CountServerDomains returns how many domains are claimed for one server —
// backs AddServerDomain's per-server cap.
func (s *Store) CountServerDomains(ctx context.Context, serverID string) (int64, error) {
	return s.q.CountServerDomains(ctx, serverID)
}

// ListAllServerDomains returns every claimed domain fleet-wide, ordered by
// server then creation time. Used by the verifier sweep and admin views.
func (s *Store) ListAllServerDomains(ctx context.Context) ([]ServerDomain, error) {
	rows, err := s.q.ListAllServerDomains(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]ServerDomain, len(rows))
	for i, r := range rows {
		out[i] = toServerDomain(r)
	}
	return out, nil
}

// RemoveServerDomain releases a domain claim, freeing it for anyone to claim
// again.
func (s *Store) RemoveServerDomain(ctx context.Context, serverID, domain string) error {
	return s.q.RemoveServerDomain(ctx, sqlc.RemoveServerDomainParams{ServerID: serverID, Domain: domain})
}

// SetServerDomainState records a verification result: state, a machine-code
// last error (empty on success), and stamps last_checked_at. verified_at is
// only set the first time state transitions through 'verified' -- see the
// CASE in the underlying query, which never blanks a prior verified_at on a
// later re-check (task 6 review: this doc predated the fix -- the query
// used to restamp verified_at on EVERY 'verified' write, which was latent
// under transition-only callers and became visibly wrong once the
// re-verification sweep started writing every pass, including steady-state
// ones; the query now carries its own IS NULL guard).
//
// serverID scopes the write to the row this caller actually holds: domain
// is the table's PRIMARY KEY, but a caller may be acting on a snapshot
// taken earlier in a longer pass (the re-verification sweep reads every row
// up front, then checks each one). If the domain was released and
// re-claimed by a DIFFERENT server in between, WHERE domain=$1 AND
// server_id=$4 fails closed -- no row matches, nothing is written -- rather
// than let a stale verdict about the old owner land on the new owner's row.
func (s *Store) SetServerDomainState(ctx context.Context, domain, serverID, state, lastErr string) error {
	return s.q.SetServerDomainState(ctx, sqlc.SetServerDomainStateParams{
		Domain: domain, State: state, LastError: lastErr, ServerID: serverID,
	})
}

// verifiedDomains filters a domain list down to the addresses that actually
// resolve. A pending or failed row is a claim, not an address.
func verifiedDomains(ds []ServerDomain) []string {
	var out []string
	for _, d := range ds {
		if d.State == DomainVerified {
			out = append(out, d.Domain)
		}
	}
	return out
}

// AliasesWithDomains returns the alias list a read projection should publish:
// the server's stored aliases plus its verified custom domains. It always
// allocates - the caller's HostnameAliases slice is written back to the
// database by ReconcileDNS, and an append that grew in place would persist a
// customer domain into the hostname_aliases column.
func AliasesWithDomains(s Server) []string {
	out := make([]string, 0, len(s.HostnameAliases)+len(s.CustomDomains))
	out = append(out, s.HostnameAliases...)
	out = append(out, s.CustomDomains...)
	return out
}
