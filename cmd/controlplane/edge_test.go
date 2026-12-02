package main

import (
	"errors"
	"testing"
	"time"

	clusterv1 "mchost/internal/genpb/cluster/v1"
	"mchost/internal/lifecycle"
	"mchost/internal/proxy"
)

func TestSessionCounterSnapshotOmitsZero(t *testing.T) {
	c := newSessionCounter()
	c.Track("a", +1)
	c.Track("a", +1)
	c.Track("b", +1)
	c.Track("b", -1) // b back to zero → omitted

	snap := c.Snapshot()
	if snap["a"] != 2 {
		t.Fatalf("a: want 2, got %d", snap["a"])
	}
	if _, ok := snap["b"]; ok {
		t.Fatalf("b at zero must be omitted, got %v", snap)
	}
}

func TestSessionCounterNeverNegative(t *testing.T) {
	c := newSessionCounter()
	c.Track("a", -1) // spurious -1
	if len(c.Snapshot()) != 0 {
		t.Fatal("negative must clamp to zero/omit")
	}
}

// The per-IP cold-wake limiter allows up to max within the window, then blocks
// that IP — while leaving other IPs unaffected (per-IP keying prevents an abuser
// from denying a victim's own wake). ADR-0033 layer B.
func TestWakeLimiterBlocksAfterMaxPerIP(t *testing.T) {
	l := newWakeLimiter(3, time.Minute)
	for i := 0; i < 3; i++ {
		if !l.allow("1.2.3.4") {
			t.Fatalf("attempt %d should be allowed (under max)", i+1)
		}
	}
	if l.allow("1.2.3.4") {
		t.Fatal("4th cold wake from same IP within window must be blocked")
	}
	if !l.allow("5.6.7.8") {
		t.Fatal("a different IP must not be affected by another IP's budget")
	}
}

// max<=0 disables the limiter (allow everything) — the config escape hatch.
func TestWakeLimiterDisabledAllowsAll(t *testing.T) {
	l := newWakeLimiter(0, time.Minute)
	for i := 0; i < 100; i++ {
		if !l.allow("1.2.3.4") {
			t.Fatal("disabled limiter must allow everything")
		}
	}
}

// reasonToSentinel is the reverse of internal/edgesvc's denyReasonForErr: it
// turns EnsureResponse.deny_reason back into the lifecycle sentinel so
// internal/proxy's errors.Is switch recognizes it on the edge-routed path
// (see ensure() in edge.go). Every reason edgesvc can emit must round-trip.
func TestReasonToSentinelRoundTrip(t *testing.T) {
	cases := []struct {
		reason string
		want   error
	}{
		{"latched", lifecycle.ErrStartFailedLatched},
		{"cooldown", lifecycle.ErrStartCoolingDown},
		{"balance", lifecycle.ErrInsufficientBalance},
		{"email", lifecycle.ErrEmailNotVerified},
		{"quota", lifecycle.ErrOverQuota},
		{"capacity", lifecycle.ErrNodeAtCapacity},
		{"free_grant", lifecycle.ErrFreeGrantExhausted},
		{"free_pool", lifecycle.ErrFreePoolBusy},
		{"spend_cap", lifecycle.ErrSpendCapReached},
		{"wake_off", lifecycle.ErrWakeOnJoinDisabled},
	}
	for _, tc := range cases {
		t.Run(tc.reason, func(t *testing.T) {
			got := reasonToSentinel(tc.reason)
			if !errors.Is(got, tc.want) {
				t.Fatalf("reasonToSentinel(%q) = %v, want %v", tc.reason, got, tc.want)
			}
		})
	}
}

// B19: the data-plane now also reports a frozen account and a node below its
// disk floor (edgesvc.denyReasonForErr); without the reverse map they would
// land in the generic "Try again shortly" kick that the whole batch removes.
func TestReasonToSentinelFrozenAndLowDisk(t *testing.T) {
	if got := reasonToSentinel("frozen"); !errors.Is(got, lifecycle.ErrAccountFrozen) {
		t.Fatalf("reasonToSentinel(frozen) = %v, want ErrAccountFrozen", got)
	}
	if got := reasonToSentinel("low_disk"); !errors.Is(got, lifecycle.ErrNodeLowOnDisk) {
		t.Fatalf("reasonToSentinel(low_disk) = %v, want ErrNodeLowOnDisk", got)
	}
}

// An unrecognized reason string (forward-compat: a newer data-plane speaking a
// reason this edge binary predates) must NOT silently succeed — it must return
// some non-nil error so ensure() doesn't dial an empty addr.
func TestReasonToSentinelUnknownReasonIsNonNilError(t *testing.T) {
	if err := reasonToSentinel("some_future_reason"); err == nil {
		t.Fatal("unknown reason must not map to a nil error")
	}
}

// TestTargetFromResolveResponseWireSecretGate proves the edge process's
// ResolveResponse -> proxy.Target conversion carries ForwardingSecret ONLY
// when wireSecret is true (the resolveID/port-routed caller) — resolve
// (hostname) must pass false and get nil back even if a (buggy/adversarial)
// data-plane sent a non-empty secret on that response. Defense in depth for
// server-networks phase 1c: forwarded sessions only ever verify through the
// port-routed path.
func TestTargetFromResolveResponseWireSecretGate(t *testing.T) {
	resp := &clusterv1.ResolveResponse{
		Found: true, ServerId: "a", Motd: "hi", MaxPlayers: 20,
		ForwardingSecret: []byte("s3cr3t-32-chars-alnum-token-here"),
	}
	if got := targetFromResolveResponse(resp, true); string(got.ForwardingSecret) != "s3cr3t-32-chars-alnum-token-here" {
		t.Fatalf("wireSecret=true: ForwardingSecret = %q, want the response's secret", got.ForwardingSecret)
	}
	if got := targetFromResolveResponse(resp, false); got.ForwardingSecret != nil {
		t.Fatalf("wireSecret=false: ForwardingSecret = %q, want nil", got.ForwardingSecret)
	}
}

// TestTargetFromResolveResponseCarriesOtherFields proves the conversion still
// carries the pre-existing fields (regression check alongside the new secret
// gate above).
func TestTargetFromResolveResponseCarriesOtherFields(t *testing.T) {
	resp := &clusterv1.ResolveResponse{
		ServerId: "a", Motd: "hi", MaxPlayers: 20, WakeBlocked: true, LimboCapable: true,
	}
	got := targetFromResolveResponse(resp, false)
	if got.ID != "a" || got.MOTD != "hi" || got.MaxPlayers != 20 || !got.WakeBlocked || !got.LimboOK {
		t.Fatalf("unexpected target: %+v", got)
	}
}

// B19: the edge used to collapse "no such server" and "the node didn't answer"
// into one silent close. They now read differently to the player, so the
// mapping from the EdgeService outcome is pinned: Found=false (unknown host,
// deleted server, private network member — the data-plane answers all three
// the same way) is proxy.ErrNoServer; an RPC failure stays an error that is
// NOT ErrNoServer.
func TestResolvedTargetNoServerVersusLookupFailure(t *testing.T) {
	if _, err := resolvedTarget(&clusterv1.ResolveResponse{Found: false}, nil, false); !errors.Is(err, proxy.ErrNoServer) {
		t.Fatalf("Found=false: err = %v, want proxy.ErrNoServer", err)
	}
	if _, err := resolvedTarget(nil, nil, false); !errors.Is(err, proxy.ErrNoServer) {
		t.Fatalf("nil response: err = %v, want proxy.ErrNoServer", err)
	}
	rpcErr := errors.New("rpc error: code = Unavailable desc = connection refused")
	_, err := resolvedTarget(nil, rpcErr, false)
	if err == nil || errors.Is(err, proxy.ErrNoServer) {
		t.Fatalf("RPC failure: err = %v, want a lookup error that is not ErrNoServer", err)
	}
	got, err := resolvedTarget(&clusterv1.ResolveResponse{Found: true, ServerId: "s1", MaxPlayers: 20, ForwardingSecret: []byte("x")}, nil, false)
	if err != nil || got.ID != "s1" || got.MaxPlayers != 20 {
		t.Fatalf("found: got %+v, %v", got, err)
	}
	if got.ForwardingSecret != nil {
		t.Fatal("wireSecret=false must still strip the forwarding secret")
	}
}

func TestTargetFromResolveResponseCopiesFavicon(t *testing.T) {
	resp := &clusterv1.ResolveResponse{Found: true, ServerId: "s1", FaviconPng: []byte{1, 2, 3}}
	if got := targetFromResolveResponse(resp, false); string(got.FaviconPNG) != "\x01\x02\x03" {
		t.Fatalf("FaviconPNG = %v", got.FaviconPNG)
	}
}
