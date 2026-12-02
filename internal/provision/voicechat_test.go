package provision

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"mchost/internal/lifecycle"
	"mchost/internal/store"
)

// The live file we are splicing into: comments, blank lines, and ~40 keys we
// do not own. Trimmed copy of poplarsmp's real voicechat-server.properties
// (eu-3, 2026-08-21) — same shape, same comment style.
const voiceFixture = `#Voice chat server config
#Fri Aug 21 09:24:40 UTC 2026
port=-1

#The address to bind the voice chat server to
bind_address=

codec=VOIP
mtu_size=1024
voice_host=
allow_recording=true
`

func TestSplicePropertiesReplacesInPlaceAndKeepsEverythingElse(t *testing.T) {
	out := string(spliceProperties([]byte(voiceFixture), map[string]string{
		"port":       "24454",
		"voice_host": "poplarsmp.truetick.gg:27703",
	}))

	if !strings.Contains(out, "\nport=24454\n") {
		t.Fatalf("port not replaced in place:\n%s", out)
	}
	if !strings.Contains(out, "\nvoice_host=poplarsmp.truetick.gg:27703\n") {
		t.Fatalf("voice_host not replaced:\n%s", out)
	}
	// Everything we do not own survives untouched, including the comment
	// lines and the keys between ours.
	for _, keep := range []string{
		"#Voice chat server config",
		"#The address to bind the voice chat server to",
		"codec=VOIP",
		"mtu_size=1024",
		"allow_recording=true",
	} {
		if !strings.Contains(out, keep) {
			t.Fatalf("lost %q from the owner's file:\n%s", keep, out)
		}
	}
	// Line count is unchanged: replacement, not append.
	if got, want := strings.Count(out, "\n"), strings.Count(voiceFixture, "\n"); got != want {
		t.Fatalf("line count %d, want %d — keys were appended instead of replaced", got, want)
	}
}

func TestSplicePropertiesAppendsMissingKey(t *testing.T) {
	src := "port=24454\ncodec=VOIP\n"
	out := string(spliceProperties([]byte(src), map[string]string{"voice_host": "x.truetick.gg:27703"}))
	if out != "port=24454\ncodec=VOIP\nvoice_host=x.truetick.gg:27703\n" {
		t.Fatalf("append = %q", out)
	}
}

func TestSplicePropertiesIsIdempotent(t *testing.T) {
	wants := map[string]string{"port": "24454", "bind_address": "", "voice_host": "a.truetick.gg:27703"}
	one := spliceProperties([]byte(voiceFixture), wants)
	two := spliceProperties(one, wants)
	three := spliceProperties(two, wants)
	if string(one) != string(two) || string(two) != string(three) {
		t.Fatalf("splice is not idempotent:\n1: %q\n2: %q\n3: %q", one, two, three)
	}
}

func TestPropertyValueIgnoresComments(t *testing.T) {
	src := "#port=9999\nport=24454\n"
	if v, ok := propertyValue([]byte(src), "port"); !ok || v != "24454" {
		t.Fatalf("propertyValue = %q,%v — a commented-out key was read as live", v, ok)
	}
	if _, ok := propertyValue([]byte(src), "voice_host"); ok {
		t.Fatal("propertyValue reported a key that is not in the file")
	}
}

func TestSplicePropertiesReplacesAllDuplicateKeys(t *testing.T) {
	// Java Properties.load() processes file sequentially and the last occurrence wins.
	// Our splice must ensure all occurrences are replaced so the final value matches.
	src := "port=1111\ncodec=VOIP\nport=2222\n"
	out := string(spliceProperties([]byte(src), map[string]string{"port": "24454"}))
	// Both port lines must be replaced
	if !strings.Contains(out, "port=24454") {
		t.Fatalf("port line not replaced: %q", out)
	}
	// codec must remain untouched
	if !strings.Contains(out, "codec=VOIP") {
		t.Fatalf("codec was corrupted: %q", out)
	}
	// Count port= occurrences — both should be 24454, none should be 1111 or 2222
	lines := strings.Split(out, "\n")
	portCount := 0
	for _, line := range lines {
		if strings.HasPrefix(strings.TrimSpace(line), "port=") {
			portCount++
			if !strings.Contains(line, "port=24454") {
				t.Fatalf("found unmodified port line: %q", line)
			}
		}
	}
	if portCount != 2 {
		t.Fatalf("expected 2 port lines, found %d in:\n%s", portCount, out)
	}
}

func TestPropertyValueReturnsLastOccurrence(t *testing.T) {
	// Java Properties.load() returns the last occurrence when a key is duplicated.
	// propertyValue must match that behavior.
	src := "port=1111\nport=2222\n"
	v, ok := propertyValue([]byte(src), "port")
	if !ok || v != "2222" {
		t.Fatalf("propertyValue = %q,%v; want 2222,true — last occurrence must win", v, ok)
	}
}

func TestSplicePropertiesIdempotentWithDuplicates(t *testing.T) {
	// Idempotence must hold even when the input has duplicate keys.
	src := "port=1111\ncodec=VOIP\nport=2222\n"
	wants := map[string]string{"port": "24454"}
	one := spliceProperties([]byte(src), wants)
	two := spliceProperties(one, wants)
	three := spliceProperties(two, wants)
	if string(one) != string(two) || string(two) != string(three) {
		t.Fatalf("splice is not idempotent with duplicates:\n1: %q\n2: %q\n3: %q", one, two, three)
	}
}

// voiceOneRow — единственная опубликованная udp-строка (24454 -> hostPort):
// та форма флота, в которой эти оракулы измерялись, и та, в которой «порт не
// 24454» действительно означает «не опубликован никакой udp-строкой».
func voiceOneRow(hostPort int) map[int]int {
	return map[int]int{voiceChatContainerPort: hostPort}
}

func TestVoiceChatWantsFixesEveryPortValueSeenLive(t *testing.T) {
	// Every wrong `port` this class produced on the fleet, with the server it
	// came from. All of them are unreachable by construction: Docker forwards
	// the host port to 24454 inside the container and nowhere else.
	for _, tc := range []struct{ name, cur string }{
		{"host port from the panel (ashsmp)", "27700"},
		{"the game port (firsmp)", "25565"},
		{"another row's port, Bedrock — with 19132 NOT published here (play)", "19132"},
		{"auto = the Minecraft port (poplarsmp, true)", "-1"},
	} {
		src := []byte("port=" + tc.cur + "\nbind_address=\nvoice_host=s.truetick.gg:27703\n")
		w := voiceChatWants(src, voiceOneRow(27703), store.Server{ID: "s", Hostname: "s.truetick.gg"})
		if w[voiceKeyPort] != "24454" {
			t.Fatalf("%s: port want %q, got %q (map %v)", tc.name, "24454", w[voiceKeyPort], w)
		}
	}
}

func TestVoiceChatWantsLeavesAWorkingFileAlone(t *testing.T) {
	src := []byte("port=24454\nbind_address=\nvoice_host=s.truetick.gg:27703\n")
	if w := voiceChatWants(src, voiceOneRow(27703), store.Server{ID: "s", Hostname: "s.truetick.gg"}); len(w) != 0 {
		t.Fatalf("wants %v on a healthy file — a no-op start would rewrite the owner's config", w)
	}
}

func TestVoiceChatWantsKeepsWildcardBindAddress(t *testing.T) {
	// 0.0.0.0 is what the container binds anyway. It is not a fault, and
	// rewriting it would be us editing a customer's file for taste.
	for _, bind := range []string{"0.0.0.0", "::", "[::]"} {
		src := []byte("port=24454\nbind_address=" + bind + "\nvoice_host=s.truetick.gg:27703\n")
		if w := voiceChatWants(src, voiceOneRow(27703), store.Server{ID: "s", Hostname: "s.truetick.gg"}); len(w) != 0 {
			t.Fatalf("bind_address=%s: wants %v, want none", bind, w)
		}
	}
}

func TestVoiceChatWantsClearsHostnameBindAddress(t *testing.T) {
	// ashsmp had its own hostname here and the plugin logged
	// "Failed to bind to address, binding to wildcard IP instead".
	src := []byte("port=24454\nbind_address=ashsmp.truetick.gg\nvoice_host=s.truetick.gg:27703\n")
	w := voiceChatWants(src, voiceOneRow(27703), store.Server{ID: "s", Hostname: "s.truetick.gg"})
	v, ok := w[voiceKeyBindAddress]
	if !ok || v != "" {
		t.Fatalf("bind_address want cleared, got %q,%v", v, ok)
	}
}

func TestVoiceChatWantsKeepsCustomHostWithTheRightPort(t *testing.T) {
	// elmsmp (na-2) runs on the legacy per-node alias and it works. The port
	// is what decides reachability; the host is the owner's to choose.
	src := []byte("port=24454\nbind_address=\nvoice_host=elmsmp.na2.truetick.gg:27701\n")
	if w := voiceChatWants(src, voiceOneRow(27701), store.Server{ID: "elmsmp", Hostname: "elmsmp.truetick.gg"}); len(w) != 0 {
		t.Fatalf("wants %v — the owner's own hostname was overwritten", w)
	}
}

func TestVoiceChatWantsFillsEmptyOrWrongPortedVoiceHost(t *testing.T) {
	for _, cur := range []string{"", "aldersmp.truetick.gg", "play.truetick.gg:27700"} {
		src := []byte("port=24454\nbind_address=\nvoice_host=" + cur + "\n")
		w := voiceChatWants(src, voiceOneRow(27703), store.Server{ID: "s", Hostname: "s.truetick.gg"})
		if w[voiceKeyVoiceHost] != "s.truetick.gg:27703" {
			t.Fatalf("voice_host=%q: want %q, got %q", cur, "s.truetick.gg:27703", w[voiceKeyVoiceHost])
		}
	}
}

func TestVoiceChatWantsAddsKeysMissingFromTheFile(t *testing.T) {
	w := voiceChatWants([]byte("codec=VOIP\n"), voiceOneRow(27703), store.Server{ID: "s", Hostname: "s.truetick.gg"})
	if w[voiceKeyPort] != "24454" || w[voiceKeyVoiceHost] != "s.truetick.gg:27703" {
		t.Fatalf("missing keys not requested: %v", w)
	}
	if _, ok := w[voiceKeyBindAddress]; ok {
		t.Fatalf("bind_address requested though absent — absent already means wildcard: %v", w)
	}
}

func TestSplitHostPortHandlesBracketedAndBareIPv6(t *testing.T) {
	for _, tc := range []struct {
		name     string
		v        string
		wantOk   bool
		wantHost string
		wantPort int
	}{
		{"bracketed IPv6 with port", "[2001:db8::1]:27703", true, "[2001:db8::1]", 27703},
		{"bracketed IPv6 without port", "[2001:db8::1]", false, "", 0},
		{"bare IPv6 (ambiguous)", "2001:db8::8080", false, "", 0},
		{"hostname with port", "s.truetick.gg:27703", true, "s.truetick.gg", 27703},
	} {
		h, p, ok := splitHostPort(tc.v)
		if ok != tc.wantOk || h != tc.wantHost || p != tc.wantPort {
			t.Fatalf("%s: got host=%q,port=%d,ok=%v; want host=%q,port=%d,ok=%v",
				tc.name, h, p, ok, tc.wantHost, tc.wantPort, tc.wantOk)
		}
	}
}

func TestVoiceChatWantsFlagsBareIPv6AsNeverFine(t *testing.T) {
	// Before fix: bare IPv6 "2001:db8::8080" would incorrectly parse as
	// host="2001:db8::" port=8080, and if hostPort=8080, it would return
	// empty map (file considered fine). After fix: returns want for voice_host.
	src := []byte("port=24454\nbind_address=\nvoice_host=2001:db8::8080\n")
	w := voiceChatWants(src, voiceOneRow(8080), store.Server{ID: "s", Hostname: "s.truetick.gg"})
	if _, ok := w[voiceKeyVoiceHost]; !ok {
		t.Fatalf("bare IPv6 should be flagged for rewrite: wants=%v", w)
	}
}

func TestVoiceChatWantsAcceptsLeadingZeroPort(t *testing.T) {
	// port=024454 should numerically match containerPort 24454.
	// Before fix: string comparison would flag for rewrite.
	// After fix: numeric comparison allows it.
	src := []byte("port=024454\nbind_address=\nvoice_host=s.truetick.gg:27703\n")
	w := voiceChatWants(src, voiceOneRow(27703), store.Server{ID: "s", Hostname: "s.truetick.gg"})
	if _, ok := w[voiceKeyPort]; ok {
		t.Fatalf("port=024454 should match containerPort 24454: wants=%v", w)
	}
}

func TestVoiceHostFollowsRenameOnly(t *testing.T) {
	srv := store.Server{ID: "quince", Hostname: "quince.truetick.gg"}
	udp := map[int]int{24454: 28202}
	cases := []struct {
		name, current, want string
	}{
		{"former primary is rewritten", "maple.truetick.gg:28202", "quince.truetick.gg:28202"},
		{"owner's legacy node alias stays", "quince.eu5.truetick.gg:28202", ""},
		{"owner's custom domain stays", "voice.example.com:28202", ""},
		{"current primary stays", "quince.truetick.gg:28202", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			src := []byte("port=24454\nvoice_host=" + c.current + "\n")
			if got := voiceChatWants(src, udp, srv)["voice_host"]; got != c.want {
				t.Fatalf("voice_host want %q, got %q", c.want, got)
			}
		})
	}
}

func voicePortMappings() []lifecycle.PortMapping {
	return []lifecycle.PortMapping{
		{ContainerPort: 19132, Proto: "udp", HostPort: 27703, HostIP: "0.0.0.0"},
		{ContainerPort: 24454, Proto: "udp", HostPort: 28203, HostIP: "0.0.0.0"},
	}
}

func writeVoiceFixture(t *testing.T, dataDir, rel, body string) string {
	t.Helper()
	p := filepath.Join(dataDir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatalf("write fixture: %v", err)
	}
	return p
}

func TestWriteVoiceChatConfigWiresPaperLayout(t *testing.T) {
	dir := t.TempDir()
	p := writeVoiceFixture(t, dir, voiceChatPluginRelPath, voiceFixture)
	srv := store.Server{ID: "poplarsmp", Hostname: "poplarsmp.truetick.gg"}

	if err := writeVoiceChatConfig(srv, dir, voicePortMappings()); err != nil {
		t.Fatalf("writeVoiceChatConfig: %v", err)
	}
	b, _ := os.ReadFile(p)
	if v, _ := propertyValue(b, voiceKeyPort); v != "24454" {
		t.Fatalf("port = %q, want 24454", v)
	}
	// The host port comes from the mapping that Docker will publish — 28203 here,
	// deliberately NOT the first row, so a bug that takes ports[0] fails.
	if v, _ := propertyValue(b, voiceKeyVoiceHost); v != "poplarsmp.truetick.gg:28203" {
		t.Fatalf("voice_host = %q, want poplarsmp.truetick.gg:28203", v)
	}
}

func TestWriteVoiceChatConfigWiresModLayout(t *testing.T) {
	dir := t.TempDir()
	p := writeVoiceFixture(t, dir, voiceChatModRelPath, voiceFixture)
	srv := store.Server{ID: "s1", Hostname: "s1.truetick.gg"}
	if err := writeVoiceChatConfig(srv, dir, voicePortMappings()); err != nil {
		t.Fatalf("writeVoiceChatConfig: %v", err)
	}
	b, _ := os.ReadFile(p)
	if v, _ := propertyValue(b, voiceKeyPort); v != "24454" {
		t.Fatalf("mod layout not wired: port = %q", v)
	}
}

func TestWriteVoiceChatConfigNoopWithoutVoicePort(t *testing.T) {
	dir := t.TempDir()
	p := writeVoiceFixture(t, dir, voiceChatPluginRelPath, voiceFixture)
	srv := store.Server{ID: "s1", Hostname: "s1.truetick.gg"}
	only19132 := []lifecycle.PortMapping{{ContainerPort: 19132, Proto: "udp", HostPort: 27703}}
	if err := writeVoiceChatConfig(srv, dir, only19132); err != nil {
		t.Fatalf("writeVoiceChatConfig: %v", err)
	}
	b, _ := os.ReadFile(p)
	if string(b) != voiceFixture {
		t.Fatalf("file touched though no udp/24454 row exists:\n%s", b)
	}
}

// Phase 1 refused to create a config file at all; that scope is superseded.
// Seeding is now the whole point (a fresh install used to need TWO restarts:
// one for the plugin to write its config, another for us to wire it —
// test-na, 2026-08-29), but it needs a layout to seed INTO. With neither
// plugins/ nor mods/ on disk the server has never booted, so there is nothing
// to decide from and we still do nothing.
func TestWriteVoiceChatConfigDoesNotSeedWhenTheLayoutIsUnknown(t *testing.T) {
	dir := t.TempDir()
	srv := store.Server{ID: "s1", Hostname: "s1.truetick.gg"}
	if err := writeVoiceChatConfig(srv, dir, voicePortMappings()); err != nil {
		t.Fatalf("an undecidable layout must be a silent no-op, got %v", err)
	}
	for _, rel := range []string{voiceChatPluginRelPath, voiceChatModRelPath} {
		if _, err := os.Stat(filepath.Join(dir, filepath.FromSlash(rel))); !os.IsNotExist(err) {
			t.Fatalf("seeded %s with no layout on disk to justify it", rel)
		}
	}
}

func TestWriteVoiceChatConfigDoesNotTouchAHealthyFile(t *testing.T) {
	dir := t.TempDir()
	healthy := "port=24454\nbind_address=\nvoice_host=s1.truetick.gg:28203\ncodec=VOIP\n"
	p := writeVoiceFixture(t, dir, voiceChatPluginRelPath, healthy)
	before, err := os.Stat(p)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	srv := store.Server{ID: "s1", Hostname: "s1.truetick.gg"}
	if err := writeVoiceChatConfig(srv, dir, voicePortMappings()); err != nil {
		t.Fatalf("writeVoiceChatConfig: %v", err)
	}
	after, err := os.Stat(p)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if !after.ModTime().Equal(before.ModTime()) {
		t.Fatal("mtime changed on a healthy file — the config was rewritten for nothing")
	}
}

// Replaces the old same-inode assertion (review round 1, finding 1): the
// brief's "never temp+rename" premise was wrong for this package, because
// the package already solves the ownership problem one way (then
// atomicWriteOwned, now the jail's writeOwnedAtomic) — temp file in the same
// dir, chown to the ORIGINAL path's owner, then rename. What actually
// matters is: the write goes through that seam (so a
// crash mid-write can never hand the customer a truncated ~40-key file), the
// content survives in full, ownership is actually handed off, and no temp
// file is left behind on success.
func TestWriteVoiceChatConfigAtomicWriteHandsOffOwnershipAndCleansUp(t *testing.T) {
	dir := t.TempDir()
	p := writeVoiceFixture(t, dir, voiceChatPluginRelPath, voiceFixture)
	// The jailed write only chowns when the ownership lookup reports an owner
	// for the file being replaced; stub the seams the way transfers_test.go's
	// fakeOwnership does, so the assertion below doesn't depend on host
	// OS/privileges.
	calls := fakeOwnership(t, map[string][2]int{p: {1000, 1000}}, nil)

	srv := store.Server{ID: "s1", Hostname: "s1.truetick.gg"}
	if err := writeVoiceChatConfig(srv, dir, voicePortMappings()); err != nil {
		t.Fatalf("writeVoiceChatConfig: %v", err)
	}

	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	// Full rewrite, not truncation: every key we do not own must survive.
	for _, keep := range []string{
		"#Voice chat server config",
		"#The address to bind the voice chat server to",
		"codec=VOIP",
		"mtu_size=1024",
		"allow_recording=true",
	} {
		if !strings.Contains(string(b), keep) {
			t.Fatalf("lost %q — write was not a full, faithful rewrite:\n%s", keep, b)
		}
	}
	if v, _ := propertyValue(b, voiceKeyPort); v != "24454" {
		t.Fatalf("port = %q, want 24454", v)
	}

	// The temp file is p + ".mchost-<random>.tmp", not the predictable p+".tmp"
	// a tenant could pre-plant as a symlink (sec-01).
	var sawTmpChown bool
	for _, c := range *calls {
		if isJailTempFor(c.path, p) {
			sawTmpChown = true
			if c.uid != 1000 || c.gid != 1000 {
				t.Fatalf("chown %s to %d:%d, want 1000:1000 (the original file's owner)", c.path, c.uid, c.gid)
			}
		}
	}
	if !sawTmpChown {
		t.Fatalf("chownFile was never called for %s.tmp — ownership was not handed off through the seam", p)
	}

	if err := jailTempLeftover(filepath.Dir(p)); err != nil {
		t.Fatalf("leftover temp file after a successful write: %v", err)
	}
}

func TestWriteVoiceChatConfigNoopWithTCPOnlyVoicePort(t *testing.T) {
	// A tcp/24454 row is not a voice row — simple-voice-chat is UDP-only.
	// Taking it would bind a port nothing ever forwards traffic to.
	dir := t.TempDir()
	writeVoiceFixture(t, dir, voiceChatPluginRelPath, voiceFixture)
	srv := store.Server{ID: "s1", Hostname: "s1.truetick.gg"}
	tcpOnly := []lifecycle.PortMapping{{ContainerPort: voiceChatContainerPort, Proto: "tcp", HostPort: 28203}}
	if err := writeVoiceChatConfig(srv, dir, tcpOnly); err != nil {
		t.Fatalf("writeVoiceChatConfig: %v", err)
	}
	b, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(voiceChatPluginRelPath)))
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if string(b) != voiceFixture {
		t.Fatalf("file touched though only a tcp row exists for 24454:\n%s", b)
	}
}

func TestWriteVoiceChatConfigPicksUDPRowOverTCPRowAtSamePort(t *testing.T) {
	// Both proto rows for 24454 can legitimately coexist in extra. Only the
	// udp one is the voice row; a bug that matched on ContainerPort alone
	// (ignoring Proto) would pick whichever came first — here, the wrong one.
	dir := t.TempDir()
	p := writeVoiceFixture(t, dir, voiceChatPluginRelPath, voiceFixture)
	srv := store.Server{ID: "s1", Hostname: "s1.truetick.gg"}
	mappings := []lifecycle.PortMapping{
		{ContainerPort: voiceChatContainerPort, Proto: "tcp", HostPort: 19999},
		{ContainerPort: voiceChatContainerPort, Proto: "udp", HostPort: 28203},
	}
	if err := writeVoiceChatConfig(srv, dir, mappings); err != nil {
		t.Fatalf("writeVoiceChatConfig: %v", err)
	}
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if v, _ := propertyValue(b, voiceKeyVoiceHost); v != "s1.truetick.gg:28203" {
		t.Fatalf("voice_host = %q, want s1.truetick.gg:28203 (the udp row, not the tcp row)", v)
	}
}

func TestWriteVoiceChatConfigWiresBothLayoutsWhenBothExist(t *testing.T) {
	// A stale loader conversion (Paper -> Fabric, say) can leave both
	// plugins/voicechat/... and config/voicechat/... on disk at once. We
	// cannot tell which one is live without trusting srv.Type — which this
	// whole path-discovery scheme exists to NOT trust (copperridge class,
	// 2026-08-05) — so both get fixed. Fixing the dead one costs nothing.
	dir := t.TempDir()
	pluginPath := writeVoiceFixture(t, dir, voiceChatPluginRelPath, voiceFixture)
	modPath := writeVoiceFixture(t, dir, voiceChatModRelPath, voiceFixture)
	srv := store.Server{ID: "s1", Hostname: "s1.truetick.gg"}
	if err := writeVoiceChatConfig(srv, dir, voicePortMappings()); err != nil {
		t.Fatalf("writeVoiceChatConfig: %v", err)
	}
	for _, p := range []string{pluginPath, modPath} {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatalf("read %s: %v", p, err)
		}
		if v, _ := propertyValue(b, voiceKeyPort); v != "24454" {
			t.Fatalf("%s not wired: port = %q", p, v)
		}
	}
}

func TestWriteVoiceChatConfigFixesOnlyTheBrokenLayoutWhenBothExist(t *testing.T) {
	// One of the two present files can already be correct (owner fixed it by
	// hand, or a previous run already wired it) while the other is not.
	// The healthy one must be left alone — same invariant as the
	// single-file no-op case, now checked with two files on disk at once.
	dir := t.TempDir()
	healthy := "port=24454\nbind_address=\nvoice_host=s1.truetick.gg:28203\ncodec=VOIP\n"
	healthyPath := writeVoiceFixture(t, dir, voiceChatPluginRelPath, healthy)
	brokenPath := writeVoiceFixture(t, dir, voiceChatModRelPath, voiceFixture)
	before, err := os.Stat(healthyPath)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	srv := store.Server{ID: "s1", Hostname: "s1.truetick.gg"}
	if err := writeVoiceChatConfig(srv, dir, voicePortMappings()); err != nil {
		t.Fatalf("writeVoiceChatConfig: %v", err)
	}
	after, err := os.Stat(healthyPath)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if !after.ModTime().Equal(before.ModTime()) {
		t.Fatal("the healthy layout's mtime changed — it was rewritten for nothing")
	}
	b, err := os.ReadFile(brokenPath)
	if err != nil {
		t.Fatalf("read broken: %v", err)
	}
	if v, _ := propertyValue(b, voiceKeyPort); v != "24454" {
		t.Fatalf("broken layout not fixed: port = %q", v)
	}
}

func TestApplyVoiceChatConfigSwallowsErrors(t *testing.T) {
	// Тесты чужд ownership-гейты (например атомарной записи джейла) могут молча
	// преуспеть на платформе/uid-комбинации, где механизм НЕ срабатывает (на
	// Windows владелец читает файл даже с mode 0o000; в CI как root всё это
	// байпасится). Вместо игр с os.Chmod используем пакетные seam-переиски,
	// которые уже есть именно для этого: fakeOwnership подменяет seam'ы
	// владения джейла и на любой ОС даёт детерминированный отказ.
	dir := t.TempDir()
	p := writeVoiceFixture(t, dir, filepath.FromSlash(voiceChatPluginRelPath), voiceFixture)

	// Заставляем chown отказаться для temp-файла — атомарная запись джейла
	// перехватит отказ, снесёт temp-файл и вернёт ошибку.
	// voiceFixture имеет port=-1, так что writeVoiceChatConfig действительно
	// достигает стадии записи, а не возвращает early.
	_ = fakeOwnership(t, map[string][2]int{p: {1000, 1000}}, errors.New("chown refused"))

	srv := store.Server{ID: "s1", Hostname: "s1.truetick.gg"}
	// applyVoiceChatConfig логирует ошибку и возвращает нормально,
	// не паникует — голос аддон.
	applyVoiceChatConfig(srv, dir, voicePortMappings())

	// temp-файл не остался позади, потому что атомарная запись удалила его
	// при ошибке chown. Ищем ЛЮБОЙ *.tmp: имя temp-файла непредсказуемо
	// (p.mchost-<random>.tmp), и Stat фиксированного p+".tmp" прошёл бы всегда.
	if err := jailTempLeftover(filepath.Dir(p)); err != nil {
		t.Fatalf("leftover temp file after chown failure: %v", err)
	}
}

// Ряд udp/24454 — ТРИГГЕР, а не единственный адресат. Владелец волен увести
// плагин на другой опубликованный udp-ряд, и это РАБОТАЕТ: Docker публикует
// 28203 -> 44444/udp ровно так же, как 27700 -> 24454/udp. Живой пример —
// три сервера флота несут по два udp-ряда (свип 2026-08-21: poplarsmp = 24454 +
// 44444 с подписью «Voice» от владельца; play = 24454 + 19132; aldersmp =
// 19132 + 24454). Перевод такого конфига на 24454 гасит рабочий голос — ровно
// тот отказ, который эта фича существует, чтобы убрать.
func TestWriteVoiceChatConfigLeavesADifferentPublishedUDPRowAlone(t *testing.T) {
	dir := t.TempDir()
	body := "port=44444\nbind_address=\nvoice_host=h.truetick.gg:28203\ncodec=VOIP\n"
	p := writeVoiceFixture(t, dir, voiceChatPluginRelPath, body)
	srv := store.Server{ID: "s1", Hostname: "h.truetick.gg"}
	rows := []lifecycle.PortMapping{
		{ContainerPort: 24454, Proto: "udp", HostPort: 27700},
		{ContainerPort: 44444, Proto: "udp", HostPort: 28203},
	}
	if err := writeVoiceChatConfig(srv, dir, rows); err != nil {
		t.Fatalf("writeVoiceChatConfig: %v", err)
	}
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if string(b) != body {
		t.Fatalf("a working config pointed at another published udp row was rewritten:\nwant %q\ngot  %q", body, b)
	}
}

// voiceTwoRows — форма флота с ДВУМЯ опубликованными udp-строками. 24454 —
// триггер (без него writeVoiceChatConfig не заходит в решение вовсе), 44444 —
// вторая строка владельца.
func voiceTwoRows() map[int]int {
	return map[int]int{24454: 27700, 44444: 28203}
}

func TestVoiceChatWantsKeepsPortOfAnotherPublishedUDPRow(t *testing.T) {
	// Плагин сидит на второй опубликованной строке, и адрес совпадает с её
	// host-портом. Это рабочая конфигурация: Docker публикует 28203 -> 44444/udp.
	// Ни одного ключа трогать нельзя.
	src := []byte("port=44444\nbind_address=\nvoice_host=h.truetick.gg:28203\n")
	if w := voiceChatWants(src, voiceTwoRows(), store.Server{ID: "h", Hostname: "h.truetick.gg"}); len(w) != 0 {
		t.Fatalf("wants %v — рабочий голос на второй udp-строке был бы переведён на 24454", w)
	}
}

func TestVoiceChatWantsFixesVoiceHostAgainstTheRowThePluginSitsOn(t *testing.T) {
	// port рабочий (44444 опубликован), а voice_host несёт чужой порт. Чинится
	// РОВНО voice_host, и host-портом СВОЕЙ строки — 28203, не 27700 от 24454.
	src := []byte("port=44444\nbind_address=\nvoice_host=h.truetick.gg:27700\n")
	w := voiceChatWants(src, voiceTwoRows(), store.Server{ID: "h", Hostname: "h.truetick.gg"})
	if _, ok := w[voiceKeyPort]; ok {
		t.Fatalf("port переписан, хотя он опубликован udp-строкой: %v", w)
	}
	if w[voiceKeyVoiceHost] != "h.truetick.gg:28203" {
		t.Fatalf("voice_host = %q, want h.truetick.gg:28203 (host-порт строки 44444, а не строки 24454): %v",
			w[voiceKeyVoiceHost], w)
	}
	if len(w) != 1 {
		t.Fatalf("тронуто больше одного ключа: %v", w)
	}
}

func TestVoiceChatWantsFallsBackToTheVoiceRowWhenPortMatchesNothing(t *testing.T) {
	// 55555 не опубликован ни одной udp-строкой — бинд туда, куда Docker
	// ничего не форвардит. Фолбэк — дефолт SVC 24454 и host-порт ЕГО строки.
	src := []byte("port=55555\nbind_address=\nvoice_host=h.truetick.gg:28203\n")
	w := voiceChatWants(src, voiceTwoRows(), store.Server{ID: "h", Hostname: "h.truetick.gg"})
	if w[voiceKeyPort] != "24454" {
		t.Fatalf("port = %q, want 24454: %v", w[voiceKeyPort], w)
	}
	if w[voiceKeyVoiceHost] != "h.truetick.gg:27700" {
		t.Fatalf("voice_host = %q, want h.truetick.gg:27700 (host-порт строки 24454): %v",
			w[voiceKeyVoiceHost], w)
	}
}

func TestVoiceChatWantsLeavesAPublishedBedrockPortAlone(t *testing.T) {
	// Живой случай `play`: udp/24454 и udp/19132 (Geyser) опубликованы оба, а в
	// конфиге SVC стоит 19132. Мы НАМЕРЕННО оставляем port как есть, хотя почти
	// наверняка владелец промахнулся строкой: 19132 опубликован, значит значение
	// РАБОТАЕТ — Docker форвардит 27600 -> 19132/udp, и голос на нём поднимется.
	// Инвариант ветки — «правим только то, что не может работать»; догадка здесь
	// стоила бы либо порта кроссплея, либо рабочего голоса, и обе цены платит
	// клиент. voice_host при этом сверяется с host-портом ИМЕННО строки 19132.
	rows := map[int]int{24454: 27700, 19132: 27600}
	src := []byte("port=19132\nbind_address=\nvoice_host=h.truetick.gg:27600\n")
	if w := voiceChatWants(src, rows, store.Server{ID: "h", Hostname: "h.truetick.gg"}); len(w) != 0 {
		t.Fatalf("wants %v — опубликованный порт был объявлен нерабочим по догадке", w)
	}
}

// voiceSeamProvisioner — Provisioner с ЗАДАННОЙ производной схемой доп-портов
// (ADR-0039: host = game + base + slot*stride). ensureProv/netProvisioner
// оставляют base и stride нулевыми, и тогда host-порт совпал бы с игровым —
// оракул ниже перестал бы отличать «взяли из спеки» от «взяли что попало».
func voiceSeamProvisioner(t *testing.T, eng lifecycle.Engine, dataRoot string) *Provisioner {
	t.Helper()
	return New(eng, NewPortAllocator(25600, 25699), Config{
		Image: "itzg/minecraft-server", DefaultVersion: "1.20.6", RconPassword: "pw",
		CpusPerServer: 1, RconPortOffset: 1000, DataRoot: dataRoot, BackupRoot: t.TempDir(),
		ExtraPortBaseOffset: 2000, ExtraPortStride: 1000, MaxExtraPortsPerServer: 2,
	}, &fixedMods{})
}

// Шов EnsureCurrent → applyVoiceChatConfig. Все остальные тесты этого файла
// зовут writeVoiceChatConfig напрямую, поэтому ни один из них не говорит
// ничего о том, ВЫЗЫВАЕТСЯ ли она вообще: удаление одной строки из
// EnsureCurrent разводит фичу насухо, а пакет остаётся зелёным (проверено
// удалением строки перед написанием этого теста).
//
// Тест заодно прибивает вывод host-порта через настоящий Spec(): 24454 -> 27700
// здесь не константа теста, а ExtraHostPort(gamePort, slot, base, stride) от
// выданного аллокатором игрового порта. Пересчёт формулы рядом с рендером —
// именно то, чего §3.4 спеки запрещает.
func TestEnsureCurrentWiresTheVoiceChatConfig(t *testing.T) {
	root := t.TempDir()
	eng := lifecycle.NewFakeEngine()
	p := voiceSeamProvisioner(t, eng, root)
	srv := store.Server{
		ID: "s1", Container: "mc_s1", Type: "PAPER", Version: "1.20.6",
		RamMB: 2048, State: "hibernated", Plan: "flat", Hostname: "s1.truetick.gg",
		Ports: []store.ServerPort{{ServerID: "s1", Slot: 0, Proto: "udp", ContainerPort: 24454, Label: "Voice"}},
	}
	addr, err := p.Provision(context.Background(), srv, nil)
	if err != nil {
		t.Fatalf("Provision: %v", err)
	}
	srv.Addr = addr
	gamePort, err := HostPort(addr)
	if err != nil {
		t.Fatalf("HostPort(%q): %v", addr, err)
	}

	// Плагин уже загрузился однажды и создал свой конфиг — предусловие фичи.
	cfgPath := writeVoiceFixture(t, filepath.Join(root, srv.ID), voiceChatPluginRelPath, voiceFixture)

	if err := p.EnsureCurrent(context.Background(), srv); err != nil {
		t.Fatalf("EnsureCurrent: %v", err)
	}

	b, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatalf("read config: %v", err)
	}
	if v, _ := propertyValue(b, voiceKeyPort); v != "24454" {
		t.Fatalf("port = %q, want 24454 — EnsureCurrent did not run the voice wiring", v)
	}
	want := srv.Hostname + ":" + strconv.Itoa(ExtraHostPort(gamePort, 0, 2000, 1000))
	if v, _ := propertyValue(b, voiceKeyVoiceHost); v != want {
		t.Fatalf("voice_host = %q, want %q (the host port Spec() will actually publish)", v, want)
	}
}

// mkLayoutDir creates the directory itzg makes on first boot for this core
// family: plugins/ for the Bukkit family, mods/ for the modded one. Presence
// on disk decides the layout — a modpack manifest lies about its loader
// (class copperridge, 2026-08-05), so the core name is not evidence.
func mkLayoutDir(t *testing.T, dataDir, name string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(dataDir, name), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", name, err)
	}
}

func TestWriteVoiceChatConfigSeedsPaperLayoutBeforeThePluginEverRuns(t *testing.T) {
	dir := t.TempDir()
	mkLayoutDir(t, dir, "plugins")
	srv := store.Server{ID: "test-na", Hostname: "test-na.truetick.gg"}

	if err := writeVoiceChatConfig(srv, dir, voicePortMappings()); err != nil {
		t.Fatalf("writeVoiceChatConfig: %v", err)
	}
	b, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(voiceChatPluginRelPath)))
	if err != nil {
		t.Fatalf("config was not seeded: %v", err)
	}
	if v, _ := propertyValue(b, voiceKeyPort); v != "24454" {
		t.Fatalf("port = %q, want 24454", v)
	}
	// Same host port the Paper-layout wiring test asserts: it comes from the
	// mapping Docker will publish, not from a second computation of the formula.
	if v, _ := propertyValue(b, voiceKeyVoiceHost); v != "test-na.truetick.gg:28203" {
		t.Fatalf("voice_host = %q, want test-na.truetick.gg:28203", v)
	}
	if v, found := propertyValue(b, voiceKeyBindAddress); !found || v != "" {
		t.Fatalf("bind_address = %q (found=%v), want present and empty", v, found)
	}
}

// The seed carries ONLY the three keys we own. simple-voice-chat merges its
// other ~40 defaults on first load and rewrites the file — the same contract
// the Geyser seed (bedrock.go) and the perf preset (preset.go) already rely on.
// Writing a fuller file would freeze upstream defaults we do not track.
func TestSeededVoiceConfigCarriesOnlyTheKeysWeOwn(t *testing.T) {
	dir := t.TempDir()
	mkLayoutDir(t, dir, "plugins")
	srv := store.Server{ID: "s1", Hostname: "s1.truetick.gg"}
	if err := writeVoiceChatConfig(srv, dir, voicePortMappings()); err != nil {
		t.Fatalf("writeVoiceChatConfig: %v", err)
	}
	b, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(voiceChatPluginRelPath)))
	if err != nil {
		t.Fatalf("nothing was seeded, so this test would pass vacuously: %v", err)
	}
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, _, _ := strings.Cut(line, "=")
		switch strings.TrimSpace(k) {
		case voiceKeyPort, voiceKeyBindAddress, voiceKeyVoiceHost:
		default:
			t.Fatalf("seed carries a key we do not own: %q", line)
		}
	}
}

func TestWriteVoiceChatConfigSeedsModLayoutWhenTheServerHasModsDir(t *testing.T) {
	dir := t.TempDir()
	mkLayoutDir(t, dir, "mods")
	srv := store.Server{ID: "s1", Hostname: "s1.truetick.gg"}
	if err := writeVoiceChatConfig(srv, dir, voicePortMappings()); err != nil {
		t.Fatalf("writeVoiceChatConfig: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, filepath.FromSlash(voiceChatModRelPath))); err != nil {
		t.Fatalf("mod layout not seeded: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, filepath.FromSlash(voiceChatPluginRelPath))); !os.IsNotExist(err) {
		t.Fatal("seeded the plugin layout too; one layout is the live one")
	}
}

// The port row is the owner's intent (ADR-0070 §2). No row, no file: seeding
// without it would litter the customer's data dir for a feature nobody asked for.
func TestWriteVoiceChatConfigDoesNotSeedWithoutAVoicePortRow(t *testing.T) {
	dir := t.TempDir()
	mkLayoutDir(t, dir, "plugins")
	srv := store.Server{ID: "s1", Hostname: "s1.truetick.gg"}
	only19132 := []lifecycle.PortMapping{{ContainerPort: 19132, Proto: "udp", HostPort: 27703}}
	if err := writeVoiceChatConfig(srv, dir, only19132); err != nil {
		t.Fatalf("writeVoiceChatConfig: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, filepath.FromSlash(voiceChatPluginRelPath))); !os.IsNotExist(err) {
		t.Fatal("seeded a config with no voice port row to justify it")
	}
}

// An existing file is authoritative: seeding must not invent a SECOND config in
// the other layout, which is exactly the ambiguity voiceChatConfigPaths exists
// to avoid.
func TestWriteVoiceChatConfigDoesNotSeedAlongsideAnExistingConfig(t *testing.T) {
	dir := t.TempDir()
	mkLayoutDir(t, dir, "plugins")
	mkLayoutDir(t, dir, "mods")
	writeVoiceFixture(t, dir, voiceChatModRelPath, voiceFixture)
	srv := store.Server{ID: "s1", Hostname: "s1.truetick.gg"}
	if err := writeVoiceChatConfig(srv, dir, voicePortMappings()); err != nil {
		t.Fatalf("writeVoiceChatConfig: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, filepath.FromSlash(voiceChatPluginRelPath))); !os.IsNotExist(err) {
		t.Fatal("seeded a second config while a live one already existed")
	}
}

// A brand-new server has no plugins/ or mods/ yet: the owner can install the
// plugin and add the port before the first start. The layout is still not in
// doubt — ModUploadDir answers it from the type, and every mod loader shares
// config/, so a lying modpack manifest cannot move the file.
func TestWriteVoiceChatConfigSeedsFromTheTypeWhenNothingIsOnDiskYet(t *testing.T) {
	for _, tc := range []struct {
		typ, wantRel string
	}{
		{"PAPER", voiceChatPluginRelPath},
		{"PURPUR", voiceChatPluginRelPath},
		{"FABRIC", voiceChatModRelPath},
		{"NEOFORGE", voiceChatModRelPath},
	} {
		dir := t.TempDir()
		srv := store.Server{ID: "s1", Hostname: "s1.truetick.gg", Type: tc.typ}
		if err := writeVoiceChatConfig(srv, dir, voicePortMappings()); err != nil {
			t.Fatalf("%s: writeVoiceChatConfig: %v", tc.typ, err)
		}
		if _, err := os.Stat(filepath.Join(dir, filepath.FromSlash(tc.wantRel))); err != nil {
			t.Fatalf("%s: %s not seeded: %v", tc.typ, tc.wantRel, err)
		}
	}
}

// Vanilla cannot load Simple Voice Chat at all, so a config there would be a
// file nothing ever reads.
func TestWriteVoiceChatConfigDoesNotSeedForATypeThatCannotLoadThePlugin(t *testing.T) {
	dir := t.TempDir()
	srv := store.Server{ID: "s1", Hostname: "s1.truetick.gg", Type: "VANILLA"}
	if err := writeVoiceChatConfig(srv, dir, voicePortMappings()); err != nil {
		t.Fatalf("writeVoiceChatConfig: %v", err)
	}
	for _, rel := range []string{voiceChatPluginRelPath, voiceChatModRelPath} {
		if _, err := os.Stat(filepath.Join(dir, filepath.FromSlash(rel))); !os.IsNotExist(err) {
			t.Fatalf("seeded %s for a core that cannot load the plugin", rel)
		}
	}
}

// Disk beats the type: a server whose data dir already carries plugins/ is
// wired there even if its recorded type says otherwise.
func TestWriteVoiceChatConfigPrefersTheDirectoryOnDiskOverTheType(t *testing.T) {
	dir := t.TempDir()
	mkLayoutDir(t, dir, "plugins")
	srv := store.Server{ID: "s1", Hostname: "s1.truetick.gg", Type: "FABRIC"}
	if err := writeVoiceChatConfig(srv, dir, voicePortMappings()); err != nil {
		t.Fatalf("writeVoiceChatConfig: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, filepath.FromSlash(voiceChatPluginRelPath))); err != nil {
		t.Fatalf("disk layout ignored in favour of the type: %v", err)
	}
}

// The pre-jail writer replaced the config through the PREDICTABLE temp name
// voicechat-server.properties.tmp: whatever sat at that name — a tenant's own
// file, or on Linux a symlink planted to steer the write out of the data dir
// (TestJailVoiceChatRefusesSymlinkEscapes) — was overwritten and renamed over
// the config. The jail's temp name is unpredictable, so an entry already at
// that name is not ours and must be left byte-for-byte alone while the config
// still gets wired.
func TestWriteVoiceChatConfigLeavesAPlantedPredictableTempAlone(t *testing.T) {
	dir := t.TempDir()
	p := writeVoiceFixture(t, dir, voiceChatPluginRelPath, voiceFixture)
	planted := p + ".tmp"
	if err := os.WriteFile(planted, []byte("not ours"), 0o644); err != nil {
		t.Fatal(err)
	}

	srv := store.Server{ID: "s1", Hostname: "s1.truetick.gg"}
	if err := writeVoiceChatConfig(srv, dir, voicePortMappings()); err != nil {
		t.Fatalf("writeVoiceChatConfig: %v", err)
	}
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if v, _ := propertyValue(b, voiceKeyPort); v != "24454" {
		t.Fatalf("config not wired: port = %q", v)
	}
	if got, err := os.ReadFile(planted); err != nil || string(got) != "not ours" {
		t.Fatalf("the writer went through the predictable temp name: err=%v content=%q", err, got)
	}
}
