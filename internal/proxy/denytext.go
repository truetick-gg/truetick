package proxy

import (
	"errors"

	"mchost/internal/lifecycle"
	"mchost/internal/protocol"
)

// NoServerMsg answers a join or ping whose address routes nowhere here: an
// unknown or mistyped hostname, a deleted server, or a private network member
// (answered exactly like a missing one, see ErrNoServer). "found" and "try
// again" are deliberate: right after a server moves nodes, a player whose DNS
// still points at the old node reaches an edge that no longer holds it until
// the record's TTL runs out — "there is no such server" would be false then.
const NoServerMsg = "No truetick.gg server found at this address. Check the address and try again."

// IPJoinMsg answers a join or ping addressed to a bare IP that routes nowhere:
// every server behind a node shares that node's IP, so only the name says
// which server the player meant.
const IPJoinMsg = "Join with the server's address (like yourserver.truetick.gg), not an IP address."

// UnreachableMsg answers when the lookup itself failed: the node's
// EdgeService did not answer (mid-deploy, crashed), or the front-proxy has no
// route table yet or could not reach the node. The server may well exist, so
// this must never read as "no such server".
const UnreachableMsg = "truetick.gg can't reach this server right now. Try again shortly."

// BackendNoAnswerMsg: Ensure reported the server up, but its port did not
// accept the connection — it crashed or stopped moments ago, is restarting,
// or its port just changed. Nothing more specific is known at that point.
const BackendNoAnswerMsg = "This server didn't answer. Try again shortly."

// ColdWakeThrottledMsg answers a join refused by the per-IP cold-wake limit
// (ADR-0036 layer B), which counts joins that would wake a sleeping server,
// per client IP, in a sliding window (wakeRateMax/wakeRateWindow in config).
// No number: the window is configuration, and how long until a slot frees
// depends on when the earlier joins happened.
const ColdWakeThrottledMsg = "Too many joins to sleeping servers from your IP address recently. Try again later."

// proxiedColdWakeThrottledMsg is ColdWakeThrottledMsg for a network port
// (HandleFixed). The address the limiter counted there is the proxy that
// dialed the port — the network's Velocity, or the owner's own proxy on an
// external backend port — shared by every player on it; players do not
// connect to that port themselves, so "your IP address" would be false.
const proxiedColdWakeThrottledMsg = "Too many joins to sleeping servers came through this network's proxy recently. Try again later."

// UnroutedMsg is the reply for a routing host that resolved to no server.
func UnroutedMsg(routingHost string) string {
	if protocol.IsIPLiteral(routingHost) {
		return IPJoinMsg
	}
	return NoServerMsg
}

// SlowWakeMsg is deliberately ETA-free: a cold first boot can take minutes
// (modpack install), so we promise nothing beyond "rejoin" (spec §4). Shared
// by the hold path (proxy.go's WakeHoldTimeout kick) and the limbo session's
// maxWait kick (internal/limbo) — single source, like WakeDenyMessage below.
const SlowWakeMsg = "Still waking up. Rejoin shortly.\nPowered by truetick.gg"

// ownerActionMsg is the one text for every refusal only the owner can clear:
// an empty wallet, an unverified email, the disk quota, a suspended account.
// It never says which: the player joining is often a stranger to the owner's
// account, and the owner's panel already names the reason and the fix
// (wallet start hint, VerifyBanner, QuotaStatus, SuspendedBanner — the last
// points at support, reachable from the panel's support widget). It never
// says "try again": retrying cannot help until the owner acts.
const ownerActionMsg = "This server can't start right now. Its owner needs to act in the panel."

// WakeDenyMessage maps an Ensure error to the honest player-facing kick text.
// Single source for the hold path and the limbo session (spec §6). Texts are
// hard-rule-5 audited — change them only via the honesty-invariant skill.
func WakeDenyMessage(err error) string {
	msg := "This server is currently unavailable. Try again shortly."
	switch {
	case errors.Is(err, lifecycle.ErrStartFailedLatched):
		// No notification claim: on any node, only a Discord webhook the owner
		// configured is notified of a latch (agent-node start failures reach it
		// through control's SetStartHooks since B12), and many owners set none.
		// What IS true on every node: the latched
		// state and the crash log reach the panel (ReportState +
		// ReportStartError on agents), where StartFailure shows them with a
		// Retry — the only thing that re-enables auto-wake.
		msg = "This server failed to start. Its owner can see why in the panel."
	case errors.Is(err, lifecycle.ErrInsufficientBalance),
		errors.Is(err, lifecycle.ErrEmailNotVerified),
		errors.Is(err, lifecycle.ErrOverQuota),
		errors.Is(err, lifecycle.ErrAccountFrozen):
		msg = ownerActionMsg
	case errors.Is(err, lifecycle.ErrNodeAtCapacity):
		// The node's guaranteed cores/RAM are all spoken for (admission
		// refuses rather than oversell). Room comes back as other servers on
		// the node sleep or stop, so "later" is the honest advice — with no
		// promised time. No "the owner can move it": both panel move paths
		// refuse every server moveBlockerRefusal blocks (per-server database,
		// network member, external backend port, mid-install — so every
		// HandleFixed target), refuse inside the move cooldowns, and find
		// nothing when no node has room; the edge knows none of that about
		// this server. The panel shows its move offer wherever one exists.
		msg = "This server's machine is full right now. Try again later."
	case errors.Is(err, lifecycle.ErrNodeLowOnDisk):
		// NOT an owner-action refusal: the node's own free disk is below the
		// floor, which no owner can fix (the in-region move offer is gated on
		// cores/RAM, not disk). Operators are paged for it (lowdisk.go), so
		// the honest advice is to come back later — with no promised time.
		msg = "This server's machine is low on disk space right now. Try again later."
	case errors.Is(err, lifecycle.ErrStartCoolingDown):
		msg = "This server is recovering from a failed start. Try again in a few minutes."
	case errors.Is(err, lifecycle.ErrFreeGrantExhausted):
		// Honest: topping up does NOT wake a free server (the grant gate
		// ignores balance) — the real path is the monthly reset or
		// switching plans in the panel. Mirrors internal/email/freetier.go
		// and internal/discordbot/render.go's notify copy.
		msg = "Free hours used up for this month. They reset on the 1st, or the owner can switch the server to a paid plan in the panel."
	case errors.Is(err, lifecycle.ErrFreePoolBusy):
		// Honest: the free pool is a shared node-capacity budget, not
		// billing — no "top up to skip the pool" false promise.
		msg = "Free pool is busy right now. Try again in a bit."
	case errors.Is(err, lifecycle.ErrSpendCapReached):
		// Honest: topping up does NOT lift a spend cap (it's a policy
		// ceiling the owner set, not a balance gate) — the real paths are
		// raising the cap in the panel or the monthly reset on the 1st.
		msg = "Monthly spend cap reached. The owner can raise it, or the server wakes on the 1st."
	case errors.Is(err, lifecycle.ErrWakeOnJoinDisabled):
		// Honest: topping up or retrying does NOT help — the owner chose
		// manual-start-only. Mirrors manualWakeOffMsg (fast path).
		msg = manualWakeOffMsg
	case errors.Is(err, lifecycle.ErrServerMoving):
		// Honest: no ETA — nothing measures transfer progress yet (task 5
		// review finding 2/4). Own tailored copy for this audience, like
		// every other case here — NOT internal/api's lifecycle.
		// ErrServerMovingText (that's the panel/admin-console text; a
		// Minecraft client kick message is a different audience).
		//
		// Generalized to "moved or renamed" (ADR-0083, Task 17, fix
		// round 1 item 1): RenameServer latches an id on the SAME shared
		// Inflight a move does, so this error fires for a rename exactly
		// as it does for a move, and "moving to another node" would be
		// false for a player joining a server stuck mid-rename.
		msg = "This server is being moved or renamed. Try again shortly."
	}
	return msg
}
