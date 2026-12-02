package api

import (
	"regexp"
	"strings"
)

// labelRe is one DNS label as a server name: lower-case letters, digits and
// hyphens, 1–63 long, no leading or trailing hyphen.
var labelRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// ValidLabel reports whether label can be a server's name — it becomes the
// first label of <name>.<domain> and a path component on the node. Both
// CreateServer and RenameServer require it.
func ValidLabel(label string) bool { return labelRe.MatchString(label) }

// serverNameRule is what CreateServer and RenameServer answer for a name that
// is not a ValidLabel — one text, so the two never read as two rules. The
// panel repeats it (web/app/actions.ts, RenameServerCard).
const serverNameRule = "Use 1–63 lower-case letters, digits and hyphens, not starting or ending with a hyphen."

// PrimaryHostname is the region-less public name: "<id>.<domain>". The id is the
// server PK, so the name is globally unique (backstopped by servers.hostname
// UNIQUE). An empty domain (dev) yields the bare id, matching the panel's
// serverHostname(label, "") preview.
//
// Exported so cmd/controlplane's node-move DNS binding derives the record name
// from this ONE definition rather than re-spelling "<id>.<domain>" of its own:
// a move must repoint EXACTLY the name ReconcileDNS manages, or it writes a
// record the next orphan sweep then deletes.
func PrimaryHostname(id, domain string) string {
	if domain == "" {
		return id
	}
	return id + "." + domain
}

// legacyHostname is the previous per-node form "<localpart>.<publicHost>", kept as
// an alias so saved player addresses keep resolving. Empty publicHost (dev /
// legacy single-box) yields "".
func legacyHostname(localpart, publicHost string) string {
	if publicHost == "" {
		return ""
	}
	return localpart + "." + publicHost
}

// reservedLabels are first-labels a server may not claim on the apex, because they
// collide with system subdomains or per-node wildcards. Kept lowercase; the check
// is case-insensitive.
var reservedLabels = map[string]bool{
	"www": true, "app": true, "api": true, "docs": true, "mc": true, "cdn": true,
	"mail": true, "ns1": true, "ns2": true, "blog": true, "status": true, "support": true,
	"admin": true, "dev": true, "staging": true, "static": true, "assets": true, "img": true,
	"cf-proxy": true, "na": true, "na1": true, "na2": true, "eu": true,
	"*": true, // wildcard: never claimable as a server id; defense-in-depth
	// cluster collides with a directory, not a subdomain: na-1 keeps its cluster
	// certificates in <dataRoot>/cluster, and files.ValidateServerID refuses the
	// id — the hard gate. Listed here so create, rename and the name lookup say
	// "reserved" instead of calling a well-formed label invalid (2026-09-23
	// review of B08, M4).
	"cluster": true,
}

// IsReservedLabel reports whether label may not be used as an apex first-label.
// Exported alongside PrimaryHostname and for the same reason: the node-move DNS
// binding must skip exactly the ids ReconcileDNS skips. A server predating the
// reserved list could still carry one of these ids, and writing an A-record for
// it would point a system subdomain at a game node.
func IsReservedLabel(label string) bool {
	return reservedLabels[strings.ToLower(label)]
}
