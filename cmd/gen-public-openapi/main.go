// cmd/gen-public-openapi filters the full grpc-gateway OpenAPI spec down to the
// subset reachable by a per-account ttk_ API key or a per-user tta_ app token,
// injecting x-required-scope and a security requirement on each kept operation,
// humanizing summaries, grouping operations into scope-based tags, and adding
// the hand-written device sign-in endpoints (ADR-0084).
//
// Usage: gen-public-openapi <controlplane.swagger.json>
// Output: filtered JSON to stdout.
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"strings"

	"mchost/internal/api"
)

// collectRefs walks a JSON value tree and adds every "#/definitions/<X>" target
// to refs. Used for transitive $ref pruning of the definitions section.
func collectRefs(val any, refs map[string]bool) {
	switch v := val.(type) {
	case map[string]any:
		for k, vv := range v {
			if k == "$ref" {
				if s, ok := vv.(string); ok && strings.HasPrefix(s, "#/definitions/") {
					refs[strings.TrimPrefix(s, "#/definitions/")] = true
				}
			} else {
				collectRefs(vv, refs)
			}
		}
	case []any:
		for _, vv := range v {
			collectRefs(vv, refs)
		}
	}
}

// operationMethods is the set of HTTP verbs that may appear as operation keys
// inside a path item object (swagger 2.0 spec).
var operationMethods = map[string]bool{
	"get": true, "put": true, "post": true, "delete": true,
	"options": true, "head": true, "patch": true,
}

// usedTags returns the set of tag names referenced by any operation in paths.
func usedTags(paths map[string]any) map[string]bool {
	used := make(map[string]bool)
	for _, pathItemAny := range paths {
		pathItem, ok := pathItemAny.(map[string]any)
		if !ok {
			continue
		}
		for method, opAny := range pathItem {
			if !operationMethods[method] {
				continue
			}
			op, ok := opAny.(map[string]any)
			if !ok {
				continue
			}
			tags, _ := op["tags"].([]any)
			for _, t := range tags {
				if name, ok := t.(string); ok {
					used[name] = true
				}
			}
		}
	}
	return used
}

// fullMethodFromOperationID converts a grpc-gateway operationId to a gRPC FullMethod.
// The grpc-gateway plugin emits operationIds of the form "ControlPlane_<RpcName>".
// We map that to "/controlplane.v1.ControlPlane/<RpcName>".
func fullMethodFromOperationID(operationID string) string {
	rpc := strings.TrimPrefix(operationID, "ControlPlane_")
	return "/controlplane.v1.ControlPlane/" + rpc
}

// knownAcronyms are rendered fully upper-case by humanizeMethodName regardless
// of word position, matching how a person reading the docs expects them.
var knownAcronyms = map[string]bool{
	"API": true, "SFTP": true, "RCON": true, "URL": true,
	"TPS": true, "MSPT": true, "ID": true,
}

// camelBoundary1 splits a run of upper-case letters from a trailing
// Capitalized word: "RCONConsole" -> "RCON Console".
var camelBoundary1 = regexp.MustCompile(`([A-Z]+)([A-Z][a-z])`)

// camelBoundary2 splits a lower-case letter (or digit) from a following
// upper-case letter: "GetServer" -> "Get Server".
var camelBoundary2 = regexp.MustCompile(`([a-z0-9])([A-Z])`)

// splitCamelWords breaks a Go-style method name into its constituent words.
func splitCamelWords(name string) []string {
	s := camelBoundary1.ReplaceAllString(name, "$1 $2")
	s = camelBoundary2.ReplaceAllString(s, "$1 $2")
	return strings.Fields(s)
}

// humanizeMethodName turns an RPC name into a human summary: words are
// space-separated, the first word is capitalized, every later word is
// lower-cased UNLESS it is a known acronym (kept fully upper-case) or a
// single letter (e.g. the "I" in WhoAmI — a lone capital surviving the camel
// split is almost always an initialism, never a word to lower-case).
//
// Examples: CreateCheckoutLink -> "Create checkout link";
// EnableSftp -> "Enable SFTP"; GetServerMetrics -> "Get server metrics";
// WhoAmI -> "Who am I".
func humanizeMethodName(name string) string {
	words := splitCamelWords(name)
	for i, w := range words {
		up := strings.ToUpper(w)
		switch {
		case knownAcronyms[up] || len(w) == 1:
			words[i] = up
		case i == 0:
			words[i] = strings.ToUpper(w[:1]) + strings.ToLower(w[1:])
		default:
			words[i] = strings.ToLower(w)
		}
	}
	return strings.Join(words, " ")
}

// tagOrder is the fixed display order for the top-level `tags` array. Only
// tags with at least one surviving operation are emitted (Step 2b).
var tagOrder = []string{"Sign in", "Account", "Servers", "Console", "Files", "Backups", "Billing"}

// tagDescriptions gives Redoc a one-line group description; plain category
// labels only, nothing that traces to a measurement (none is claimed).
var tagDescriptions = map[string]string{
	"Sign in": "Device authorization for third-party apps and the CLI (RFC 8628).",
	"Account": "Identity and per-user app-token operations.",
	"Servers": "Create, control, and inspect Minecraft servers.",
	"Console": "Live console and RCON commands.",
	"Files":   "Server file manager.",
	"Backups": "Server backups.",
	"Billing": "Wallet, billing, and checkout.",
}

// groupTag maps an operation's required scope to its display tag (Step 2b).
// isAppToken (the op is reachable by a tta_ app token — WhoAmI or
// ListMyServers) always wins: those are account-identity operations
// regardless of the ttk_ scope, if any, they also carry.
func groupTag(scope string, isAppToken bool) string {
	if isAppToken {
		return "Account"
	}
	switch scope {
	case api.ScopeServersRead, api.ScopeServersWrite:
		return "Servers"
	case api.ScopeConsole:
		return "Console"
	case api.ScopeFilesRead, api.ScopeFilesWrite:
		return "Files"
	case api.ScopeBackups:
		return "Backups"
	case api.ScopeBillingRead:
		return "Billing"
	default:
		// A key-accessible, no-specific-scope op (keyAnyScope) that isn't also
		// an app-token op doesn't exist today, but if one appears it is an
		// identity-shaped operation like WhoAmI — group it with Account rather
		// than silently dropping it from every tag.
		return "Account"
	}
}

// filterPublic is a pure function: it reads a swagger 2.0 JSON spec, drops every
// operation that is neither public (scopeOf) nor app-token-reachable
// (appTokenScopeOf), drops paths that become empty, and injects
// x-required-scope + a security requirement on kept ops. It also humanizes
// summaries, regroups operations into scope-based tags, adds the hand-written
// device sign-in endpoints, and injects the ApiKeyAuth/AppToken security
// definitions plus document metadata (info/host/schemes).
func filterPublic(spec []byte, scopeOf func(method string) (string, bool), appTokenScopeOf func(method string) (string, bool)) ([]byte, error) {
	// Decode into a generic map to preserve all top-level fields.
	var doc map[string]any
	if err := json.Unmarshal(spec, &doc); err != nil {
		return nil, fmt.Errorf("unmarshal swagger: %w", err)
	}

	rawPaths, _ := doc["paths"].(map[string]any)
	publicPaths := make(map[string]any, len(rawPaths))

	for path, pathItemAny := range rawPaths {
		pathItem, ok := pathItemAny.(map[string]any)
		if !ok {
			continue
		}
		filteredItem := make(map[string]any)
		// Copy non-operation fields (parameters, x-* etc.).
		for k, v := range pathItem {
			if !operationMethods[k] {
				filteredItem[k] = v
			}
		}

		for method, opAny := range pathItem {
			if !operationMethods[method] {
				continue
			}
			op, ok := opAny.(map[string]any)
			if !ok {
				continue
			}
			operationID, _ := op["operationId"].(string)
			fullMethod := fullMethodFromOperationID(operationID)
			scope, public := scopeOf(fullMethod)
			appScope, appOK := appTokenScopeOf(fullMethod)
			if !public && !appOK {
				continue // drop
			}

			// Security: ApiKeyAuth for a public ttk_-reachable op, AppToken for
			// a tta_-reachable one, both when an op (WhoAmI) allows either.
			var security []any
			effectiveScope := scope
			switch {
			case public && appOK:
				security = []any{
					map[string]any{"ApiKeyAuth": []any{}},
					map[string]any{"AppToken": []any{}},
				}
			case public:
				security = []any{map[string]any{"ApiKeyAuth": []any{}}}
			case appOK:
				security = []any{map[string]any{"AppToken": []any{}}}
				effectiveScope = appScope
			}
			op["security"] = security
			// Inject x-required-scope only when a specific scope is needed;
			// keyAnyScope/no-scope app-token ops (e.g. WhoAmI) get security but
			// no scope annotation.
			if effectiveScope != "" {
				op["x-required-scope"] = effectiveScope
			} else {
				delete(op, "x-required-scope")
			}

			// Humanize the summary only when grpc-gateway didn't already carry
			// one from a proto comment — a real doc comment always wins.
			if summary, _ := op["summary"].(string); summary == "" {
				op["summary"] = humanizeMethodName(strings.TrimPrefix(operationID, "ControlPlane_"))
			}

			// Replace the per-service tag ("ControlPlane") with the scope-based
			// group (Step 2b) — operationId itself is left untouched for
			// SDK/codegen stability.
			op["tags"] = []any{groupTag(scope, appOK)}

			filteredItem[method] = op
		}

		// Keep path only when at least one operation survived.
		hasOp := false
		for k := range filteredItem {
			if operationMethods[k] {
				hasOp = true
				break
			}
		}
		if hasOp {
			publicPaths[path] = filteredItem
		}
	}

	// Hand-written device sign-in endpoints (ADR-0084, Step 3): device/start
	// and device/poll are raw HTTP handlers, not proto RPCs, so grpc-gateway
	// never produced them. Bodies are JSON, not form-encoded, despite RFC 8628
	// examples usually showing form posts.
	publicPaths["/v1/public/device/start"] = map[string]any{"post": map[string]any{
		"operationId": "DeviceStart", "tags": []any{"Sign in"}, "security": []any{},
		"summary": "Start device sign-in",
		"description": "Start a device authorization grant (RFC 8628). With client_id the grant " +
			"yields a user-bound tta_ app token; without it, a CLI ttk_ key. Request and response " +
			"bodies are JSON.",
		"parameters": []any{map[string]any{"in": "body", "name": "body", "schema": map[string]any{
			"type": "object", "properties": map[string]any{
				"client_id": map[string]any{"type": "string"},
				"scope":     map[string]any{"type": "string", "example": "servers:list"},
			}}}},
		"responses": map[string]any{
			"200": map[string]any{"description": "JSON body: device_code, user_code, verify_url, " +
				"verification_uri, verification_uri_complete, expires_in, interval"},
			"400": map[string]any{"description": "JSON body {error}: invalid_client | invalid_scope | " +
				"invalid_request (scope without client_id) | invalid body (malformed or over 4 KiB)"},
			"429": map[string]any{"description": "Too many requests from this IP; see Retry-After"},
			"500": map[string]any{"description": "JSON body {error: server_error} — transient, retry later"},
		},
	}}
	publicPaths["/v1/public/device/poll"] = map[string]any{"post": map[string]any{
		"operationId": "DevicePoll", "tags": []any{"Sign in"}, "security": []any{},
		"summary":     "Poll device sign-in",
		"description": "Poll a pending device grant (RFC 8628). Request and response bodies are JSON.",
		"parameters": []any{map[string]any{"in": "body", "name": "body", "schema": map[string]any{
			"type": "object", "required": []any{"device_code"},
			"properties": map[string]any{"device_code": map[string]any{"type": "string"}}}}},
		"responses": map[string]any{
			"200": map[string]any{"description": "JSON body: access_token, token_type: Bearer, scope " +
				"— returned once"},
			"400": map[string]any{"description": "JSON body {error}: authorization_pending | slow_down | " +
				"access_denied | expired_token"},
			"404": map[string]any{"description": "JSON body {error: \"unknown device code\"}"},
			"429": map[string]any{"description": "Polled this device_code too often; see Retry-After"},
			"500": map[string]any{"description": "JSON body {error: server_error} — transient, keep polling"},
		},
	}}

	doc["paths"] = publicPaths

	// Rebuild the top-level tags array from the scope-based groups actually in
	// use (Step 2b), in the fixed display order. This replaces the per-service
	// tags ("ControlPlane", "NodeService", ...) the merged swagger declared —
	// their descriptions are internal proto comments (Russian prose, and which
	// loopback RPC surface runs without mTLS) that must never reach
	// docs.truetick.gg, and operations no longer carry those tag names anyway.
	used := usedTags(publicPaths)
	newTags := make([]any, 0, len(tagOrder))
	for _, name := range tagOrder {
		if used[name] {
			newTags = append(newTags, map[string]any{"name": name, "description": tagDescriptions[name]})
		}
	}
	doc["tags"] = newTags

	// Prune unreferenced definitions (Fix B).
	// Walk the kept paths transitively to collect every #/definitions/<X> target,
	// then drop any definition not reachable from the public surface.
	if rawDefs, ok := doc["definitions"].(map[string]any); ok {
		reachable := make(map[string]bool)
		collectRefs(publicPaths, reachable)
		// Expand transitively: definitions may reference other definitions.
		for changed := true; changed; {
			changed = false
			for name := range reachable {
				if defVal, exists := rawDefs[name]; exists {
					before := len(reachable)
					collectRefs(defVal, reachable)
					if len(reachable) > before {
						changed = true
					}
				}
			}
		}
		for name := range rawDefs {
			if !reachable[name] {
				delete(rawDefs, name)
			}
		}
		doc["definitions"] = rawDefs
	}

	// Inject the security definitions so consumers know how to auth.
	secDefs, _ := doc["securityDefinitions"].(map[string]any)
	if secDefs == nil {
		secDefs = make(map[string]any)
	}
	secDefs["ApiKeyAuth"] = map[string]any{
		"type": "apiKey",
		"in":   "header",
		"name": "x-api-key",
		"description": "Your per-account ttk_ API key. " +
			"Send it in the x-api-key header: `x-api-key: ttk_<key>`.",
	}
	secDefs["AppToken"] = map[string]any{
		"type":        "apiKey",
		"in":          "header",
		"name":        "Authorization",
		"description": "User-bound app token from Sign in with TrueTick: `Authorization: Bearer tta_…`. See https://docs.truetick.gg/guides/sign-in-with-truetick",
	}
	doc["securityDefinitions"] = secDefs

	// Document metadata: without these, the published title was the raw proto
	// filename ("cluster/v1/cluster.proto (version not set)") and there was no
	// host, so a docs "Try it" click would hit docs.truetick.gg itself.
	doc["info"] = map[string]any{"title": "TrueTick Public API", "version": "v1"}
	doc["host"] = "api.truetick.gg"
	doc["schemes"] = []any{"https"}

	out, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("marshal filtered spec: %w", err)
	}
	return out, nil
}

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: gen-public-openapi <swagger.json>")
		os.Exit(1)
	}
	data, err := os.ReadFile(os.Args[1])
	if err != nil {
		fmt.Fprintf(os.Stderr, "read %s: %v\n", os.Args[1], err)
		os.Exit(1)
	}
	out, err := filterPublic(data, api.PublicScope, api.AppTokenScope)
	if err != nil {
		fmt.Fprintf(os.Stderr, "filter: %v\n", err)
		os.Exit(1)
	}
	if _, err := os.Stdout.Write(out); err != nil {
		fmt.Fprintf(os.Stderr, "write: %v\n", err)
		os.Exit(1)
	}
}
