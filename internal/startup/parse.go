// Package startup turns itzg/Minecraft dedicated-server boot logs into a coarse
// progress signal for the panel. Markers used ("Preparing spawn area: N%",
// "Done (") are stable vanilla-MC server logs — see the design doc's
// known-coupling note.
package startup

import (
	"regexp"
	"strconv"
	"strings"
)

// Phase values, ordered earliest→latest.
const (
	PhaseStarting    = "starting"
	PhaseLoadingMods = "loading_mods"
	PhaseGenWorld    = "generating_world"
	PhaseReady       = "ready"
)

// Progress is the parsed boot state. Percent is meaningful only for
// generating_world (0 otherwise; 100 for ready).
type Progress struct {
	Phase   string
	Percent int32
}

var spawnRe = regexp.MustCompile(`Preparing spawn area: (\d+)%`)

// Parse derives the furthest-reached boot phase from recent log text. modded
// lets us label the pre-worldgen window as loading_mods (no loader-specific
// strings needed).
func Parse(logs string, modded bool) Progress {
	// The "Done (" marker is the vanilla "Done (Ns)! For help" ready line.
	if strings.Contains(logs, "Done (") {
		return Progress{PhaseReady, 100}
	}
	if m := spawnRe.FindAllStringSubmatch(logs, -1); len(m) > 0 {
		pct, _ := strconv.Atoi(m[len(m)-1][1]) // last occurrence — percent climbs
		return Progress{PhaseGenWorld, int32(pct)}
	}
	if modded {
		return Progress{PhaseLoadingMods, 0}
	}
	return Progress{PhaseStarting, 0}
}
