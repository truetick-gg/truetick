package api

import (
	"context"
	"errors"
	"log"
	"strings"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"mchost/internal/domainverify"
	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

// toPBServerDomain converts a store.ServerDomain to the protobuf message.
// LastCheckedAt is nil until the verifier's first pass; nil becomes "".
func toPBServerDomain(d store.ServerDomain) *pb.ServerDomain {
	lastChecked := ""
	if d.LastCheckedAt != nil {
		lastChecked = d.LastCheckedAt.UTC().Format(time.RFC3339)
	}
	return &pb.ServerDomain{
		Domain:        d.Domain,
		State:         d.State,
		LastError:     d.LastError,
		LastCheckedAt: lastChecked,
	}
}

// domainSetupFor computes the DNS record the panel should tell the customer
// to create for srv: a CNAME to this server's own <id>.<domain>, plus the
// owning node's public IP for a bare A-record fallback. Built from
// activeNodePublicIP (domainscheck.go) — the EXACT SAME single-node lookup
// domainverify.Verify's Target.IPs is scoped to for this server (C1,
// whole-branch review) — so the instruction shown to the customer can never
// drift from what verification actually accepts, in either direction: the
// verifier must never accept an address we did not tell the customer to
// use, and it must never reject the one we did.
//
// activeNodePublicIP walks s.nodeRegistry (map[region][]store.Node, ACTIVE
// nodes only — see SetNodeRegistry), never s.nodeByID (EVERY node regardless
// of state, pinned by noderegistry_test.go): a server on a drained/non-active
// node must not be handed an IP verification would then reject. Left "" when
// the node isn't found in the active set; the panel omits the A-record row
// rather than being handed an invented value. A customer on a drained node
// still gets the CNAME (and SRV) instructions, which is honest: we would
// have rejected their A record anyway.
//
// CnameTarget is likewise "" when s.domain is unset (dev/no region-less
// addressing configured) — PrimaryHostname's bare-id fallback for that case
// is a valid internal hostname, not a name to hand a customer as if it were
// one.
func (s *Service) domainSetupFor(srv store.Server) *pb.ServerDomainSetup {
	cname := ""
	if s.domain != "" {
		cname = PrimaryHostname(srv.ID, s.domain)
	}
	return &pb.ServerDomainSetup{
		CnameTarget: cname,
		ARecordIp:   s.activeNodePublicIP(srv.NodeID),
	}
}

// domainList builds the ServerDomainList response shared by all three RPCs:
// the domains on file for srv plus the setup targets computed from the same
// source Verify uses (domainSetupFor).
func (s *Service) domainList(ctx context.Context, srv store.Server) (*pb.ServerDomainList, error) {
	rows, err := s.cache.ListServerDomains(ctx, srv.ID)
	if err != nil {
		log.Printf("ListServerDomains %q: %v", srv.ID, err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	out := make([]*pb.ServerDomain, len(rows))
	for i, r := range rows {
		out[i] = toPBServerDomain(r)
	}
	return &pb.ServerDomainList{Domains: out, Setup: s.domainSetupFor(srv)}, nil
}

// AddServerDomain claims domain for a server on a paid plan. Gate order —
// ownership, OWNER role, plan, email, per-server limit, THEN body validation
// — mirrors AddServerPort (internal/api/extraports.go): the ownership gate
// (s.ownServer) must refuse before the domain is ever parsed, so a non-owner
// (or an owner whose request carries no acting user) sending a deliberately
// malformed domain still comes back PermissionDenied/NotFound, never
// InvalidArgument — a 400 there would mean the request reached validation,
// i.e. the gate was open (same instrument as the ADR-0078 staff-role QA).
//
// The role check right after ownServer requires "owner" specifically —
// ownServer alone admits "limited" (a per-server-scoped member), and this
// feature changes the server's PUBLIC ADDRESS, which the design reserves to
// the account owner (spec §8). Same idiom AttachServer/DeleteServer/
// SetServerPlan use: ownServer for tenant + existence, then requireMemberOf
// for the role floor.
//
// The whole gate stack plus the insert runs inside WithServerLock, mirroring
// AddServerPort's identical count -> limit -> insert sequence
// (internal/api/extraports.go): without the lock, two concurrent adds could
// both read n = cap-1 and both insert, bypassing maxDomainsPerServer — a cap
// that bounds the alias list shipped to every node, not a cosmetic limit.
//
// Plan gate is an ALLOWLIST, not a blocklist (ADR-0055's reasoning, same
// shape as AddServerPort): a customer domain becomes a public address for the
// server, so free and any unrecognised/future plan value are refused by
// default rather than admitted because they merely aren't "free". Metered
// additionally requires a verified email (ADR-0020 layer 2, same condition
// StartServer/AddServerPort use) — otherwise a throwaway account could bind a
// public name for free.
//
// Network members are refused too (I4, whole-branch review): a server
// attached to a network (ADR-0050) routes by PORT, not hostname, so a
// hostname-based custom domain can never reach it — the domain would still
// verify (the ticker checks DNS, which knows nothing about port routing) and
// the panel would report "Working" for an address that resolves to nothing.
// The panel already hides the tab when srv.NetworkID is set
// (ServerSettings.tsx), but that is not a gate: a ttk_ API key, the CLI or
// MCP can still call this RPC directly, so the refusal has to live here too.
//
// The row is inserted store.DomainPending: store.AliasesWithDomains only
// folds in VERIFIED domains, so a freshly-added domain is not yet projected
// as an address anywhere until the verifier has actually observed the DNS.
func (s *Service) AddServerDomain(ctx context.Context, r *pb.AddServerDomainRequest) (*pb.ServerDomainList, error) {
	var srv store.Server
	var addedDomain string
	err := s.ctl.WithServerLock(r.Id, func() error {
		var err error
		srv, err = s.ownServer(ctx, r.Id)
		if err != nil {
			return err
		}
		if err := s.requireMemberOf(ctx, srv.AccountID, "owner"); err != nil {
			return err
		}
		if srv.NetworkID != "" {
			return status.Error(codes.FailedPrecondition, "servers in a network route by port, not hostname, so a domain could not reach this one")
		}
		if srv.Plan != "flat" && srv.Plan != "metered" {
			return status.Error(codes.FailedPrecondition, "custom domains need a paid plan")
		}
		if srv.Plan == "metered" && s.emailVerifyRequired {
			ok, verr := s.auth.EmailVerified(ctx, srv.AccountID)
			if verr != nil {
				log.Printf("AddServerDomain email-verified %q: %v", r.Id, verr)
				return status.Error(codes.Internal, "internal error")
			}
			if !ok {
				return status.Error(codes.FailedPrecondition, "verify your email to add a custom domain")
			}
		}
		n, err := s.cache.CountServerDomains(ctx, r.Id)
		if err != nil {
			log.Printf("AddServerDomain count %q: %v", r.Id, err)
			return status.Error(codes.Internal, "internal error")
		}
		// Guarded by ">0" like maxExtraPortsPerServer (AddServerPort): a
		// Service built without SetCustomDomainConfig (every test that
		// doesn't call it, and any construction that predates config wiring)
		// leaves the cap at its zero value, which must mean "unconfigured",
		// not "refuse every add" — in production config.go always applies a
		// positive default (3), so this guard only matters before that
		// wiring runs.
		if s.maxDomainsPerServer > 0 && int(n) >= s.maxDomainsPerServer {
			return status.Errorf(codes.FailedPrecondition, "at most %d domains per server", s.maxDomainsPerServer)
		}
		domain, verr := domainverify.Normalize(r.Domain)
		if verr != nil {
			return status.Error(codes.InvalidArgument, "that does not look like a domain name")
		}
		// Our own zone can never be claimed as a customer domain — it would let a
		// customer squat another server's <id>.<domain> address or the apex itself.
		if s.domain != "" && (domain == s.domain || strings.HasSuffix(domain, "."+s.domain)) {
			return status.Errorf(codes.InvalidArgument, "%s addresses are ours. Your server already has one", s.domain)
		}
		if _, err := s.cache.AddServerDomain(ctx, store.ServerDomain{
			Domain: domain, ServerID: r.Id, AccountID: srv.AccountID, State: store.DomainPending,
		}); err != nil {
			if errors.Is(err, store.ErrDomainTaken) {
				// store.ErrDomainTaken comes from a PRIMARY KEY on domain
				// ALONE, so it also fires when THIS SAME server re-adds its
				// own already-claimed domain (a double submit, or a retry
				// after a failed check) — not only when another server holds
				// it. The message must not assert a fact ("another server")
				// the code never checked (hard rule 5): say only what's
				// actually established.
				return status.Error(codes.AlreadyExists, "that domain is already claimed")
			}
			log.Printf("AddServerDomain %q: %v", r.Id, err)
			return status.Error(codes.Internal, "internal error")
		}
		// Audit the NORMALIZED value, never r.Domain as it arrived: the audit row
		// is a channel that carries customer input, and text that reaches it
		// unvalidated has produced fabricated content in an audit row here before
		// (extract-archive, 2026-09-07).
		s.recordAudit(ctx, r.Id, "domain.add", domain)
		addedDomain = domain
		return nil
	})
	if err != nil {
		return nil, err
	}
	// Detached first look (Task 6): the customer is watching the panel, so a
	// freshly pending domain does not wait up to domainCheckInterval (default
	// 6h, task 6 review finding 3) for the ticker's next pass. Kicked AFTER
	// WithServerLock has released above — never while holding it, review
	// note — with its own short timeout; the ticker (cmd/controlplane/main.go)
	// is the backstop, so a slow or lost detached check changes nothing about
	// correctness.
	s.kickDomainCheck(srv, addedDomain)
	return s.domainList(ctx, srv)
}

// RemoveServerDomain releases a domain claim for a server the caller owns.
// Same ownership + OWNER-role gate as AddServerDomain (see its doc) — giving
// up a claim still changes the server's public address, so it is not open to
// "limited" any more than adding one is. No plan/email/limit gate: releasing
// a claim never creates new liability. Wrapped in WithServerLock for the same
// reason AddServerPort/RemoveServerPort both are — serialized against
// concurrent mutation of this server, even though a bare delete has no
// count-then-insert race of its own. The store scopes the delete to
// (server_id, domain) together, so naming a domain that belongs to some
// other server is a silent no-op here, never a cross-server mutation.
func (s *Service) RemoveServerDomain(ctx context.Context, r *pb.RemoveServerDomainRequest) (*pb.ServerDomainList, error) {
	var srv store.Server
	err := s.ctl.WithServerLock(r.Id, func() error {
		var err error
		srv, err = s.ownServer(ctx, r.Id)
		if err != nil {
			return err
		}
		if err := s.requireMemberOf(ctx, srv.AccountID, "owner"); err != nil {
			return err
		}
		domain, verr := domainverify.Normalize(r.Domain)
		if verr != nil {
			return status.Error(codes.InvalidArgument, "that does not look like a domain name")
		}
		if err := s.cache.RemoveServerDomain(ctx, r.Id, domain); err != nil {
			log.Printf("RemoveServerDomain %q %q: %v", r.Id, domain, err)
			return status.Error(codes.Internal, "internal error")
		}
		// Audit the normalized value, same reasoning as AddServerDomain above.
		s.recordAudit(ctx, r.Id, "domain.remove", domain)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return s.domainList(ctx, srv)
}

// ListServerDomains returns the domains claimed for a server the caller owns,
// plus the setup targets (Correction 2). Read-only — no plan/email/limit
// gate, ownership only. Also the RPC the "staff" role may reach for this
// feature (see staffReadable in staff.go): a support agent needs to see what
// a customer configured without gaining any write access.
func (s *Service) ListServerDomains(ctx context.Context, r *pb.ListServerDomainsRequest) (*pb.ServerDomainList, error) {
	srv, err := s.ownServer(ctx, r.Id)
	if err != nil {
		return nil, err
	}
	return s.domainList(ctx, srv)
}
