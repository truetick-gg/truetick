package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// noAppTokens is the appTokenScopeOf stand-in for tests that don't care about
// the AppToken security path — every method is "not an app-token method".
func noAppTokens(string) (string, bool) { return "", false }

// nonDeviceCount excludes the two hand-written device sign-in paths that
// filterPublic always injects (Step 3), so older tests asserting an exact
// count of THEIR fixture's paths don't have to also account for them.
func nonDeviceCount(paths map[string]any) int {
	n := 0
	for p := range paths {
		if !strings.HasPrefix(p, "/v1/public/device/") {
			n++
		}
	}
	return n
}

func TestFilterPublicKeepsOnlyKeyAccessible(t *testing.T) {
	in := []byte(`{"swagger":"2.0","paths":{
	  "/v1/servers":{"post":{"operationId":"ControlPlane_CreateServer"}},
	  "/v1/admin/x":{"get":{"operationId":"ControlPlane_AdminGetStats"}},
	  "/v1/internal/y":{"get":{"operationId":"ControlPlane_Unmapped"}}}}`)
	scopeOf := func(m string) (string, bool) {
		switch m {
		case "/controlplane.v1.ControlPlane/CreateServer":
			return "servers:write", true
		default:
			return "", false
		}
	}
	out, err := filterPublic(in, scopeOf, noAppTokens)
	if err != nil {
		t.Fatal(err)
	}
	var s map[string]any
	if err := json.Unmarshal(out, &s); err != nil {
		t.Fatal(err)
	}
	paths := s["paths"].(map[string]any)
	if nonDeviceCount(paths) != 1 {
		t.Fatalf("kept %d paths, want 1", len(paths))
	}
	op := paths["/v1/servers"].(map[string]any)["post"].(map[string]any)
	if op["x-required-scope"] != "servers:write" {
		t.Fatalf("scope tag = %v, want servers:write", op["x-required-scope"])
	}
	// Security requirement must be present.
	sec, ok := op["security"]
	if !ok {
		t.Fatal("security field missing on kept operation")
	}
	secSlice, ok := sec.([]any)
	if !ok || len(secSlice) == 0 {
		t.Fatalf("security field has wrong shape: %v", sec)
	}
}

func TestFilterPublicDropsEmptyPaths(t *testing.T) {
	// All operations in a path are non-public → path is dropped entirely.
	in := []byte(`{"swagger":"2.0","paths":{
	  "/v1/admin/x":{"get":{"operationId":"ControlPlane_AdminGetStats"},"post":{"operationId":"ControlPlane_AdminListAccounts"}}}}`)
	scopeOf := func(m string) (string, bool) { return "", false }
	out, err := filterPublic(in, scopeOf, noAppTokens)
	if err != nil {
		t.Fatal(err)
	}
	var s map[string]any
	if err := json.Unmarshal(out, &s); err != nil {
		t.Fatal(err)
	}
	paths := s["paths"].(map[string]any)
	if nonDeviceCount(paths) != 0 {
		t.Fatalf("expected 0 paths, got %d", len(paths))
	}
}

func TestFilterPublicNoScopeOpIncluded(t *testing.T) {
	// A keyAnyScope-style op (public=true, scope="") must be KEPT, have a security
	// requirement, and must NOT have an x-required-scope key.
	in := []byte(`{"swagger":"2.0","paths":{
	  "/v1/whoami":{"get":{"operationId":"ControlPlane_WhoAmI"}}}}`)
	scopeOf := func(m string) (string, bool) {
		if m == "/controlplane.v1.ControlPlane/WhoAmI" {
			return "", true // any key, no specific scope
		}
		return "", false
	}
	out, err := filterPublic(in, scopeOf, noAppTokens)
	if err != nil {
		t.Fatal(err)
	}
	var s map[string]any
	if err := json.Unmarshal(out, &s); err != nil {
		t.Fatal(err)
	}
	paths := s["paths"].(map[string]any)
	if nonDeviceCount(paths) != 1 {
		t.Fatalf("kept %d paths, want 1", len(paths))
	}
	op := paths["/v1/whoami"].(map[string]any)["get"].(map[string]any)
	if _, has := op["x-required-scope"]; has {
		t.Fatalf("x-required-scope must be absent for keyAnyScope op, got %v", op["x-required-scope"])
	}
	if _, has := op["security"]; !has {
		t.Fatal("security field must be present even for no-scope public op")
	}
}

func TestFilterPublicPrunesUnreferencedDefinitions(t *testing.T) {
	// AdminBody is referenced only by the admin (dropped) path.
	// PublicBody is referenced by the kept path.
	// After filtering, only PublicBody should survive in definitions.
	in := []byte(`{"swagger":"2.0",
	  "definitions":{
	    "AdminBody":{"type":"object"},
	    "PublicBody":{"type":"object"}},
	  "paths":{
	    "/v1/servers":{"post":{"operationId":"ControlPlane_CreateServer",
	      "parameters":[{"in":"body","schema":{"$ref":"#/definitions/PublicBody"}}]}},
	    "/v1/admin/x":{"get":{"operationId":"ControlPlane_AdminGetStats",
	      "parameters":[{"in":"body","schema":{"$ref":"#/definitions/AdminBody"}}]}}}}`)
	scopeOf := func(m string) (string, bool) {
		if m == "/controlplane.v1.ControlPlane/CreateServer" {
			return "servers:write", true
		}
		return "", false
	}
	out, err := filterPublic(in, scopeOf, noAppTokens)
	if err != nil {
		t.Fatal(err)
	}
	var s map[string]any
	if err := json.Unmarshal(out, &s); err != nil {
		t.Fatal(err)
	}
	defs := s["definitions"].(map[string]any)
	if _, ok := defs["AdminBody"]; ok {
		t.Fatal("AdminBody (admin-only ref) should have been pruned from definitions")
	}
	if _, ok := defs["PublicBody"]; !ok {
		t.Fatal("PublicBody (kept-path ref) should survive in definitions")
	}
}

// The merged swagger carries a tag per gRPC service, including the internal
// cluster ones, and each tag's description is the service's proto comment.
// Those comments are written for us, not for customers: they are in Russian and
// they name which internal RPC surface runs without mTLS. filterPublic now
// discards the raw per-service tags entirely (Step 2b) and rebuilds `tags`
// from the fixed scope-based allowlist (tagOrder), so an internal service tag
// can never leak through regardless of what the merged swagger declared.
func TestFilterPublicPrunesInternalServiceTags(t *testing.T) {
	in := []byte(`{"swagger":"2.0",
	  "tags":[
	    {"name":"ControlPlane"},
	    {"name":"NodeService","description":"NodeService — агент отдаёт, control зовёт."},
	    {"name":"EdgeService","description":"Loopback-only, no mTLS."}],
	  "paths":{
	    "/v1/servers":{"post":{"operationId":"ControlPlane_CreateServer","tags":["ControlPlane"]}},
	    "/v1/node/x":{"get":{"operationId":"NodeService_Heartbeat","tags":["NodeService"]}}}}`)
	scopeOf := func(m string) (string, bool) {
		if m == "/controlplane.v1.ControlPlane/CreateServer" {
			return "servers:write", true
		}
		return "", false
	}
	out, err := filterPublic(in, scopeOf, noAppTokens)
	if err != nil {
		t.Fatal(err)
	}
	var s map[string]any
	if err := json.Unmarshal(out, &s); err != nil {
		t.Fatal(err)
	}
	tags, ok := s["tags"].([]any)
	if !ok {
		t.Fatalf("tags missing or wrong shape: %v", s["tags"])
	}
	names := map[string]bool{}
	for _, tg := range tags {
		names[tg.(map[string]any)["name"].(string)] = true
	}
	for _, internal := range []string{"ControlPlane", "NodeService", "EdgeService"} {
		if names[internal] {
			t.Errorf("internal service tag %q survived filtering — its proto comment ships to docs.truetick.gg", internal)
		}
	}
	// The proto-comment text itself must not leak either — e.g. if a future
	// change forwarded an internal tag's description onto a surviving
	// scope-group tag or an operation's own description field instead of
	// dropping it, the name-only check above wouldn't catch that.
	outStr := string(out)
	internalDescriptions := map[string]string{
		"NodeService": "NodeService — агент отдаёт, control зовёт.",
		"EdgeService": "Loopback-only, no mTLS.",
	}
	for internal, desc := range internalDescriptions {
		if strings.Contains(outStr, desc) {
			t.Errorf("description text for internal tag %q survived filtering: %q", internal, desc)
		}
	}
	if !names["Servers"] {
		t.Error("CreateServer (servers:write) did not land in the Servers tag group")
	}
	op := s["paths"].(map[string]any)["/v1/servers"].(map[string]any)["post"].(map[string]any)
	opTags, _ := op["tags"].([]any)
	if len(opTags) != 1 || opTags[0] != "Servers" {
		t.Errorf("CreateServer op tags = %v, want [\"Servers\"]", opTags)
	}

	// Every tag referenced by a surviving operation must be declared in the
	// top-level tags array. Under scope-based tagging this should always
	// hold (groupTag only ever returns names from tagOrder, and tagOrder
	// entries are only omitted from `tags` when unused) — but the pruning
	// logic (what lands in `tags`) and the tagging logic (what an op is
	// stamped with) are two different code paths, and nothing stops them
	// from drifting apart.
	paths, _ := s["paths"].(map[string]any)
	for _, pathItemAny := range paths {
		pathItem, ok := pathItemAny.(map[string]any)
		if !ok {
			continue
		}
		for _, opAny := range pathItem {
			opMap, ok := opAny.(map[string]any)
			if !ok {
				continue
			}
			opID, _ := opMap["operationId"].(string)
			opMapTags, _ := opMap["tags"].([]any)
			for _, tg := range opMapTags {
				tagName, _ := tg.(string)
				if names[tagName] {
					continue
				}
				if tagName == "ControlPlane" {
					t.Error("ControlPlane tag was pruned, but a surviving operation references it")
				} else {
					t.Errorf("operation %s references undeclared tag %q", opID, tagName)
				}
			}
		}
	}
}

func TestFilterPublicOperationIdMapping(t *testing.T) {
	// Verify operationId→FullMethod mapping: ControlPlane_Foo → /controlplane.v1.ControlPlane/Foo
	in := []byte(`{"swagger":"2.0","paths":{
	  "/v1/files":{"get":{"operationId":"ControlPlane_ListFiles"}}}}`)
	var called string
	scopeOf := func(m string) (string, bool) {
		called = m
		if m == "/controlplane.v1.ControlPlane/ListFiles" {
			return "files:read", true
		}
		return "", false
	}
	out, err := filterPublic(in, scopeOf, noAppTokens)
	if err != nil {
		t.Fatal(err)
	}
	if called != "/controlplane.v1.ControlPlane/ListFiles" {
		t.Fatalf("scopeOf called with %q, want /controlplane.v1.ControlPlane/ListFiles", called)
	}
	var s map[string]any
	_ = json.Unmarshal(out, &s)
	paths := s["paths"].(map[string]any)
	if nonDeviceCount(paths) != 1 {
		t.Fatalf("kept %d paths, want 1", len(paths))
	}
}

// TestHumanizeMethodName is the table from the task brief: humanize splits on
// case boundaries, lower-cases every word after the first, and keeps known
// acronyms (and the lone-letter "I") upper-case wherever they land.
func TestHumanizeMethodName(t *testing.T) {
	cases := []struct{ in, want string }{
		{"CreateCheckoutLink", "Create checkout link"},
		{"EnableSftp", "Enable SFTP"},
		{"GetServerMetrics", "Get server metrics"},
		{"WhoAmI", "Who am I"},
		{"ListMyServers", "List my servers"},
		{"GetServerBuild", "Get server build"},
	}
	for _, c := range cases {
		if got := humanizeMethodName(c.in); got != c.want {
			t.Errorf("humanizeMethodName(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

// TestGroupTag is the scope→tag mapping from the task brief.
func TestGroupTag(t *testing.T) {
	cases := []struct {
		scope      string
		isAppToken bool
		want       string
	}{
		{"servers:read", false, "Servers"},
		{"servers:write", false, "Servers"},
		{"console", false, "Console"},
		{"files:read", false, "Files"},
		{"files:write", false, "Files"},
		{"backups", false, "Backups"},
		{"billing:read", false, "Billing"},
		{"servers:list", true, "Account"}, // ListMyServers
		{"", true, "Account"},             // WhoAmI (app-token side)
	}
	for _, c := range cases {
		if got := groupTag(c.scope, c.isAppToken); got != c.want {
			t.Errorf("groupTag(%q, %v) = %q, want %q", c.scope, c.isAppToken, got, c.want)
		}
	}
}

// TestFilterPublicAppTokenOnlySecurity covers Step 1's ListMyServers case:
// PublicScope says not-public, AppTokenScope says ok → kept with AppToken-only
// security, x-required-scope from the app-token scope, and the Account tag.
func TestFilterPublicAppTokenOnlySecurity(t *testing.T) {
	in := []byte(`{"swagger":"2.0","paths":{
	  "/v1/servers/mine":{"get":{"operationId":"ControlPlane_ListMyServers"}}}}`)
	scopeOf := func(m string) (string, bool) { return "", false }
	appScopeOf := func(m string) (string, bool) {
		if m == "/controlplane.v1.ControlPlane/ListMyServers" {
			return "servers:list", true
		}
		return "", false
	}
	out, err := filterPublic(in, scopeOf, appScopeOf)
	if err != nil {
		t.Fatal(err)
	}
	var s map[string]any
	if err := json.Unmarshal(out, &s); err != nil {
		t.Fatal(err)
	}
	paths := s["paths"].(map[string]any)
	if nonDeviceCount(paths) != 1 {
		t.Fatalf("kept %d paths, want 1 (app-token-only op must survive even though PublicScope denies it)", len(paths))
	}
	op := paths["/v1/servers/mine"].(map[string]any)["get"].(map[string]any)
	sec, _ := op["security"].([]any)
	if len(sec) != 1 {
		t.Fatalf("security = %v, want exactly one AppToken requirement", sec)
	}
	if _, hasAppToken := sec[0].(map[string]any)["AppToken"]; !hasAppToken {
		t.Fatalf("security[0] = %v, want AppToken", sec[0])
	}
	if op["x-required-scope"] != "servers:list" {
		t.Fatalf("x-required-scope = %v, want servers:list", op["x-required-scope"])
	}
	if op["operationId"] != "ControlPlane_ListMyServers" {
		t.Fatalf("operationId changed: %v", op["operationId"])
	}
	tags, _ := op["tags"].([]any)
	if len(tags) != 1 || tags[0] != "Account" {
		t.Fatalf("tags = %v, want [\"Account\"]", tags)
	}
}

// TestFilterPublicWhoAmIDualSecurity covers Step 1's WhoAmI case: reachable by
// BOTH a ttk_ key and a tta_ app token → both security schemes, no
// x-required-scope (both sides are scope-less), Account tag.
func TestFilterPublicWhoAmIDualSecurity(t *testing.T) {
	in := []byte(`{"swagger":"2.0","paths":{
	  "/v1/whoami":{"get":{"operationId":"ControlPlane_WhoAmI"}}}}`)
	scopeOf := func(m string) (string, bool) {
		if m == "/controlplane.v1.ControlPlane/WhoAmI" {
			return "", true
		}
		return "", false
	}
	appScopeOf := func(m string) (string, bool) {
		if m == "/controlplane.v1.ControlPlane/WhoAmI" {
			return "", true
		}
		return "", false
	}
	out, err := filterPublic(in, scopeOf, appScopeOf)
	if err != nil {
		t.Fatal(err)
	}
	var s map[string]any
	if err := json.Unmarshal(out, &s); err != nil {
		t.Fatal(err)
	}
	op := s["paths"].(map[string]any)["/v1/whoami"].(map[string]any)["get"].(map[string]any)
	sec, _ := op["security"].([]any)
	if len(sec) != 2 {
		t.Fatalf("security = %v, want [ApiKeyAuth, AppToken]", sec)
	}
	if _, ok := sec[0].(map[string]any)["ApiKeyAuth"]; !ok {
		t.Fatalf("security[0] = %v, want ApiKeyAuth", sec[0])
	}
	if _, ok := sec[1].(map[string]any)["AppToken"]; !ok {
		t.Fatalf("security[1] = %v, want AppToken", sec[1])
	}
	if _, has := op["x-required-scope"]; has {
		t.Fatalf("x-required-scope must be absent for WhoAmI, got %v", op["x-required-scope"])
	}
	tags, _ := op["tags"].([]any)
	if len(tags) != 1 || tags[0] != "Account" {
		t.Fatalf("tags = %v, want [\"Account\"]", tags)
	}
}

// TestFilterPublicHumanizesMissingSummary covers Step 2b: an operation with no
// proto-comment summary gets one derived from its operationId.
func TestFilterPublicHumanizesMissingSummary(t *testing.T) {
	in := []byte(`{"swagger":"2.0","paths":{
	  "/v1/checkout":{"post":{"operationId":"ControlPlane_CreateCheckoutLink"}}}}`)
	scopeOf := func(m string) (string, bool) { return "billing:read", true }
	out, err := filterPublic(in, scopeOf, noAppTokens)
	if err != nil {
		t.Fatal(err)
	}
	var s map[string]any
	_ = json.Unmarshal(out, &s)
	op := s["paths"].(map[string]any)["/v1/checkout"].(map[string]any)["post"].(map[string]any)
	if op["summary"] != "Create checkout link" {
		t.Fatalf("summary = %v, want %q", op["summary"], "Create checkout link")
	}
}

// TestFilterPublicKeepsExistingSummary: a real proto-comment summary must
// survive unchanged — humanization is a fallback, not an override.
func TestFilterPublicKeepsExistingSummary(t *testing.T) {
	in := []byte(`{"swagger":"2.0","paths":{
	  "/v1/checkout":{"post":{"operationId":"ControlPlane_CreateCheckoutLink",
	    "summary":"Create a Paddle checkout link for this account."}}}}`)
	scopeOf := func(m string) (string, bool) { return "billing:read", true }
	out, err := filterPublic(in, scopeOf, noAppTokens)
	if err != nil {
		t.Fatal(err)
	}
	var s map[string]any
	_ = json.Unmarshal(out, &s)
	op := s["paths"].(map[string]any)["/v1/checkout"].(map[string]any)["post"].(map[string]any)
	want := "Create a Paddle checkout link for this account."
	if op["summary"] != want {
		t.Fatalf("summary = %v, want %q (proto comment must win)", op["summary"], want)
	}
}

// TestFilterPublicDeviceOpsAndMetadata covers Steps 2 and 3: the hand-written
// device endpoints are always present with the Sign in tag and no security,
// the AppToken security definition is injected, and document metadata
// (info/host/schemes) points "Try it" at api.truetick.gg instead of the docs
// site itself.
func TestFilterPublicDeviceOpsAndMetadata(t *testing.T) {
	in := []byte(`{"swagger":"2.0","paths":{}}`)
	out, err := filterPublic(in, func(string) (string, bool) { return "", false }, noAppTokens)
	if err != nil {
		t.Fatal(err)
	}
	var s map[string]any
	if err := json.Unmarshal(out, &s); err != nil {
		t.Fatal(err)
	}

	paths := s["paths"].(map[string]any)
	for _, p := range []string{"/v1/public/device/start", "/v1/public/device/poll"} {
		item, ok := paths[p].(map[string]any)
		if !ok {
			t.Fatalf("missing hand-written path %s", p)
		}
		op, ok := item["post"].(map[string]any)
		if !ok {
			t.Fatalf("%s: missing post operation", p)
		}
		tags, _ := op["tags"].([]any)
		if len(tags) != 1 || tags[0] != "Sign in" {
			t.Errorf("%s tags = %v, want [\"Sign in\"]", p, tags)
		}
		sec, ok := op["security"].([]any)
		if !ok || len(sec) != 0 {
			t.Errorf("%s security = %v, want empty (unauthenticated)", p, sec)
		}
	}

	tags, _ := s["tags"].([]any)
	foundSignIn := false
	for _, tg := range tags {
		if tg.(map[string]any)["name"] == "Sign in" {
			foundSignIn = true
		}
	}
	if !foundSignIn {
		t.Errorf("top-level tags = %v, want \"Sign in\" present", tags)
	}

	secDefs, _ := s["securityDefinitions"].(map[string]any)
	if _, ok := secDefs["AppToken"].(map[string]any); !ok {
		t.Fatal("securityDefinitions.AppToken missing")
	}
	if _, ok := secDefs["ApiKeyAuth"].(map[string]any); !ok {
		t.Fatal("securityDefinitions.ApiKeyAuth missing")
	}

	info, _ := s["info"].(map[string]any)
	if info["title"] != "TrueTick Public API" {
		t.Errorf("info.title = %v, want TrueTick Public API", info["title"])
	}
	if s["host"] != "api.truetick.gg" {
		t.Errorf("host = %v, want api.truetick.gg", s["host"])
	}
	schemes, _ := s["schemes"].([]any)
	if len(schemes) != 1 || schemes[0] != "https" {
		t.Errorf("schemes = %v, want [\"https\"]", schemes)
	}
}

// TestPublishedDiagnosticDocsCarryNoInternalJargon reads the COMMITTED public
// spec — the file docs.truetick.gg actually serves — rather than a fixture,
// because the defect it guards is a property of the generated artifact, not
// of filterPublic.
//
// Two things went wrong at once and both are gated here.
//
// First, comment reattachment. protoc-gen-openapiv2 has no slot for a comment
// on a `reserved` statement, so the note explaining why tag 22 was retired
// silently became the ENTIRE public description of the field declared next to
// it — `mobCaps` was documented as a paragraph about loaded_chunks. Nothing in
// the .proto looks wrong when this happens; it is only visible in the output.
//
// Second, jargon. These descriptions are read by third-party API clients, and
// they carried our internal task numbers, review-ruling ids and Go import
// paths. Every honesty claim in them survives — "absent is not a zero" is a
// contract a client needs — but the pointers back into our own tree do not
// belong on a public surface.
//
// Scoped deliberately to the lag-diagnostics surfaces. The same class exists
// on several older definitions (v1ServerMetrics, v1Server.properties,
// ControlPlaneSetNetworkAuthModeBody); those predate this feature and cleaning
// them is a separate change, not something to smuggle in behind a test.
func TestPublishedDiagnosticDocsCarryNoInternalJargon(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "docs-site", "public", "openapi.json"))
	if err != nil {
		t.Fatalf("read published spec: %v", err)
	}
	var spec map[string]any
	if err := json.Unmarshal(raw, &spec); err != nil {
		t.Fatalf("parse published spec: %v", err)
	}

	// "loaded_chunks" leads the list: it is the reattachment tell. The retired
	// tag has no field, so its name can only appear in the published spec by
	// having leaked out of the `reserved` note.
	banned := []string{
		"loaded_chunks", "reserved 22",
		"internal/", ".go'", ".go ", "diagnose.", "cluster.v1",
		"Task ", "task-", "design doc", "review",
	}

	check := func(where, text string) {
		t.Helper()
		for _, b := range banned {
			if strings.Contains(text, b) {
				t.Errorf("published %s contains internal jargon %q:\n%s", where, b, text)
			}
		}
	}

	defs, _ := spec["definitions"].(map[string]any)
	diag, ok := defs["v1Diagnostic"].(map[string]any)
	if !ok {
		t.Fatal("v1Diagnostic is not in the published spec — this test is checking nothing")
	}
	if d, ok := diag["description"].(string); ok {
		check("v1Diagnostic description", d)
	}
	props, ok := diag["properties"].(map[string]any)
	if !ok || len(props) == 0 {
		t.Fatal("v1Diagnostic has no published properties — this test is checking nothing")
	}
	sawMobCaps := false
	for name, p := range props {
		if name == "mobCaps" {
			sawMobCaps = true
		}
		pm, _ := p.(map[string]any)
		if d, ok := pm["description"].(string); ok {
			check("v1Diagnostic."+name, d)
		}
	}
	if !sawMobCaps {
		t.Fatal("mobCaps is not in the published v1Diagnostic — the field the reattachment landed on must be covered")
	}

	paths, _ := spec["paths"].(map[string]any)
	sawOp := false
	for path, ops := range paths {
		if !strings.Contains(path, "/diagnostics") {
			continue
		}
		om, _ := ops.(map[string]any)
		for method, op := range om {
			opm, _ := op.(map[string]any)
			for _, key := range []string{"summary", "description"} {
				if d, ok := opm[key].(string); ok && d != "" {
					sawOp = true
					check(path+" "+method+" "+key, d)
				}
			}
		}
	}
	if !sawOp {
		t.Fatal("no documented /diagnostics operation found in the published spec — this test is checking nothing")
	}
}
