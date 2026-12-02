package discordbot

import (
	"context"
	"testing"

	pb "mchost/internal/genpb/controlplane/v1"
)

// --- usesGuildAutocomplete: which commands may use the guild-binding branch

func TestUsesGuildAutocompleteScopedToStatusAndWhitelist(t *testing.T) {
	allow := []string{"status", "whitelist"}
	for _, name := range allow {
		if !usesGuildAutocomplete(name) {
			t.Errorf("usesGuildAutocomplete(%q) = false, want true", name)
		}
	}
	deny := []string{"start", "stop", "restart", "panel", "servers", "wallet", "setup", ""}
	for _, name := range deny {
		if usesGuildAutocomplete(name) {
			t.Errorf("usesGuildAutocomplete(%q) = true, want false", name)
		}
	}
}

// --- autocompleteChoices: H2 fix — the guild-binding branch must only apply
// to /status and /whitelist, not to every command with a `server` option.
// Before the fix, ANY command (start/stop/restart/panel) in a bound guild
// suggested the guild's bound hostnames instead of the CALLING user's own
// servers — e.g. a member with their own servers running /start in a guild
// that happens to have a bound community server would see the wrong
// suggestions entirely.

func TestAutocompleteChoicesStartInBoundGuildUsesOwnerPath(t *testing.T) {
	cp := &guildFakeCP{bindingsFn: func(string) ([]*pb.GuildBinding, error) {
		return []*pb.GuildBinding{{Hostname: "brookfield.truetick.gg"}}, nil
	}}
	cp.stubCP.resolve = func(string) (string, error) { return "acc1", nil }
	cp.stubCP.servers = func(string) ([]*pb.Server, error) {
		return []*pb.Server{{Id: "s1", Hostname: "owner.truetick.gg"}}, nil
	}

	choices := autocompleteChoices(context.Background(), cp, "start", "g1", "u1")
	if len(choices) != 1 || choices[0].Name != "owner.truetick.gg" {
		t.Fatalf("/start in a bound guild must use the OWNER path, got %+v", choices)
	}
}

func TestAutocompleteChoicesStatusInBoundGuildUsesGuildBinding(t *testing.T) {
	cp := &guildFakeCP{bindingsFn: func(string) ([]*pb.GuildBinding, error) {
		return []*pb.GuildBinding{{Hostname: "brookfield.truetick.gg"}}, nil
	}}
	// resolve/servers deliberately unset: stubCP panics if called — pins that
	// /status in a bound guild never falls through to the owner path.

	choices := autocompleteChoices(context.Background(), cp, "status", "g1", "u1")
	if len(choices) != 1 || choices[0].Name != "brookfield.truetick.gg" {
		t.Fatalf("/status in a bound guild must use the guild-binding path, got %+v", choices)
	}
}

func TestAutocompleteChoicesWhitelistInBoundGuildUsesGuildBinding(t *testing.T) {
	cp := &guildFakeCP{bindingsFn: func(string) ([]*pb.GuildBinding, error) {
		return []*pb.GuildBinding{{Hostname: "brookfield.truetick.gg"}}, nil
	}}
	choices := autocompleteChoices(context.Background(), cp, "whitelist", "g1", "u1")
	if len(choices) != 1 || choices[0].Name != "brookfield.truetick.gg" {
		t.Fatalf("/whitelist in a bound guild must use the guild-binding path, got %+v", choices)
	}
}

func TestAutocompleteChoicesStatusOutsideGuildUsesOwnerPath(t *testing.T) {
	cp := &guildFakeCP{}
	cp.stubCP.resolve = func(string) (string, error) { return "acc1", nil }
	cp.stubCP.servers = func(string) ([]*pb.Server, error) {
		return []*pb.Server{{Id: "s1", Hostname: "owner.truetick.gg"}}, nil
	}
	// guildID == "" (a DM) must never consult GetGuildBindings.
	choices := autocompleteChoices(context.Background(), cp, "status", "", "u1")
	if len(choices) != 1 || choices[0].Name != "owner.truetick.gg" {
		t.Fatalf("a DM must use the owner path regardless of command, got %+v", choices)
	}
}

// --- server option matching: hand-typed hostnames keep the user's case -----

// TestHostnameMatchCaseInsensitive: hostnames and ids are stored lower-case
// (CreateServer refuses mixed case), but a hand-typed `server` option keeps
// whatever case the user typed — only an autocomplete pick has the stored
// case. "/status server:Cedarffa.truetick.gg" answered "No such server" for a
// server the caller owns.
func TestHostnameMatchCaseInsensitive(t *testing.T) {
	servers := []*pb.Server{
		{Id: "a", Hostname: "a.truetick.gg"},
		{Id: "cedarffa", Hostname: "cedarffa.truetick.gg"},
	}
	for _, opt := range []string{"Cedarffa.truetick.gg", "CEDARFFA.TRUETICK.GG", " cedarffa.truetick.gg ", "Cedarffa"} {
		if s := pickServerByHost(servers, opt); s == nil || s.Id != "cedarffa" {
			t.Errorf("owner path: server option %q picked %v, want cedarffa", opt, s)
		}
	}
	if s := pickServerByHost(servers, "cedarff.truetick.gg"); s != nil {
		t.Errorf("a near-miss must still miss, picked %v", s)
	}

	// Guild bindings: /whitelist picks by hostname...
	bindings := []*pb.GuildBinding{
		{ServerId: "s1", AccountId: "acc1", Hostname: "survival.truetick.gg"},
		{ServerId: "s2", AccountId: "acc2", Hostname: "creative.truetick.gg"},
	}
	if bd, ok := pickGuildBinding(bindings, "SURVIVAL.truetick.gg"); !ok || bd.ServerId != "s1" {
		t.Errorf("guild pick by mixed-case hostname = %v, %v; want s1", bd, ok)
	}

	// ...and the public /status answers for the server that was named.
	cp := &statusFakeCP{bindingsFn: func(string) ([]*pb.GuildBinding, error) { return bindings, nil }}
	cp.stubCP.servers = func(string) ([]*pb.Server, error) {
		return []*pb.Server{{Id: "s2", Hostname: "creative.truetick.gg", State: "running"}}, nil
	}
	res := guildStatusCommand(context.Background(), cp, freshCooldown(), "g1", "chan1", "Creative.TrueTick.gg")
	if !res.handled || res.errText != "" || res.comps == nil {
		t.Fatalf("guild /status with a mixed-case hostname = %+v, want the public view", res)
	}
	if len(cp.metricsCalls) != 1 || cp.metricsCalls[0].id != "s2" {
		t.Fatalf("guild /status must answer for s2, metrics calls %+v", cp.metricsCalls)
	}
}

// TestPanelUnknownServerReplies: /panel with a `server` option that names none
// of the caller's servers used to open the FIRST server's panel instead — whose
// Start/Stop/Restart buttons then acted on a server nobody asked for.
func TestPanelUnknownServerReplies(t *testing.T) {
	servers := []*pb.Server{
		{Id: "a", Hostname: "a.truetick.gg"},
		{Id: "b", Hostname: "b.truetick.gg"},
	}

	srv, errText := panelTarget(servers, "typo.truetick.gg")
	if srv != nil || errText != "No such server. Try `/servers`." {
		t.Fatalf("/panel with an unknown server = %v, %q; want no panel and the no-such-server reply", srv, errText)
	}

	if srv, errText = panelTarget(servers, "B.truetick.gg"); srv == nil || srv.Id != "b" || errText != "" {
		t.Fatalf("/panel with a named server = %v, %q; want b", srv, errText)
	}
	if srv, errText = panelTarget(servers, ""); srv == nil || srv.Id != "a" || errText != "" {
		t.Fatalf("/panel without a server = %v, %q; want the first server", srv, errText)
	}
}
