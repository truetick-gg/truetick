package gen

import "sort"

// This file is HAND-OWNED — cmd/limbogen never writes it. The packet tables and
// registry blobs next to it are generated, but which protocols the wake-limbo
// engine is allowed to speak is a human decision (live-client QA), and keeping
// it out of the generated file means a codegen re-run cannot silently demote a
// protocol that QA already promoted.
//
// A protocol listed here still only reaches a player when the node's
// limbo.enabled flag is on (default false, see cmd/controlplane/config.go); a
// protocol absent here falls back to the proven login-screen hold path.

// supportedProtocols is the set of protocol versions the engine may speak.
// Every entry must have a PacketIDs table and config_pre/config_post blobs
// (pinned by TestSupportedProtocolsHaveGeneratedTables).
//
// Status 2026-07-14: the full generated range is open for DEV live-QA — the
// DEV test server runs 1.21.11 (protocol 774), so pinning the set to one
// protocol would have sent the QA client down the hold path instead of the
// limbo. These are wire-verified against generated tables and the e2e walk,
// but only 769 had been through a real launcher then. (The prod edges of the
// time, NA and EU, were switched to limbo.enabled=true in v2026.07.14-3 after
// a live 1.21.11 QA — docs/STATUS.md.)
//
// Status 2026-09-23: 775-777 (26.1.x, 26.2, 26.3 — every release since
// 1.21.11; the launcher's default profile tracks the newest) are open. Beyond
// the walk, every packet the engine sends them
// was decoded by the matching Mojang server jar's own codecs
// (`cmd/limbogen -codeccheck`), which is how the four 26.x layout changes were
// found and fixed. None of them has been through a real launcher yet: DEV QA
// with the vanilla 26.1/26.2/26.3 launchers comes first. CD never recreates
// the edge, on DEV or in prod, so players only get this set where an edge has
// been redeployed by hand (docs/ops/deploy.md, "Когда ОБЯЗАН передеплоить
// edge").
var supportedProtocols = map[int]bool{
	766: true, // 1.20.6
	767: true, // 1.21.1
	768: true, // 1.21.3
	769: true, // 1.21.4
	770: true, // 1.21.5
	771: true, // 1.21.6
	772: true, // 1.21.8
	773: true, // 1.21.10
	774: true, // 1.21.11
	775: true, // 26.1, 26.1.1, 26.1.2
	776: true, // 26.2
	777: true, // 26.3
}

// Supported reports whether the wake-limbo engine may speak proto. Protocols
// with a generated PacketIDs/blob but Supported() == false exist so the set can
// be widened without a codegen re-run.
func Supported(proto int) bool {
	return supportedProtocols[proto]
}

// SupportedProtocols returns the supported set in ascending order, so its last
// element is the newest protocol the engine speaks — what cmd/limbofresh
// compares Mojang's newest release against.
func SupportedProtocols() []int {
	out := make([]int, 0, len(supportedProtocols))
	for p, ok := range supportedProtocols {
		if ok {
			out = append(out, p)
		}
	}
	sort.Ints(out)
	return out
}
