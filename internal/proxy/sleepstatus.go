package proxy

import "strings"

// ownerMOTDLines splits the owner's MOTD the way Paper will show it: the
// panel field stores a literal backslash-n (validateMotd refuses control
// characters) and server.properties' Java Properties loader turns it into a
// line break. The list shows two lines at most; an empty second line (a
// trailing "\n") counts as a one-line MOTD.
func ownerMOTDLines(motd string) []string {
	if motd == "" {
		return nil
	}
	lines := strings.Split(strings.ReplaceAll(motd, `\n`, "\n"), "\n")
	if len(lines) > 2 {
		lines = lines[:2]
	}
	if len(lines) == 2 && lines[1] == "" {
		lines = lines[:1]
	}
	return lines
}

// sleepDescription is the visible text of a sleeping server's list entry
// (ADR-0080): a two-line MOTD stays whole, a one-line MOTD keeps the grey
// sleep line under it, no MOTD shows the sleep line alone. The sleep line
// also always rides in the player-count tooltip (see serve).
func sleepDescription(ownerMOTD, sleepLine string) string {
	switch lines := ownerMOTDLines(ownerMOTD); len(lines) {
	case 0:
		return sleepLine
	case 1:
		return lines[0] + "\n§7" + sleepLine
	default:
		return lines[0] + "\n" + lines[1]
	}
}
