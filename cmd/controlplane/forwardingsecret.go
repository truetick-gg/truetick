package main

import (
	"mchost/internal/provision"
)

// readProxyForwardingSecret reads a network's proxy's Velocity modern-
// forwarding secret from local disk (server-networks phase 1c): the VELOCITY
// container mounts /server from <dataRoot>/<proxyID> and the itzg image
// writes forwarding.secret into it on first boot (1b invariant, confirmed by
// the 1c spike). Both the control adapter (main.go) and the agent adapter
// (agent.go) call this exact function — same package, so the two can never
// silently diverge on how the secret is found and read (the class of bug
// that bit region-less hostnames: two copies of "read local state" drifting
// apart).
//
// The read itself is provision.ReadProxyForwardingSecret, the one the network
// render uses too — so that copy and this one cannot drift either. It runs as
// root on a file the proxy's owner controls (their jar writes that dir as the
// game uid), so it goes through a jail rooted at the proxy's data dir: a
// forwarding.secret that links out of it, a FIFO or an oversized file fails
// the read instead of being followed, parking the resolve, or filling memory
// (sec-01). The image may end the file with a newline; the secret itself is
// the 32-char alnum token the container generates (1c spike journal §40), so
// surrounding whitespace is trimmed before it reaches the HMAC verifier
// (internal/limbo).
//
// Not cached: the file is tiny and resolve is not a game-tick-hot path, so
// re-reading it on every call is simpler than a cache that could go stale
// across a proxy recreate. A read failure (proxy isn't VELOCITY, network just
// created and the proxy hasn't booted yet, file genuinely absent, or refused
// by the jail) is returned as an error — callers are expected to treat it as
// "no secret available" and resolve the backend as normal (fail-open: a
// missing secret must never fail the whole resolve).
func readProxyForwardingSecret(dataRoot, proxyID string) ([]byte, error) {
	return provision.ReadProxyForwardingSecret(dataRoot, proxyID)
}
