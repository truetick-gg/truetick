package discordbot

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
)

// statusFakeCP is a configurable CP for guildStatusCommand tests: embeds
// stubCP for ResolveAccount/ListServers (unset stubCP funcs panic — the
// signal a test path wrongly reached ResolveAccount, which the guild-binding
// path must never touch) and adds GetGuildBindings/GetServerMetrics fakes
// with call capture.
type statusFakeCP struct {
	stubCP

	bindingsFn   func(guildID string) ([]*pb.GuildBinding, error)
	metricsFn    func(account, id string) (*pb.ServerMetrics, error)
	metricsCalls []metricsCall
}

type metricsCall struct{ account, id string }

func (s *statusFakeCP) GetGuildBindings(_ context.Context, guildID string) ([]*pb.GuildBinding, error) {
	if s.bindingsFn != nil {
		return s.bindingsFn(guildID)
	}
	return nil, nil
}

func (s *statusFakeCP) GetServerMetrics(_ context.Context, account, id string) (*pb.ServerMetrics, error) {
	s.metricsCalls = append(s.metricsCalls, metricsCall{account, id})
	if s.metricsFn != nil {
		return s.metricsFn(account, id)
	}
	return nil, nil
}

// freshCooldown is a statusCooldown with the real clock, for tests that don't
// care about timing.
func freshCooldown() *statusCooldown {
	return &statusCooldown{last: make(map[string]time.Time), now: time.Now}
}

// --- renderGuildStatus: honest public status view -------------------------

func TestRenderGuildStatusRunningLive(t *testing.T) {
	srv := &pb.Server{Id: "s1", Hostname: "survival.truetick.gg", State: "running", Addr: "127.0.0.1:25601"}
	// This row always meant "the core reported 19.9" — say so explicitly now
	// that an unset tps_source means "no reading yet", not "trust the number".
	comps := renderGuildStatus(srv, &pb.ServerMetrics{Live: true, Tps: 19.9, Mspt: 8.2, Players: 3, TpsSource: pb.TPSSource_TPS_SOURCE_CORE})

	cont, ok := comps[0].(discordgo.Container)
	if !ok {
		t.Fatalf("top-level component is not a Container: %T", comps[0])
	}
	if cont.AccentColor == nil || *cont.AccentColor != accentGood {
		t.Fatalf("running accent should be good, got %v", cont.AccentColor)
	}
	text := flattenText(comps)
	for _, want := range []string{"survival.truetick.gg", "19.9", "8.2"} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing %q in %q", want, text)
		}
	}
	if strings.Contains(text, "127.0.0.1") || strings.Contains(text, "25601") {
		t.Fatalf("internal addr leaked: %q", text)
	}
	// Read-only: no lifecycle buttons in the public view.
	btns := findButtons(comps)
	for _, label := range []string{"Start", "Stop", "Restart", "Refresh"} {
		if _, found := btnByLabel(btns, label); found {
			t.Fatalf("guild status must not expose the %q lifecycle button (read-only)", label)
		}
	}
}

func TestRenderGuildStatusSleepingHonest(t *testing.T) {
	srv := &pb.Server{Id: "s1", Hostname: "survival.truetick.gg", State: "hibernated", WakeOnJoin: true}
	comps := renderGuildStatus(srv, nil)

	cont := comps[0].(discordgo.Container)
	if cont.AccentColor == nil || *cont.AccentColor != accentNeutral {
		t.Fatalf("sleeping accent must be neutral, not green: %v", cont.AccentColor)
	}
	text := flattenText(comps)
	if !strings.Contains(text, "💤 Sleeping: join to wake it") {
		t.Fatalf("missing exact sleeping copy: %q", text)
	}
	if !strings.Contains(text, "survival.truetick.gg") {
		t.Fatalf("missing the server address: %q", text)
	}
	if strings.Contains(text, "TPS") {
		t.Fatalf("must not invent TPS numbers for a sleeping server: %q", text)
	}
}

func TestRenderGuildStatusSleepingWakeOffHonest(t *testing.T) {
	// wake_on_join=false means a join no longer wakes the server (it gets an
	// honest kick instead) — the guild must not be told to "just join it".
	srv := &pb.Server{Id: "s1", Hostname: "survival.truetick.gg", State: "hibernated", WakeOnJoin: false}
	comps := renderGuildStatus(srv, nil)

	cont := comps[0].(discordgo.Container)
	if cont.AccentColor == nil || *cont.AccentColor != accentNeutral {
		t.Fatalf("sleeping accent must be neutral, not green: %v", cont.AccentColor)
	}
	text := flattenText(comps)
	if !strings.Contains(text, "💤 Sleeping: a server operator starts it from the panel") {
		t.Fatalf("missing exact wake-off sleeping copy: %q", text)
	}
	if strings.Contains(text, "join to wake it") {
		t.Fatalf("must not promise join-to-wake for a wake-off server: %q", text)
	}
	if !strings.Contains(text, "survival.truetick.gg") {
		t.Fatalf("missing the server address: %q", text)
	}
	if strings.Contains(text, "TPS") {
		t.Fatalf("must not invent TPS numbers for a sleeping server: %q", text)
	}
}

// The state this whole branch exists to make representable, seen from the most
// public place the bot writes to: a RUNNING server whose tick stats are fresh
// (MSPT + players are real) but whose TPS has not been measured yet — the first
// poll after start/wake, or a pause-when-empty world where the tick loop is
// legitimately parked. `live` is true and `tps` is 0 only because 0 is the
// proto3 zero value; tps_source is the sole way to tell that apart from a core
// reporting a genuine zero. Posting "TPS 0.0" into the customer's community
// channel is a public, wrong claim about our own product.
func TestRenderGuildStatusNoTPSReadingKeepsMSPTAndPlayers(t *testing.T) {
	srv := &pb.Server{Id: "s1", Hostname: "survival.truetick.gg", State: "running"}
	comps := renderGuildStatus(srv, &pb.ServerMetrics{
		Live: true, Tps: 0, Mspt: 3.0, Players: 2,
		TpsSource: pb.TPSSource_TPS_SOURCE_UNSPECIFIED,
	})

	text := flattenText(comps)
	if strings.Contains(text, "TPS 0") {
		t.Fatalf("guild post must not publish a zero-value TPS as a reading: %q", text)
	}
	// MSPT and the player count came off the wire as real measurements — hiding
	// them would trade one dishonesty for another (a live server shown as dark).
	if !strings.Contains(text, "MSPT 3.0ms") || !strings.Contains(text, "2 online") {
		t.Fatalf("real MSPT/players must still be published: %q", text)
	}
	if strings.Contains(strings.ToLower(text), "metrics not available") {
		t.Fatalf("the sample IS live; the honest-empty fallback would discard a real MSPT: %q", text)
	}
}

func TestRenderGuildStatusStaleMetricsHonestEmpty(t *testing.T) {
	srv := &pb.Server{Id: "s1", Hostname: "survival.truetick.gg", State: "running"}

	// Live: false == stale — must never be shown as if it were current.
	stale := renderGuildStatus(srv, &pb.ServerMetrics{Live: false, Tps: 19.9, Mspt: 8.2, Players: 3})
	text := flattenText(stale)
	if strings.Contains(text, "19.9") || strings.Contains(text, "8.2") {
		t.Fatalf("stale metrics must never be rendered as if live: %q", text)
	}
	if !strings.Contains(strings.ToLower(text), "metrics not available") {
		t.Fatalf("want the honest empty-state copy, got %q", text)
	}

	// nil metrics must render the same honest empty-state.
	absent := renderGuildStatus(srv, nil)
	if !strings.Contains(strings.ToLower(flattenText(absent)), "metrics not available") {
		t.Fatalf("nil metrics must render the honest empty-state, got %q", flattenText(absent))
	}
}

func TestRenderGuildStatusFooterBrand(t *testing.T) {
	srv := &pb.Server{Id: "s1", Hostname: "survival.truetick.gg", State: "running"}
	comps := renderGuildStatus(srv, &pb.ServerMetrics{Live: true, Tps: 19.9, Mspt: 8.0, Players: 2, TpsSource: pb.TPSSource_TPS_SOURCE_CORE})

	text := flattenText(comps)
	if !strings.Contains(text, "Powered by TrueTick") {
		t.Fatalf("missing brand footer: %q", text)
	}
	btns := findButtons(comps)
	var link discordgo.Button
	var found bool
	for _, b := range btns {
		if b.Style == discordgo.LinkButton {
			link, found = b, true
			break
		}
	}
	if !found || link.URL != "https://truetick.gg" {
		t.Fatalf("want a link button to https://truetick.gg, got %+v found=%v", link, found)
	}
}

// --- statusCooldown ---------------------------------------------------

func TestStatusCooldownBlocksWithinWindow(t *testing.T) {
	fixed := time.Date(2026, 7, 9, 12, 0, 0, 0, time.UTC)
	cd := &statusCooldown{last: make(map[string]time.Time), now: func() time.Time { return fixed }}
	if !cd.allow("chan1") {
		t.Fatal("first call should be allowed")
	}
	if cd.allow("chan1") {
		t.Fatal("second call within the window must be blocked")
	}
}

func TestStatusCooldownAllowsAfterWindow(t *testing.T) {
	now := time.Date(2026, 7, 9, 12, 0, 0, 0, time.UTC)
	cd := &statusCooldown{last: make(map[string]time.Time), now: func() time.Time { return now }}
	if !cd.allow("chan1") {
		t.Fatal("first call should be allowed")
	}
	now = now.Add(statusCooldownWindow + time.Second)
	if !cd.allow("chan1") {
		t.Fatal("call after the window has passed should be allowed again")
	}
}

func TestStatusCooldownPerChannelIndependent(t *testing.T) {
	fixed := time.Date(2026, 7, 9, 12, 0, 0, 0, time.UTC)
	cd := &statusCooldown{last: make(map[string]time.Time), now: func() time.Time { return fixed }}
	if !cd.allow("chan1") {
		t.Fatal("chan1 first call should be allowed")
	}
	if !cd.allow("chan2") {
		t.Fatal("a different channel must not be blocked by chan1's cooldown")
	}
}

// --- respondV2Public: public counterpart to respondV2 ----------------------

func TestRespondV2PublicNotEphemeral(t *testing.T) {
	r := respondV2PublicResponse([]discordgo.MessageComponent{discordgo.TextDisplay{Content: "x"}})
	if r.Data.Flags&discordgo.MessageFlagsEphemeral != 0 {
		t.Fatal("public status reply must NOT be ephemeral")
	}
	if r.Data.Flags&discordgo.MessageFlagsIsComponentsV2 == 0 {
		t.Fatal("public status reply must still be Components V2")
	}
}

// --- guildStatusCommand: the guild-binding /status decision logic ----------

func TestGuildStatusCommandEmptyGuildIDFallsThrough(t *testing.T) {
	// A DM interaction carries GuildID == "" — must never even query
	// bindings, let alone post publicly.
	cp := &statusFakeCP{bindingsFn: func(string) ([]*pb.GuildBinding, error) {
		t.Fatal("must not query bindings for an empty guildID (DM)")
		return nil, nil
	}}
	res := guildStatusCommand(context.Background(), cp, freshCooldown(), "", "chan1", "")
	if res.handled {
		t.Fatalf("DM (empty guildID) must fall through to the legacy owner path, got %+v", res)
	}
}

func TestGuildStatusCommandNoBindingFallsThrough(t *testing.T) {
	cp := &statusFakeCP{bindingsFn: func(string) ([]*pb.GuildBinding, error) { return nil, nil }}
	res := guildStatusCommand(context.Background(), cp, freshCooldown(), "g1", "chan1", "")
	if res.handled {
		t.Fatalf("guild without a binding must fall through to the owner path, got %+v", res)
	}
}

func TestGuildStatusCommandBindingsErrorFallsThrough(t *testing.T) {
	cp := &statusFakeCP{bindingsFn: func(string) ([]*pb.GuildBinding, error) {
		return nil, status.Error(codes.Unavailable, "cp down")
	}}
	res := guildStatusCommand(context.Background(), cp, freshCooldown(), "g1", "chan1", "")
	if res.handled {
		t.Fatalf("a bindings lookup failure must fall through, got %+v", res)
	}
}

func TestGuildStatusCommandSingleBindingNoHostOpt(t *testing.T) {
	cp := &statusFakeCP{bindingsFn: func(string) ([]*pb.GuildBinding, error) {
		return []*pb.GuildBinding{{ServerId: "s1", AccountId: "acc1", Hostname: "survival.truetick.gg"}}, nil
	}}
	cp.stubCP.servers = func(acc string) ([]*pb.Server, error) {
		if acc != "acc1" {
			t.Fatalf("ListServers must use the binding's account, got %q", acc)
		}
		return []*pb.Server{{Id: "s1", Hostname: "survival.truetick.gg", State: "running"}}, nil
	}
	cp.metricsFn = func(string, string) (*pb.ServerMetrics, error) {
		return &pb.ServerMetrics{Live: true, Tps: 20, Mspt: 5, Players: 1}, nil
	}

	res := guildStatusCommand(context.Background(), cp, freshCooldown(), "g1", "chan1", "")
	if !res.handled || res.comps == nil {
		t.Fatalf("want a rendered public view, got %+v", res)
	}
	if len(cp.metricsCalls) != 1 || cp.metricsCalls[0].account != "acc1" || cp.metricsCalls[0].id != "s1" {
		t.Fatalf("metrics must be fetched with the binding's account+server, got %+v", cp.metricsCalls)
	}
}

func TestGuildStatusCommandHostnameMatchUsesBindingAccount(t *testing.T) {
	bindings := []*pb.GuildBinding{
		{ServerId: "s1", AccountId: "acc1", Hostname: "survival.truetick.gg"},
		{ServerId: "s2", AccountId: "acc2", Hostname: "creative.truetick.gg"},
	}
	cp := &statusFakeCP{bindingsFn: func(string) ([]*pb.GuildBinding, error) { return bindings, nil }}
	var gotAccount string
	cp.stubCP.servers = func(acc string) ([]*pb.Server, error) {
		gotAccount = acc
		return []*pb.Server{{Id: "s2", Hostname: "creative.truetick.gg", State: "running"}}, nil
	}

	res := guildStatusCommand(context.Background(), cp, freshCooldown(), "g1", "chan1", "creative.truetick.gg")
	if !res.handled || res.comps == nil {
		t.Fatalf("want a rendered public view, got %+v", res)
	}
	if gotAccount != "acc2" {
		t.Fatalf("want ListServers called with the matched binding's account acc2, got %q", gotAccount)
	}
	if len(cp.metricsCalls) != 1 || cp.metricsCalls[0].account != "acc2" || cp.metricsCalls[0].id != "s2" {
		t.Fatalf("metrics must use the matched binding's account, got %+v", cp.metricsCalls)
	}
}

func TestGuildStatusCommandHostnameMismatchHonestError(t *testing.T) {
	// A hostOpt that doesn't match ANY binding (typo, stale autocomplete
	// cache, or a hostname from a different guild) must be an honest error —
	// never a silent fallback to a different bound server than requested.
	bindings := []*pb.GuildBinding{
		{ServerId: "s1", AccountId: "acc1", Hostname: "survival.truetick.gg"},
	}
	cp := &statusFakeCP{bindingsFn: func(string) ([]*pb.GuildBinding, error) { return bindings, nil }}
	cp.stubCP.servers = func(string) ([]*pb.Server, error) {
		t.Fatal("must not fetch servers for an unmatched hostname")
		return nil, nil
	}

	res := guildStatusCommand(context.Background(), cp, freshCooldown(), "g1", "chan1", "typo.truetick.gg")
	if !res.handled || res.comps != nil {
		t.Fatalf("an unmatched hostname must not post a public view (of the wrong server), got %+v", res)
	}
	if res.errText == "" {
		t.Fatal("want an honest 'no such server' error for the unmatched hostname")
	}
	if len(cp.metricsCalls) != 0 {
		t.Fatalf("must not fetch metrics for an unmatched hostname, got %+v", cp.metricsCalls)
	}
}

func TestGuildStatusCommandCooldownBlocksSecondCall(t *testing.T) {
	cp := &statusFakeCP{bindingsFn: func(string) ([]*pb.GuildBinding, error) {
		return []*pb.GuildBinding{{ServerId: "s1", AccountId: "acc1", Hostname: "survival.truetick.gg"}}, nil
	}}
	cp.stubCP.servers = func(string) ([]*pb.Server, error) {
		return []*pb.Server{{Id: "s1", Hostname: "survival.truetick.gg", State: "running"}}, nil
	}
	cp.metricsFn = func(string, string) (*pb.ServerMetrics, error) { return &pb.ServerMetrics{Live: true}, nil }

	fixed := time.Date(2026, 7, 9, 12, 0, 0, 0, time.UTC)
	cd := &statusCooldown{last: make(map[string]time.Time), now: func() time.Time { return fixed }}

	first := guildStatusCommand(context.Background(), cp, cd, "g1", "chan1", "")
	if !first.handled || first.cooldownHit || first.comps == nil {
		t.Fatalf("first call should post publicly, got %+v", first)
	}
	callsAfterFirst := len(cp.metricsCalls)

	second := guildStatusCommand(context.Background(), cp, cd, "g1", "chan1", "")
	if !second.handled || !second.cooldownHit || second.comps != nil {
		t.Fatalf("second call within the window must be the cooldown reply, got %+v", second)
	}
	if len(cp.metricsCalls) != callsAfterFirst {
		t.Fatalf("a cooldown-blocked call must not fetch metrics, got %d new call(s)", len(cp.metricsCalls)-callsAfterFirst)
	}
}

func TestGuildStatusCommandServerNotFoundHonestError(t *testing.T) {
	cp := &statusFakeCP{bindingsFn: func(string) ([]*pb.GuildBinding, error) {
		return []*pb.GuildBinding{{ServerId: "gone", AccountId: "acc1", Hostname: "survival.truetick.gg"}}, nil
	}}
	cp.stubCP.servers = func(string) ([]*pb.Server, error) { return nil, nil } // server no longer exists

	res := guildStatusCommand(context.Background(), cp, freshCooldown(), "g1", "chan1", "")
	if !res.handled || res.comps != nil {
		t.Fatalf("a broken binding must not post a public view, got %+v", res)
	}
	if res.errText == "" {
		t.Fatal("want an ephemeral error reply for a broken binding")
	}
}

// --- guildAutocompleteChoices -----------------------------------------

func TestGuildAutocompleteChoicesFromBindings(t *testing.T) {
	bindings := []*pb.GuildBinding{
		{ServerId: "s1", Hostname: "survival.truetick.gg"},
		{ServerId: "s2", Hostname: "creative.truetick.gg"},
	}
	choices := guildAutocompleteChoices(bindings)
	if len(choices) != 2 {
		t.Fatalf("want 2 choices, got %d", len(choices))
	}
	if choices[0].Name != "survival.truetick.gg" || choices[0].Value != "survival.truetick.gg" {
		t.Fatalf("bad choice: %+v", choices[0])
	}
}

func TestGuildAutocompleteChoicesCapsAt25(t *testing.T) {
	var bindings []*pb.GuildBinding
	for i := 0; i < 30; i++ {
		bindings = append(bindings, &pb.GuildBinding{ServerId: fmt.Sprintf("s%d", i), Hostname: fmt.Sprintf("s%d.truetick.gg", i)})
	}
	choices := guildAutocompleteChoices(bindings)
	if len(choices) != 25 {
		t.Fatalf("want the 25-choice Discord cap, got %d", len(choices))
	}
}
