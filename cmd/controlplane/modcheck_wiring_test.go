package main

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"mchost/internal/cluster"
	"mchost/internal/modcheck"
	"mchost/internal/store"
)

// modCheckInterval defaults a zero/negative configured interval to 1h —
// upstream release channels change slowly, and a version change gets its one
// server revalidated immediately regardless (SetOnModVerdictsInvalidated), so
// this cadence only needs to be safe, not tight.
func TestModCheckInterval(t *testing.T) {
	cases := []struct {
		name string
		in   time.Duration
		want time.Duration
	}{
		{"zero defaults to an hour", 0, time.Hour},
		{"negative defaults to an hour", -time.Minute, time.Hour},
		{"a configured value passes through", 5 * time.Minute, 5 * time.Minute},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := modCheckInterval(c.in); got != c.want {
				t.Errorf("modCheckInterval(%v) = %v, want %v", c.in, got, c.want)
			}
		})
	}
}

// modVerdictRouting decides what an owner sees when a verdict transitions.
//
// The routing table below replaces the brief's original rule (alert only on
// From == store.ModStateOK). That rule went silent on the exact case this
// feature exists for: an owner changes their Minecraft version,
// applyServerVersion clears the server's verdicts to "" (Cleared, not
// re-checked), and the revalidator re-earns them. A plugin that becomes
// incompatible on the new version transitions from empty to fatal, not from ok —
// the original rule stayed silent on it.
//
//	From    To     audit action       webhook alert
//	''      ok     none               no
//	''      fatal  mods.unavailable   yes
//	ok      fatal  mods.unavailable   yes
//	fatal   ok     mods.available     no
//	fatal A fatal B mods.unavailable  no
func TestModVerdictChangeRouting(t *testing.T) {
	cases := []struct {
		name        string
		ev          modcheck.Change
		wantAudit   string
		wantWebhook bool
	}{
		{
			name:        "empty to ok is not recorded (first measurement, not a change)",
			ev:          modcheck.Change{From: "", To: store.ModStateOK},
			wantAudit:   "",
			wantWebhook: false,
		},
		{
			name:        "empty to fatal alerts (the post-version-change case)",
			ev:          modcheck.Change{From: "", To: store.ModStatePrereleaseOnly},
			wantAudit:   "mods.unavailable",
			wantWebhook: true,
		},
		{
			name:        "ok to fatal alerts",
			ev:          modcheck.Change{From: store.ModStateOK, To: store.ModStateNoBuild},
			wantAudit:   "mods.unavailable",
			wantWebhook: true,
		},
		{
			name:        "fatal to ok is audited only",
			ev:          modcheck.Change{From: store.ModStatePrereleaseOnly, To: store.ModStateOK},
			wantAudit:   "mods.available",
			wantWebhook: false,
		},
		{
			name:        "fatal to a different fatal is audited but not alerted",
			ev:          modcheck.Change{From: store.ModStatePrereleaseOnly, To: store.ModStateNoBuild},
			wantAudit:   "mods.unavailable",
			wantWebhook: false,
		},
		// pin_mismatch is advisory: audited from any state — "" included,
		// since a version change clears rows first — never alerted, and its
		// way back is not "available" (the entry never stopped installing).
		{
			name:        "empty to pin_mismatch is audited, not alerted",
			ev:          modcheck.Change{From: "", To: store.ModStatePinMismatch},
			wantAudit:   "mods.pin_mismatch",
			wantWebhook: false,
		},
		{
			name:        "ok to pin_mismatch is audited, not alerted",
			ev:          modcheck.Change{From: store.ModStateOK, To: store.ModStatePinMismatch},
			wantAudit:   "mods.pin_mismatch",
			wantWebhook: false,
		},
		{
			name:        "pin_mismatch to fatal alerts: the jar now stops being installed",
			ev:          modcheck.Change{From: store.ModStatePinMismatch, To: store.ModStateNotFound},
			wantAudit:   "mods.unavailable",
			wantWebhook: true,
		},
		{
			name:        "pin_mismatch to ok is audited as the pin fitting again",
			ev:          modcheck.Change{From: store.ModStatePinMismatch, To: store.ModStateOK},
			wantAudit:   "mods.pin_fits",
			wantWebhook: false,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			action, alert := modVerdictRouting(c.ev)
			if action != c.wantAudit {
				t.Errorf("audit action = %q, want %q", action, c.wantAudit)
			}
			if alert != c.wantWebhook {
				t.Errorf("webhook = %v, want %v", alert, c.wantWebhook)
			}
		})
	}
}

// modVerdictAuditDetail must state what the verdict was earned against
// (type/version), and must substitute a readable word for an empty From —
// review round 1, reviewer's audit-detail note on top of C4: bare
// "unchecked -> no_build" with no version context hides that the owner's own
// version change caused this row.
func TestModVerdictAuditDetail(t *testing.T) {
	cases := []struct {
		name string
		ev   modcheck.Change
		want string
	}{
		{
			name: "normal transition with a display name",
			ev: modcheck.Change{
				Source: "modrinth", ProjectID: "chunky", Name: "Chunky",
				From: store.ModStateOK, To: store.ModStateNoBuild,
				Type: "PAPER", Version: "1.22.0",
			},
			want: "modrinth chunky (Chunky): ok -> no_build on PAPER 1.22.0",
		},
		{
			name: "no display name — falls back to bare source/projectId",
			ev: modcheck.Change{
				Source: "modrinth", ProjectID: "chunky",
				From: store.ModStateOK, To: store.ModStateNoBuild,
				Type: "PAPER", Version: "1.22.0",
			},
			want: "modrinth chunky: ok -> no_build on PAPER 1.22.0",
		},
		{
			name: "empty From reads as 'unchecked', not a blank",
			ev: modcheck.Change{
				Source: "modrinth", ProjectID: "chunky", Name: "Chunky",
				From: "", To: store.ModStateNoBuild,
				Type: "PAPER", Version: "1.22.0",
			},
			want: "modrinth chunky (Chunky): unchecked -> no_build on PAPER 1.22.0",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := modVerdictAuditDetail(c.ev); got != c.want {
				t.Errorf("modVerdictAuditDetail = %q, want %q", got, c.want)
			}
		})
	}
}

// modVerdictAuditRows is the extracted flood-prevention guard (review round
// 1, I3): it must skip exactly the changes modVerdictRouting says need no
// audit row (the empty-to-ok transition) while still producing a row for
// everything else, in one batch that mixes both. AccountID must ride along
// (review round 2, Min-2) so the caller never needs a second server lookup.
func TestModVerdictAuditRows(t *testing.T) {
	changes := []modcheck.Change{
		{ServerID: "s1", AccountID: "acct-1", ProjectID: "a", From: "", To: store.ModStateOK}, // must produce nothing
		{ServerID: "s1", AccountID: "acct-1", ProjectID: "b", From: store.ModStateOK, To: store.ModStateNoBuild, Type: "PAPER", Version: "1.22.0"},
		{ServerID: "s1", AccountID: "acct-1", ProjectID: "c", From: store.ModStateNoBuild, To: store.ModStateOK, Type: "PAPER", Version: "1.22.0"},
	}
	rows := modVerdictAuditRows(changes)
	if len(rows) != 2 {
		t.Fatalf("rows = %+v, want 2 (the '' -> ok change must produce nothing)", rows)
	}
	if rows[0].Action != "mods.unavailable" || rows[0].ServerID != "s1" || rows[0].AccountID != "acct-1" {
		t.Errorf("row[0] = %+v", rows[0])
	}
	if rows[1].Action != "mods.available" || rows[1].AccountID != "acct-1" {
		t.Errorf("row[1] = %+v", rows[1])
	}
}

func TestModVerdictAuditRowsEmptyToOkProducesNothing(t *testing.T) {
	rows := modVerdictAuditRows([]modcheck.Change{{From: "", To: store.ModStateOK}})
	if len(rows) != 0 {
		t.Fatalf("rows = %+v, want none written for '' -> ok", rows)
	}
}

// modVerdictAlertText does not take a modSkipEnabled flag as a parameter — it
// reads cluster.SkipFatalModsEnabled(), the SAME package state
// cluster.SpecFromStore filters by (Task 7, spec
// 2026-08-23-plugin-install-validity), so the alert's wording and the actual
// container filtering can never disagree about whether the switch is on.
// This test covers the default/off state: with the switch off, nothing skips
// the plugin and the one true statement is that the server won't start.
//
// M3 (review round 1): the switch is set to false EXPLICITLY, mirroring
// internal/cluster's spec_test.go:TestSpecFromStoreKeepsFatalModsWhenSkipDisabled
// — this test should not depend on the package global's zero value happening
// to already be false.
func TestModVerdictAlertTextSaysTheServerWillFailToStart(t *testing.T) {
	cluster.SetSkipFatalMods(false)

	changes := []modcheck.Change{{
		ServerID: "s1", Hostname: "s1.example.com", Source: "modrinth", ProjectID: "chunky", Name: "Chunky",
		From: store.ModStateOK, To: store.ModStateNoBuild,
		Type: "PAPER", Version: "1.22.0",
	}}

	msg, color := modVerdictAlertText(changes)
	if !strings.Contains(msg, "Chunky has no build for PAPER 1.22.0") {
		t.Errorf("message = %q, missing the expected subject", msg)
	}
	if !strings.Contains(msg, "Your server will fail to start until you remove it in the Plugins tab or switch to a version it supports.") {
		t.Errorf("message must say the server WILL FAIL TO START, got %q", msg)
	}
	if strings.Contains(msg, "will be skipped") {
		t.Errorf("message must NOT claim the plugin will be skipped with the switch off, got %q", msg)
	}
	if strings.Contains(msg, "can no longer be installed") {
		t.Errorf("message must not assert a regression that may not have happened, got %q", msg)
	}
	if color != 0xcc3333 {
		t.Errorf("color = %#x, want the fail-to-start severity color 0xcc3333", color)
	}
}

// With the switch on, the filter really does drop the plugin from the
// container env (cluster.SpecFromStore / provision.Provisioner.Spec) instead
// of aborting the boot, so the alert must say THAT — a lower-severity
// heads-up, not a failure — and must never hardcode the noun or tab name
// (that defect already shipped three times in this codebase: see
// diag.TabName's doc).
//
// M1 (review round 1): the tail says "so this no longer blocks the boot", not
// "so the server still runs" — we control that itzg stops aborting, we do NOT
// control that the server is otherwise fine (I3's not_found jar-deletion case
// and the anti-cheat known-boundary both say it might not be). Claim only
// what the filter does.
//
// M2 (review round 1): table-driven over BOTH PAPER->Plugins and
// FABRIC->Mods for BOTH the singular and plural branch — a version of this
// test that only ever tried PAPER would have shipped a hardcoded "Plugins"
// green, exactly the defect class TestModVerdictAlertTextNamesTheRightTab
// exists to catch on the fail-to-start branch.
func TestModVerdictAlertTextSaysSkippedWhenSwitchIsOn(t *testing.T) {
	cluster.SetSkipFatalMods(true)
	t.Cleanup(func() { cluster.SetSkipFatalMods(false) })

	change := func(serverID, hostname, projectID, name, serverType string) modcheck.Change {
		return modcheck.Change{
			ServerID: serverID, Hostname: hostname, Source: "modrinth", ProjectID: projectID, Name: name,
			From: store.ModStateOK, To: store.ModStateNoBuild, Type: serverType, Version: "1.22.0",
		}
	}

	cases := []struct {
		name       string
		serverType string
		changes    []modcheck.Change
		wantTail   string
	}{
		{
			name:       "PAPER singular",
			serverType: "PAPER",
			changes:    []modcheck.Change{change("s1", "s1.example.com", "chunky", "Chunky", "PAPER")},
			wantTail:   "It will be skipped on the next start, so this no longer blocks the boot — remove it in the Plugins tab to stop seeing this.",
		},
		{
			name:       "FABRIC singular",
			serverType: "FABRIC",
			changes:    []modcheck.Change{change("s1", "s1.example.com", "chunky", "Chunky", "FABRIC")},
			wantTail:   "It will be skipped on the next start, so this no longer blocks the boot — remove it in the Mods tab to stop seeing this.",
		},
		{
			name:       "PAPER plural",
			serverType: "PAPER",
			changes: []modcheck.Change{
				change("s2", "s2.example.com", "a", "Alpha", "PAPER"),
				change("s2", "s2.example.com", "b", "Beta", "PAPER"),
			},
			wantTail: "They will be skipped on the next start, so this no longer blocks the boot — remove them in the Plugins tab to stop seeing this.",
		},
		{
			name:       "FABRIC plural",
			serverType: "FABRIC",
			changes: []modcheck.Change{
				change("s2", "s2.example.com", "a", "Alpha", "FABRIC"),
				change("s2", "s2.example.com", "b", "Beta", "FABRIC"),
			},
			wantTail: "They will be skipped on the next start, so this no longer blocks the boot — remove them in the Mods tab to stop seeing this.",
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			msg, color := modVerdictAlertText(c.changes)
			if !strings.Contains(msg, c.wantTail) {
				t.Errorf("message = %q, missing expected tail %q", msg, c.wantTail)
			}
			if strings.Contains(msg, "will fail to start") {
				t.Errorf("message must NOT claim the server fails to start with the switch on, got %q", msg)
			}
			if strings.Contains(msg, "still runs") {
				t.Errorf("message must not claim the server still runs (M1) — we only control that boot is not blocked, got %q", msg)
			}
			if color != 0xddaa33 {
				t.Errorf("color = %#x, want the lower-severity skip color 0xddaa33", color)
			}
		})
	}
}

// modVerdictAlertText picks the right noun ("plugin"/"mod") and tab name
// ("Plugins"/"Mods") from the server's TYPE (review round 2, Imp-3, and
// round 3, Imp-1 for the noun specifically) — the exact bug internal/diag
// fixed on 2026-08-23 after hardcoding "Mods" sent 39 of 53 live servers
// (every PAPER/PURPUR one) to a tab that does not exist on their screen.
//
// This case must be a TWO-mod batch (round 3, Imp-1): a single-plugin batch
// never reaches the multi-plugin subject line at all, so the round-2 version
// of this test passed while the subject still hardcoded "plugins" for a
// FABRIC server's mods — a self-contradicting sentence ("3 plugins can't
// run… remove them in the Mods tab") that this test could not catch.
//
// modVerdictAlertText builds the multi-item subject on TWO different
// branches, each with its own `kind`-interpolating Sprintf: the "dominant
// real case" collapsed same-state branch (:1188,
// `modVerdictCollapsedClause(..., kind+"s")`) and the mixed-state branch
// (:1201, `fmt.Sprintf("%d %ss can't run on this server: %s", ...,
// kind, ...)`). Each loader × each branch is its own way for a hardcoded
// noun to regress, so all four combinations are covered here — PAPER and
// FABRIC crossed with same-state (secondTo == first To, collapsed branch)
// and mixed-state (secondTo different, round-of-fixes on 2026-08-24, fifth
// time this exact defect class shipped in 48h). Before this, PAPER was the
// only serverType ever exercising the mixed-state branch, and a single
// same-state case per loader never exercised anything BUT the collapsed
// branch — so a regression on either loader's mixed-state Sprintf shipped
// green.
func TestModVerdictAlertTextNamesTheRightTab(t *testing.T) {
	cases := []struct {
		name        string
		serverType  string
		secondTo    string // same as the first change's To -> collapsed branch; different -> mixed-state branch
		wantTab     string
		wantSubject string
		wantAbsent  string
	}{
		{"PAPER same-state (collapsed branch)", "PAPER", store.ModStateNoBuild, "Plugins tab", "2 plugins", "2 mods"},
		{"PAPER mixed-state", "PAPER", store.ModStateWrongKind, "Plugins tab", "2 plugins", "2 mods"},
		{"FABRIC same-state (collapsed branch)", "FABRIC", store.ModStateNoBuild, "Mods tab", "2 mods", "2 plugins"},
		{"FABRIC mixed-state", "FABRIC", store.ModStateWrongKind, "Mods tab", "2 mods", "2 plugins"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			changes := []modcheck.Change{
				{
					ServerID: "s1", Hostname: "s1.example.com", Source: "modrinth", ProjectID: "x", Name: "X",
					From: store.ModStateOK, To: store.ModStateNoBuild,
					Type: c.serverType, Version: "1.22.0",
				},
				{
					ServerID: "s1", Hostname: "s1.example.com", Source: "modrinth", ProjectID: "y", Name: "Y",
					From: store.ModStateOK, To: c.secondTo,
					Type: c.serverType, Version: "1.22.0",
				},
			}
			msg, _ := modVerdictAlertText(changes)
			if !strings.Contains(msg, c.wantTab) {
				t.Errorf("%s: message = %q, must name the %q", c.name, msg, c.wantTab)
			}
			if !strings.Contains(msg, c.wantSubject) {
				t.Errorf("%s: message = %q, must say %q", c.name, msg, c.wantSubject)
			}
			if strings.Contains(msg, c.wantAbsent) {
				t.Errorf("%s: message = %q, must NOT say %q — that is the wrong noun for this loader", c.name, msg, c.wantAbsent)
			}
		})
	}
}

// No alerting change in the batch (e.g. only a fatal -> ok heal, or a
// fatal -> different-fatal reclassification) must produce no message at all.
func TestModVerdictAlertTextEmptyWhenNothingAlerts(t *testing.T) {
	changes := []modcheck.Change{
		{ProjectID: "a", From: store.ModStateNoBuild, To: store.ModStateOK},
		{ProjectID: "b", From: store.ModStatePrereleaseOnly, To: store.ModStateNoBuild},
	}
	msg, color := modVerdictAlertText(changes)
	if msg != "" || color != 0 {
		t.Errorf("message=%q color=%#x, want empty/0 when nothing in the batch should alert", msg, color)
	}
}

// An empty/nil changes slice must not panic (review round 2, Min-6's concern
// about indexing changes[0] with no length check applies to this function
// too — it is the one most likely to be handed an empty slice first).
func TestModVerdictAlertTextEmptySliceReturnsNothing(t *testing.T) {
	msg, color := modVerdictAlertText(nil)
	if msg != "" || color != 0 {
		t.Errorf("message=%q color=%#x, want empty/0 for a nil/empty slice", msg, color)
	}
}

// Multiple alerting plugins on the same server in one run must produce ONE
// message naming all of them (review round 1, C1) — not silently pick one.
func TestModVerdictAlertTextAggregatesMultiplePlugins(t *testing.T) {
	changes := []modcheck.Change{
		{ServerID: "s1", Hostname: "s1.example.com", Source: "modrinth", ProjectID: "a", Name: "Alpha", From: store.ModStateOK, To: store.ModStateNoBuild, Type: "PAPER", Version: "1.22.0"},
		{ServerID: "s1", Hostname: "s1.example.com", Source: "modrinth", ProjectID: "b", Name: "Beta", From: "", To: store.ModStatePrereleaseOnly, Type: "PAPER", Version: "1.22.0"},
		// Not alerting: fatal -> a different fatal.
		{ServerID: "s1", Hostname: "s1.example.com", Source: "modrinth", ProjectID: "c", Name: "Gamma", From: store.ModStateNoBuild, To: store.ModStateWrongKind, Type: "PAPER", Version: "1.22.0"},
	}
	msg, _ := modVerdictAlertText(changes)
	if !strings.Contains(msg, "Alpha") || !strings.Contains(msg, "Beta") {
		t.Errorf("message must name every alerting plugin, got %q", msg)
	}
	if strings.Contains(msg, "Gamma") {
		t.Errorf("message must not name a non-alerting change, got %q", msg)
	}
	if !strings.Contains(msg, "2 plugins") {
		t.Errorf("message should state the count for a multi-plugin alert, got %q", msg)
	}
}

// When every alerting change shares the same To state — the dominant real
// case, an entire modded server going the same kind of fatal on one version
// bump — the subject states the shared reason ONCE instead of repeating the
// same ~30-char clause per plugin (review round 3 minor).
func TestModVerdictAlertTextCollapsesWhenAllSameState(t *testing.T) {
	changes := []modcheck.Change{
		{ServerID: "s1", Hostname: "s1.example.com", Source: "modrinth", ProjectID: "a", Name: "Alpha", From: store.ModStateOK, To: store.ModStateNoBuild, Type: "PAPER", Version: "1.22.0"},
		{ServerID: "s1", Hostname: "s1.example.com", Source: "modrinth", ProjectID: "b", Name: "Beta", From: "", To: store.ModStateNoBuild, Type: "PAPER", Version: "1.22.0"},
		{ServerID: "s1", Hostname: "s1.example.com", Source: "modrinth", ProjectID: "c", Name: "Gamma", From: store.ModStateOK, To: store.ModStateNoBuild, Type: "PAPER", Version: "1.22.0"},
	}
	msg, _ := modVerdictAlertText(changes)
	if !strings.Contains(msg, "3 plugins have no build for PAPER 1.22.0") {
		t.Errorf("message must state the shared reason once, got %q", msg)
	}
	if !strings.Contains(msg, "Alpha") || !strings.Contains(msg, "Beta") || !strings.Contains(msg, "Gamma") {
		t.Errorf("message must still name every plugin, got %q", msg)
	}
	if strings.Count(msg, "no build for PAPER 1.22.0") != 1 {
		t.Errorf("the reason must appear exactly once, not once per plugin, got %q", msg)
	}
}

// joinCapped must use the SAME separator between items and before the
// overflow count (review round 3 minor: a prior version always used
// ", and N more" regardless of the join separator, so a semicolon-joined
// list read as "A; B; C, and 37 more").
func TestJoinCappedUsesConsistentSeparator(t *testing.T) {
	items := make([]string, 12)
	for i := range items {
		items[i] = fmt.Sprintf("item%d", i)
	}
	got := joinCapped(items, "; ")
	if !strings.Contains(got, "; and 2 more") {
		t.Errorf("joinCapped(_, \"; \") = %q, want the overflow joined with the same \"; \" separator", got)
	}
	if strings.Contains(got, ", and") {
		t.Errorf("joinCapped(_, \"; \") = %q, must not mix in a comma separator", got)
	}

	got2 := joinCapped(items, ", ")
	if !strings.Contains(got2, ", and 2 more") {
		t.Errorf("joinCapped(_, \", \") = %q, want the overflow joined with the same \", \" separator", got2)
	}
}

// modVerdictProblemClause: the subject must be state-specific (review round
// 2, Imp-2) — a flat "X has no build for PAPER 1.22.0" is false for
// wrong_kind (the project HAS builds, it is the wrong KIND of thing —
// catalog.go:27-34) and for not_found (not resolvable at all, nothing to do
// with version compatibility). Vocabulary matches AddServerMod's own
// refusals (mods.go) so the two surfaces never describe one verdict two
// different ways.
func TestModVerdictProblemClauseAllFourStates(t *testing.T) {
	cases := []struct {
		to   string
		want string
	}{
		{store.ModStateNoBuild, "Chunky has no build for PAPER 1.22.0"},
		{store.ModStatePrereleaseOnly, "Chunky has no stable build for PAPER 1.22.0 — only pre-releases"},
		{store.ModStateWrongKind, "Chunky is not a plugin on modrinth"},
		{store.ModStateNotFound, "Chunky was not found on modrinth"},
	}
	for _, c := range cases {
		t.Run(c.to, func(t *testing.T) {
			ev := modcheck.Change{Source: "modrinth", Type: "PAPER", Version: "1.22.0", To: c.to}
			if got := modVerdictProblemClause(ev, "Chunky", "plugin"); got != c.want {
				t.Errorf("modVerdictProblemClause = %q, want %q", got, c.want)
			}
		})
	}
}

// The "switch to a version it supports" clause is only true for no_build and
// prerelease_only. For wrong_kind/not_found it is useless advice (round 2,
// Imp-2) and must be suppressed.
func TestModVerdictAlertTextSuppressesVersionAdviceForWrongKindAndNotFound(t *testing.T) {
	cases := []struct {
		to           string
		wantVersion  bool
		wantContains string
	}{
		{store.ModStateNoBuild, true, "has no build for"},
		{store.ModStatePrereleaseOnly, true, "only pre-releases"},
		{store.ModStateWrongKind, false, "is not a plugin on"},
		{store.ModStateNotFound, false, "was not found on"},
	}
	for _, c := range cases {
		t.Run(c.to, func(t *testing.T) {
			changes := []modcheck.Change{{
				ServerID: "s1", Hostname: "s1.example.com", Source: "modrinth", ProjectID: "x", Name: "X",
				From: store.ModStateOK, To: c.to, Type: "PAPER", Version: "1.22.0",
			}}
			msg, _ := modVerdictAlertText(changes)
			if !strings.Contains(msg, c.wantContains) {
				t.Errorf("%s: message = %q, want it to contain %q", c.to, msg, c.wantContains)
			}
			hasVersionAdvice := strings.Contains(msg, "switch to a version")
			if hasVersionAdvice != c.wantVersion {
				t.Errorf("%s: message = %q, \"switch to a version\" present = %v, want %v", c.to, msg, hasVersionAdvice, c.wantVersion)
			}
			if !strings.Contains(msg, "remove it in the Plugins tab") {
				t.Errorf("%s: message must always offer the remove-it fix, got %q", c.to, msg)
			}
		})
	}
}

// The message must never exceed Discord's 4096-char embed description limit
// (review round 2, Imp-4). The old design joined every plugin name with no
// cap: a modded server with ~140 mods going fatal on a version bump would
// send Discord a request it silently rejects (alerter.Send only logs a
// non-2xx), so the customer receives NOTHING. Names are capped at 10 plus
// ", and N more"; the true total stays in the subject's leading count.
func TestModVerdictAlertTextCapsPluginListForDiscordLimit(t *testing.T) {
	const n = 200
	changes := make([]modcheck.Change, n)
	for i := range changes {
		changes[i] = modcheck.Change{
			ServerID: "s1", Hostname: "s1.example.com", Source: "modrinth",
			ProjectID: fmt.Sprintf("p%d", i), Name: fmt.Sprintf("Plugin%d", i),
			From: store.ModStateOK, To: store.ModStateNoBuild, Type: "PAPER", Version: "1.22.0",
		}
	}
	msg, _ := modVerdictAlertText(changes)
	if len(msg) >= 4096 {
		t.Fatalf("message is %d bytes, want < 4096 (Discord's embed description limit)", len(msg))
	}
	if !strings.Contains(msg, fmt.Sprintf("%d plugins", n)) {
		t.Errorf("message must keep the TRUE total (%d) in the subject even though the list is capped, got %q", n, msg)
	}
	if !strings.Contains(msg, "and 190 more") {
		t.Errorf("message must cap the named list at 10 and say how many more, got %q", msg)
	}
	if strings.Contains(msg, "Plugin199") {
		t.Errorf("message must not name every one of 200 plugins, got a name past the cap: %q", msg)
	}
}
