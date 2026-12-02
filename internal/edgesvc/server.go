// Package edgesvc implements the loopback EdgeService that the standalone edge
// proxy calls to resolve hostnames, wake servers, and report live sessions.
// The data-plane process (control on NA, agent on EU) serves it; the edge is
// its only client. Splitting the proxy into its own process lets control/agent
// redeploy without severing live player TCP sessions.
package edgesvc

import (
	"context"
	"errors"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	clusterv1 "mchost/internal/genpb/cluster/v1"
	"mchost/internal/lifecycle"
)

// Resolved is a hostname lookup result for the edge proxy.
type Resolved struct {
	ID                string
	MOTD              string
	MaxPlayers        int
	Addr              string // live backend addr; "" when not running
	Running           bool
	ProxyProtoCapable bool
	WakeBlocked       bool // join must not wake right now (wake_on_join off + not running/starting)
	LimboCapable      bool // backend can host a limbo wait (paper-family/vanilla >= 1.20.5)
	// ForwardingSecret is the network's proxy's Velocity modern-forwarding
	// secret, for a network-member backend (server-networks phase 1c). Set
	// ONLY by a ResolveID-backed lookup — implementations must leave it nil
	// for ResolveHost, since forwarded sessions only exist through the
	// port-routed path (a private network member never resolves by hostname
	// at all, 1b). Server.Resolve additionally strips it defensively (see
	// below) so this invariant holds even if a Resolver implementation gets
	// it wrong. nil also means "not a network member" or "secret
	// unavailable right now" — never a resolve failure (fail-open).
	ForwardingSecret []byte
	// FaviconPNG is the server's on-disk server-icon.png for the synthetic
	// sleep ping (ADR-0080); nil for a running server, a server whose data
	// lives on another node, or no usable icon.
	FaviconPNG []byte
}

// PortBinding is one node-local port->server_id mapping the edge should
// listen for (server-networks phase 1b, ADR-0050): a network member gets a
// dedicated node-local Velocity edge port on attach, and the edge needs to
// know which server id each open port maps to.
type PortBinding struct {
	Port     int
	ServerID string
	// Public marks an external-backend port (an external proxy on another
	// host dials this directly): the edge must bind it on 0.0.0.0 rather
	// than its usual loopback+docker0 set (internal/proxy.PortBinding.Public
	// carries this the rest of the way). False for a network-member port.
	Public bool
}

// Resolver maps a player-facing hostname to its server record, and separately
// serves the port-routed lookup path (server-networks phase 1b).
type Resolver interface {
	ResolveHost(host string) (Resolved, bool)
	// ResolveID looks up a server record by id — the port-routed counterpart
	// to ResolveHost. Deliberately does NOT gate on PublicJoinDisabled: a
	// private network member is hidden only from the public hostname path
	// (ADR-0050 п.4); a connection arriving on the server's own dedicated
	// allocated network port has, by construction, already gone through the
	// network's join surface, so filtering it here would break the very
	// port-routing this method exists to serve. Implementations (registry.Cache
	// on control, clustersvc.AgentStore on agent) must not add that filter.
	ResolveID(id string) (Resolved, bool)
	// NetworkPortBindings returns every node-local port->server_id mapping
	// this node currently holds, so the edge can open a listener per attached
	// network member.
	NetworkPortBindings() []PortBinding
}

// Waker wakes a server (blocking until ready) and records a wake grace so idle
// can't immediately hibernate it before the first session snapshot.
type Waker interface {
	EnsureRunning(ctx context.Context, id string) (string, error)
	Wake(id string)
}

// SessionSink receives live-session signals from the edge: absolute counts
// (ReportSessions) and, for a join to an already-running server, a login notice
// (EnsureRunning).
type SessionSink interface {
	ApplySnapshot(counts map[string]int)
	// NoteLogin: a login to an already-RUNNING server began. A login is not a
	// player (ADR-0036): the sink may briefly hold an expiring idle countdown
	// for it, never reset it (idle.Monitor.NoteLogin).
	NoteLogin(id string)
}

// Server implements clusterv1.EdgeServiceServer.
type Server struct {
	clusterv1.UnimplementedEdgeServiceServer
	r Resolver
	w Waker
	s SessionSink
}

// NewServer returns a Server wired to the given resolver, waker, and sink.
func NewServer(r Resolver, w Waker, s SessionSink) *Server {
	return &Server{r: r, w: w, s: s}
}

// Resolve looks up the server record for the given hostname.
// Returns Found=false (nil error) when the hostname is unknown.
func (s *Server) Resolve(_ context.Context, req *clusterv1.ResolveRequest) (*clusterv1.ResolveResponse, error) {
	rec, ok := s.r.ResolveHost(req.Hostname)
	if !ok {
		return &clusterv1.ResolveResponse{Found: false}, nil
	}
	resp := resolvedToProto(rec)
	// Defense in depth (server-networks phase 1c): the hostname path must
	// NEVER carry a forwarding secret — forwarded sessions only exist
	// through the port-routed ResolveByID path (a private network member
	// doesn't resolve by hostname at all, 1b). The Resolver contract already
	// says ResolveHost must leave Resolved.ForwardingSecret nil; this strip
	// makes the guarantee hold at the RPC boundary too, even if some future
	// Resolver implementation gets that wrong.
	resp.ForwardingSecret = nil
	return resp, nil
}

// ResolveByID looks up the server record for the given server id — the
// port-routed counterpart to Resolve (hostname). Deliberately does NOT filter
// on privacy: see Resolver.ResolveID's doc comment for why a private network
// member must still resolve here.
func (s *Server) ResolveByID(_ context.Context, req *clusterv1.ResolveByIDRequest) (*clusterv1.ResolveResponse, error) {
	rec, ok := s.r.ResolveID(req.ServerId)
	if !ok {
		return &clusterv1.ResolveResponse{Found: false}, nil
	}
	return resolvedToProto(rec), nil
}

// resolvedToProto converts a found Resolved record to the wire response.
// Shared by Resolve and ResolveByID — both surface the identical field set,
// they differ only in how the record was looked up.
func resolvedToProto(rec Resolved) *clusterv1.ResolveResponse {
	return &clusterv1.ResolveResponse{
		Found:             true,
		ServerId:          rec.ID,
		Motd:              rec.MOTD,
		MaxPlayers:        int32(rec.MaxPlayers),
		Addr:              rec.Addr,
		Running:           rec.Running,
		ProxyProtoCapable: rec.ProxyProtoCapable,
		WakeBlocked:       rec.WakeBlocked,
		LimboCapable:      rec.LimboCapable,
		ForwardingSecret:  rec.ForwardingSecret,
		FaviconPng:        rec.FaviconPNG,
	}
}

// NetworkPorts returns the node-local port->server_id bindings this node
// currently holds (server-networks phase 1b, ADR-0050).
func (s *Server) NetworkPorts(_ context.Context, _ *clusterv1.NetworkPortsRequest) (*clusterv1.NetworkPortsResponse, error) {
	bindings := s.r.NetworkPortBindings()
	out := make([]*clusterv1.NetworkPortBinding, 0, len(bindings))
	for _, b := range bindings {
		out = append(out, &clusterv1.NetworkPortBinding{Port: int32(b.Port), ServerId: b.ServerID, Public: b.Public})
	}
	return &clusterv1.NetworkPortsResponse{Bindings: out}, nil
}

// EnsureRunning calls Wake first (grace window before blocking wake so a racing
// snapshot can't hibernate the server), then EnsureRunning on the Waker — but
// only for a COLD wake: the server is not RUNNING, or the resolver doesn't know
// it (fail toward the grace). A join to a server that is already up gets no
// grace and no idle reset. The edge calls EnsureRunning on every login, so
// granting the grace here let one login attempt per idle timeout keep a metered
// server awake and billing with no player on it, even with wake-on-join off
// (wake-01). Such a login is only noted to the SessionSink, whose hold on an
// expiring countdown is bounded.
//
// A KNOWN wake-denial sentinel (see denyReasonForErr) is surfaced as a
// SUCCESSFUL response carrying deny_reason (addr empty) rather than an RPC
// error — this lets the caller (cmd/controlplane/edge.go ensure()) reverse-map
// it back to the same lifecycle sentinel, so internal/proxy's errors.Is
// error-switch produces the honest player-facing text on the edge-routed path
// too (previously always lost to the generic Unavailable flatten below).
// Any other/unknown error keeps today's behavior: flattened to codes.Unavailable.
func (s *Server) EnsureRunning(ctx context.Context, req *clusterv1.EnsureRequest) (*clusterv1.EnsureResponse, error) {
	if rec, ok := s.r.ResolveID(req.ServerId); ok && rec.Running {
		s.s.NoteLogin(req.ServerId)
	} else {
		// Grant the grace window first so a snapshot racing the wake can't hibernate.
		s.w.Wake(req.ServerId)
	}
	addr, err := s.w.EnsureRunning(ctx, req.ServerId)
	if err != nil {
		if reason := denyReasonForErr(err); reason != "" {
			return &clusterv1.EnsureResponse{DenyReason: reason}, nil
		}
		return nil, status.Errorf(codes.Unavailable, "ensure running %s: %v", req.ServerId, err)
	}
	return &clusterv1.EnsureResponse{Addr: addr}, nil
}

// denyReasonForErr maps a known lifecycle wake-denial sentinel to its
// versioned reason string (EnsureResponse.deny_reason; see cluster.proto).
// Unknown or wrapped-but-unrecognized errors return "" so the caller keeps
// the existing generic Unavailable flatten. Deliberately closed list — add a
// case here (and to the proto comment + edge.go's reverse map) when a new
// wake-denial sentinel is introduced.
func denyReasonForErr(err error) string {
	switch {
	case errors.Is(err, lifecycle.ErrStartFailedLatched):
		return "latched"
	case errors.Is(err, lifecycle.ErrStartCoolingDown):
		return "cooldown"
	case errors.Is(err, lifecycle.ErrInsufficientBalance):
		return "balance"
	case errors.Is(err, lifecycle.ErrEmailNotVerified):
		return "email"
	case errors.Is(err, lifecycle.ErrOverQuota):
		return "quota"
	case errors.Is(err, lifecycle.ErrNodeAtCapacity):
		return "capacity"
	case errors.Is(err, lifecycle.ErrFreeGrantExhausted):
		return "free_grant"
	case errors.Is(err, lifecycle.ErrFreePoolBusy):
		return "free_pool"
	case errors.Is(err, lifecycle.ErrSpendCapReached):
		return "spend_cap"
	case errors.Is(err, lifecycle.ErrWakeOnJoinDisabled):
		return "wake_off"
	case errors.Is(err, lifecycle.ErrServerMoving):
		return "moving"
	// frozen and low_disk (B19) are not yet in cluster.proto's deny_reason
	// comment: that comment-only proto change is deferred so this batch does
	// not regenerate genpb. The wire field is a free string; an edge that
	// predates these two maps them to its generic kick, exactly what both
	// errors produced before (flattened Unavailable) — no regression.
	case errors.Is(err, lifecycle.ErrAccountFrozen):
		return "frozen"
	case errors.Is(err, lifecycle.ErrNodeLowOnDisk):
		return "low_disk"
	default:
		return ""
	}
}

// ReportSessions converts the int32 wire counts to int and feeds the SessionSink.
func (s *Server) ReportSessions(_ context.Context, req *clusterv1.ReportSessionsRequest) (*clusterv1.Empty, error) {
	counts := make(map[string]int, len(req.Counts))
	for id, n := range req.Counts {
		counts[id] = int(n)
	}
	s.s.ApplySnapshot(counts)
	return &clusterv1.Empty{}, nil
}
