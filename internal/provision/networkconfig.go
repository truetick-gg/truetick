package provision

import (
	"bytes"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	toml "github.com/pelletier/go-toml/v2"
	"gopkg.in/yaml.v3"

	"mchost/internal/store"
)

// networkConfigBeginMarker/networkConfigEndMarker delimit the block we own
// inside config/paper-global.yml. The comment text lives on the begin marker
// itself — the warning belongs where the mistake happens (editing between
// the markers), not only in the panel (network-config-ownership design §3.3).
const (
	networkConfigBeginMarker = "# mchost-managed: network forwarding below is rewritten on every start — edits here are discarded, not merged. Change auth mode from the proxy's Network tab instead."
	networkConfigEndMarker   = "# mchost-managed: network forwarding end"
)

// paperGlobalRelPath is the backend config the render wires Velocity
// forwarding into, and velocityTOMLName the proxy config it splices members
// into — both relative to the server's data dir, in the jail's slash form.
const (
	paperGlobalRelPath = "config/paper-global.yml"
	velocityTOMLName   = "velocity.toml"
)

// ReadProxyForwardingSecret reads a network proxy's Velocity modern-forwarding
// secret, <dataRoot>/<proxyID>/forwarding.secret, trimmed of surrounding
// whitespace (the itzg image may end it with a newline). It is the ONE read
// both root-side consumers share — the network render below and the edge's
// resolve path (cmd/controlplane/forwardingsecret.go, which used to carry its
// own copy) — so the two cannot drift apart on how the secret is found.
//
// The file lives in the proxy's own data dir, which its owner's jar can write
// as the game uid, so the read goes through a jail rooted THERE (os.OpenRoot,
// jailfs.go): a forwarding.secret that links out of the proxy's dir — to
// another tenant's file, or to /proc/self/environ with the platform's API key
// in it — is refused instead of being handed back as "the secret", and a FIFO
// or an oversized file fails the read instead of parking or exhausting the
// caller (sec-01). The proxy id has to be a single path segment: joined
// unchecked, "../x" would aim the read out of the data root before any jail
// was opened.
//
// Callers decide what an empty secret means; this only reads.
func ReadProxyForwardingSecret(dataRoot, proxyID string) ([]byte, error) {
	if !singlePathSegment(proxyID) {
		return nil, fmt.Errorf("proxy id %q is not a single path segment", proxyID)
	}
	j, err := openJail(filepath.Join(dataRoot, proxyID))
	if err != nil {
		return nil, err
	}
	defer j.close()
	b, err := j.readFile("forwarding.secret")
	if err != nil {
		return nil, err
	}
	return bytes.TrimSpace(b), nil
}

// readForwardingSecret reads a network's proxy's Velocity modern-forwarding
// secret from local disk: the VELOCITY container mounts /server from
// <dataRoot>/<proxyID>, and the itzg image writes forwarding.secret into it
// on first boot (server-networks phase 1c). The read itself is
// ReadProxyForwardingSecret, shared with the edge's limbo resolve; this adds
// the render's own refusals (no proxy id, empty secret) on top.
//
// The secret never travels over the wire (network-config-ownership design
// §3.2): backend and proxy are on the same node by construction (a guard
// enforces the attach), and this function is what leans on that invariant —
// a missing proxy dir means either the guard weakened or the render is
// running on the wrong node, and either way the render must fail rather than
// guess.
//
// A present-but-empty file is treated the same as a missing one: it can only
// mean the proxy hasn't finished its own first boot yet, and a rendered
// block carrying an empty secret is worse than no block at all — the backend
// would advertise forwarding as enabled while trusting nothing.
func readForwardingSecret(dataRoot, proxyID string) ([]byte, error) {
	// An empty proxy id is a reachable state, not a programming error: a
	// member on a node whose network has no proxy yet gets an empty
	// NetworkProxyId next to a perfectly non-empty auth mode (the enrichment
	// leaves the id empty on the honest "no proxy on this node" answer). It
	// must be refused HERE, before the join, because filepath.Join(dataRoot,
	// "") silently collapses to dataRoot: with no file there the render fails
	// naming a path that is not a proxy directory, and with a file there —
	// left by an operator, a restore, a stray write — it succeeds and wires
	// the backend to a secret belonging to no proxy at all. The failure then
	// surfaces only as a login that dies with clean logs on both sides, which
	// is the exact class this arc exists to remove (whole-branch review M1).
	if proxyID == "" {
		return nil, errors.New("this network has no proxy on this server's node, so there is no forwarding.secret to read; add a proxy there (or detach this server from the network)")
	}
	path := filepath.Join(dataRoot, proxyID, "forwarding.secret")
	secret, err := ReadProxyForwardingSecret(dataRoot, proxyID)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if len(secret) == 0 {
		return nil, fmt.Errorf("%s: empty", path)
	}
	return secret, nil
}

// writeNetworkConfig routes srv to the ONE network renderer its type has: a
// VELOCITY proxy gets the velocity.toml half, everything else the
// paper-global.yml + server.properties half. Both Provision and EnsureCurrent
// call exactly this — never either writer directly (whole-branch review C1).
//
// The routing must be a fork, not "call the backend writer always, gate only
// the proxy writer on Type". A proxy is itself a member of its own network
// (AddProxyToNetwork sets servers.network_id on it, and migration 0066
// backfilled the anchor proxy of every existing network), and specForWatch
// stamps network_auth_mode onto any spec with a non-empty network_id without
// looking at Type — so an unconditional backend call reaches
// networkBackendConfigEligible, which refuses VELOCITY, and the refusal is
// fatal to PreStart (internal/lifecycle/controller.go: state → Hibernated,
// error surfaced). A proxy whose container died could then never come back,
// and the message told its owner to detach the proxy from its own network.
//
// Neither writer is a no-op-on-wrong-type by design: the proxy writer's own
// doc explains why its type check is fail-closed rather than a silent skip.
// One fork here is what keeps that property honest on both sides.
func writeNetworkConfig(srv store.Server, cfg Config, dataDir string) error {
	// Exact match, not a case fold: it is the same predicate
	// writeProxyNetworkConfig's own fail-closed type check uses, and the one
	// every other VELOCITY branch in the codebase uses (internal/api,
	// clustersvc). Routing on a looser predicate than the destination's own
	// check would hand a server to a writer guaranteed to reject it.
	if srv.Type == "VELOCITY" {
		if err := writeProxyNetworkConfig(srv, dataDir); err != nil {
			return fmt.Errorf("proxy network config: %w", err)
		}
		return nil
	}
	if err := writeBackendNetworkConfig(srv, cfg, dataDir); err != nil {
		return fmt.Errorf("network config: %w", err)
	}
	return nil
}

// writeBackendNetworkConfig enforces the backend half of Velocity modern
// forwarding for srv: the managed proxies.velocity block in
// config/paper-global.yml, and online-mode=false in server.properties (false
// in BOTH auth modes — it is the condition for the proxy to do the real
// authentication, not part of the premium/offline toggle; see
// network-config-ownership design §5).
//
// srv.NetworkID == "" is NOT a no-op: it is the reverse operation
// (unwireBackendNetworkConfig — go-fix round 2, N2). It stays marker-gated, so
// a server that was never wired by us is still left completely alone, which is
// what disambiguation rule 3 actually asks for.
//
// One case is a deliberate no-op, not an error:
//
//   - srv.NetworkAuthMode == "" while srv.NetworkID != "": the network's
//     auth mode hasn't been sourced yet (store.Server.NetworkAuthMode is ""
//     until network-config-ownership Task 6 wires server_networks.auth_mode;
//     it is NOT a synonym for "premium"). Guessing premium for what might be
//     an offline network would desync online-mode across proxy and backend
//     silently — a clean-log kick on login, exactly the failure mode this
//     arc exists to remove. Leave the managed block exactly as it is, the
//     same treatment store.Server.NetworkMembersComplete gets on the proxy
//     side for an undelivered member list.
//
// Every other case is fail-closed, and checked in this order, BEFORE any
// read of the secret or any write to disk (design §3.3a, task-4 fix round 1
// Critical 2 + Minor 2):
//
//   - srv.Type outside the Paper family (networkBackendConfigEligible):
//     config/paper-global.yml is meaningless to it, and rendering it anyway
//     would still flip server.properties online-mode=false — a backend with
//     no working forwarding section and online-mode=false trusts any
//     connecting client. The error tells the owner what to do (detach from
//     the network or switch to PAPER/PURPUR), not just what happened, since
//     it is expected to reach the panel and gate the server's start.
//   - srv.NetworkAuthMode neither "premium" nor "offline"
//     (resolveNetworkAuthMode): a third value is a data error, not a
//     "guess offline" case — silently defaulting would desync online-mode
//     from the proxy side, the exact clean-log kick this arc removes.
//   - no readable forwarding secret: a partial render (forwarding section
//     missing, online-mode already flipped) is worse than none (design
//     §4.1).
//
// The caller (provision.Provision / EnsureCurrent) is expected to fail the
// server's start on any of these errors, the same way it already does for
// writeAcceptsTransfers.
func writeBackendNetworkConfig(srv store.Server, cfg Config, dataDir string) error {
	if srv.NetworkID == "" {
		return unwireBackendNetworkConfig(srv, dataDir)
	}
	if srv.NetworkAuthMode == "" {
		return nil
	}
	if !networkBackendConfigEligible(srv) {
		return fmt.Errorf("server type %q cannot carry Velocity modern forwarding (config/paper-global.yml is read only by Paper-family cores) — detach it from the network or switch its type to PAPER/PURPUR", srv.Type)
	}
	onlineMode, err := resolveNetworkAuthMode(srv.NetworkAuthMode)
	if err != nil {
		return fmt.Errorf("server %s: %w", srv.ID, err)
	}
	secret, err := readForwardingSecret(cfg.DataRoot, srv.ProxyServerID)
	if err != nil {
		// Name the network (whole-branch review M1): an owner reading a start
		// failure needs to know WHICH of their networks is missing a proxy on
		// this node, not just that some secret could not be read.
		return fmt.Errorf("forwarding secret for network %s: %w", srv.NetworkID, err)
	}
	// The receipt goes down FIRST, before either file it accounts for: it is
	// what proves at detach time that this wiring is ours to take back, and the
	// markers it replaces do not survive Paper (networkreceipt.go).
	if err := writeNetworkWiringReceipt(dataDir, networkWiringReceipt{
		NetworkID:    srv.NetworkID,
		ProxyID:      srv.ProxyServerID,
		SecretSHA256: secretFingerprint(secret),
	}); err != nil {
		return fmt.Errorf("network wiring receipt: %w", err)
	}
	if err := writeVelocityBlock(dataDir, onlineMode, secret); err != nil {
		return fmt.Errorf("velocity block: %w", err)
	}
	if err := writePropertiesKey(dataDir, "online-mode", "false"); err != nil {
		return fmt.Errorf("server.properties online-mode: %w", err)
	}
	return nil
}

// unwireBackendNetworkConfig is writeBackendNetworkConfig run backwards, for a
// server that is no longer a member of any network (go-fix round 2, N2).
//
// Before this arc a detach changed no files at all. The arc is the first thing
// that writes them automatically, and it shipped without the reverse
// operation: after DetachServer — or after a network delete, which cascades
// through store.DeleteNetworkCascade -> DetachAllFromNetwork and clears
// network_id on EVERY attached server — the backend kept our managed block
// with enabled:true and a secret belonging to a proxy that no longer routes to
// it, plus our online-mode=false in server.properties. The RPC returned
// success, the panel showed the server out of the network and running, and a
// player joining directly got "This server requires you to connect with
// Velocity". Nothing in the panel could undo that; the arc had created a state
// its own owner could not leave.
//
// Ownership is proven by the receipt the wiring render leaves (networkreceipt.go),
// or — where it still survives — by our own marker comment. It is NOT proven by
// the presence of a proxies.velocity branch: Paper seeds that branch into every
// paper-global.yml it writes, and our own published guide has owners fill it in
// by hand for an EXTERNAL proxy on a server that is in no network of ours
// (web/content/guides/external-velocity-proxy.md). Every one of those servers
// takes this path on every start.
//
// This gate used to be the MARKER AND NOTHING ELSE, and that is the blocker the
// first live QA on DEV found (spec §3.3, "Поправка 2026-08-18"): Paper had
// eaten both markers long before any detach, so the whole reverse operation was
// a silent no-op — the RPC succeeded, the panel showed the server out of the
// network, and the backend went on demanding a Velocity handshake from a proxy
// that no longer routed to it, with online-mode=false and nothing in the panel
// able to undo it.
//
// Given ownership, the block is LOCATED structurally — the same velocity: child
// of the root proxies: section the render itself replaces (cutManagedYAMLBlock,
// sharing findVelocityChildSpan with spliceManagedBlock so the two cannot
// disagree about what "our block" means).
//
// One refusal on top of ownership: a receipt carries a fingerprint of the
// secret we wrote, and a branch whose secret no longer matches it is one the
// owner has re-pointed at a proxy of their own since. That is not ours to cut —
// so the receipt is dropped and the file left exactly as it is, which also
// stops the question from being asked again on every later start.
//
// Ordering is deliberate: online-mode is restored BEFORE the block is cut, and
// the receipt is dropped last. A crash between the steps then leaves a backend
// that still demands the Velocity handshake (a closed door, and the state the
// owner already had), never one with no forwarding section and
// online-mode=false (a backend that believes whoever shows up — design §3.3a),
// and the surviving receipt makes the next start finish the job.
//
// online-mode is restored only once the branch has been confirmed OURS (fix
// wave 2, M4). It used to be written first, on the argument that for a server
// in no network the stored property is what BuildEnv hands itzg on this very
// start anyway — so the write could only agree with the container. That holds
// exactly while a property IS stored. With none stored, BuildEnv emits no
// ONLINE_MODE, itzg leaves server.properties alone, and this write becomes the
// only writer — putting ownerOnlineMode's vanilla DEFAULT where the owner put a
// choice.
//
// Which is not a corner: it is the owner we published a guide for. ADR-0052 /
// web/content/guides/external-velocity-proxy.md tells them to hand-edit
// server.properties online-mode=false and fill proxies.velocity with an
// EXTERNAL proxy's secret. If that server was ever in one of our networks its
// receipt is still on disk, ownership holds, and the old order flipped their
// online-mode to true on the next start — modern forwarding then refuses every
// player, and the file they edited says the opposite of what they typed.
//
// Every read and write goes through the jail (os.OpenRoot, jailfs.go). This
// path runs on EVERY start of every server in no network, and the pre-jail
// os.ReadFile followed a symlink the tenant planted on config/ or on the file —
// copying the target into their dir, or rewriting it in place — and parked
// the start forever on a FIFO (sec-01). A missing data dir stays a no-op: there
// is nothing of ours on it to take back.
func unwireBackendNetworkConfig(srv store.Server, dataDir string) error {
	receipt, wired := readNetworkWiringReceipt(dataDir)
	j, err := openJail(dataDir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer j.close()
	orig, err := j.readFile(paperGlobalRelPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			if wired {
				return removeNetworkWiringReceipt(dataDir)
			}
			return nil
		}
		return err
	}
	if !wired && !hasManagedMarker(orig) {
		return nil
	}
	if !velocityBranchIsOurs(orig, receipt.SecretSHA256) {
		// The one branch in this whole path where doing nothing is the
		// right answer AND indistinguishable from a bug. Silence is not
		// read as success — this arc's own rule — so say which server and
		// which network we decided about. Never the secret, ours or theirs.
		log.Printf("network unwire %s: proxies.velocity carries a secret that is not the one we wrote for network %s "+
			"— leaving the forwarding block and server.properties alone, and dropping our receipt", srv.ID, receipt.NetworkID)
		return removeNetworkWiringReceipt(dataDir)
	}
	if err := writePropertiesKey(dataDir, "online-mode", ownerOnlineMode(srv)); err != nil {
		return fmt.Errorf("server.properties online-mode: %w", err)
	}
	content, cut := cutManagedYAMLBlock(orig)
	if cut && !bytes.Equal(content, orig) {
		content = pruneEmptyProxiesSection(content)
		// Nothing left at all means this is the file the render CREATED on a
		// first boot (a Paper-written one always carries its own header and
		// keys), so the honest end state is the one the server was in before
		// we wrote anything: no file. Paper writes a complete one with its own
		// defaults on the next load — the same behaviour the render already
		// relies on for a partial file (design §3.3b). An empty file, or a
		// lone childless "proxies:", is a shape no live server has (fix wave
		// 2, M7).
		if len(bytes.TrimSpace(content)) == 0 {
			if err := j.root.Remove(paperGlobalRelPath); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
			return removeNetworkWiringReceipt(dataDir)
		}
		// Same parse-before-write contract writeVelocityBlock keeps: a render
		// that would not load is worse than one that never happened, and here
		// the file we are editing may already have been hand-edited into a
		// shape the cut does not anticipate.
		if err := yaml.Unmarshal(content, new(map[string]any)); err != nil {
			return fmt.Errorf("config/paper-global.yml would not parse after removing the managed forwarding block, refusing to write it: %w", err)
		}
		if err := j.writeOwnedAtomic(paperGlobalRelPath, content, 0o644, j.ownerOf(paperGlobalRelPath)); err != nil {
			return err
		}
	}
	return removeNetworkWiringReceipt(dataDir)
}

// hasManagedMarker reports whether either of our marker comments is still in
// content. Markers are no longer the ownership signal (see networkreceipt.go),
// but where they DO survive they are still unambiguous proof: nothing but this
// render writes that text. Keeping them as a second accepted proof is what
// makes the receipt purely additive for servers wired before it existed.
func hasManagedMarker(content []byte) bool {
	return bytes.Contains(content, []byte(networkConfigBeginMarker)) ||
		bytes.Contains(content, []byte(networkConfigEndMarker))
}

// velocityBranchIsOurs answers the one question the structural anchor cannot:
// is the proxies.velocity branch currently on disk still the one we rendered?
//
// It compares the secret in the file against the fingerprint the receipt kept.
// A missing fingerprint (ownership proven by a marker, or a receipt we could
// not read back) and a file with no branch at all both answer yes — the first
// because there is nothing to check against, the second because there is
// nothing to protect. A branch carrying somebody else's secret answers no.
//
// A file that will not parse also answers yes: the cut's own parse-before-write
// check is the layer that refuses that file, with an error naming the offending
// key, and it is a better place to fail than a silent "not ours".
func velocityBranchIsOurs(content []byte, fingerprint string) bool {
	if fingerprint == "" {
		return true
	}
	var doc map[string]any
	if err := yaml.Unmarshal(content, &doc); err != nil {
		return true
	}
	proxies, ok := doc["proxies"].(map[string]any)
	if !ok {
		return true
	}
	velocity, ok := proxies["velocity"].(map[string]any)
	if !ok {
		return true
	}
	secret, ok := velocity["secret"]
	if !ok {
		return true
	}
	// %v, not a string assertion: a purely numeric secret comes back from YAML
	// as an int once Paper has re-serialised it unquoted, and that is still our
	// secret.
	return secretFingerprint([]byte(fmt.Sprintf("%v", secret))) == fingerprint
}

// ownerOnlineMode is the online-mode server.properties must carry once the
// network no longer owns the setting: the owner's own stored property, or —
// when they never set one — the vanilla default. "Whatever we last wrote"
// would not do: we last wrote false, and false with no forwarding section left
// is a backend that believes whoever shows up.
//
// Anything other than the two legal booleans is treated as unset. serverprops
// validation makes a third value unreachable through the API, and guessing
// through garbage here would put it into a file the game reads.
func ownerOnlineMode(srv store.Server) string {
	switch srv.Properties["online-mode"] {
	case "true", "false":
		return srv.Properties["online-mode"]
	default:
		return "true"
	}
}

// cutManagedYAMLBlock returns orig with our managed block removed, and whether
// there was anything of ours to remove (false = the file is already clean and
// must not be rewritten).
//
// Two things go: our marker comments wherever they still are, and the whole
// velocity: child of the root proxies: section — located with the very function
// spliceManagedBlock uses to find the branch it replaces (findVelocityChildSpan),
// so the cut and the render can never disagree about what "our block" is.
//
// It does NOT decide ownership. That question is answered before this is ever
// called (unwireBackendNetworkConfig: the receipt, or a surviving marker, plus
// the secret fingerprint) — precisely because a velocity: branch on its own
// proves nothing: Paper seeds one into every file it writes, and owners
// following our external-proxy guide fill it in themselves.
func cutManagedYAMLBlock(orig []byte) ([]byte, bool) {
	lines := strings.Split(strings.TrimSuffix(string(orig), "\n"), "\n")
	drop := make(map[int]bool)
	for i, ln := range lines {
		switch strings.TrimSpace(ln) {
		case networkConfigBeginMarker, networkConfigEndMarker:
			drop[i] = true
		}
	}
	if start, end, ok := findVelocityChildSpan(lines); ok {
		for i := start; i < end; i++ {
			drop[i] = true
		}
	}
	if len(drop) == 0 {
		return orig, false
	}
	out := make([]string, 0, len(lines))
	for i, ln := range lines {
		if !drop[i] {
			out = append(out, ln)
		}
	}
	return []byte(strings.Join(out, "\n") + "\n"), true
}

// pruneEmptyProxiesSection drops a root proxies: key that has no children left
// (fix wave 2, M7). Only that key, and only when childless: proxies.bungee-cord
// and proxies.proxy-protocol are real siblings of our branch — the second is set
// by our own itzg patch (ADR-0023) — and taking the parent out from under them
// would break DDoS protection on every backend that ever left a network.
//
// It is a no-op unless the cut above emptied the section, which in practice
// means the file was the one the render created on a first boot. Everything
// Paper writes carries its own header and keys, so a Paper-written file never
// reaches this shape.
func pruneEmptyProxiesSection(content []byte) []byte {
	lines := strings.Split(strings.TrimSuffix(string(content), "\n"), "\n")
	idx, sectionEnd, _, hasChildren := rootProxiesSection(lines)
	if idx < 0 || hasChildren {
		return content
	}
	out := make([]string, 0, len(lines))
	out = append(out, lines[:idx]...)
	out = append(out, lines[sectionEnd:]...)
	return []byte(strings.Join(out, "\n") + "\n")
}

// rootProxiesSection locates the file's root proxies: key and reports how far
// its children run and what indent they use. proxiesIdx is -1 when the file has
// no root proxies: key at all; hasChildren is false when the key is there but
// carries nothing yet, which is the state with no indent to match and no branch
// to find.
func rootProxiesSection(lines []string) (proxiesIdx, sectionEnd int, childIndent string, hasChildren bool) {
	proxiesIdx = -1
	for i, ln := range lines {
		if rootProxiesLine.MatchString(ln) {
			proxiesIdx = i
			break
		}
	}
	if proxiesIdx < 0 {
		return -1, 0, "", false
	}
	sectionEnd = len(lines)
	childFound := false
	for i := proxiesIdx + 1; i < len(lines); i++ {
		// Blank lines are swallowed rather than treated as a section boundary:
		// YAML nesting is indentation, and an empty line has none.
		if strings.TrimSpace(lines[i]) == "" {
			continue
		}
		n := leadingSpaces(lines[i])
		if n == 0 {
			sectionEnd = i
			break
		}
		if !childFound {
			childIndent = lines[i][:n]
			childFound = true
		}
	}
	return proxiesIdx, sectionEnd, childIndent, childFound
}

// findVelocityChildSpan returns the [start, end) line range of the velocity:
// child of the root proxies: section — the key line itself plus everything
// indented deeper than it. This is the structural anchor both directions of the
// arc stand on: the render replaces exactly this span, the unwire removes
// exactly this span, and neither depends on a comment surviving somebody else's
// serialiser.
func findVelocityChildSpan(lines []string) (start, end int, ok bool) {
	proxiesIdx, sectionEnd, childIndent, hasChildren := rootProxiesSection(lines)
	if !hasChildren {
		return 0, 0, false
	}
	ci := len(childIndent)
	for i := proxiesIdx + 1; i < sectionEnd; i++ {
		if strings.TrimSpace(lines[i]) == "" {
			continue
		}
		if leadingSpaces(lines[i]) != ci || strings.TrimSpace(lines[i]) != "velocity:" {
			continue
		}
		j := i + 1
		for j < sectionEnd {
			if strings.TrimSpace(lines[j]) == "" {
				j++
				continue
			}
			if leadingSpaces(lines[j]) <= ci {
				break
			}
			j++
		}
		return i, j, true
	}
	return 0, 0, false
}

// networkOwnsOnlineMode reports whether srv is a network member for which
// writeBackendNetworkConfig actually WRITES online-mode=false — i.e. the case
// where the owner's own online-mode property must be ignored, because the
// network owns that setting (design §5) and the proxy is what authenticates.
//
// Its API-side counterpart is internal/api's networkProjectsOnlineMode, which
// is deliberately WIDER: it gates a projection on read and therefore holds even
// while NetworkAuthMode is unsourced, where this one must not, because with no
// mode the render leaves the managed block exactly as it is and writing
// online-mode next to an untouched block would desync the two halves. The two
// used to share this name, which read as one rule copied twice and hid the one
// condition that separates them (fix wave 2, M9).
//
// Exactly the conditions under which writeBackendNetworkConfig reaches its
// writes, and no wider, because the two must agree:
//
//   - not a network member: online-mode is the owner's own single-server
//     setting;
//   - auth mode not sourced yet: the render leaves the managed block exactly
//     as it is;
//   - a type outside the Paper family: the render REFUSES (it never writes a
//     forwarding section for it), and forcing online-mode=false there on our
//     own would produce the very state §3.3a forbids — a backend with no
//     working forwarding that believes whoever shows up.
//
// A member whose auth mode is neither premium nor offline is included here,
// and that is harmless: the render refuses that value, so the server never
// starts and the env is never applied.
//
// Correction (go-fix round 2, N1): the middle bullet used to end "…so the env
// must leave online-mode exactly as it is too", and BuildEnv's only lever was
// this predicate, so a false answer meant "emit whatever the owner stored".
// That is not leaving the property as it is — itzg rewrites it from any env
// var that is SET. The two answers this predicate gives are therefore no
// longer enough on their own, and BuildEnv now splits the false side: an
// eligible member with an unsourced mode gets the key DELETED, everything else
// keeps the owner's own value. Read the switch in BuildEnv for the full rule;
// this predicate answers only "does the network own the setting".
func networkOwnsOnlineMode(srv store.Server) bool {
	return srv.NetworkID != "" && srv.NetworkAuthMode != "" && networkBackendConfigEligible(srv)
}

// networkBackendConfigEligible reports whether srv's server type is one
// config/paper-global.yml's proxies.velocity block means anything for
// (network-config-ownership design §3.3a): PAPER and PURPUR read that file
// for modern forwarding. VANILLA has no forwarding mechanism at all,
// FABRIC/FORGE/NEOFORGE keep it in a mod config we don't own, and PUMPKIN
// has its own model. Empty Type is not covered here and stays ineligible —
// fail-closed, the same convention acceptsTransfersEligible (transfers.go)
// uses for its own empty-Type case, and the OPPOSITE of what paperFamilyPlain
// (preset.go) answers for the same input. That divergence is deliberate and
// its reasoning is written out at paperFamilyPlain: the classification follows
// the cost of guessing wrong, and here that cost is a backend that trusts
// whoever shows up (whole-branch review M2).
func networkBackendConfigEligible(srv store.Server) bool {
	return NetworkBackendEligible(srv.Type)
}

// NetworkBackendEligible is networkBackendConfigEligible over a bare type
// string, exported so the layers ABOVE the renderer can ask the same question
// without keeping a second copy of the answer (go-fix round 2).
//
// internal/api needs it to scope its online-mode coercion to exactly the
// members whose render really writes a forwarding block. Coercing the stored
// property to false for a type the render REFUSES would push the row — and,
// through BuildEnv's serverprops loop, the container — into the "online-mode
// off with no forwarding section" state design §3.3a exists to forbid.
//
// One function, so the classification cannot drift between the layer that
// decides and the layer that renders. It deliberately does NOT agree with
// paperFamilyPlain (preset.go) on an empty type: see
// networkBackendConfigEligible's doc for why the two follow the cost of
// guessing wrong rather than one shared notion of "Paper family".
func NetworkBackendEligible(typ string) bool {
	switch strings.ToUpper(typ) {
	case "PAPER", "PURPUR":
		return true
	default:
		return false
	}
}

// resolveNetworkAuthMode maps a network's auth mode to Velocity's
// online-mode setting. srv.NetworkAuthMode == "" is handled by the caller
// before this is ever reached (not sourced yet, Ruling 6 — a no-op, not a
// guess). The only other legal values per design § "network_auth_mode" are
// "premium" and "offline"; anything else is a data error, not something to
// guess through — silently falling back to offline for garbage input would
// desync online-mode from whatever the proxy side rendered, silently, which
// is the exact clean-log-kick failure mode this arc exists to remove.
func resolveNetworkAuthMode(mode string) (bool, error) {
	switch mode {
	case "premium":
		return true, nil
	case "offline":
		return false, nil
	default:
		return false, fmt.Errorf("network_auth_mode %q is neither premium nor offline", mode)
	}
}

// velocityBackendDialHost is the fixed address a VELOCITY proxy container
// dials to reach any backend on the SAME docker host: 172.17.0.1 is the
// docker0 bridge gateway, which every container sees as its host. This is
// not a guess — it's the documented invariant the rest of the product
// already leans on:
//   - docs/ops/deploy.md:158 ("A Velocity PROXY CONTAINER reaches its
//     backend by dialing 172.17.0.1:<port>")
//   - web/components/dashboard/NetworkManager.tsx:173,221 (the panel
//     already prints this exact address to the owner)
//   - web/content/guides/minecraft-server-network.md:56 (the public guide
//     promises the client that part never changes)
//
// Deliberately not threaded through provision.Config: it isn't a knob, and
// plumbing a constant through Config just to read it back here would be
// ceremony without a decision behind it.
const velocityBackendDialHost = "172.17.0.1"

// velocityForwardingMode is the value we always render for
// player-info-forwarding-mode: Velocity's own native ("modern") forwarding,
// the mechanism this whole arc exists to wire up automatically. It does not
// vary with network_auth_mode (design §5's premium/offline table only
// touches online-mode) — modern forwarding is the plumbing itself, not part
// of the auth toggle.
//
// Lowercase, matching PaperMC's own docs' casing, despite the live fixture
// shipping "NONE" uppercase: Velocity's own parser — VelocityConfiguration.java's
// `config.getEnumOrElse("player-info-forwarding-mode",
// PlayerInfoForwarding.NONE)` — resolves through night-config's
// UnmodifiableConfig.getEnumOrElse(String, Enum), whose 2-arg overload is
// documented to call the 3-arg one with EnumGetMethod.NAME_IGNORECASE
// (TheElectronWill/night-config, core/.../UnmodifiableConfig.java, opened
// directly: lines 281-282 "Calls {@link #getEnumOrElse(String, Enum,
// EnumGetMethod)} with method {@link EnumGetMethod#NAME_IGNORECASE}."). So
// casing here cannot silently break forwarding.
const velocityForwardingMode = "modern"

// validNetworkMemberName matches what a network member's Name must satisfy
// to be safe as a bare TOML key AND a DNS label: lowercase ASCII letters,
// digits, and hyphens. NetworkMember.Name is the member server's id, and
// velocityBlockLines writes it BARE as a TOML key (tomlLineKeyMatches's own
// doc: "the form velocityBlockLines itself renders"). The id's only current
// gate is files.ValidateServerID (internal/files/files.go:82-93), which
// rejects empty/"."/".."/path separators/NUL/non-canonical paths but lets a
// space or a quote through — the DNS-label restriction that would catch
// those lives only in the panel's own server action (web/lib/hostname.ts),
// a single caller of the create-server RPC, not the RPC itself, so the
// public API/CLI can still create a member named e.g. "bad name" and reach
// this render. Fixing the gate at the source (CreateServer) is a separate
// task outside this arc (network-config-ownership design §3.3b) — this
// render still has to explain its own refusal today.
var validNetworkMemberName = regexp.MustCompile(`^[a-z0-9-]+$`)

// validateNetworkMemberNames returns an error naming the FIRST member whose
// Name isn't a valid bare TOML key / DNS label, or nil if every member
// passes. Called before velocityBlockLines ever runs (network-config-
// ownership design §3.3b): without this, an invalid name is still caught —
// layer 2's parse-before-write check below still refuses to write an
// unparsable render — but the resulting error is a raw toml.Unmarshal
// message that names no server, which tells an owner nothing beyond "the
// proxy won't start." This check does not replace layer 2 (its parse-
// before-write stays as a backstop for shapes this one doesn't anticipate);
// it just reaches the same conclusion earlier, with a diagnosis.
func validateNetworkMemberNames(members []store.NetworkMember) error {
	for _, m := range members {
		if !validNetworkMemberName.MatchString(m.Name) {
			return fmt.Errorf("network member %q has a name that is not valid in velocity.toml (must be lowercase letters, digits, and hyphens only)", m.Name)
		}
	}
	return nil
}

// writeProxyNetworkConfig enforces the managed [servers] block (the
// network's backend entries plus try) and the two root scalars modern
// forwarding needs (online-mode, player-info-forwarding-mode) inside
// dataDir/velocity.toml — the proxy half of network-config-ownership; see
// writeBackendNetworkConfig above for the backend half.
//
// The caller (Provisioner.Provision/EnsureCurrent) is expected to invoke
// this ONLY for srv.Type == "VELOCITY" (network-config-ownership design
// §3.3b): calling it unconditionally the way writeBackendNetworkConfig is
// called would error on every ordinary backend, since — unlike the
// backend's NetworkID=="" gate — there is no no-op branch here for "wrong
// type": a networked PAPER backend
// legitimately has NetworkID set and must not be rejected just because this
// function got called on it by mistake, so the type check below is
// deliberately unconditional and fail-closed rather than a no-op.
//
// Four no-op cases, checked in this order after the type check:
//
//   - srv.NetworkID == "": srv isn't attached to any network yet (e.g. a
//     freshly created proxy before the owner links it) — nothing to route.
//   - srv.NetworkAuthMode == "": the network's auth mode hasn't been
//     sourced yet (store.Server.NetworkAuthMode is "" until
//     network-config-ownership Task 6; NOT a synonym for "premium"), same
//     no-op writeBackendNetworkConfig applies for the identical state.
//   - !srv.NetworkMembersComplete (network-config-ownership design §3.3b):
//     store.Server.NetworkMembersComplete distinguishes "no members" from
//     "couldn't build the member list". A PARTIAL list is more dangerous
//     than an empty one — it looks legitimate while silently dropping a
//     route — so the managed block is left exactly as it is and the file
//     isn't even opened for write.
//   - velocity.toml is absent, or present but empty: the image has not
//     written its stock config yet, and a file we have not seen is not a
//     file we may create (first live QA on DEV, 2026-08-18 — the blocker
//     this gate exists for, spec §3.3 "Поправка 2026-08-19"). Writing a
//     minimal config of our own is unrecoverable, not merely incomplete, and
//     both halves of the mechanism are somebody else's behaviour: itzg's
//     mc-image-helper skips its download for a path that already exists
//     ("The file /server/velocity.toml already exists"), and Velocity then
//     fills every section our file omits from its own built-in defaults —
//     [forced-hosts] included, which references lobby/factions/minigames,
//     the stock [servers] entries our file does not carry. Velocity calls
//     that configuration invalid and exits 1, on every start, forever. The
//     wiring instead lands on the NEXT start, once the image has put the
//     stock file there — the same "applies on restart" contract the panel
//     already states for every network change.
//
// Fail-closed, before any read/write:
//
//   - srv.Type != "VELOCITY": this file means nothing to any other type.
//   - srv.NetworkAuthMode neither "premium" nor "offline"
//     (resolveNetworkAuthMode, shared with the backend half): a third value
//     is a data error, not a guess-through case.
//   - any srv.NetworkMembers[i].Name that isn't valid as a bare TOML key /
//     DNS label (validateNetworkMemberNames, network-config-ownership design
//     §3.3b): checked last, after the three no-op gates above (nothing to
//     validate if the render would be a no-op anyway), but still strictly
//     before the file is ever opened. Without this check, layer 2 below
//     still refuses the write, but with a raw toml.Unmarshal error that
//     names no server — useless to an owner who only sees the proxy failing
//     to start.
func writeProxyNetworkConfig(srv store.Server, dataDir string) error {
	if srv.Type != "VELOCITY" {
		return fmt.Errorf("server type %q cannot carry a managed velocity.toml [servers] block (only VELOCITY proxies read it)", srv.Type)
	}
	if srv.NetworkID == "" {
		return unwireProxyNetworkConfig(dataDir)
	}
	if srv.NetworkAuthMode == "" {
		return nil
	}
	onlineMode, err := resolveNetworkAuthMode(srv.NetworkAuthMode)
	if err != nil {
		return fmt.Errorf("server %s: %w", srv.ID, err)
	}
	if !srv.NetworkMembersComplete {
		return nil
	}
	if err := validateNetworkMemberNames(srv.NetworkMembers); err != nil {
		return err
	}

	// Fourth no-op, and the one that cost a blocker (live QA on DEV,
	// 2026-08-18): no velocity.toml on disk yet, or an empty one. See this
	// function's doc. We may splice into the config the image ships; we may
	// never write one of our own.
	//
	// Read and written through the jail (os.OpenRoot, jailfs.go): the proxy's
	// owner can plant a symlink or a FIFO at velocity.toml from their own
	// plugin, and the pre-jail os.ReadFile followed the one and parked on the
	// other (sec-01). No data dir at all is the same no-op as no file in it.
	j, err := openJail(dataDir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer j.close()
	orig, err := j.readFile(velocityTOMLName)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	if len(orig) == 0 {
		return nil
	}

	// Read the PREVIOUS receipt before overwriting it: it is the only record of
	// the names we wrote last time, and a member that has since LEFT the network
	// is invisible to srv.NetworkMembers by definition (fix wave 2, I2). With the
	// markers gone — the normal state, not the exotic one — that departed entry
	// sits outside every span the render touches and survives forever.
	// network_port is per-node and reused after a detach, so in time the line
	// dials a DIFFERENT backend on the same node: /server <name> still works for
	// players, the secret does not match, and the kick has clean logs on both
	// sides. The unwire path already solved this by cutting from the receipt's
	// names; the render had the same receipt and was not reading it.
	prev, _ := readNetworkWiringReceipt(dataDir)

	// The receipt records WHICH [servers] keys are ours, before they are
	// written — the proxy's half of the ownership record the markers cannot
	// carry across a night-config rewrite (networkreceipt.go). Written on every
	// render, including the ones that change nothing, so that a proxy wired by
	// an earlier build acquires one on its next start. It records the CURRENT
	// membership only: the departed names are consumed by this very render, and
	// keeping them would make a name the owner later reuses look departed.
	if err := writeNetworkWiringReceipt(dataDir, networkWiringReceipt{
		NetworkID: srv.NetworkID,
		Members:   memberNames(srv.NetworkMembers),
	}); err != nil {
		return fmt.Errorf("network wiring receipt: %w", err)
	}

	content := spliceVelocityBlock(orig, srv.NetworkMembers, sweepMembers(srv.NetworkMembers, prev.Members), onlineMode)
	// layer 2 (network-config-ownership design §3.3b): parse before this is
	// ever eligible to reach disk. layer 1 covers every marker-loss shape we
	// know Velocity's own autosave + night-config TOML writer can produce,
	// but that mechanism (VelocityConfiguration.java's
	// CommentedFileConfig.autosave(), plus ConfigurationMigration entries
	// that call config.set(...) on a config-version bump) runs on a schedule
	// we don't control, against file states we don't fully enumerate — a
	// hand edit landing between two renders is the same class of "we didn't
	// predict this shape" case. The alternative to catching it here is
	// discovering it only when Velocity's own loader tries to read the file:
	// a crash-looping proxy, i.e. every backend behind it down, with reload
	// having silently applied nothing (spike journal §1). Parsing here turns
	// any of that into a returned Go error instead, which reaches the panel
	// and fails the start.
	if err := toml.Unmarshal(content, new(map[string]any)); err != nil {
		return fmt.Errorf("rendered velocity.toml would not parse, refusing to write it: %w", err)
	}
	if bytes.Equal(content, orig) {
		return nil
	}
	// The replacement inherits the owner of the file it replaces: every path
	// that reaches this point found a non-empty file on disk (the gate above
	// returns early otherwise).
	return j.writeOwnedAtomic(velocityTOMLName, content, 0o644, j.ownerOf(velocityTOMLName))
}

// velocityForwardingModeNone is what player-info-forwarding-mode goes back to
// when a proxy leaves every network: Velocity's own documented default, and
// the value the itzg-shipped file arrives with. Lowercase for the same reason
// velocityForwardingMode is (night-config resolves the enum with
// NAME_IGNORECASE), even though the stock file writes it uppercase.
const velocityForwardingModeNone = "none"

// unwireProxyNetworkConfig is writeProxyNetworkConfig run backwards for a
// proxy that belongs to no network (go-fix round 2, N2). Reachable through the
// panel's own delete-network dialog: store.DeleteNetworkCascade clears
// network_id on every attached server, and a network's proxies are attached
// servers (AddProxyToNetwork writes servers.network_id; migration 0066
// backfilled the anchor proxy of every existing network).
//
// Ownership is proven the same way the backend's is (networkreceipt.go): the
// receipt the render left, or a surviving marker. It is NOT proven by the
// entries themselves — an owner's own [servers] entry can dial 172.17.0.1 just
// as ours does, because that is the address the panel and the network guide
// print for them.
//
// The QA that found the backend's silent no-op saw this side behave correctly,
// but what it exercised was the RENDER with a member dropped from the list (a
// backend leaving a network whose proxy stays), not this function, which runs
// only when the PROXY ITSELF leaves every network. That path had the same
// marker-only gate; it survives today only because Velocity leaves velocity.toml
// alone while its config-version matches, and this file's own comments record
// that night-config rewrites it on an autosave or a version migration.
//
// Three things go back, and all three are ours by construction whenever we have
// that proof — the render never writes one without the other two:
//
//   - the managed [servers] span, which routed to backends this proxy no
//     longer serves;
//   - online-mode, back to Velocity's default true. An offline network's proxy
//     carries false, and a proxy still accepting any claimed username after
//     it stopped being part of an offline network is the security half of the
//     same leftover;
//   - player-info-forwarding-mode, back to "none": modern forwarding is the
//     network's wiring, and there is no network.
//
// Everything else is left exactly where it is — the three stock entries
// (lobby/factions/minigames), [forced-hosts], MOTD, limits (design §3.3b:
// foreign entries are not ours to touch).
//
// The stock try line is NOT restored, and that is a deliberate asymmetry
// rather than an oversight: velocityBlockLines absorbed it because the file
// the image ships arrives with try = ["lobby"] pointing at a backend nothing
// listens on (proven live on proxy.truetick.gg, eu-3, 2026-08-17). Handing
// that back would restore a broken default, not the owner's own setting.
//
// With the markers gone, the entries are found the way the RENDER finds them:
// by the member names, which the receipt kept (isOwnedTOMLLine — the same
// predicate spliceTOMLServersSection reconciles with, so a name is either ours
// on both paths or on neither). A receipt with no names still takes try and the
// stock comment it absorbed, because those are ours unconditionally once a
// render has run.
//
// Read and written through the jail, for the render's reasons (sec-01); a
// missing data dir is a no-op, as a missing velocity.toml is.
func unwireProxyNetworkConfig(dataDir string) error {
	receipt, wired := readNetworkWiringReceipt(dataDir)
	j, err := openJail(dataDir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer j.close()
	orig, err := j.readFile(velocityTOMLName)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			if wired {
				return removeNetworkWiringReceipt(dataDir)
			}
			return nil
		}
		return err
	}
	if !wired && !hasManagedMarker(orig) {
		return nil
	}
	lines := strings.Split(strings.TrimSuffix(string(orig), "\n"), "\n")
	// Sweep markers that migrated out of [servers] first (night-config binds a
	// comment to the entry that followed it at parse time, so our END marker
	// travels into the NEXT table on a rewrite). Doing this before the span cut
	// is what stops an outside marker from pairing with an inside one and
	// taking every line between them with it.
	lines = stripStrayTOMLMarkers(lines)
	lines = cutManagedTOMLSpan(lines)
	lines = cutOwnedServersEntries(lines, receipt.Members)
	lines = setTOMLRootScalar(lines, tomlRootOnlineModeLine, "online-mode = true")
	lines = setTOMLRootScalar(lines, tomlRootForwardingModeLine, fmt.Sprintf("player-info-forwarding-mode = %q", velocityForwardingModeNone))

	content := []byte(strings.Join(lines, "\n") + "\n")
	if err := toml.Unmarshal(content, new(map[string]any)); err != nil {
		return fmt.Errorf("velocity.toml would not parse after removing the managed [servers] block, refusing to write it: %w", err)
	}
	if !bytes.Equal(content, orig) {
		if err := j.writeOwnedAtomic(velocityTOMLName, content, 0o644, j.ownerOf(velocityTOMLName)); err != nil {
			return err
		}
	}
	return removeNetworkWiringReceipt(dataDir)
}

// cutOwnedServersEntries removes from the [servers] table every line the render
// itself owns: try, the stock comment that now describes OUR try, and each
// entry keyed by one of the member names the receipt recorded (isOwnedTOMLLine
// — literally the predicate the render reconciles with).
//
// This is what makes the removal marker-independent. cutManagedTOMLSpan above
// still handles the span when the markers did survive; this pass finishes the
// job when they did not, and is a no-op when the span cut already took the
// lines.
//
// Scoped to the [servers] table for the same reason spliceTOMLServersSection
// scopes its own use: outside it a member name means something else, or
// nothing, and lines outside the table are not ours to guess about.
func cutOwnedServersEntries(lines []string, members []string) []string {
	headerIdx := -1
	for i, ln := range lines {
		if tomlServersHeader.MatchString(ln) {
			headerIdx = i
			break
		}
	}
	if headerIdx < 0 {
		return lines
	}
	sectionEnd := len(lines)
	for i := headerIdx + 1; i < len(lines); i++ {
		if tomlSectionHeader.MatchString(lines[i]) {
			sectionEnd = i
			break
		}
	}
	named := make([]store.NetworkMember, 0, len(members))
	for _, name := range members {
		named = append(named, store.NetworkMember{Name: name})
	}
	out := make([]string, 0, len(lines))
	out = append(out, lines[:headerIdx+1]...)
	for i := headerIdx + 1; i < sectionEnd; i++ {
		if isOwnedTOMLLine(lines[i], named) {
			continue
		}
		out = append(out, lines[i])
	}
	out = append(out, lines[sectionEnd:]...)
	return out
}

// memberNames is the receipt's view of a member list: the names, which are the
// keys the [servers] entries carry, and nothing else. A port changes with a
// reallocation; the name is what identifies the line as ours.
func memberNames(members []store.NetworkMember) []string {
	if len(members) == 0 {
		return nil
	}
	names := make([]string, len(members))
	for i, m := range members {
		names[i] = m.Name
	}
	return names
}

// cutManagedTOMLSpan removes our managed span from inside the [servers] table.
// Scoped to that table on purpose: stripStrayTOMLMarkers has already swept
// every marker outside it, so anything still matching in here is part of the
// real span.
func cutManagedTOMLSpan(lines []string) []string {
	headerIdx := -1
	for i, ln := range lines {
		if tomlServersHeader.MatchString(ln) {
			headerIdx = i
			break
		}
	}
	if headerIdx < 0 {
		return lines
	}
	sectionEnd := len(lines)
	for i := headerIdx + 1; i < len(lines); i++ {
		if tomlSectionHeader.MatchString(lines[i]) {
			sectionEnd = i
			break
		}
	}
	beginIdx, endIdx := -1, -1
	for i := headerIdx + 1; i < sectionEnd; i++ {
		switch strings.TrimSpace(lines[i]) {
		case networkConfigBeginMarker:
			if beginIdx < 0 {
				beginIdx = i
			}
		case networkConfigEndMarker:
			if endIdx < 0 {
				endIdx = i
			}
		}
	}
	drop := make(map[int]bool)
	switch {
	case beginIdx >= 0 && endIdx > beginIdx:
		for i := beginIdx; i <= endIdx; i++ {
			drop[i] = true
		}
	default:
		if beginIdx >= 0 {
			drop[beginIdx] = true
		}
		if endIdx >= 0 {
			drop[endIdx] = true
		}
	}
	if len(drop) == 0 {
		return lines
	}
	out := make([]string, 0, len(lines))
	for i, ln := range lines {
		if !drop[i] {
			out = append(out, ln)
		}
	}
	return out
}

// velocityBlockLines renders the managed span's exact lines: the marker
// pair, one "name = \"172.17.0.1:port\"" entry per network member (indented
// to sit as a child of [servers]), and a try listing those same members in
// order.
//
// try is INSIDE the managed span, not left to the owner (network-config-
// ownership design §3.3b): the file the itzg image ships arrives with
// try = ["lobby"] pointing at a backend nothing listens on — proven live on
// proxy.truetick.gg (eu-3, 2026-08-17; network-config-ownership design
// §3.3b) — leaving it alone means leaving a proxy that sends players
// nowhere.
func velocityBlockLines(indent string, members []store.NetworkMember) []string {
	lines := make([]string, 0, len(members)+4)
	lines = append(lines, indent+networkConfigBeginMarker)
	names := make([]string, len(members))
	for i, m := range members {
		lines = append(lines, fmt.Sprintf("%s%s = %q", indent, m.Name, fmt.Sprintf("%s:%d", velocityBackendDialHost, m.Port)))
		names[i] = fmt.Sprintf("%q", m.Name)
	}
	// Minor 1 (task-5 fix round 1): try is ours now, so the stock comment
	// explaining it travels inside the managed span with it, instead of
	// being left dangling outside over what would otherwise read as an empty
	// spot (or, worse, an owner's own try = [...] typed under it, which used
	// to be silently erased on the next render — see isOwnedTOMLLine).
	lines = append(lines, indent+tomlTryComment)
	lines = append(lines, indent+"try = ["+strings.Join(names, ", ")+"]")
	lines = append(lines, indent+networkConfigEndMarker)
	return lines
}

// tomlRootOnlineModeLine / tomlRootForwardingModeLine match velocity.toml's
// two root-level scalars we own, at column 0 (no leading whitespace — an
// indented match would belong to a table, not the root; TOML tables can't
// nest a key of the same bare name at root by construction here). Table
// headers ("[section]") are also always column 0, which is what
// tomlSectionHeader uses to find the end of a table.
var (
	tomlRootOnlineModeLine     = regexp.MustCompile(`^online-mode[ \t]*=.*$`)
	tomlRootForwardingModeLine = regexp.MustCompile(`^player-info-forwarding-mode[ \t]*=.*$`)
	tomlServersHeader          = regexp.MustCompile(`^\[servers\][ \t]*(#.*)?$`)
	tomlSectionHeader          = regexp.MustCompile(`^\[`)
	tomlTryLine                = regexp.MustCompile(`^[ \t]*try[ \t]*=.*$`)
)

// tomlTryComment is the itzg-shipped stock comment explaining try — it now
// describes OUR try line (velocityBlockLines puts try inside the managed
// span, Ruling 4), so it travels inside the span with it (Minor 1, task-5
// fix round 1): stripped by exact text match from wherever it sits outside,
// re-emitted as part of the block every render.
const tomlTryComment = "# In what order we should try servers when a player logs in or is kicked from a server."

// spliceVelocityBlock returns orig with the two owned root scalars replaced
// in place and the managed [servers] span spliced into the existing
// [servers] table (creating one at EOF if the file has none yet) — the TOML
// analogue of spliceManagedBlock above, but deliberately a SEPARATE function
// (network-config-ownership design §3.3): TOML's rules for what a duplicate
// section means (a hard parse error, not YAML's silent last-wins) and its
// lack of indentation semantics make a shared implementation more dangerous
// than two small ones.
//
// Splice, never append (network-config-ownership design §3.3, spike P3): a
// second "[servers]" header is a hard TOML parse error, and bare scalars
// appended at EOF silently land in whatever table was last open
// ([packet-limiter] in the real fixture) without ever taking effect — the
// quieter and more dangerous failure of the two.
//
// orig is never empty: writeProxyNetworkConfig returns before calling this
// when the image has not written its stock config yet. This function used to
// carry an "empty orig -> write a minimal file" branch for the first-boot
// case, on a comment that was true by the letter ("the image downloads it
// then") and wrong by its consequence — the image skips the download for a
// file that is already there, and the minimal file it skipped over cannot
// boot. See writeProxyNetworkConfig's fourth no-op for the measured mechanism;
// the branch is gone rather than guarded so it cannot come back by looking
// harmless.
func spliceVelocityBlock(orig []byte, members, sweep []store.NetworkMember, onlineMode bool) []byte {
	onlineModeLine := fmt.Sprintf("online-mode = %t", onlineMode)
	forwardingModeLine := fmt.Sprintf("player-info-forwarding-mode = %q", velocityForwardingMode)

	lines := strings.Split(strings.TrimSuffix(string(orig), "\n"), "\n")
	lines = setTOMLRootScalar(lines, tomlRootOnlineModeLine, onlineModeLine)
	lines = setTOMLRootScalar(lines, tomlRootForwardingModeLine, forwardingModeLine)
	lines = spliceTOMLServersSection(lines, members, sweep)
	return []byte(strings.Join(lines, "\n") + "\n")
}

// sweepMembers is the set of [servers] keys THIS render is entitled to remove:
// the members it is about to write, plus every name the previous receipt says
// we wrote last time (fix wave 2, I2). The second half is the whole point — a
// member that left the network is absent from members by definition, and with
// the markers eaten nothing else in the file identifies its line as ours.
//
// Union, not replacement: the receipt is written before the render, so a crash
// between the two must not lose the current members from the sweep either.
// Ports are irrelevant here — isOwnedTOMLLine matches on the key alone — so the
// receipt's bare names travel as zero-port members.
func sweepMembers(members []store.NetworkMember, previous []string) []store.NetworkMember {
	if len(previous) == 0 {
		return members
	}
	seen := make(map[string]bool, len(members)+len(previous))
	out := make([]store.NetworkMember, 0, len(members)+len(previous))
	for _, m := range members {
		if seen[m.Name] {
			continue
		}
		seen[m.Name] = true
		out = append(out, m)
	}
	for _, name := range previous {
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		out = append(out, store.NetworkMember{Name: name})
	}
	return out
}

// setTOMLRootScalar replaces key's line in place if present (same line
// position every render — what keeps repeated renders idempotent), or
// inserts newLine right before the first table header if key is missing
// entirely (the position itzg's own stock file already uses). A file with no
// table header at all gets it appended at EOF.
func setTOMLRootScalar(lines []string, key *regexp.Regexp, newLine string) []string {
	for i, ln := range lines {
		if key.MatchString(ln) {
			lines[i] = newLine
			return lines
		}
	}
	for i, ln := range lines {
		if tomlSectionHeader.MatchString(ln) {
			out := make([]string, 0, len(lines)+1)
			out = append(out, lines[:i]...)
			out = append(out, newLine)
			out = append(out, lines[i:]...)
			return out
		}
	}
	return append(lines, newLine)
}

// tomlLineKeyMatches reports whether line (a raw [servers] line, indentation
// and all) assigns the TOML key name — either bare/unquoted (the form
// velocityBlockLines itself renders) or basic-string-quoted (a form an owner
// could hand-write). This is layer 1's structural anchor (network-config-
// ownership design §3.3b): a network member's NAME is known from
// srv.NetworkMembers independently of whatever the markers currently look
// like, so a line carrying that name is ours to reconcile even with both
// markers gone.
func tomlLineKeyMatches(line, name string) bool {
	trimmed := strings.TrimSpace(line)
	for _, key := range []string{name, strconv.Quote(name)} {
		rest, ok := strings.CutPrefix(trimmed, key)
		if !ok {
			continue
		}
		if strings.HasPrefix(strings.TrimLeft(rest, " \t"), "=") {
			return true
		}
	}
	return false
}

// isOwnedTOMLLine reports whether line is something writeProxyNetworkConfig
// itself owns and must never survive standing outside the managed span:
//   - the bare try = [...] line (itzg's stock entry, or a hand edit) — try
//     moved INSIDE the managed span (Ruling 4), so a bare line left standing
//     would leave two try keys in the same table, which TOML rejects
//     outright;
//   - its explanatory stock comment (Minor 1) — try is ours now, so the
//     comment describing it belongs with it, not orphaned above whatever
//     line happens to follow;
//   - an entry whose key is one of members' names (layer 1) — the structural
//     anchor that survives even when both markers are gone (the review's
//     Important finding: Velocity's own autosave + night-config's TOML
//     writer can drop a marker that has nothing attached to it).
func isOwnedTOMLLine(line string, members []store.NetworkMember) bool {
	if tomlTryLine.MatchString(line) {
		return true
	}
	if strings.TrimSpace(line) == tomlTryComment {
		return true
	}
	for _, m := range members {
		if tomlLineKeyMatches(line, m.Name) {
			return true
		}
	}
	return false
}

// spliceTOMLServersSection finds (or creates) the [servers] table and
// returns lines with the managed span spliced into it, in the position its
// previous occurrence held (or as the section's last child, on first
// render).
//
// Two things are stripped from OUTSIDE any valid marker span before the new
// block is inserted, regardless of whether markers are present at all
// (isOwnedTOMLLine): the bare try line plus its stock comment (Ruling 4 /
// Minor 1), and any entry whose key matches a name in `sweep` — layer 1's
// structural anchor, which is what keeps a render correct even when the marker
// pair itself has been lost (network-config-ownership design §3.3b).
//
// `members` is what gets WRITTEN; `sweep` is what may be REMOVED, and the two
// differ by exactly the members that have LEFT the network since the last
// render (sweepMembers, fix wave 2 I2). They used to be one list, which meant a
// departed member's entry was ours to write but nobody's to remove.
// The three other stock entries (lobby/factions/minigames) are left exactly
// where they are (network-config-ownership design §3.3b: foreign entries
// are not ours to touch), only try and our own named entries are ours to
// overwrite.
func spliceTOMLServersSection(lines []string, members, sweep []store.NetworkMember) []string {
	lines = stripStrayTOMLMarkers(lines)
	headerIdx := -1
	for i, ln := range lines {
		if tomlServersHeader.MatchString(ln) {
			headerIdx = i
			break
		}
	}
	if headerIdx < 0 {
		// No [servers] table at all: the only case allowed to create one,
		// appended at EOF — same convention spliceManagedBlock uses for a
		// missing root proxies: key.
		out := make([]string, 0, len(lines)+len(members)+4)
		out = append(out, lines...)
		out = append(out, "", "[servers]")
		out = append(out, velocityBlockLines("\t", members)...)
		return out
	}

	sectionEnd := len(lines)
	for i := headerIdx + 1; i < len(lines); i++ {
		if tomlSectionHeader.MatchString(lines[i]) {
			sectionEnd = i
			break
		}
	}

	beginIdx, endIdx := -1, -1
	for i := headerIdx + 1; i < sectionEnd; i++ {
		switch strings.TrimSpace(lines[i]) {
		case networkConfigBeginMarker:
			if beginIdx < 0 {
				beginIdx = i
			}
		case networkConfigEndMarker:
			if endIdx < 0 {
				endIdx = i
			}
		}
	}
	haveSpan := beginIdx >= 0 && endIdx > beginIdx

	// Isomorphic to spliceManagedBlock's Minor 1 handling, as a SEPARATE
	// implementation (network-config-ownership design §3.3: TOML's
	// duplicate-section/no-indentation-semantics rules make sharing one
	// function across formats more dangerous than two small ones). A single
	// surviving marker, or both present but in the wrong order, is stray
	// noise, not a region on its own: strip it here — removing the larger
	// index first so the smaller index doesn't shift — and fall through to
	// the by-name reconciliation below, the same path a file with no markers
	// at all takes.
	if !haveSpan {
		switch {
		case beginIdx >= 0 && endIdx >= 0:
			hi, lo := beginIdx, endIdx
			if lo > hi {
				hi, lo = lo, hi
			}
			lines = append(lines[:hi], lines[hi+1:]...)
			lines = append(lines[:lo], lines[lo+1:]...)
			sectionEnd -= 2
			beginIdx, endIdx = -1, -1
		case beginIdx >= 0:
			lines = append(lines[:beginIdx], lines[beginIdx+1:]...)
			sectionEnd--
			beginIdx = -1
		case endIdx >= 0:
			lines = append(lines[:endIdx], lines[endIdx+1:]...)
			sectionEnd--
			endIdx = -1
		}
	}

	kept := make([]string, 0, sectionEnd-headerIdx-1)
	insertPos := -1
	childIndent := ""
	childFound := false
	for i := headerIdx + 1; i < sectionEnd; i++ {
		if haveSpan && i == beginIdx {
			insertPos = len(kept)
		}
		if haveSpan && i >= beginIdx && i <= endIdx {
			continue
		}
		if isOwnedTOMLLine(lines[i], sweep) {
			continue
		}
		if !childFound && strings.TrimSpace(lines[i]) != "" {
			childIndent = lines[i][:leadingTOMLIndent(lines[i])]
			childFound = true
		}
		kept = append(kept, lines[i])
	}
	if !haveSpan {
		insertPos = len(kept)
	}

	indent := "\t"
	if childFound {
		indent = childIndent
	}
	block := velocityBlockLines(indent, members)

	newSection := make([]string, 0, len(kept)+len(block))
	newSection = append(newSection, kept[:insertPos]...)
	newSection = append(newSection, block...)
	newSection = append(newSection, kept[insertPos:]...)

	out := make([]string, 0, len(lines))
	out = append(out, lines[:headerIdx+1]...)
	out = append(out, newSection...)
	out = append(out, lines[sectionEnd:]...)
	return out
}

// stripStrayTOMLMarkers removes every managed-marker line that sits OUTSIDE
// the [servers] table, leaving the table's own contents untouched for the
// span logic below to reconcile.
//
// Marker scanning used to be asymmetric (whole-branch review M4): the YAML
// side sweeps the whole file, the TOML side only ever looked inside
// [servers]. A marker OUTSIDE the table was therefore never removed and
// accumulated one copy per render. That is not a hypothetical placement —
// it is precisely what night-config's TOML writer produces (design §3.3b): a
// comment is bound to the entry it preceded at parse time, and our END marker
// precedes the NEXT table's header, so a rewrite carries it into that table.
//
// Only our own two marker comments are removed, never any other line: foreign
// content outside the managed span is not ours to touch (§3.3). With no
// [servers] table at all, every marker in the file is by definition outside
// it and all are swept — the same whole-file behaviour the YAML side has.
func stripStrayTOMLMarkers(lines []string) []string {
	headerIdx, sectionEnd := -1, -1
	for i, ln := range lines {
		if tomlServersHeader.MatchString(ln) {
			headerIdx = i
			break
		}
	}
	if headerIdx >= 0 {
		sectionEnd = len(lines)
		for i := headerIdx + 1; i < len(lines); i++ {
			if tomlSectionHeader.MatchString(lines[i]) {
				sectionEnd = i
				break
			}
		}
	}
	out := make([]string, 0, len(lines))
	for i, ln := range lines {
		inSection := headerIdx >= 0 && i > headerIdx && i < sectionEnd
		if !inSection {
			switch strings.TrimSpace(ln) {
			case networkConfigBeginMarker, networkConfigEndMarker:
				continue
			}
		}
		out = append(out, ln)
	}
	return out
}

// leadingTOMLIndent counts s's leading spaces/tabs. The real fixture indents
// [servers] entries with tabs; TOML itself is indent-insensitive, but
// matching whatever the file already uses keeps a rendered diff readable.
func leadingTOMLIndent(s string) int {
	n := 0
	for n < len(s) && (s[n] == ' ' || s[n] == '\t') {
		n++
	}
	return n
}

// blockLines renders the managed block's exact lines — the marker pair plus
// the three keys PaperMC's modern-forwarding docs require under
// proxies.velocity (enabled, online-mode, secret) — indented to sit as a
// child of whichever proxies: section they get spliced into. online-mode
// here must match the proxy's own velocity.toml online-mode byte-for-byte —
// that's PaperMC's rule, not ours
// (docs.papermc.io/velocity/player-information-forwarding). The secret is
// QUOTED (whole-branch review I2). It used to be written bare on the argument
// that it is always a plain alnum token — but that argument rests on itzg's
// generator, i.e. on somebody else's behaviour that we neither control nor
// pin, and a purely numeric token IS alnum: unquoted, YAML decodes it as an
// integer and Paper reads the wrong type for a field whose mismatch shows up
// only as a failed login. %q also covers anything a hand-placed secret file
// could contain.
//
// This block never carries its own root "proxies:" key (network-config-
// ownership design §3.3, task-4 fix round 1 Critical 1): config/
// paper-global.yml routinely already HAS a proxies: section (bungee-cord,
// proxy-protocol from our own itzg patch) before we ever touch the file, and
// a second root proxies: key doesn't error in YAML the way a duplicate TOML
// table does — it silently keeps only the LAST occurrence, taking the
// first one's content (bungee-cord, proxy-protocol) down with it, with
// nothing in the loader's output to say so. spliceManagedBlock is what finds
// the existing section and nests this block inside it instead.
func blockLines(indent string, onlineMode bool, secret []byte) []string {
	child := indent + "  "
	return []string{
		indent + networkConfigBeginMarker,
		indent + "velocity:",
		child + "enabled: true",
		child + fmt.Sprintf("online-mode: %t", onlineMode),
		child + fmt.Sprintf("secret: %q", string(secret)),
		indent + networkConfigEndMarker,
	}
}

// writeVelocityBlock enforces blockLines's content inside dataDir's
// config/paper-global.yml, nested inside the file's existing proxies:
// section (spliceManagedBlock), and leaving every other line untouched — the
// same "preserve everything else" contract writeAcceptsTransfers
// (transfers.go) keeps for server.properties, adapted from a single line to
// a block.
//
// config/paper-global.yml does not exist before a server's first boot —
// Paper writes it, not itzg — so the common first call creates it fresh.
// EnsureCurrent re-renders it on every later wake; by then Paper has
// rewritten the file with its own defaults around whatever we last wrote (and
// dropped any comments in it, markers included — spliceManagedBlock handles
// that case by finding our branch by its position in proxies:, not just by
// its markers).
//
// Everything goes through the jail (os.OpenRoot, jailfs.go): the pre-jail
// os.Stat/os.ReadFile/os.MkdirAll followed a symlink the tenant planted on
// config/ or on the file, and the write went through the predictable
// paper-global.yml.tmp (sec-01).
func writeVelocityBlock(dataDir string, onlineMode bool, secret []byte) error {
	j, err := openJail(dataDir)
	if err != nil {
		return err
	}
	defer j.close()

	dirExisted, err := j.exists("config")
	if err != nil {
		return err
	}

	var orig []byte
	if b, err := j.readFile(paperGlobalRelPath); err == nil {
		orig = b
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}

	content := spliceManagedBlock(orig, onlineMode, secret)
	// Parse before this is ever eligible to reach disk — the YAML counterpart
	// of writeProxyNetworkConfig's TOML check, missing until the whole-branch
	// review (I2). The shape it is actually here for is a file with TWO root
	// proxies: keys (a hand edit, a restored older file, two guides pasted
	// together): rootProxiesLine finds the FIRST one, snakeyaml — the loader
	// Paper really uses — applies last-wins and does NOT error on the
	// duplicate (design §3.3), so our block would land in the section Paper
	// ignores. yaml.v3 rejects a duplicate mapping key, which is what turns
	// that into an error here.
	//
	// Deliberately BEFORE the "unchanged, skip the write" shortcut below, not
	// after: a file already carrying the duplicate renders to itself, so an
	// after-the-shortcut check would return nil and let writePropertiesKey
	// flip online-mode=false a moment later — a backend with no working
	// forwarding section and online-mode off believes whoever shows up
	// (§3.3a). The TOML side orders its own check the same way.
	//
	// Parse only, never re-serialise: a round-trip through yaml.v3 would drop
	// the file's comments, which is not ours to do.
	if err := yaml.Unmarshal(content, new(map[string]any)); err != nil {
		return paperGlobalParseRefusal(content, err)
	}
	if orig != nil && bytes.Equal(content, orig) {
		return nil
	}

	if !dirExisted {
		// We create config/ as root (the control-plane/agent's own uid); Paper
		// (game uid) writes more than paper-global.yml into it on first boot
		// and needs to be able to create files there, so it goes to the data
		// dir's owner as it is made — the same as the Geyser seed's subdirs
		// (bedrock.go): a no-op on a genuinely brand-new server (data dir is
		// still root until itzg's own first-boot chown), the fix on an
		// existing one.
		if err := j.mkdirAllOwned("config", j.ownerOf(".")); err != nil {
			return err
		}
	}
	return j.writeOwnedAtomic(paperGlobalRelPath, content, 0o644, j.inheritOwner(paperGlobalRelPath, orig != nil))
}

// paperGlobalParseRefusal wraps a yaml.Unmarshal failure with a cause only
// when we can see that cause in the file (go-fix round 2, N5).
//
// The check is deliberately broad — yaml.v3 rejects a duplicate mapping key at
// ANY depth — but the message used to name one cause for all of them: "a
// duplicate root proxies: key is the usual cause". For a duplicate nested
// inside settings: that sends the owner to a key which appears exactly once,
// in a section unrelated to the failure, while the real duplicate sits
// untouched and the server stays refused. A diagnosis that fits one measured
// shape must not be asserted over every shape (rule 5, applied to an error
// string the owner reads).
//
// So: count root proxies: keys. More than one IS the shape design §3.3
// measured on a live file (snakeyaml applies last-wins and silently takes
// proxies.proxy-protocol down with it), and that diagnosis stays. Otherwise
// the refusal states what happened and hands over the parser's own message,
// which names the offending key and line itself.
func paperGlobalParseRefusal(content []byte, err error) error {
	roots := 0
	for _, ln := range strings.Split(string(content), "\n") {
		if rootProxiesLine.MatchString(ln) {
			roots++
		}
	}
	if roots > 1 {
		return fmt.Errorf("rendered config/paper-global.yml would not parse, refusing to write it (it has %d duplicate root proxies: keys — Paper's own loader would silently keep only the last one): %w", roots, err)
	}
	return fmt.Errorf("rendered config/paper-global.yml would not parse, refusing to write it — fix the key the parser names below and start the server again: %w", err)
}

// rootProxiesLine matches a root-level "proxies:" key: column 0 (no leading
// whitespace — an indented "proxies:" belongs to something else and is not
// ours to touch), optionally followed by a trailing comment.
var rootProxiesLine = regexp.MustCompile(`^proxies:[ \t]*(#.*)?$`)

// spliceManagedBlock returns orig with the managed velocity: branch nested
// inside the file's existing root proxies: section — never introducing a
// SECOND root proxies: key (network-config-ownership design §3.3, task-4 fix
// round 1 Critical 1). Two paths, tried in order:
//
//  1. Both markers present, in file order: the steady-state re-render of our
//     own block, wherever it currently sits. Replace the span between and
//     including the markers in place — same position, every other line
//     untouched — which is what keeps repeated renders idempotent.
//
//     Exactly one marker present (a hand edit or partial file surgery left
//     one behind, task-4 fix round 1 Minor 1) is stray noise, not a region:
//     drop just that line and fall through to path 2 as if no markers
//     existed at all — the alternative, treating it as "no markers found"
//     without cleanup, is what used to append a second copy at EOF.
//
//  2. No clean marker pair: find the root proxies: section. If it has an
//     existing velocity: child — ours with the markers stripped by a Paper
//     rewrite (Paper does not preserve comments when it re-serializes a file
//     it owns), or a foreign default Paper itself seeded on first boot —
//     delete that child and its whole subtree and remember where it stood;
//     the new block goes back to that exact spot, so a file that has already
//     lost its markers once still converges to the same bytes as one that
//     never did. No existing velocity: child: the new block becomes the
//     section's first child, indented to match its siblings (or 2 spaces if
//     it has none). No root proxies: at all: append one at EOF — the only
//     case that creates the root key — with the block as its 2-space-indent
//     child; this is what a server's very first boot looks like, before
//     Paper has written the file at all.
func spliceManagedBlock(orig []byte, onlineMode bool, secret []byte) []byte {
	if len(orig) == 0 {
		return []byte("proxies:\n" + strings.Join(blockLines("  ", onlineMode, secret), "\n") + "\n")
	}

	lines := strings.Split(strings.TrimSuffix(string(orig), "\n"), "\n")

	beginIdx, endIdx := -1, -1
	for i, ln := range lines {
		switch strings.TrimSpace(ln) {
		case networkConfigBeginMarker:
			if beginIdx < 0 {
				beginIdx = i
			}
		case networkConfigEndMarker:
			if endIdx < 0 {
				endIdx = i
			}
		}
	}

	// Path 1: both markers found — splice the span in place.
	if beginIdx >= 0 && endIdx > beginIdx {
		indent := lines[beginIdx][:leadingSpaces(lines[beginIdx])]
		block := blockLines(indent, onlineMode, secret)
		out := make([]string, 0, len(lines)-(endIdx-beginIdx+1)+len(block))
		out = append(out, lines[:beginIdx]...)
		out = append(out, block...)
		out = append(out, lines[endIdx+1:]...)
		return []byte(strings.Join(out, "\n") + "\n")
	}

	// Minor 1: at most one stray marker line survives. It isn't a region on
	// its own — strip it so it doesn't linger forever (the section search
	// below only ever matches "velocity:", never a marker comment).
	// Also handle the case where both markers exist but in reverse order
	// (endIdx < beginIdx from hand edit or line swap): remove both by
	// descending index to avoid shifting remaining indices.
	if beginIdx >= 0 && endIdx >= 0 && endIdx < beginIdx {
		// Both markers found but in wrong order, remove by descending index
		lines = append(lines[:beginIdx], lines[beginIdx+1:]...)
		lines = append(lines[:endIdx], lines[endIdx+1:]...)
	} else if beginIdx >= 0 {
		lines = append(lines[:beginIdx], lines[beginIdx+1:]...)
	} else if endIdx >= 0 {
		lines = append(lines[:endIdx], lines[endIdx+1:]...)
	}

	proxiesIdx, _, childIndent, childFound := rootProxiesSection(lines)
	// Path 2, step 5: no root proxies: at all — the only case allowed to
	// create it.
	if proxiesIdx < 0 {
		lines = append(lines, "proxies:")
		lines = append(lines, blockLines("  ", onlineMode, secret)...)
		return []byte(strings.Join(lines, "\n") + "\n")
	}

	insertAt := proxiesIdx + 1
	blockIndent := "  "
	if childFound {
		blockIndent = childIndent
		// Same locator the unwire uses (findVelocityChildSpan): whatever the
		// render replaces here is exactly what a detach removes, and neither
		// side depends on our marker comments having survived.
		if veloStart, veloEnd, ok := findVelocityChildSpan(lines); ok {
			insertAt = veloStart
			lines = append(lines[:veloStart], lines[veloEnd:]...)
		}
	}

	block := blockLines(blockIndent, onlineMode, secret)
	out := make([]string, 0, len(lines)+len(block))
	out = append(out, lines[:insertAt]...)
	out = append(out, block...)
	out = append(out, lines[insertAt:]...)
	return []byte(strings.Join(out, "\n") + "\n")
}

// leadingSpaces counts s's leading ASCII spaces. YAML output from Paper/itzg
// only ever uses spaces for indentation, never tabs.
func leadingSpaces(s string) int {
	n := 0
	for n < len(s) && s[n] == ' ' {
		n++
	}
	return n
}

// writePropertiesKey enforces key=value in dataDir/server.properties,
// preserving every other line byte-for-byte and skipping the write when the
// file already matches. This is writeAcceptsTransfers's exact enforce-each-
// boot technique (transfers.go), generalized from the one hardcoded key to
// any key — kept as its own copy here rather than a shared helper because
// this change's scope is networkconfig.go + provision.go, not a
// transfers.go refactor. Like writeAcceptsTransfers it reads and writes
// through the jail (os.OpenRoot, jailfs.go), so a symlink or FIFO the tenant
// planted at server.properties, or at the old predictable
// server.properties.tmp, can no longer steer or park it (sec-01).
func writePropertiesKey(dataDir, key, value string) error {
	j, err := openJail(dataDir)
	if err != nil {
		return err
	}
	defer j.close()
	prefix := key + "="

	var orig []byte
	var lines []string
	if b, err := j.readFile("server.properties"); err == nil {
		orig = b
		lines = strings.Split(strings.TrimRight(string(b), "\n"), "\n")
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}

	out := make([]string, 0, len(lines)+1)
	replaced := false
	for _, ln := range lines {
		if strings.HasPrefix(strings.TrimSpace(ln), prefix) {
			if replaced {
				continue
			}
			ln = prefix + value
			replaced = true
		}
		out = append(out, ln)
	}
	if !replaced {
		out = append(out, prefix+value)
	}
	content := []byte(strings.Join(out, "\n") + "\n")
	if orig != nil && bytes.Equal(content, orig) {
		return nil
	}
	// Same-dir temp + rename, never a truncate-in-place (a deploy restart can
	// SIGKILL an in-flight wake), with the replacement handed to the replaced
	// file's owner — or, for a new file, the data dir's — before the rename: a
	// failed chown aborts the write rather than publish a file the game
	// container cannot write to (incident 2026-07-20, elmsmp).
	return j.writeOwnedAtomic("server.properties", content, 0o644, j.inheritOwner("server.properties", orig != nil))
}
