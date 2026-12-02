// Package domainverify checks whether a customer's domain currently points
// at this control-plane. It is deliberately self-contained: no database, no
// gRPC, no panel. Nothing here mutates anything — Verify is a pure DNS read.
package domainverify

import (
	"context"
	"errors"
	"net"
	"regexp"
	"strings"
)

// Resolver is the DNS surface Verify needs. *net.Resolver satisfies it as-is;
// tests pass a fake so they never touch live DNS — a test that resolves live
// names is a flake, not a test.
type Resolver interface {
	LookupHost(ctx context.Context, host string) ([]string, error)
	LookupCNAME(ctx context.Context, host string) (string, error)
	LookupSRV(ctx context.Context, service, proto, name string) (string, []*net.SRV, error)
}

// Target is what a domain is allowed to point at: this server's own
// <id>.truetick.gg hostname, plus the fleet's node IPs (for a bare A record).
type Target struct {
	Hostname string
	IPs      []string

	// AlsoHostnames are further names the server answers to — a renamed
	// server's held former primaries (ADR-0083). A CNAME or SRV target equal
	// to any of them is as good as one equal to Hostname.
	AlsoHostnames []string
}

// minecraftPort is the game port every SRV record we accept must target (I5,
// whole-branch review). Before this, Verify matched an SRV record's Target
// and ignored its Port entirely, so a customer whose SRV record named this
// server's hostname but pointed at some OTHER port still verified as
// "Working" for an address that goes nowhere. The panel's own SRV
// instruction (web/components/server/CustomDomains.tsx) always specifies
// 25565, so this makes the check agree with the instruction we actually gave
// the customer — not a live measurement, just the port we told them to use.
const minecraftPort = 25565

// Verify reports whether domain currently points at t. Pointing at us is the
// proof of ownership: only whoever controls the domain can change its DNS, so
// the record is both the proof and the thing that makes the binding work
// (spec §4). It is deliberately not a TXT challenge, which proves control but
// not reachability.
//
// Three checks, any one of which is sufficient, tried in the order a
// customer is most likely to have configured: CNAME to the server's own
// hostname, SRV whose target is that hostname, then a bare A record on one
// of the fleet's node IPs.
func Verify(ctx context.Context, r Resolver, domain string, t Target) (bool, string) {
	d, err := Normalize(domain)
	if err != nil {
		return false, "nxdomain"
	}
	accepted := append([]string{t.Hostname}, t.AlsoHostnames...)
	pointsAtUs := func(name string) bool {
		for _, a := range accepted {
			if a != "" && fqdnEqual(name, strings.TrimSuffix(a, ".")) {
				return true
			}
		}
		return false
	}

	// sawRecord becomes true the instant we get positive proof the domain
	// exists — a CNAME distinct from the name we queried — even when that
	// CNAME doesn't point at us. It matters below: a name that carries a
	// CNAME record cannot also carry its own A record (RFC 1034 §3.6.2), so
	// a subsequent LookupHost "not found" for that same name is not the
	// domain being absent, it's the CNAME's target not being modeled by
	// this lookup. Without this, "points at someone else" and "doesn't
	// exist at all" collapse into the same nxdomain code, and callers must
	// tell them apart: nxdomain means the customer typo'd or hasn't set DNS
	// yet, not_pointing_at_us means the record is live but wrong.
	sawRecord := false

	if cname, err := r.LookupCNAME(ctx, d); err == nil {
		if pointsAtUs(cname) {
			return true, ""
		}
		if !fqdnEqual(cname, d) {
			sawRecord = true
		}
	} else if code := errCode(err); code == "resolve_timeout" {
		return false, code
	}

	if _, srvs, err := r.LookupSRV(ctx, "minecraft", "tcp", d); err == nil {
		for _, s := range srvs {
			// Target alone is not enough (I5): a record that names our
			// hostname exactly but sends traffic to a different port is not
			// pointing at us in any sense that matters to a joining player.
			if pointsAtUs(s.Target) && s.Port == minecraftPort {
				return true, ""
			}
		}
		if len(srvs) > 0 {
			// Same reasoning as the CNAME branch above: a live SRV record
			// that isn't ours is still proof the domain exists.
			sawRecord = true
		}
	} else if code := errCode(err); code == "resolve_timeout" {
		return false, code
	}

	ips, err := r.LookupHost(ctx, d)
	if err != nil {
		code := errCode(err)
		if code == "nxdomain" && sawRecord {
			code = "not_pointing_at_us"
		}
		return false, code
	}
	for _, ip := range ips {
		for _, ours := range t.IPs {
			if ip == ours {
				return true, ""
			}
		}
	}
	return false, "not_pointing_at_us"
}

// fqdnEqual compares two DNS names the way LookupCNAME and SRV.Target hand
// them back: fully-qualified, case-insensitive, with an optional trailing
// dot on either side. It is NOT Normalize — Normalize is for what a customer
// types into our panel (and rejects junk); this is for comparing what DNS
// itself returns, which is always well-formed.
func fqdnEqual(a, b string) bool {
	a = strings.ToLower(strings.TrimSuffix(a, "."))
	b = strings.ToLower(strings.TrimSuffix(b, "."))
	return a == b
}

// errCode classifies a Resolver error into the taxonomy Verify returns.
// context.DeadlineExceeded, any net.Error that reports Timeout(), and a
// *net.DNSError with IsTemporary (SERVFAIL / "server misbehaving", which can
// be true while Timeout() is false) all mean the same thing: WE failed to
// see the answer, not that the customer's DNS genuinely points elsewhere.
// All three map to resolve_timeout so a transient failure on our resolver
// can never be read as "not pointing at us" and demote a working domain. A
// net.DNSError with IsNotFound means the name genuinely does not exist —
// nxdomain. Everything else collapses to not_pointing_at_us: the caller only
// needs to know "not this".
func errCode(err error) string {
	if err == nil {
		return ""
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "resolve_timeout"
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return "resolve_timeout"
	}
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		if dnsErr.IsTemporary {
			return "resolve_timeout"
		}
		if dnsErr.IsNotFound {
			return "nxdomain"
		}
	}
	return "not_pointing_at_us"
}

// labelRe matches one valid DNS label: alphanumeric, may contain internal
// hyphens, must not start or end with one.
var labelRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?$`)

// Normalize is the single place a domain typed into our panel is
// canonicalised: lower-case, strip one trailing dot, and reject anything
// that is not a plausible DNS name. It is NOT for comparing DNS answers —
// see fqdnEqual for that.
func Normalize(domain string) (string, error) {
	d := strings.ToLower(strings.TrimSuffix(domain, "."))
	if d == "" {
		return "", errors.New("domainverify: empty domain")
	}
	if len(d) > 253 {
		return "", errors.New("domainverify: domain too long")
	}
	if !strings.Contains(d, ".") {
		return "", errors.New("domainverify: domain has no dot")
	}
	labels := strings.Split(d, ".")
	for _, l := range labels {
		if !labelRe.MatchString(l) {
			return "", errors.New("domainverify: invalid label " + l)
		}
	}
	return d, nil
}

// Compile-time proof that *net.Resolver satisfies Resolver as-is — no
// adapter needed to use it in production.
var _ Resolver = (*net.Resolver)(nil)
