package protocol

import "testing"

// A join through an SRV record carries the record's target in its FQDN form,
// trailing dot included ("oaksmp.truetick.gg."): Velocity and BungeeCord both
// strip that dot before routing for exactly this reason. Without the trim the
// edge asks for a hostname nobody registered and the player is refused.
func TestRoutingHostTrimsTrailingDot(t *testing.T) {
	if got := RoutingHost("oaksmp.truetick.gg."); got != "oaksmp.truetick.gg" {
		t.Fatalf("RoutingHost(%q) = %q, want %q", "oaksmp.truetick.gg.", got, "oaksmp.truetick.gg")
	}
}

func TestRoutingHostNormalizes(t *testing.T) {
	cases := []struct{ in, want string }{
		// DNS is case-insensitive; the client sends exactly what was typed.
		{"Oaksmp.TrueTick.gg", "oaksmp.truetick.gg"},
		// Case and the SRV dot together.
		{"Oaksmp.truetick.gg.", "oaksmp.truetick.gg"},
		// Forge/FML and legacy-forwarding tails ride after a NUL.
		{"a.host\x00FML3\x00", "a.host"},
		{"a.host.\x00FML3\x00", "a.host"},
		// Only ONE trailing dot is the FQDN marker; anything more is not a
		// name we would ever have registered, so it must not start matching.
		{"a.host..", "a.host."},
		{"", ""},
		{".", ""},
		// Already normalized: unchanged (idempotent).
		{"oaksmp.truetick.gg", "oaksmp.truetick.gg"},
	}
	for _, tc := range cases {
		if got := RoutingHost(tc.in); got != tc.want {
			t.Errorf("RoutingHost(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestIsIPLiteral(t *testing.T) {
	cases := []struct {
		host string
		want bool
	}{
		{"198.51.100.2", true},
		{"2001:db8::1", true},
		{"[2001:db8::1]", true},
		{"oaksmp.truetick.gg", false},
		{"1.2.3.4.example.com", false},
		{"localhost", false},
		{"", false},
	}
	for _, tc := range cases {
		if got := IsIPLiteral(tc.host); got != tc.want {
			t.Errorf("IsIPLiteral(%q) = %v, want %v", tc.host, got, tc.want)
		}
	}
}
