package bridge

import (
	"regexp"
	"strings"
)

// EventKind identifies the type of a parsed Minecraft log event.
type EventKind int

const (
	// KindChat is a player chat message.
	KindChat EventKind = iota
	// KindJoin is a player joining the game.
	KindJoin
	// KindLeave is a player leaving the game.
	KindLeave
	// KindDeath is a player death message.
	KindDeath
)

// Event is a single game event parsed from a Minecraft server log line.
type Event struct {
	Kind   EventKind
	Player string
	Text   string
}

// namePat is a player name as the server logs it: a Java name, or one leading
// non-name character and then a name — Floodgate gives Bedrock players a
// prefixed name ("." by default), the same tolerance players.plausibleName
// applies. The prefix can't be whitespace or a bracket, so a tag such as
// "[Rcon]" or a stray "<" never passes for one.
const namePat = `[A-Za-z0-9_]{3,16}|[^\sA-Za-z0-9_<>\[\]][A-Za-z0-9_]{1,15}`

var (
	// prefixRe matches the console prefix of an INFO line in each shape a
	// server's docker stdout carries (captured 2026-09-23, see parser_test.go):
	//   Vanilla, Fabric:  [23:15:18] [Server thread/INFO]:
	//   Forge, NeoForge:  [23:20:49] [Server thread/INFO] [minecraft/MinecraftServer]:
	//   Paper, Purpur:    [23:10:11 INFO]:
	prefixRe = regexp.MustCompile(`^(?:\[[0-9:]+\] \[[^\]]*/INFO\](?: \[[^\]]+\])?|\[[0-9:]+ INFO\]): `)
	chatRe   = regexp.MustCompile(`^(?:\[Not Secure\] )?<(` + namePat + `)> (.+)$`)
	joinRe   = regexp.MustCompile(`^(` + namePat + `) (joined|left) the game$`)
	deathRe  = regexp.MustCompile(`^(` + namePat + `) ((?:was slain by|was shot by|was killed by|was blown up by|was squashed by|drowned|blew up|burned to death|fell from a high place|fell out of the world|hit the ground too hard|starved to death|suffocated in a wall|tried to swim in lava|withered away|froze to death|experienced kinetic energy).*)$`)
)

// Parse extracts a chat/join/leave/death Event from a raw Minecraft server
// log line; ok is false for every other line (non-INFO, Rcon/Server/plugin
// tags, startup noise, blank bodies).
func Parse(line string) (Event, bool) {
	// Strip the console prefix (any shape prefixRe knows) + `: `.
	// Only INFO lines carry chat/join/leave/death.
	idx := prefixRe.FindStringIndex(line)
	if idx == nil {
		return Event{}, false
	}

	// Remove the prefix from the line
	body := line[idx[1]:]

	// Reject lines still starting with `[` (Rcon/Server/plugin tags)
	// EXCEPT the `[Not Secure] ` chat prefix which chatRe itself consumes
	if strings.HasPrefix(body, "[") && !chatRe.MatchString(body) {
		return Event{}, false
	}

	// Try chat
	if matches := chatRe.FindStringSubmatch(body); matches != nil {
		return Event{Kind: KindChat, Player: matches[1], Text: matches[2]}, true
	}

	// Try join/leave
	if matches := joinRe.FindStringSubmatch(body); matches != nil {
		kind := KindJoin
		if matches[2] == "left" {
			kind = KindLeave
		}
		return Event{Kind: kind, Player: matches[1], Text: ""}, true
	}

	// Try death
	if matches := deathRe.FindStringSubmatch(body); matches != nil {
		return Event{Kind: KindDeath, Player: matches[1], Text: matches[2]}, true
	}

	return Event{}, false
}
