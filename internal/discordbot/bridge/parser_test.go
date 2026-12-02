package bridge

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestParse(t *testing.T) {
	cases := []struct {
		line string
		want Event
		ok   bool
	}{
		// Hand-written, in the vanilla/Fabric stdout shape (the captures below
		// confirm it) — NOT Paper/Purpur, whose console prints `[HH:MM:SS INFO]: `.
		{`[12:34:56] [Server thread/INFO]: <Steve> hello world`, Event{KindChat, "Steve", "hello world"}, true},
		{`[12:34:56] [Server thread/INFO]: [Not Secure] <Steve> hi`, Event{KindChat, "Steve", "hi"}, true},
		{`[12:34:56] [Server thread/INFO]: Steve joined the game`, Event{KindJoin, "Steve", ""}, true},
		{`[12:34:56] [Server thread/INFO]: Steve left the game`, Event{KindLeave, "Steve", ""}, true},
		{`[12:34:56] [Server thread/INFO]: Steve was slain by Zombie`, Event{KindDeath, "Steve", "was slain by Zombie"}, true},
		{`[12:34:56] [Server thread/INFO]: Steve drowned`, Event{KindDeath, "Steve", "drowned"}, true},
		// Forge/NeoForge shape (bracketed logger before the colon); Fabric prints
		// the vanilla shape above
		{`[12:34:56] [Server thread/INFO] [minecraft/MinecraftServer]: <Alex> modded hi`, Event{KindChat, "Alex", "modded hi"}, true},
		{`[12:34:56] [Server thread/INFO] [minecraft/PlayerList]: Alex joined the game`, Event{KindJoin, "Alex", ""}, true},
		// anti-fixtures: MUST NOT match
		{`[12:34:56] [Server thread/INFO]: [Rcon] <Steve> fake`, Event{}, false},
		{`[12:34:56] [Server thread/INFO]: [Server] announcement`, Event{}, false},
		{`[12:34:56] [Server thread/INFO]: Done (3.14s)! For help, type "help"`, Event{}, false},
		{`[12:34:56] [Worker-Main-1/INFO]: Preparing spawn area: 85%`, Event{}, false},
		{`[12:34:56] [Server thread/WARN]: Steve moved too quickly!`, Event{}, false}, // WARN level: skip
		// blank plugin log lines: logger.info("") renders the prefix with an empty
		// body — must return false, never panic
		{`[12:34:56] [Server thread/INFO]: `, Event{}, false},
		{`[12:34:56] [Server thread/INFO]:  `, Event{}, false}, // single-space body
	}

	for i, tc := range cases {
		got, ok := Parse(tc.line)
		if ok != tc.ok || (ok && (got.Kind != tc.want.Kind || got.Player != tc.want.Player || got.Text != tc.want.Text)) {
			t.Errorf("case %d: Parse(%q) = {Kind:%d Player:%q Text:%q}, %v; want {Kind:%d Player:%q Text:%q}, %v",
				i, tc.line, got.Kind, got.Player, got.Text, ok, tc.want.Kind, tc.want.Player, tc.want.Text, tc.ok)
		}
	}
}

// ---- captured fixtures (project rule: a parser fixture is a capture) --------
//
// testdata/*.json hold every line dockerEngine.TailLogs returned — the bridge's
// exact input — from a real itzg/minecraft-server container, captured
// 2026-09-23 on a local stand: image tag as internal/provision picks it for the
// version (java25 for 1.21.11, java17 for 1.20.1, java21 for 1.21.1), env as
// BuildEnv sets it (EULA, CREATE_CONSOLE_IN_PIPE, MEMORY, ENABLE_RCON), plus
// ONLINE_MODE=FALSE for the offline test client — hence the [Not Secure] tag on
// every chat line. Builds: Paper 1.21.11-132, Purpur 1.21.11-2568, Vanilla
// 1.21.11, Fabric 1.21.11 (loader 0.19.5), Forge 47.4.10 (1.20.1), NeoForge
// 21.1.251 (1.21.1).
//
// The same scripted session ran on each: B14Cap (a Java client, mineflayer
// 4.37.1) joins, chats, dies three ways — a 40-block fall, /damage by a zombie,
// /kill (printed as "was killed", which deathRe does not list) — chats again;
// then .B14Bedrock joins under Floodgate's default "." username prefix (a Java
// client: the server logs the same lines it logs for a Floodgate player; no
// Bedrock client was captured), chats, falls, and both leave. On vanilla the
// fall damage never registered for the test client, so its capture has no fall
// deaths.

// sessionEvents is what the bridge must relay from that session, in order.
var sessionEvents = []Event{
	{KindJoin, "B14Cap", ""},
	{KindChat, "B14Cap", "hello from the b14 capture"},
	{KindDeath, "B14Cap", "fell from a high place"},
	{KindDeath, "B14Cap", "was slain by Zombie"},
	{KindChat, "B14Cap", "second message after respawn"},
	{KindJoin, ".B14Bedrock", ""},
	{KindChat, ".B14Bedrock", "hi from a floodgate-style name"},
	{KindDeath, ".B14Bedrock", "fell from a high place"},
	{KindLeave, ".B14Bedrock", ""},
	{KindLeave, "B14Cap", ""},
}

// vanillaSessionEvents is sessionEvents without the two fall deaths the
// vanilla server never logged.
var vanillaSessionEvents = []Event{
	{KindJoin, "B14Cap", ""},
	{KindChat, "B14Cap", "hello from the b14 capture"},
	{KindDeath, "B14Cap", "was slain by Zombie"},
	{KindChat, "B14Cap", "second message after respawn"},
	{KindJoin, ".B14Bedrock", ""},
	{KindChat, ".B14Bedrock", "hi from a floodgate-style name"},
	{KindLeave, ".B14Bedrock", ""},
	{KindLeave, "B14Cap", ""},
}

func loadCapture(t *testing.T, name string) []string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatalf("read capture: %v", err)
	}
	var lines []string
	if err := json.Unmarshal(b, &lines); err != nil {
		t.Fatalf("decode capture %s: %v", name, err)
	}
	return lines
}

// checkCapture runs Parse over every captured line — boot noise, RCON
// feedback, WARN lines and all — and requires exactly want, in order.
func checkCapture(t *testing.T, capture string, want []Event) {
	t.Helper()
	var got []Event
	for _, line := range loadCapture(t, capture) {
		if ev, ok := Parse(line); ok {
			got = append(got, ev)
		}
	}
	if len(got) != len(want) {
		t.Fatalf("%s: parsed %d events, want %d\n got: %+v\nwant: %+v", capture, len(got), len(want), got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("%s: event %d = %+v, want %+v", capture, i, got[i], want[i])
		}
	}
}

// TestParsePaperConsoleChatJoinLeaveDeath: Paper and Purpur print
// `[HH:MM:SS INFO]: ` on stdout — not the latest.log shape — so before the fix
// every one of their lines was dropped and the game→Discord half of the bridge
// was silent on the default engine.
func TestParsePaperConsoleChatJoinLeaveDeath(t *testing.T) {
	for _, capture := range []string{"paper-1.21.11.json", "purpur-1.21.11.json"} {
		t.Run(capture, func(t *testing.T) { checkCapture(t, capture, sessionEvents) })
	}
}

// TestParseCapturedLatestLogShapes: the vanilla-shaped stdout (Vanilla, Fabric)
// and the Forge/NeoForge shape with a bracketed logger before the colon.
func TestParseCapturedLatestLogShapes(t *testing.T) {
	cases := []struct {
		capture string
		want    []Event
	}{
		{"vanilla-1.21.11.json", vanillaSessionEvents},
		{"fabric-1.21.11.json", sessionEvents},
		{"forge-1.20.1.json", sessionEvents},
		{"neoforge-1.21.1.json", sessionEvents},
	}
	for _, tc := range cases {
		t.Run(tc.capture, func(t *testing.T) { checkCapture(t, tc.capture, tc.want) })
	}
}

// TestParseFloodgateName: Floodgate hands Bedrock players a prefixed name ("."
// by default); before the fix every regex required a bare Java name, so no
// Bedrock player's chat, join, leave or death reached Discord on any engine.
// Every line here is copied from the captures above.
func TestParseFloodgateName(t *testing.T) {
	cases := []struct {
		line string
		want Event
		ok   bool
	}{
		{`[23:10:39 INFO]: .B14Bedrock joined the game`, Event{KindJoin, ".B14Bedrock", ""}, true},
		{`[23:10:42 INFO]: [Not Secure] <.B14Bedrock> hi from a floodgate-style name`, Event{KindChat, ".B14Bedrock", "hi from a floodgate-style name"}, true},
		{`[23:10:47 INFO]: .B14Bedrock fell from a high place`, Event{KindDeath, ".B14Bedrock", "fell from a high place"}, true},
		{`[23:10:54 INFO]: .B14Bedrock left the game`, Event{KindLeave, ".B14Bedrock", ""}, true},
		{`[23:15:47] [Server thread/INFO]: .B14Bedrock joined the game`, Event{KindJoin, ".B14Bedrock", ""}, true},
		{`[23:21:16] [Server thread/INFO] [minecraft/MinecraftServer]: .B14Bedrock joined the game`, Event{KindJoin, ".B14Bedrock", ""}, true},
		{`[23:21:19] [Server thread/INFO] [minecraft/MinecraftServer]: [Not Secure] <.B14Bedrock> hi from a floodgate-style name`, Event{KindChat, ".B14Bedrock", "hi from a floodgate-style name"}, true},
		// must NOT match: connection bookkeeping and a WARN line about the same player
		{`[23:10:39 INFO]: .B14Bedrock[/172.17.0.1:34142] logged in with entity id 483 at ([world]4.5, 110.0, 3.5)`, Event{}, false},
		{`[23:10:54 INFO]: .B14Bedrock lost connection: Disconnected`, Event{}, false},
		{`[23:21:22] [Server thread/WARN] [minecraft/ServerGamePacketListenerImpl]: .B14Bedrock moved too quickly! 0.0,40.0,0.0`, Event{}, false},
	}
	for _, tc := range cases {
		got, ok := Parse(tc.line)
		if ok != tc.ok || got != tc.want {
			t.Errorf("Parse(%q) = %+v, %v; want %+v, %v", tc.line, got, ok, tc.want, tc.ok)
		}
	}
}
