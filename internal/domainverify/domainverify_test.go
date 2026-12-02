package domainverify

import (
	"context"
	"net"
	"strings"
	"testing"
)

type fakeResolver struct {
	hosts map[string][]string
	cname map[string]string
	srv   map[string][]*net.SRV
	err   error
}

func (f fakeResolver) LookupHost(_ context.Context, host string) ([]string, error) {
	if f.err != nil {
		return nil, f.err
	}
	v, ok := f.hosts[host]
	if !ok {
		return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
	}
	return v, nil
}

func (f fakeResolver) LookupCNAME(_ context.Context, host string) (string, error) {
	if f.err != nil {
		return "", f.err
	}
	if v, ok := f.cname[host]; ok {
		return v, nil
	}
	return host + ".", nil // stdlib returns the name itself when there is no CNAME
}

func (f fakeResolver) LookupSRV(_ context.Context, _, _, name string) (string, []*net.SRV, error) {
	if f.err != nil {
		return "", nil, f.err
	}
	return "", f.srv[name], nil
}

func target() Target {
	return Target{Hostname: "oaksmp.truetick.gg", IPs: []string{"203.0.113.20", "198.51.100.10"}}
}

func TestVerify(t *testing.T) {
	cases := []struct {
		name     string
		domain   string
		res      fakeResolver
		wantOK   bool
		wantCode string
	}{
		{
			name:   "CNAME to our per-server hostname",
			domain: "mc.oaksmp.example",
			res:    fakeResolver{cname: map[string]string{"mc.oaksmp.example": "oaksmp.truetick.gg."}},
			wantOK: true,
		},
		{
			// The measured live case: oaksmp.example has an A record on eu-4.
			name:   "A record on one of our node IPs",
			domain: "oaksmp.example",
			res:    fakeResolver{hosts: map[string][]string{"oaksmp.example": {"203.0.113.20"}}},
			wantOK: true,
		},
		{
			name:   "SRV target is our per-server hostname",
			domain: "oaksmp.example",
			res:    fakeResolver{srv: map[string][]*net.SRV{"oaksmp.example": {{Target: "oaksmp.truetick.gg.", Port: 25565}}}},
			wantOK: true,
		},
		{
			name:     "A record somewhere else",
			domain:   "testsmp.example",
			res:      fakeResolver{hosts: map[string][]string{"testsmp.example": {"192.0.2.45"}}},
			wantCode: "not_pointing_at_us",
		},
		{
			// A CNAME onto SOME truetick hostname is not enough: it has to be
			// THIS server's. Otherwise one customer could point their domain at
			// another customer's server.
			name:     "CNAME to a different customer's server",
			domain:   "mc.oaksmp.example",
			res:      fakeResolver{cname: map[string]string{"mc.oaksmp.example": "someoneelse.truetick.gg."}},
			wantCode: "not_pointing_at_us",
		},
		{
			name:     "domain does not exist",
			domain:   "nope.example",
			res:      fakeResolver{},
			wantCode: "nxdomain",
		},
		{
			name:     "resolver timed out",
			domain:   "slow.example",
			res:      fakeResolver{err: context.DeadlineExceeded},
			wantCode: "resolve_timeout",
		},
		{
			// Same class as the CNAME security case above: a live SRV record
			// that isn't ours is proof the domain exists. Without the SRV
			// branch marking that, this used to fall through to LookupHost's
			// not-found and misreport nxdomain instead of not_pointing_at_us.
			name:   "SRV target is a different customer's server",
			domain: "srv.oaksmp.example",
			res: fakeResolver{srv: map[string][]*net.SRV{
				"srv.oaksmp.example": {{Target: "someoneelse.truetick.gg.", Port: 25565}},
			}},
			wantCode: "not_pointing_at_us",
		},
		{
			// I5 (whole-branch review): the Target matches exactly, but the
			// port doesn't. The panel's own SRV instruction
			// (CustomDomains.tsx) always specifies 25565, so an SRV record on
			// any other port was never what we told this customer to create,
			// and traffic sent there reaches nothing of ours.
			name:   "SRV target matches but the port is wrong",
			domain: "oaksmp.example",
			res: fakeResolver{srv: map[string][]*net.SRV{
				"oaksmp.example": {{Target: "oaksmp.truetick.gg.", Port: 19132}},
			}},
			wantCode: "not_pointing_at_us",
		},
		{
			// SERVFAIL / "server misbehaving": IsTemporary is set but
			// IsTimeout (and so Timeout()) is false. This is OUR resolver
			// failing to see the answer, not the customer's DNS genuinely
			// pointing elsewhere, so it must classify as resolve_timeout,
			// not fall through to the not_pointing_at_us catch-all.
			name:   "resolver reports a temporary failure (SERVFAIL)",
			domain: "servfail.example",
			res: fakeResolver{err: &net.DNSError{
				Err: "server misbehaving", Name: "servfail.example", IsTemporary: true,
			}},
			wantCode: "resolve_timeout",
		},
		{
			name:   "verification is case-insensitive",
			domain: "OakSMP.example",
			res:    fakeResolver{hosts: map[string][]string{"oaksmp.example": {"203.0.113.20"}}},
			wantOK: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ok, code := Verify(context.Background(), tc.res, tc.domain, target())
			if ok != tc.wantOK {
				t.Fatalf("ok = %v, want %v (code %q)", ok, tc.wantOK, code)
			}
			if code != tc.wantCode {
				t.Fatalf("code = %q, want %q", code, tc.wantCode)
			}
		})
	}
}

func TestVerifyAcceptsAlsoHostnames(t *testing.T) {
	r := fakeResolver{
		cname: map[string]string{"play.example.com": "maple.truetick.gg."},
		srv: map[string][]*net.SRV{
			"srv.example.com": {{Target: "maple.truetick.gg.", Port: 25565}},
		},
	}
	target := Target{Hostname: "quince.truetick.gg", AlsoHostnames: []string{"maple.truetick.gg"}}
	for _, d := range []string{"play.example.com", "srv.example.com"} {
		if ok, code := Verify(context.Background(), r, d, target); !ok {
			t.Errorf("%s points at a held name: ok=false code=%q", d, code)
		}
	}
	if ok, _ := Verify(context.Background(), r, "play.example.com", Target{Hostname: "quince.truetick.gg"}); ok {
		t.Error("without AlsoHostnames the old CNAME must not verify — the new field is what makes it pass")
	}
}

func TestNormalize(t *testing.T) {
	ok := map[string]string{
		"MC.Clan.com":  "mc.clan.com",
		"clan.com.":    "clan.com",
		"a-b.clan.com": "a-b.clan.com",
	}
	for in, want := range ok {
		got, err := Normalize(in)
		if err != nil {
			t.Fatalf("Normalize(%q): %v", in, err)
		}
		if got != want {
			t.Fatalf("Normalize(%q) = %q, want %q", in, got, want)
		}
	}
	for _, bad := range []string{"", "no-dot", "-lead.clan.com", "sp ace.com", "under_score.com", strings.Repeat("a", 254) + ".com"} {
		if _, err := Normalize(bad); err == nil {
			t.Fatalf("Normalize(%q): want error, got none", bad)
		}
	}
}
