package serverprops

import "testing"

func TestValidateAcceptsKnownGoodValues(t *testing.T) {
	in := map[string]string{
		"gamemode":      "creative",
		"difficulty":    "hard",
		"pvp":           "false",
		"max-players":   "20",
		"view-distance": "12",
	}
	if err := Validate(in); err != nil {
		t.Fatalf("Validate: %v", err)
	}
}

func TestValidateRejectsUnknownKey(t *testing.T) {
	if err := Validate(map[string]string{"not-a-prop": "x"}); err == nil {
		t.Fatal("want error for unknown key")
	}
}

func TestValidateRejectsBadEnumAndRange(t *testing.T) {
	if err := Validate(map[string]string{"gamemode": "god"}); err == nil {
		t.Fatal("want error for bad enum")
	}
	if err := Validate(map[string]string{"max-players": "0"}); err == nil {
		t.Fatal("want error for out-of-range int")
	}
	if err := Validate(map[string]string{"pvp": "yes"}); err == nil {
		t.Fatal("want error for non-bool")
	}
}

func TestEnvKeysCoversEveryProp(t *testing.T) {
	if len(EnvKeys()) != len(Props) {
		t.Fatalf("EnvKeys=%d Props=%d — every prop needs an env key", len(EnvKeys()), len(Props))
	}
}

func TestLevelNameProp(t *testing.T) {
	props := map[string]string{"level-name": "myworld"}
	if err := Validate(props); err != nil {
		t.Fatalf("valid level-name rejected: %v", err)
	}
	// the prop is registered with Env LEVEL
	found := false
	for _, p := range Props {
		if p.Key == "level-name" {
			found = true
			if p.Env != "LEVEL" {
				t.Fatalf("level-name Env = %q, want LEVEL", p.Env)
			}
		}
	}
	if !found {
		t.Fatal("level-name not in Props")
	}
	// over-long rejected (KindText MaxLen 64)
	long := ""
	for i := 0; i < 65; i++ {
		long += "a"
	}
	if err := Validate(map[string]string{"level-name": long}); err == nil {
		t.Fatal("65-char level-name should be rejected")
	}
}

// level-name becomes a directory segment under the server's data dir
// (provision.ResetWorld/hardcore.go/worldimport). KindText only ever checked
// length and newlines, so a tenant could set level-name to "..", ".",
// "../victim" or "sub/world" and steer a later world-reset RemoveAll out of the
// data dir (finding: ResetWorld level-name traversal). Validate must reject any
// value that is not a single folder segment.
func TestLevelNameRejectsPathTraversal(t *testing.T) {
	for _, v := range []string{"..", ".", "../victim", "sub/world", `a\b`, "world/"} {
		if err := Validate(map[string]string{"level-name": v}); err == nil {
			t.Errorf("level-name %q accepted; want rejected as path-like", v)
		}
	}
	// a plain, single-segment world name still passes
	if err := Validate(map[string]string{"level-name": "smp"}); err != nil {
		t.Errorf("plain level-name rejected: %v", err)
	}
}

// PathLikeLevelName is the one predicate behind Validate's level-name check,
// provision.ResetWorld's refusal and ResetServerWorld's FailedPrecondition for a
// row stored before Validate refused such names. A stored "" is not path-like:
// every caller defaults it to "world" first.
func TestPathLikeLevelName(t *testing.T) {
	for _, v := range []string{"..", ".", "../victim", "sub/world", `a\b`, "world/", "/abs"} {
		if !PathLikeLevelName(v) {
			t.Errorf("PathLikeLevelName(%q) = false, want true", v)
		}
	}
	for _, v := range []string{"", "world", "smp", "My World", "world_nether", "..world", "a.b"} {
		if PathLikeLevelName(v) {
			t.Errorf("PathLikeLevelName(%q) = true, want false", v)
		}
	}
}

// sync-chunk-writes — половина слоя пропсов пресета v2. Он должен быть в
// реестре, а не эмититься мимо него: реестр — единственное место, откуда
// managedEnvKeys узнаёт про ключ, и единственное, что валидирует значение.
func TestSyncChunkWritesIsRegistered(t *testing.T) {
	p, ok := Lookup("sync-chunk-writes")
	if !ok {
		t.Fatal("sync-chunk-writes отсутствует в реестре")
	}
	if p.Env != "SYNC_CHUNK_WRITES" {
		t.Errorf("Env = %q, want SYNC_CHUNK_WRITES", p.Env)
	}
	if p.Kind != KindBool {
		t.Errorf("Kind = %v, want KindBool", p.Kind)
	}
	if err := Validate(map[string]string{"sync-chunk-writes": "false"}); err != nil {
		t.Errorf("Validate(false) = %v, want nil", err)
	}
	if err := Validate(map[string]string{"sync-chunk-writes": "6"}); err == nil {
		t.Error("Validate(\"6\") = nil, want error — это bool, а не int")
	}
}

func TestResourcePackProps(t *testing.T) {
	// Check all 3 props are registered with the right Env names.
	wantEnvs := map[string]string{
		"resource-pack":         "RESOURCE_PACK",
		"resource-pack-sha1":    "RESOURCE_PACK_SHA1",
		"require-resource-pack": "RESOURCE_PACK_ENFORCE",
	}
	for key, wantEnv := range wantEnvs {
		found := false
		for _, p := range Props {
			if p.Key == key {
				found = true
				if p.Env != wantEnv {
					t.Errorf("prop %q Env = %q, want %q", key, p.Env, wantEnv)
				}
			}
		}
		if !found {
			t.Errorf("prop %q not in Props", key)
		}
	}

	// Validate accepts a valid resource-pack URL.
	if err := Validate(map[string]string{"resource-pack": "https://example.com/pack.zip"}); err != nil {
		t.Fatalf("valid resource-pack URL rejected: %v", err)
	}

	// Validate rejects a resource-pack value that exceeds MaxLen (2048).
	long := ""
	for i := 0; i < 2049; i++ {
		long += "a"
	}
	if err := Validate(map[string]string{"resource-pack": long}); err == nil {
		t.Fatal("2049-char resource-pack should be rejected")
	}

	// Validate accepts valid sha1 and require-resource-pack values.
	if err := Validate(map[string]string{"resource-pack-sha1": "da39a3ee5e6b4b0d3255bfef95601890afd80709"}); err != nil {
		t.Fatalf("valid sha1 rejected: %v", err)
	}
	if err := Validate(map[string]string{"require-resource-pack": "true"}); err != nil {
		t.Fatalf("valid require-resource-pack=true rejected: %v", err)
	}
}

// log-ips is the vanilla server.properties switch that stops the server from
// writing a joining player's IP into the log. Two sources, both read directly
// while this was added (2026-08-15):
//   - docs.papermc.io/paper/reference/server-properties documents `log-ips` as
//     "Whether player IP addresses should be logged by the server. This does
//     not impact the ability of plugins to log the IP addresses of players".
//   - docker-minecraft-server.readthedocs.io (server-properties) maps the env
//     var LOG_IPS onto that key, which is what BuildEnv emits.
//
// It is a plain bool in a table full of bools, so the value of this test is
// the Env NAME: a typo there is silent — itzg ignores an unknown env, the
// container boots fine, and the panel shows a toggle that changes nothing
// while claiming IPs are no longer logged. That is the honesty failure this
// pins down, not the validation.
func TestLogIPsProp(t *testing.T) {
	var p Prop
	for _, cand := range Props {
		if cand.Key == "log-ips" {
			p = cand
		}
	}
	if p.Key == "" {
		t.Fatal("prop \"log-ips\" not in Props")
	}
	if p.Env != "LOG_IPS" {
		t.Errorf("log-ips Env = %q, want %q (itzg's mapping; a wrong name fails silently)", p.Env, "LOG_IPS")
	}
	if p.Kind != KindBool {
		t.Errorf("log-ips Kind = %v, want KindBool", p.Kind)
	}
	if err := Validate(map[string]string{"log-ips": "false"}); err != nil {
		t.Errorf("Validate(log-ips=false) = %v, want nil", err)
	}
	if err := Validate(map[string]string{"log-ips": "off"}); err == nil {
		t.Error("Validate(log-ips=off) = nil, want error — bool takes true/false only")
	}
}
