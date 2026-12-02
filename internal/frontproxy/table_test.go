package frontproxy

import (
	"context"
	"errors"
	"testing"
)

func TestRouteTableSetLookupReplace(t *testing.T) {
	tb := NewRouteTable()
	if _, ok := tb.Lookup("a"); ok {
		t.Fatal("empty table should miss")
	}
	tb.Set(map[string]string{"a.eu": "1.1.1.1:25575", "b.eu": "2.2.2.2:25575"})
	if addr, ok := tb.Lookup("a.eu"); !ok || addr != "1.1.1.1:25575" {
		t.Fatalf("lookup a.eu = %q,%v", addr, ok)
	}
	// Replace atomically; b.eu gone, c.eu added.
	tb.Set(map[string]string{"c.eu": "3.3.3.3:25575"})
	if _, ok := tb.Lookup("b.eu"); ok {
		t.Fatal("b.eu should be gone after replace")
	}
	if addr, _ := tb.Lookup("c.eu"); addr != "3.3.3.3:25575" {
		t.Fatalf("c.eu = %q", addr)
	}
}

// wake-02 (verifier's correction): Lookup was a bare map read — case-sensitive
// and blind to the trailing dot an SRV join sends. It now routes by
// protocol.RoutingHost on both sides, like the node edge.
func TestRouteTableLookupUsesRoutingHost(t *testing.T) {
	tb := NewRouteTable()
	tb.Set(map[string]string{"Srv.EU.truetick.gg": "1.1.1.1:25575"})
	for _, h := range []string{"srv.eu.truetick.gg", "SRV.eu.truetick.gg", "srv.eu.truetick.gg.", "srv.eu.truetick.gg\x00FML3\x00"} {
		if addr, ok := tb.Lookup(h); !ok || addr != "1.1.1.1:25575" {
			t.Errorf("Lookup(%q) = %q,%v, want the route", h, addr, ok)
		}
	}
}

// An empty table that never loaded is not a table that says "no such host":
// until the first successful fetch, a miss means we don't know yet.
func TestRouteTableLoaded(t *testing.T) {
	tb := NewRouteTable()
	if tb.Loaded() {
		t.Fatal("a fresh table must not report loaded")
	}
	if err := tb.Refresh(context.Background(), func(_ context.Context) (map[string]string, error) {
		return nil, errors.New("control unreachable")
	}); err == nil {
		t.Fatal("expected refresh error")
	}
	if tb.Loaded() {
		t.Fatal("a failed first fetch must not mark the table loaded")
	}
	tb.Set(map[string]string{})
	if !tb.Loaded() {
		t.Fatal("a successful load — even of zero routes — must mark the table loaded")
	}
}

func TestRouteTableRefresh(t *testing.T) {
	tb := NewRouteTable()
	fetch := func(_ context.Context) (map[string]string, error) {
		return map[string]string{"x.eu": "9.9.9.9:25575"}, nil
	}
	if err := tb.Refresh(context.Background(), fetch); err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	if addr, ok := tb.Lookup("x.eu"); !ok || addr != "9.9.9.9:25575" {
		t.Fatalf("after refresh x.eu = %q,%v", addr, ok)
	}
	// Fetch error → table unchanged, error returned.
	prev, _ := tb.Lookup("x.eu")
	if err := tb.Refresh(context.Background(), func(_ context.Context) (map[string]string, error) {
		return nil, errors.New("boom")
	}); err == nil {
		t.Fatal("expected refresh error")
	}
	if addr, _ := tb.Lookup("x.eu"); addr != prev {
		t.Fatal("table must be unchanged on fetch error")
	}
}
