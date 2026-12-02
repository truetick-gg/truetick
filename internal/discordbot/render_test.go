package discordbot

import (
	"strings"
	"testing"

	"github.com/bwmarrin/discordgo"
	pb "mchost/internal/genpb/controlplane/v1"
)

// flattenText walks the component tree and concatenates every TextDisplay.
func flattenText(comps []discordgo.MessageComponent) string {
	var b strings.Builder
	var walk func(c discordgo.MessageComponent)
	walk = func(c discordgo.MessageComponent) {
		switch v := c.(type) {
		case discordgo.Container:
			for _, ch := range v.Components {
				walk(ch)
			}
		case discordgo.Section:
			for _, ch := range v.Components {
				walk(ch)
			}
		case discordgo.TextDisplay:
			b.WriteString(v.Content + "\n")
		}
	}
	for _, c := range comps {
		walk(c)
	}
	return b.String()
}

// findButtons returns every Button in the tree.
func findButtons(comps []discordgo.MessageComponent) []discordgo.Button {
	var out []discordgo.Button
	var walk func(c discordgo.MessageComponent)
	walk = func(c discordgo.MessageComponent) {
		switch v := c.(type) {
		case discordgo.Container:
			for _, ch := range v.Components {
				walk(ch)
			}
		case discordgo.ActionsRow:
			for _, ch := range v.Components {
				walk(ch)
			}
		case discordgo.Button:
			out = append(out, v)
		}
	}
	for _, c := range comps {
		walk(c)
	}
	return out
}

func btnByLabel(btns []discordgo.Button, label string) (discordgo.Button, bool) {
	for _, b := range btns {
		if b.Label == label {
			return b, true
		}
	}
	return discordgo.Button{}, false
}

// live=true means the tick stats are fresh — MSPT and the player count are
// real measurements — but NOT that a TPS reading exists. The `tick` flavor
// sets TickLive as soon as it parses MSPT, while the tick-counter rate needs a
// SECOND poll to produce a number, and a pause-when-empty world never produces
// one at all. In that state Tps is the proto3 zero value and tps_source is the
// only thing that says so. metricsText is posted into the CUSTOMER'S OWN
// Discord community (renderGuildStatus), so a fabricated "TPS 0.0" there is a
// public claim that our product is broken when it isn't.
func TestMetricsTextHidesTPSWithNoReading(t *testing.T) {
	got := metricsText(&pb.ServerMetrics{
		Live: true, Tps: 0, Mspt: 3.0, Players: 2,
		TpsSource: pb.TPSSource_TPS_SOURCE_UNSPECIFIED,
	}, "no live data")
	if strings.Contains(got, "TPS 0") {
		t.Fatalf("a zero-value TPS must never be printed as a reading: %q", got)
	}
	if !strings.Contains(got, "MSPT 3.0ms") || !strings.Contains(got, "2 online") {
		t.Fatalf("MSPT and the player count are real and must survive: %q", got)
	}
	if got == "no live data" {
		t.Fatalf("the sample IS live — falling back to the empty state throws away a real MSPT: %q", got)
	}
}

// The number is printed only for the two sources that mean "somebody actually
// counted this". The unknown-value row pins the allow-list: a source minted by
// a control plane newer than this bot binary must read as "no reading I can
// render", never as a number this build cannot interpret. Same shape as
// web/lib/tps.ts's hasTPSReading, deliberately.
func TestMetricsTextTPSBySource(t *testing.T) {
	cases := []struct {
		name string
		src  pb.TPSSource
		want string
	}{
		{"core-reported prints the number", pb.TPSSource_TPS_SOURCE_CORE, "TPS 19.9"},
		{"measured prints the number", pb.TPSSource_TPS_SOURCE_MEASURED, "TPS 19.9"},
		{"no reading prints an em dash", pb.TPSSource_TPS_SOURCE_UNSPECIFIED, "TPS —"},
		{"unknown future source prints an em dash", pb.TPSSource(99), "TPS —"},
	}
	for _, c := range cases {
		got := metricsText(&pb.ServerMetrics{Live: true, Tps: 19.9, Mspt: 8.2, Players: 3, TpsSource: c.src}, "empty")
		if !strings.Contains(got, c.want) {
			t.Errorf("%s: metricsText = %q, want it to contain %q", c.name, got, c.want)
		}
	}
}

func TestRenderPanelRunning(t *testing.T) {
	srv := &pb.Server{Id: "s1", Hostname: "survival.truetick.gg", State: "running", Addr: "127.0.0.1:25601"}
	comps := renderPanel(PanelView{
		Server: srv,
		// TpsSource predates neither the fixture nor the assertion below: this
		// row always meant "the core reported 19.9", so it must say so now that
		// an unset source means "no reading yet".
		Metrics:  &pb.ServerMetrics{Live: true, Tps: 19.9, Mspt: 8.2, Players: 3, TpsSource: pb.TPSSource_TPS_SOURCE_CORE},
		Servers:  []*pb.Server{srv},
		PanelURL: "https://truetick.gg/dashboard",
		MarkPNG:  "https://truetick.gg/brand/icon-512.png",
	})
	if len(comps) != 1 {
		t.Fatalf("want a single top-level Container, got %d", len(comps))
	}
	cont, ok := comps[0].(discordgo.Container)
	if !ok {
		t.Fatalf("top-level component is not a Container: %T", comps[0])
	}
	if cont.AccentColor == nil || *cont.AccentColor != accentGood {
		t.Fatalf("running accent should be good green, got %v", cont.AccentColor)
	}
	text := flattenText(comps)
	if !strings.Contains(text, "survival.truetick.gg") || !strings.Contains(text, "running") {
		t.Fatalf("missing header: %q", text)
	}
	if !strings.Contains(text, "19.9") || !strings.Contains(text, "8.2") || !strings.Contains(text, "3") {
		t.Fatalf("missing live metrics: %q", text)
	}
	if strings.Contains(text, "127.0.0.1") || strings.Contains(text, "25601") {
		t.Fatalf("internal addr leaked: %q", text)
	}
	btns := findButtons(comps)
	start, _ := btnByLabel(btns, "Start")
	if !start.Disabled {
		t.Fatal("Start must be disabled while running")
	}
	stop, _ := btnByLabel(btns, "Stop")
	if stop.Disabled || stop.Style != discordgo.DangerButton {
		t.Fatal("Stop must be enabled + danger while running")
	}
}

func TestRenderPanelDormantHonestEmpty(t *testing.T) {
	srv := &pb.Server{Id: "s1", Hostname: "demo", State: "hibernated"}
	comps := renderPanel(PanelView{Server: srv, Metrics: nil, Servers: []*pb.Server{srv}, PanelURL: "x"})
	cont := comps[0].(discordgo.Container)
	if cont.AccentColor == nil || *cont.AccentColor != accentNeutral {
		t.Fatalf("dormant accent must be neutral, not green: %v", cont.AccentColor)
	}
	text := flattenText(comps)
	if strings.Contains(text, "TPS 0") || !strings.Contains(text, "no live data") {
		t.Fatalf("want honest-empty metrics, got %q", text)
	}
	btns := findButtons(comps)
	if start, _ := btnByLabel(btns, "Start"); start.Disabled {
		t.Fatal("Start must be enabled while hibernated")
	}
	if stop, _ := btnByLabel(btns, "Stop"); !stop.Disabled {
		t.Fatal("Stop must be disabled while hibernated")
	}
}

func TestRenderPanelSelectOnlyWhenMultiple(t *testing.T) {
	one := []*pb.Server{{Id: "a", Hostname: "a"}}
	if _, ok := serverSelect(one, "a"); ok {
		t.Fatal("no select for a single server")
	}
	two := []*pb.Server{{Id: "a", Hostname: "a", State: "running"}, {Id: "b", Hostname: "b", State: "stopped"}}
	row, ok := serverSelect(two, "a")
	if !ok {
		t.Fatal("want a select for 2+ servers")
	}
	sm := row.Components[0].(discordgo.SelectMenu)
	if len(sm.Options) != 2 || sm.Options[0].Value != "a" || !sm.Options[0].Default {
		t.Fatalf("bad select options: %+v", sm.Options)
	}
}

func TestRenderPanelErrorLine(t *testing.T) {
	srv := &pb.Server{Id: "s1", Hostname: "demo", State: "stopped"}
	comps := renderPanel(PanelView{Server: srv, Servers: []*pb.Server{srv}, PanelURL: "x", Err: "top up your wallet to start this server"})
	if !strings.Contains(flattenText(comps), "top up your wallet") {
		t.Fatal("error line not surfaced in panel")
	}
}

func TestAccentForHonest(t *testing.T) {
	cases := map[string]int{
		"running":        accentGood,
		"starting":       accentWarn,
		"stopping":       accentWarn,
		"installing":     accentWarn,
		"install_failed": accentBad,
		"quota_exceeded": accentBad,
		"stopped":        accentNeutral,
		"hibernated":     accentNeutral,
		"":               accentNeutral,
	}
	for state, want := range cases {
		if got := accentFor(state); got != want {
			t.Fatalf("accentFor(%q)=%#x want %#x", state, got, want)
		}
	}
	// A sleeping server must never get the "good" green.
	if accentFor("hibernated") == accentGood {
		t.Fatal("dormant server wrongly colored good")
	}
}

func TestCustomIDRoundTrip(t *testing.T) {
	id := customID("start", "abc-123")
	action, server, ok := parseCustomID(id)
	if !ok || action != "start" || server != "abc-123" {
		t.Fatalf("round-trip failed: %q -> %q %q %v", id, action, server, ok)
	}
	// wallet has no server id — still valid (empty server allowed, empty action not).
	a, s, ok := parseCustomID(customID("wallet", ""))
	if !ok || a != "wallet" || s != "" {
		t.Fatalf("wallet id parse: %q %q %v", a, s, ok)
	}
}

func TestParseCustomIDRejectsGarbage(t *testing.T) {
	for _, bad := range []string{"", "nope", "srv|", "other|start|x", "srv||x"} {
		if _, _, ok := parseCustomID(bad); ok {
			t.Fatalf("parseCustomID(%q) should be invalid", bad)
		}
	}
}

func TestRenderServersV2(t *testing.T) {
	out := renderServersV2(nil, "https://truetick.gg/dashboard", "")
	if !strings.Contains(strings.ToLower(flattenText(out)), "no servers") {
		t.Fatalf("empty state copy missing: %q", flattenText(out))
	}
	list := renderServersV2([]*pb.Server{
		{Id: "a", Hostname: "a.truetick.gg", State: "running", Addr: "127.0.0.1:25601"},
		{Id: "b", Hostname: "b.truetick.gg", State: "hibernated"},
	}, "https://truetick.gg/dashboard", "")
	text := flattenText(list)
	for _, want := range []string{"a.truetick.gg", "running", "b.truetick.gg", "hibernated"} {
		if !strings.Contains(text, want) {
			t.Fatalf("want %q in %q", want, text)
		}
	}
	if strings.Contains(text, "127.0.0.1") {
		t.Fatalf("internal addr leaked: %q", text)
	}
	// 2+ servers -> a switch select is present.
	if _, ok := serverSelect([]*pb.Server{{Id: "a"}, {Id: "b"}}, ""); !ok {
		t.Fatal("expected select for multiple servers")
	}
}

func TestRenderWalletV2(t *testing.T) {
	out := renderWalletV2(&pb.Wallet{BalanceMicros: 1_234_500}, []*pb.LedgerEntry{
		{Kind: "topup", AmountMicros: 5_000_000},
		{Kind: "meter", AmountMicros: -120_000},
	}, "https://truetick.gg/dashboard", "", "srv-1")
	text := flattenText(out)
	if !strings.Contains(text, "$1.23") || !strings.Contains(text, "topup") || !strings.Contains(text, "meter") {
		t.Fatalf("wallet render missing detail: %q", text)
	}
	// The link-out button is present.
	if _, ok := btnByLabel(findButtons(out), "Open panel ↗"); !ok {
		t.Fatal("wallet panel missing Open-panel link")
	}
	// A Back button must exist and target the originating server's panel, so the
	// user is never stranded on the wallet view (the bug this fixes).
	back, ok := btnByLabel(findButtons(out), "Back")
	if !ok {
		t.Fatal("wallet view missing Back button — user can't return to the panel")
	}
	if back.CustomID != customID("back", "srv-1") {
		t.Fatalf("Back must return to the origin server panel, got %q", back.CustomID)
	}
	// The redundant self-looping "Wallet" button is gone from the wallet view.
	if _, ok := btnByLabel(findButtons(out), "Wallet"); ok {
		t.Fatal("wallet view should not show a Wallet button (self-loop)")
	}
}

func TestRenderWalletV2BackToServersWhenNoOrigin(t *testing.T) {
	// Reached via the /wallet command (no originating server) → Back goes to the
	// servers list.
	out := renderWalletV2(&pb.Wallet{BalanceMicros: 0}, nil, "https://truetick.gg/dashboard", "", "")
	back, ok := btnByLabel(findButtons(out), "Back")
	if !ok || back.CustomID != customID("back", "") {
		t.Fatalf("Back should target servers list, got %q ok=%v", back.CustomID, ok)
	}
}

func TestRenderPanelWalletButtonCarriesServer(t *testing.T) {
	// The panel's Wallet button must carry the current server id so the wallet
	// view knows where Back should return.
	srv := &pb.Server{Id: "s1", Hostname: "demo", State: "running"}
	out := renderPanel(PanelView{Server: srv, Metrics: &pb.ServerMetrics{Live: true}, Servers: []*pb.Server{srv}, PanelURL: "x"})
	w, ok := btnByLabel(findButtons(out), "Wallet")
	if !ok || w.CustomID != customID("wallet", "s1") {
		t.Fatalf("panel Wallet button must carry server id, got %q ok=%v", w.CustomID, ok)
	}
}

func TestRenderNotificationV2(t *testing.T) {
	woke := renderNotificationV2(&pb.Notification{Kind: "server_woke", Payload: map[string]string{"hostname": "demo"}})
	if !strings.Contains(flattenText(woke), "demo") {
		t.Fatalf("woke text missing host: %q", flattenText(woke))
	}
	if c := woke[0].(discordgo.Container); c.AccentColor == nil || *c.AccentColor != accentGood {
		t.Fatal("woke should use good accent")
	}
	low := renderNotificationV2(&pb.Notification{Kind: "low_balance", Payload: map[string]string{"hostname": "demo", "balanceUsd": "0.10"}})
	if !strings.Contains(flattenText(low), "0.10") {
		t.Fatalf("low_balance missing balance: %q", flattenText(low))
	}
	if c := low[0].(discordgo.Container); c.AccentColor == nil || *c.AccentColor != accentWarn {
		t.Fatal("low_balance should use warn accent")
	}
	slept := renderNotificationV2(&pb.Notification{Kind: "server_slept", Payload: map[string]string{"hostname": "demo"}})
	if c := slept[0].(discordgo.Container); c.AccentColor == nil || *c.AccentColor != accentNeutral {
		t.Fatal("slept should use neutral accent (sleeping is not good-green)")
	}
}

func TestRenderNotificationV2GuildBindingBroken(t *testing.T) {
	got := renderNotificationV2(&pb.Notification{Kind: "guild_binding_broken",
		Payload: map[string]string{"hostname": "survival.truetick.gg", "guild_id": "g1"}})
	flat := flattenText(got)
	if !strings.Contains(flat, "survival.truetick.gg") {
		t.Fatalf("render missing hostname: %s", flat)
	}
	if !strings.Contains(flat, "/setup") {
		t.Fatalf("render missing the /setup reconnect instruction: %s", flat)
	}
	if c := got[0].(discordgo.Container); c.AccentColor == nil || *c.AccentColor != accentBad {
		t.Fatal("guild_binding_broken should use the bad accent (a real problem needing admin action)")
	}
}

func TestRenderAutoTopUpLinkV2(t *testing.T) {
	got := renderNotificationV2(&pb.Notification{Kind: "autotopup_link",
		Payload: map[string]string{"balanceUsd": "0.85", "amountUsd": "5.00"}})
	flat := flattenText(got)
	if !strings.Contains(flat, "0.85") || !strings.Contains(flat, "5.00") {
		t.Fatalf("render: %s", flat)
	}
	// Honesty parity with the email: no "one click" promise, and the
	// no-auto-charge line must be present (founder decision 2026-07-06).
	if strings.Contains(strings.ToLower(flat), "one click") || strings.Contains(strings.ToLower(flat), "one-click") {
		t.Fatalf("render must not promise one-click: %s", flat)
	}
	if !strings.Contains(flat, "Nothing is charged automatically") {
		t.Fatalf("render missing honesty parity line: %s", flat)
	}
	if c := got[0].(discordgo.Container); c.AccentColor == nil || *c.AccentColor != accentWarn {
		t.Fatal("autotopup_link should use warn accent")
	}
}

func TestRenderFreeHoursExhaustedV2(t *testing.T) {
	got := renderNotificationV2(&pb.Notification{Kind: "free_hours_exhausted",
		Payload: map[string]string{"hostname": "survival-1", "grantHours": "20"}})
	flat := flattenText(got)
	if !strings.Contains(flat, "survival-1") || !strings.Contains(flat, "20") {
		t.Fatalf("render missing server name / grant hours: %s", flat)
	}
	if !strings.Contains(flat, "1st") {
		t.Fatalf("render missing the honest 'wakes on the 1st' fact: %s", flat)
	}
	// The reaper's rule, not the old "Your world is safe.":
	// internal/api/freereaper.go backs up and removes a free server nobody
	// starts for 30 days, after a warning email at least 3 days before.
	if !strings.Contains(flat, "Your world is kept, but a free server nobody starts for 30 days is backed up and removed, and we email you at least 3 days before that.") {
		t.Fatalf("render missing the reaper's rule: %s", flat)
	}
	if strings.Contains(flat, "safe") {
		t.Fatalf("render must not promise the world is safe — the reaper removes idle free servers: %s", flat)
	}
	if !strings.Contains(flat, "switch it to a paid plan") {
		t.Fatalf("render missing the honest switch-plan path: %s", flat)
	}
	// Regression pin: topping up does NOT resume a free-plan server (the grant
	// gate ignores balance), so the copy must never claim "as metered".
	if strings.Contains(flat, "as metered") {
		t.Fatalf("render must not promise 'as metered' (topping up cannot convert a free server): %s", flat)
	}
	// Honesty: never claim autonomous wake; join-qualification is mandatory.
	if strings.Contains(flat, "wakes automatically") {
		t.Fatalf("render must not claim 'wakes automatically' (must name join): %s", flat)
	}
	if c := got[0].(discordgo.Container); c.AccentColor == nil || *c.AccentColor != accentWarn {
		t.Fatal("free_hours_exhausted should use warn accent")
	}
}

func TestRenderSpendCapReachedV2(t *testing.T) {
	// No hostname in payload: the cap is account-scoped and a single meter
	// tick can hibernate several of the account's metered servers at once,
	// so the render is account-level plural and never names one server.
	got := renderNotificationV2(&pb.Notification{Kind: "spend_cap_reached",
		Payload: map[string]string{"capUsd": "5.00"}})
	flat := flattenText(got)
	if !strings.Contains(flat, "metered servers") || !strings.Contains(flat, "5.00") {
		t.Fatalf("render missing account-level plural copy / cap amount: %s", flat)
	}
	if !strings.Contains(flat, "1st") {
		t.Fatalf("render missing the honest 'resets on the 1st' fact: %s", flat)
	}
	if !strings.Contains(flat, "safe") {
		t.Fatalf("render missing the world-safe honesty line: %s", flat)
	}
	// Honesty: the 1st only resets the MonthSpend counter, it does not
	// autonomously wake anything — a join is still required either way.
	if !strings.Contains(flat, "the next join wakes them") {
		t.Fatalf("render missing join-qualified wake fact: %s", flat)
	}
	// Honesty: raising the cap is the owner's action, never an invented
	// autonomous behavior, and topping up the wallet must never be implied
	// to lift the cap.
	if strings.Contains(strings.ToLower(flat), "top up") {
		t.Fatalf("render must not carry a 'top up' CTA (a top-up cannot lift the cap): %s", flat)
	}
	if strings.Contains(flat, "wakes automatically") {
		t.Fatalf("render must not claim 'wakes automatically' (must name join): %s", flat)
	}
	if c := got[0].(discordgo.Container); c.AccentColor == nil || *c.AccentColor != accentWarn {
		t.Fatal("spend_cap_reached should use warn accent")
	}
}

func TestRenderDiscountExpiringV2(t *testing.T) {
	got := renderNotificationV2(&pb.Notification{Kind: "discount_expiring",
		Payload: map[string]string{"percent": "50", "untilDate": "2026-09-12"}})
	flat := flattenText(got)
	if !strings.Contains(flat, "50%") || !strings.Contains(flat, "2026-09-12") {
		t.Fatalf("render missing percent/date: %s", flat)
	}
	if !strings.Contains(flat, "check-in") {
		t.Fatalf("render missing the check-in renewal fact: %s", flat)
	}
	if !strings.Contains(flat, "Nothing stops") {
		t.Fatalf("render missing the honesty parity line: %s", flat)
	}
	if c := got[0].(discordgo.Container); c.AccentColor == nil || *c.AccentColor != accentWarn {
		t.Fatal("discount_expiring should use warn accent")
	}
}

func TestRenderDiscountEndedV2(t *testing.T) {
	got := renderNotificationV2(&pb.Notification{Kind: "discount_ended",
		Payload: map[string]string{"percent": "25.5", "untilDate": "2026-09-02"}})
	flat := flattenText(got)
	if !strings.Contains(flat, "25.5%") || !strings.Contains(flat, "2026-09-02") {
		t.Fatalf("render missing percent/date: %s", flat)
	}
	if !strings.Contains(flat, "public rate") {
		t.Fatalf("render missing the public-rate honesty line: %s", flat)
	}
	if strings.Contains(strings.ToLower(flat), "save") {
		t.Fatalf("no marketing verbs in a billing notice: %s", flat)
	}
	if c := got[0].(discordgo.Container); c.AccentColor == nil || *c.AccentColor != accentNeutral {
		t.Fatal("discount_ended should use neutral accent (the discount lapsing is not a problem)")
	}
}

func TestRenderSpendCapWarningV2(t *testing.T) {
	got := renderNotificationV2(&pb.Notification{Kind: "spend_cap_warning",
		Payload: map[string]string{"spentMicros": "8300000", "spentUsd": "8.30", "capMicros": "10000000", "capUsd": "10.00"}})
	flat := flattenText(got)
	if !strings.Contains(flat, "$8.30") || !strings.Contains(flat, "$10.00") || !strings.Contains(flat, "metered servers") {
		t.Fatalf("render missing the real spend / cap / account-level plural: %s", flat)
	}
	if !strings.Contains(flat, "1st") {
		t.Fatalf("render missing the reset on the 1st: %s", flat)
	}
	// A top-up cannot lift a spend cap (same rule as spend_cap_reached).
	if strings.Contains(strings.ToLower(flat), "top up") {
		t.Fatalf("render must not suggest a top-up: %s", flat)
	}
	if c := got[0].(discordgo.Container); c.AccentColor == nil || *c.AccentColor != accentWarn {
		t.Fatal("spend_cap_warning should use the warn accent")
	}
}

// Every kind the platform inserts into the notifications outbox, with the
// payload its producer writes — and the older shape where a payload grew, so
// rows queued before a deploy still render. A kind the renderer doesn't know
// falls to the generic "Update" branch, which is how the $0-balance stop went
// out as "Update for ****." (review 2026-09-22, bill-06 / diag-07).
//
//	server_woke, server_slept            cmd/controlplane/main.go (OnTransition)
//	low_balance, server_stopped_no_balance,
//	spend_cap_reached, spend_cap_warning cmd/controlplane/billingnotify.go
//	free_hours_exhausted                 cmd/controlplane/main.go (SetOnGrantExhausted)
//	autotopup_link                       internal/billing/autotopup.go
//	discount_expiring, discount_ended    internal/billing/expiry.go
//	guild_binding_broken                 internal/api/discordguild.go
//	contribution_decision                internal/api/contribution_admin.go
//	ram_resized                          internal/api/admin_ops.go
func TestRenderCoversEveryInsertedKind(t *testing.T) {
	discount := map[string]string{"percent": "50", "bps": "5000", "until": "2026-10-01T00:00:00Z", "untilDate": "2026-10-01", "note": "partner"}
	for _, tc := range []struct {
		name    string
		kind    string
		payload map[string]string
	}{
		{"woke", "server_woke", map[string]string{"hostname": "demo"}},
		{"slept", "server_slept", map[string]string{"hostname": "demo", "wakeOnJoin": "true"}},
		{"slept, older row", "server_slept", map[string]string{"hostname": "demo"}},
		{"low balance", "low_balance", map[string]string{"hostname": "demo", "balanceUsd": "1.00", "balanceMicros": "1000000", "runwayMinutes": "240"}},
		{"low balance, older row", "low_balance", map[string]string{"hostname": "demo", "balanceUsd": "0.40"}},
		{"stopped at $0", "server_stopped_no_balance", map[string]string{"hostname": "demo", "wakeOnJoin": "true"}},
		{"stopped at $0, older row", "server_stopped_no_balance", nil},
		{"free hours", "free_hours_exhausted", map[string]string{"hostname": "demo", "grantHours": "20"}},
		{"cap reached", "spend_cap_reached", map[string]string{"capMicros": "10000000", "capUsd": "10.00"}},
		{"cap warning", "spend_cap_warning", map[string]string{"spentMicros": "8300000", "spentUsd": "8.30", "capMicros": "10000000", "capUsd": "10.00"}},
		{"auto top-up", "autotopup_link", map[string]string{"amountMicros": "5000000", "balanceMicros": "850000", "amountUsd": "5.00", "balanceUsd": "0.85"}},
		{"discount expiring", "discount_expiring", discount},
		{"discount ended", "discount_ended", discount},
		{"guild broken", "guild_binding_broken", map[string]string{"hostname": "demo", "guild_id": "g1"}},
		{"contribution approved", "contribution_decision", map[string]string{"kind": "video", "approved": "true", "rewardMicros": "30000000"}},
		{"contribution rejected", "contribution_decision", map[string]string{"kind": "post", "approved": "false", "reason": "the link is dead"}},
		{"ram resized", "ram_resized", map[string]string{"old": "4096", "new": "8192", "hostname": "demo"}},
		{"ram resized, older row", "ram_resized", map[string]string{"old": "4096", "new": "8192"}},
	} {
		flat := flattenText(renderNotificationV2(&pb.Notification{Kind: tc.kind, Payload: tc.payload}))
		for _, bad := range []string{"**Update**", "Update for", "****", "%!", "$$"} {
			if strings.Contains(flat, bad) {
				t.Errorf("%s (%s): render contains %q:\n%s", tc.name, tc.kind, bad, flat)
			}
		}
	}
}

// A kind added later without a render case still must not print an empty
// name: the fallback names the server only when it has one.
func TestRenderUnknownKindNeverPrintsAnEmptyName(t *testing.T) {
	flat := flattenText(renderNotificationV2(&pb.Notification{Kind: "something_new"}))
	if strings.Contains(flat, "****") {
		t.Fatalf("fallback printed an empty server name:\n%s", flat)
	}
	named := flattenText(renderNotificationV2(&pb.Notification{Kind: "something_new", Payload: map[string]string{"hostname": "demo"}}))
	if !strings.Contains(named, "demo") {
		t.Fatalf("fallback lost the server name it had:\n%s", named)
	}
}

// The $0 stop DM says what happened and what brings the server back: it does
// not restart by itself, the balance has to be above $0 (the wake gate), and
// then a start from the panel — or a player joining, only when wake-on-join
// is on. An older row without the flag gets the panel only, never a guess.
func TestRenderServerStoppedNoBalanceV2(t *testing.T) {
	render := func(p map[string]string) (string, discordgo.Container) {
		out := renderNotificationV2(&pb.Notification{Kind: "server_stopped_no_balance", Payload: p})
		return flattenText(out), out[0].(discordgo.Container)
	}
	joinable, c := render(map[string]string{"hostname": "survival-1", "wakeOnJoin": "true"})
	for _, want := range []string{"survival-1", "$0", "above $0", "from the panel", "a player join"} {
		if !strings.Contains(joinable, want) {
			t.Errorf("wake-on-join on: render missing %q:\n%s", want, joinable)
		}
	}
	if c.AccentColor == nil || *c.AccentColor != accentBad {
		t.Error("a stop for lack of balance is a real problem: bad accent")
	}
	for _, p := range []map[string]string{{"hostname": "manual-only", "wakeOnJoin": "false"}, nil} {
		flat, _ := render(p)
		if !strings.Contains(flat, "from the panel") || strings.Contains(flat, "join") {
			t.Errorf("payload %v: want the panel as the only way back, got:\n%s", p, flat)
		}
	}
	for _, p := range []map[string]string{{"hostname": "survival-1", "wakeOnJoin": "true"}, nil} {
		flat, _ := render(p)
		if strings.Contains(flat, "wakes on the next join") || strings.Contains(flat, "restarts automatically") {
			t.Errorf("payload %v: a $0 stop must not promise an automatic wake:\n%s", p, flat)
		}
	}
}

// The low-balance DM gives the runway the billers estimated, never rounded
// up (the owner acts on it), and says it holds only if what runs now keeps
// running. An older row without the estimate shows just the balance.
func TestRenderLowBalanceRunwayV2(t *testing.T) {
	for _, tc := range []struct{ minutes, want string }{
		{"937", "in about 15 hours"},
		{"240", "in about 4 hours"},
		{"119", "in about 1 hour 55 minutes"},
		{"62", "in about 1 hour"},
		{"47", "in about 45 minutes"},
		{"3", "in a few minutes"},
	} {
		flat := flattenText(renderNotificationV2(&pb.Notification{Kind: "low_balance",
			Payload: map[string]string{"hostname": "demo", "balanceUsd": "1.00", "balanceMicros": "1000000", "runwayMinutes": tc.minutes}}))
		if !strings.Contains(flat, tc.want) || !strings.Contains(flat, "$1.00") || !strings.Contains(flat, "keep running") {
			t.Errorf("runway %s min: want %q, the balance and the keep-running condition:\n%s", tc.minutes, tc.want, flat)
		}
	}
	legacy := flattenText(renderNotificationV2(&pb.Notification{Kind: "low_balance",
		Payload: map[string]string{"hostname": "demo", "balanceUsd": "0.40"}}))
	if !strings.Contains(legacy, "$0.40") || strings.Contains(legacy, "hour") || strings.Contains(legacy, "minute") {
		t.Errorf("older row: want the balance and no invented estimate:\n%s", legacy)
	}
}

// An idle sleep DM promises a wake on the next join only when a join can do
// it: with wake-on-join off the server starts from the panel only.
func TestRenderServerSleptRespectsWakeOnJoin(t *testing.T) {
	off := flattenText(renderNotificationV2(&pb.Notification{Kind: "server_slept",
		Payload: map[string]string{"hostname": "demo", "wakeOnJoin": "false"}}))
	if strings.Contains(off, "wakes on the next join") || !strings.Contains(off, "from the panel") {
		t.Errorf("wake-on-join off: want the panel, not a join promise:\n%s", off)
	}
	on := flattenText(renderNotificationV2(&pb.Notification{Kind: "server_slept",
		Payload: map[string]string{"hostname": "demo", "wakeOnJoin": "true"}}))
	if !strings.Contains(on, "wakes on the next join") {
		t.Errorf("wake-on-join on: want the join wake:\n%s", on)
	}
}

// A RAM change made by support names the server and both sizes.
func TestRenderRamResizedV2(t *testing.T) {
	flat := flattenText(renderNotificationV2(&pb.Notification{Kind: "ram_resized",
		Payload: map[string]string{"old": "4096", "new": "8192", "hostname": "survival-1"}}))
	for _, want := range []string{"survival-1", "4096 MB", "8192 MB"} {
		if !strings.Contains(flat, want) {
			t.Errorf("render missing %q:\n%s", want, flat)
		}
	}
}

// A contribution decision mirrors its email: an approval states the exact
// credit that moved (cents rounded half up, like email.formatMicroUSD), a
// rejection names the reason and mentions no money.
func TestRenderContributionDecisionV2(t *testing.T) {
	yes := flattenText(renderNotificationV2(&pb.Notification{Kind: "contribution_decision",
		Payload: map[string]string{"kind": "video", "approved": "true", "rewardMicros": "12345000"}}))
	for _, want := range []string{"video", "approved", "$12.35", "cannot be withdrawn"} {
		if !strings.Contains(yes, want) {
			t.Errorf("approval missing %q:\n%s", want, yes)
		}
	}
	no := flattenText(renderNotificationV2(&pb.Notification{Kind: "contribution_decision",
		Payload: map[string]string{"kind": "post", "approved": "false", "reason": "the link is dead"}}))
	for _, want := range []string{"not approved", "the link is dead", "submit again"} {
		if !strings.Contains(no, want) {
			t.Errorf("rejection missing %q:\n%s", want, no)
		}
	}
	if strings.Contains(no, "$") {
		t.Errorf("a rejection moved no money and must not mention any:\n%s", no)
	}
}

// A DM shows the same cents as the email about the same money. The producer's
// *Usd strings are float "%.2f", which turns 1 005 000 µ$ into "1.00" (and
// 8 305 000 into "8.30", 20 005 000 into "20.00") while the email
// (email.FormatMicroUSD, integer, half up) says $1.01 (review fix round 1,
// finding 4); the DM now renders from the payload's µ$ the same way. A row
// queued before the µ$ keys existed keeps its *Usd string.
func TestRenderMoneyMatchesTheEmailsCents(t *testing.T) {
	for _, tc := range []struct {
		name      string
		kind      string
		payload   map[string]string
		want, not []string
	}{
		{"low balance", "low_balance",
			map[string]string{"hostname": "demo", "balanceUsd": "1.00", "balanceMicros": "1005000", "runwayMinutes": "240"},
			[]string{"$1.01"}, []string{"$1.00"}},
		{"cap warning", "spend_cap_warning",
			map[string]string{"spentUsd": "8.30", "spentMicros": "8305000", "capUsd": "20.00", "capMicros": "20005000"},
			[]string{"$8.31", "$20.01"}, []string{"$8.30", "$20.00"}},
		{"cap reached", "spend_cap_reached",
			map[string]string{"capUsd": "20.00", "capMicros": "20005000"},
			[]string{"$20.01"}, []string{"$20.00"}},
		{"low balance, older row", "low_balance",
			map[string]string{"hostname": "demo", "balanceUsd": "0.40"},
			[]string{"$0.40"}, nil},
		{"cap reached, older row", "spend_cap_reached",
			map[string]string{"capUsd": "5.00"},
			[]string{"$5.00"}, nil},
	} {
		flat := flattenText(renderNotificationV2(&pb.Notification{Kind: tc.kind, Payload: tc.payload}))
		for _, w := range tc.want {
			if !strings.Contains(flat, w) {
				t.Errorf("%s: render missing %q:\n%s", tc.name, w, flat)
			}
		}
		for _, n := range tc.not {
			if strings.Contains(flat, n) {
				t.Errorf("%s: render shows the float-rounded %q, not the email's cents:\n%s", tc.name, n, flat)
			}
		}
	}
}
