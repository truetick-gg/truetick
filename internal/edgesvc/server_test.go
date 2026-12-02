package edgesvc

import (
	"context"
	"errors"
	"fmt"
	"testing"

	clusterv1 "mchost/internal/genpb/cluster/v1"
	"mchost/internal/lifecycle"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type fakeResolver struct {
	res   map[string]Resolved // by hostname
	byID  map[string]Resolved // by server id
	ports []PortBinding
}

func (f fakeResolver) ResolveHost(h string) (Resolved, bool) { r, ok := f.res[h]; return r, ok }
func (f fakeResolver) ResolveID(id string) (Resolved, bool)  { r, ok := f.byID[id]; return r, ok }
func (f fakeResolver) NetworkPortBindings() []PortBinding    { return f.ports }

type fakeWaker struct {
	addr   string
	err    error
	woken  []string
	ensure []string
	calls  []string // "wake:<id>" / "ensure:<id>" in call order
}

func (f *fakeWaker) EnsureRunning(_ context.Context, id string) (string, error) {
	f.ensure = append(f.ensure, id)
	f.calls = append(f.calls, "ensure:"+id)
	return f.addr, f.err
}
func (f *fakeWaker) Wake(id string) {
	f.woken = append(f.woken, id)
	f.calls = append(f.calls, "wake:"+id)
}

type fakeSink struct {
	last   map[string]int
	logins []string
}

func (f *fakeSink) ApplySnapshot(c map[string]int) { f.last = c }
func (f *fakeSink) NoteLogin(id string)            { f.logins = append(f.logins, id) }

func TestResolveReturnsRecord(t *testing.T) {
	r := fakeResolver{res: map[string]Resolved{
		"a.truetick.gg": {ID: "a", MOTD: "hi", MaxPlayers: 20, Addr: "127.0.0.1:25601", Running: true, ProxyProtoCapable: true, LimboCapable: true},
	}}
	s := NewServer(r, &fakeWaker{}, &fakeSink{})
	resp, err := s.Resolve(context.Background(), &clusterv1.ResolveRequest{Hostname: "a.truetick.gg"})
	if err != nil {
		t.Fatal(err)
	}
	if !resp.Found || resp.ServerId != "a" || resp.Addr != "127.0.0.1:25601" || !resp.Running || !resp.ProxyProtoCapable || !resp.LimboCapable {
		t.Fatalf("unexpected resolve resp: %+v", resp)
	}
}

func TestResolveReturnsWakeBlocked(t *testing.T) {
	r := fakeResolver{res: map[string]Resolved{
		"a.truetick.gg": {ID: "a", MOTD: "hi", MaxPlayers: 20, Addr: "127.0.0.1:25601", Running: true, ProxyProtoCapable: true, WakeBlocked: true},
	}}
	s := NewServer(r, &fakeWaker{}, &fakeSink{})
	resp, err := s.Resolve(context.Background(), &clusterv1.ResolveRequest{Hostname: "a.truetick.gg"})
	if err != nil {
		t.Fatal(err)
	}
	if !resp.WakeBlocked {
		t.Fatalf("expected WakeBlocked=true in response, got %+v", resp)
	}
}

func TestResolveNotFound(t *testing.T) {
	s := NewServer(fakeResolver{res: map[string]Resolved{}}, &fakeWaker{}, &fakeSink{})
	resp, _ := s.Resolve(context.Background(), &clusterv1.ResolveRequest{Hostname: "x"})
	if resp.Found {
		t.Fatal("expected not found")
	}
}

func TestEnsureRunningWakesAndReturnsAddr(t *testing.T) {
	w := &fakeWaker{addr: "127.0.0.1:25601"}
	s := NewServer(fakeResolver{}, w, &fakeSink{})
	resp, err := s.EnsureRunning(context.Background(), &clusterv1.EnsureRequest{ServerId: "a"})
	if err != nil || resp.Addr != "127.0.0.1:25601" {
		t.Fatalf("ensure: resp=%+v err=%v", resp, err)
	}
	if len(w.woken) != 1 || w.woken[0] != "a" {
		t.Fatalf("expected Wake(a) grace, got %v", w.woken)
	}
}

func TestEnsureRunningErrorPropagates(t *testing.T) {
	w := &fakeWaker{err: errors.New("boom")}
	s := NewServer(fakeResolver{}, w, &fakeSink{})
	resp, err := s.EnsureRunning(context.Background(), &clusterv1.EnsureRequest{ServerId: "a"})
	if err == nil {
		t.Fatal("expected error")
	}
	if resp != nil {
		t.Fatalf("expected nil response on unknown error, got %+v", resp)
	}
	if status.Code(err) != codes.Unavailable {
		t.Fatalf("expected codes.Unavailable for an unmapped error, got %v", status.Code(err))
	}
}

// Known lifecycle wake-denial sentinels must round-trip through EnsureResponse
// as a SUCCESSFUL response (addr empty) carrying the versioned deny_reason
// string, instead of being flattened into a generic Unavailable — this is
// what lets internal/proxy's errors.Is switch recognize the reason again on
// the edge-routed path (previously lost, see cmd/controlplane/edge.go ensure()).
func TestEnsureRunningKnownSentinelReturnsDenyReason(t *testing.T) {
	cases := []struct {
		name   string
		err    error
		reason string
	}{
		{"latched", lifecycle.ErrStartFailedLatched, "latched"},
		{"cooldown", lifecycle.ErrStartCoolingDown, "cooldown"},
		{"balance", lifecycle.ErrInsufficientBalance, "balance"},
		{"email", lifecycle.ErrEmailNotVerified, "email"},
		{"quota", lifecycle.ErrOverQuota, "quota"},
		{"capacity", lifecycle.ErrNodeAtCapacity, "capacity"},
		{"free_grant", lifecycle.ErrFreeGrantExhausted, "free_grant"},
		{"free_pool", lifecycle.ErrFreePoolBusy, "free_pool"},
		{"spend_cap", lifecycle.ErrSpendCapReached, "spend_cap"},
		{"wake_off", lifecycle.ErrWakeOnJoinDisabled, "wake_off"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := &fakeWaker{err: tc.err}
			s := NewServer(fakeResolver{}, w, &fakeSink{})
			resp, err := s.EnsureRunning(context.Background(), &clusterv1.EnsureRequest{ServerId: "a"})
			if err != nil {
				t.Fatalf("expected a successful response carrying deny_reason, got err=%v", err)
			}
			if resp.DenyReason != tc.reason {
				t.Fatalf("DenyReason = %q, want %q", resp.DenyReason, tc.reason)
			}
			if resp.Addr != "" {
				t.Fatalf("Addr must be empty on a denied wake, got %q", resp.Addr)
			}
		})
	}
}

// B19: a frozen account and a node below its disk floor are known refusals
// too. Flattened to Unavailable they reached the player as "Try again
// shortly", which is false for a suspended account and says nothing true
// about a full disk. The agent wraps its PreStart refusal
// ("pre-start %q: %w"), so the wrap must still map.
func TestEnsureRunningFrozenAndLowDiskReturnDenyReason(t *testing.T) {
	cases := []struct {
		name   string
		err    error
		reason string
	}{
		{"frozen", lifecycle.ErrAccountFrozen, "frozen"},
		{"frozen via agent PreStart", fmt.Errorf("pre-start %q: %w", "a", lifecycle.ErrAccountFrozen), "frozen"},
		{"low_disk", lifecycle.ErrNodeLowOnDisk, "low_disk"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := NewServer(fakeResolver{}, &fakeWaker{err: tc.err}, &fakeSink{})
			resp, err := s.EnsureRunning(context.Background(), &clusterv1.EnsureRequest{ServerId: "a"})
			if err != nil {
				t.Fatalf("expected a successful response carrying deny_reason, got err=%v", err)
			}
			if resp.DenyReason != tc.reason {
				t.Fatalf("DenyReason = %q, want %q", resp.DenyReason, tc.reason)
			}
		})
	}
}

// Backward-compat: nil error (success) must still return addr with an empty
// deny_reason — no behavior change for the happy path.
func TestEnsureRunningSuccessHasEmptyDenyReason(t *testing.T) {
	w := &fakeWaker{addr: "127.0.0.1:25601"}
	s := NewServer(fakeResolver{}, w, &fakeSink{})
	resp, err := s.EnsureRunning(context.Background(), &clusterv1.EnsureRequest{ServerId: "a"})
	if err != nil {
		t.Fatal(err)
	}
	if resp.DenyReason != "" {
		t.Fatalf("expected empty DenyReason on success, got %q", resp.DenyReason)
	}
	if resp.Addr != "127.0.0.1:25601" {
		t.Fatalf("Addr = %q, want 127.0.0.1:25601", resp.Addr)
	}
}

func TestReportSessionsFeedsSink(t *testing.T) {
	sink := &fakeSink{}
	s := NewServer(fakeResolver{}, &fakeWaker{}, sink)
	_, err := s.ReportSessions(context.Background(), &clusterv1.ReportSessionsRequest{Counts: map[string]int32{"a": 3}})
	if err != nil {
		t.Fatal(err)
	}
	if sink.last["a"] != 3 {
		t.Fatalf("expected sink counts a=3, got %v", sink.last)
	}
}

// TestResolveByIDReturnsRecord mirrors TestResolveReturnsRecord: ResolveByID
// carries the same fields as Resolve, just keyed by server id instead of
// hostname (server-networks phase 1b port-routed path).
func TestResolveByIDReturnsRecord(t *testing.T) {
	r := fakeResolver{byID: map[string]Resolved{
		"a": {ID: "a", MOTD: "hi", MaxPlayers: 20, Addr: "127.0.0.1:31000", Running: true, ProxyProtoCapable: true, LimboCapable: true},
	}}
	s := NewServer(r, &fakeWaker{}, &fakeSink{})
	resp, err := s.ResolveByID(context.Background(), &clusterv1.ResolveByIDRequest{ServerId: "a"})
	if err != nil {
		t.Fatal(err)
	}
	if !resp.Found || resp.ServerId != "a" || resp.Addr != "127.0.0.1:31000" || !resp.Running || !resp.ProxyProtoCapable || !resp.LimboCapable {
		t.Fatalf("unexpected resolveByID resp: %+v", resp)
	}
}

func TestResolveByIDNotFound(t *testing.T) {
	s := NewServer(fakeResolver{byID: map[string]Resolved{}}, &fakeWaker{}, &fakeSink{})
	resp, err := s.ResolveByID(context.Background(), &clusterv1.ResolveByIDRequest{ServerId: "missing"})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Found {
		t.Fatal("expected not found")
	}
}

// TestResolveByIDDoesNotGateOnPrivacy proves the edge's ResolveByID RPC
// forwards straight to Resolver.ResolveID with no privacy filtering of its
// own. The fake resolver below stands in for what registry.Cache.Resolve /
// clustersvc.AgentStore.ResolveByHost do for a private network member
// (PublicJoinDisabled=true, ADR-0050 п.4): its hostname deliberately resolves
// to nothing (`res` is empty), yet the SAME server's id must still resolve —
// a join arriving on the server's dedicated allocated network port has
// already gone through the network's own join surface, not the public
// hostname path that privacy gates (see Resolver.ResolveID's doc comment).
func TestResolveByIDDoesNotGateOnPrivacy(t *testing.T) {
	r := fakeResolver{
		res: map[string]Resolved{}, // hostname path: nothing resolves (stands in for a private backend)
		byID: map[string]Resolved{
			"priv": {ID: "priv", MOTD: "shh", MaxPlayers: 10, Addr: "127.0.0.1:31000", Running: true},
		},
	}
	s := NewServer(r, &fakeWaker{}, &fakeSink{})
	// Regression check: the hostname path indeed refuses (mirrors the private
	// backend behavior this test is modeling).
	if _, ok := r.ResolveHost("priv.truetick.gg"); ok {
		t.Fatal("test setup: hostname path must not resolve the private backend")
	}
	resp, err := s.ResolveByID(context.Background(), &clusterv1.ResolveByIDRequest{ServerId: "priv"})
	if err != nil {
		t.Fatal(err)
	}
	if !resp.Found || resp.ServerId != "priv" || resp.Addr != "127.0.0.1:31000" {
		t.Fatalf("expected private backend to resolve by id, got %+v", resp)
	}
}

// TestNetworkPortsReturnsBindings proves NetworkPorts forwards the resolver's
// port->server_id bindings onto the wire unchanged.
func TestNetworkPortsReturnsBindings(t *testing.T) {
	r := fakeResolver{ports: []PortBinding{
		{Port: 31000, ServerID: "a"},
		{Port: 31001, ServerID: "b"},
	}}
	s := NewServer(r, &fakeWaker{}, &fakeSink{})
	resp, err := s.NetworkPorts(context.Background(), &clusterv1.NetworkPortsRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.Bindings) != 2 {
		t.Fatalf("expected 2 bindings, got %d: %+v", len(resp.Bindings), resp.Bindings)
	}
	got := map[int32]string{}
	for _, b := range resp.Bindings {
		got[b.Port] = b.ServerId
	}
	if got[31000] != "a" || got[31001] != "b" {
		t.Fatalf("unexpected bindings map: %+v", got)
	}
}

// TestResolveByIDCarriesForwardingSecret proves ResolveByID forwards
// Resolved.ForwardingSecret onto the wire unchanged (server-networks phase
// 1c) — the port-routed path is the only one the limbo forwarding-handshake
// verification needs it on.
func TestResolveByIDCarriesForwardingSecret(t *testing.T) {
	r := fakeResolver{byID: map[string]Resolved{
		"a": {ID: "a", ForwardingSecret: []byte("s3cr3t-32-chars-alnum-token-here")},
	}}
	s := NewServer(r, &fakeWaker{}, &fakeSink{})
	resp, err := s.ResolveByID(context.Background(), &clusterv1.ResolveByIDRequest{ServerId: "a"})
	if err != nil {
		t.Fatal(err)
	}
	if string(resp.ForwardingSecret) != "s3cr3t-32-chars-alnum-token-here" {
		t.Fatalf("ForwardingSecret = %q, want the resolver's secret", resp.ForwardingSecret)
	}
}

// TestResolveNeverCarriesForwardingSecret proves the hostname path (Resolve)
// strips ForwardingSecret even if a (buggy/adversarial) Resolver implementation
// sets it on the ResolveHost result — defense in depth for the invariant that
// forwarded sessions only ever verify through the port-routed ResolveByID
// path (server-networks phase 1c).
func TestResolveNeverCarriesForwardingSecret(t *testing.T) {
	r := fakeResolver{res: map[string]Resolved{
		"a.truetick.gg": {ID: "a", ForwardingSecret: []byte("should-never-leave-this-process")},
	}}
	s := NewServer(r, &fakeWaker{}, &fakeSink{})
	resp, err := s.Resolve(context.Background(), &clusterv1.ResolveRequest{Hostname: "a.truetick.gg"})
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.ForwardingSecret) != 0 {
		t.Fatalf("Resolve (hostname path) must never carry a forwarding secret, got %q", resp.ForwardingSecret)
	}
}

// TestNetworkPortsEmpty proves an empty binding set round-trips as an empty
// (not nil-panicking) response.
func TestNetworkPortsEmpty(t *testing.T) {
	s := NewServer(fakeResolver{}, &fakeWaker{}, &fakeSink{})
	resp, err := s.NetworkPorts(context.Background(), &clusterv1.NetworkPortsRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.Bindings) != 0 {
		t.Fatalf("expected no bindings, got %+v", resp.Bindings)
	}
}

func TestResolveCarriesFavicon(t *testing.T) {
	icon := []byte{0x89, 'P', 'N', 'G'}
	r := fakeResolver{
		res:  map[string]Resolved{"a.truetick.gg": {ID: "a", FaviconPNG: icon}},
		byID: map[string]Resolved{"a": {ID: "a", FaviconPNG: icon}},
	}
	s := NewServer(r, &fakeWaker{}, &fakeSink{})
	resp, err := s.Resolve(context.Background(), &clusterv1.ResolveRequest{Hostname: "a.truetick.gg"})
	if err != nil || string(resp.FaviconPng) != string(icon) {
		t.Fatalf("Resolve favicon = %q, err %v", resp.GetFaviconPng(), err)
	}
	resp, err = s.ResolveByID(context.Background(), &clusterv1.ResolveByIDRequest{ServerId: "a"})
	if err != nil || string(resp.FaviconPng) != string(icon) {
		t.Fatalf("ResolveByID favicon = %q, err %v", resp.GetFaviconPng(), err)
	}
}

// wake-01: a join to a server that is already RUNNING gets no wake grace and no
// idle reset. Wake used to run on every EnsureRunning, and the edge calls it on
// every login, so one login attempt per idle timeout kept a metered server
// awake and billing with no player on it — even with wake-on-join switched off,
// the owner's way out. The login is only noted to the session sink, whose hold
// is bounded (idle.Monitor.NoteLogin).
func TestEnsureRunningOnRunningServerDoesNotWake(t *testing.T) {
	r := fakeResolver{byID: map[string]Resolved{"a": {ID: "a", Addr: "127.0.0.1:25601", Running: true}}}
	w := &fakeWaker{addr: "127.0.0.1:25601"}
	sink := &fakeSink{}
	s := NewServer(r, w, sink)
	resp, err := s.EnsureRunning(context.Background(), &clusterv1.EnsureRequest{ServerId: "a"})
	if err != nil || resp.Addr != "127.0.0.1:25601" {
		t.Fatalf("ensure: resp=%+v err=%v", resp, err)
	}
	if len(w.woken) != 0 {
		t.Fatalf("a join to a running server must not get the wake grace, got Wake(%v)", w.woken)
	}
	if len(w.ensure) != 1 || w.ensure[0] != "a" {
		t.Fatalf("EnsureRunning must still reach the waker (it returns the addr), got %v", w.ensure)
	}
	if len(sink.logins) != 1 || sink.logins[0] != "a" {
		t.Fatalf("a join to a running server must be noted as a login, got %v", sink.logins)
	}
}

// A cold wake keeps its grace, granted BEFORE the blocking EnsureRunning so a
// snapshot racing the boot can't hibernate the server; it is not a login to a
// running server, so it is not noted as one.
func TestEnsureRunningOnSleepingServerWakesBeforeEnsure(t *testing.T) {
	r := fakeResolver{byID: map[string]Resolved{"a": {ID: "a", Running: false}}}
	w := &fakeWaker{addr: "127.0.0.1:25601"}
	sink := &fakeSink{}
	s := NewServer(r, w, sink)
	if _, err := s.EnsureRunning(context.Background(), &clusterv1.EnsureRequest{ServerId: "a"}); err != nil {
		t.Fatal(err)
	}
	if len(w.calls) != 2 || w.calls[0] != "wake:a" || w.calls[1] != "ensure:a" {
		t.Fatalf("a sleeping server must get Wake before EnsureRunning, got %v", w.calls)
	}
	if len(sink.logins) != 0 {
		t.Fatalf("a cold wake must not be noted as a login, got %v", sink.logins)
	}
}
