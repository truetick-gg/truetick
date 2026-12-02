package protocol

import (
	"net"
	"strings"
)

// RoutingHost turns a handshake's server address into the key the fleet
// routes by. Every hostname-routed entry point (the node edge and the
// front-proxy) must look servers up through it, so a name routes the same way
// wherever the player lands:
//
//   - everything from the first NUL on is dropped — Forge/FML and legacy
//     forwarding append NUL-delimited tails (ParseHandshake already splits
//     them off; this keeps the key right for any caller that did not);
//   - one trailing dot is trimmed — a join through an SRV record carries the
//     record's target in FQDN form ("name.truetick.gg."), which Velocity and
//     BungeeCord strip for the same reason, and which the panel's own custom
//     domain setup offers as an alternative to a CNAME;
//   - the result is lower-cased — DNS names are case-insensitive, and the
//     client sends exactly the string the player typed.
//
// The raw address is still what a backend or a Transfer must see; this is
// only the lookup key.
func RoutingHost(addr string) string {
	if i := strings.IndexByte(addr, 0); i >= 0 {
		addr = addr[:i]
	}
	return strings.ToLower(strings.TrimSuffix(addr, "."))
}

// IsIPLiteral reports whether a routing host is a bare IP address (v4, or v6
// with or without brackets) rather than a name. Every server behind one node
// shares that node's IP, so an IP on its own cannot say which server a player
// meant.
func IsIPLiteral(host string) bool {
	return net.ParseIP(strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")) != nil
}
