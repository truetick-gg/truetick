package assistant

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func fakeAnthropic(t *testing.T, body []byte, seen *map[string]any) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, seen)
		// The SDK sends one "anthropic-beta" header line per beta
		// (option.WithHeaderAdd per params.Betas entry, beta.go), not one
		// comma-joined header, so Header.Get would only see the first.
		// Header.Values collects every line; join them the same way a
		// real multi-value header is conventionally read.
		(*seen)["_beta"] = strings.Join(r.Header.Values("anthropic-beta"), ",")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(body)
	}))
}

func TestAnthropicRequestShapeAndReplyParsing(t *testing.T) {
	body, _ := os.ReadFile("testdata/anthropic_tool_use.json")
	seen := map[string]any{}
	srv := fakeAnthropic(t, body, &seen)
	defer srv.Close()
	a := NewAnthropic("test-key", srv.URL, "claude-opus-5-5", "high", 16000)
	user, _ := a.UserText("why is my server lagging")
	reply, err := a.Complete(context.Background(), ProviderRequest{System: SystemPrompt,
		Tools: []ToolSpec{{Name: "run_diagnostic", Description: "d", Properties: map[string]any{}}}, History: []json.RawMessage{user}})
	if err != nil {
		t.Fatal(err)
	}
	if reply.Stop != StopToolUse || len(reply.ToolCalls) != 1 || reply.ToolCalls[0].ID != "toolu_1" || reply.Text != "Let me measure." {
		t.Fatalf("reply = %+v", reply)
	}
	if reply.Usage.CacheWriteTokens != 900 || reply.Usage.InputTokens != 120 {
		t.Fatalf("usage = %+v", reply.Usage)
	}
	if !strings.Contains(string(reply.Message), "sig-abc") {
		t.Fatal("thinking block (signature) was not kept in the message to replay")
	}
	if seen["model"] != "claude-opus-5-5" || seen["fallbacks"] != "default" {
		t.Fatalf("request model/fallbacks = %v / %v", seen["model"], seen["fallbacks"])
	}
	if _, has := seen["tool_choice"]; has {
		t.Fatal("tool_choice sent; Opus 5.5 rejects forced tool use")
	}
	// Opus 5.5 rejects every explicit thinking config except adaptive; the
	// adaptive one carries block_binding so an edited prefix drops stale
	// thinking blocks instead of failing the thread.
	th, _ := seen["thinking"].(map[string]any)
	bb, _ := th["block_binding"].(map[string]any)
	if th["type"] != "adaptive" || bb["prefix_mismatch_behavior"] != "drop_block" {
		t.Fatalf("thinking = %v; want adaptive with block_binding.prefix_mismatch_behavior=drop_block", seen["thinking"])
	}
	beta := seen["_beta"].(string)
	if !strings.Contains(beta, "thinking-binding-controls-2026-08-01") {
		t.Fatalf("beta header missing thinking-binding-controls: %v", beta)
	}
	if !strings.Contains(beta, "server-side-fallback-2026-07-01") || !strings.Contains(beta, "context-management-2025-06-27") {
		t.Fatalf("beta header = %v", beta)
	}
	if !strings.Contains(beta, "mid-conversation-system-clear-at-2026-08-21") {
		t.Fatalf("beta header missing mid-conversation-system-clear-at: %v", beta)
	}
	if _, has := seen["context_management"]; !has {
		t.Fatal("no context_management: long threads would grow until they fail")
	}
	// Top-level cache_control caches the whole growing history, not only the
	// system prompt: every tool round re-sends the thread so far, and without
	// it the stand's first live turn (2026-09-24) billed ~20k input tokens at
	// the full rate for one question.
	if cc, ok := seen["cache_control"].(map[string]any); !ok || cc["type"] != "ephemeral" {
		t.Fatalf("top-level cache_control = %v, want {type: ephemeral}", seen["cache_control"])
	}
}

// Append-only: a stored message must replay to the same wire JSON.
func TestAnthropicHistoryRoundTripsUnchanged(t *testing.T) {
	body, _ := os.ReadFile("testdata/anthropic_tool_use.json")
	seen := map[string]any{}
	srv := fakeAnthropic(t, body, &seen)
	defer srv.Close()
	a := NewAnthropic("k", srv.URL, "claude-opus-5-5", "high", 16000)
	u, _ := a.UserText("q")
	r1, _ := a.Complete(context.Background(), ProviderRequest{History: []json.RawMessage{u}})
	_, _ = a.Complete(context.Background(), ProviderRequest{History: []json.RawMessage{u, r1.Message}})
	msgs := seen["messages"].([]any)
	replayed, _ := json.Marshal(msgs[1])
	var a1, a2 any
	_ = json.Unmarshal(r1.Message, &a1)
	_ = json.Unmarshal(replayed, &a2)
	if !jsonEqual(a1, a2) {
		t.Fatalf("replayed assistant message differs:\nstored   %s\nreplayed %s", r1.Message, replayed)
	}
}

// A filled-in progress-update block replays byte for byte, text and signature.
func TestAnthropicProgressUpdateRoundTripsUnchanged(t *testing.T) {
	body, _ := os.ReadFile("testdata/anthropic_progress_update.json")
	seen := map[string]any{}
	srv := fakeAnthropic(t, body, &seen)
	defer srv.Close()
	a := NewAnthropic("k", srv.URL, "claude-opus-5-5", "high", 16000)
	u, _ := a.UserText("q")
	r1, _ := a.Complete(context.Background(), ProviderRequest{History: []json.RawMessage{u}})
	_, _ = a.Complete(context.Background(), ProviderRequest{History: []json.RawMessage{u, r1.Message}})
	replayed, _ := json.Marshal(seen["messages"].([]any)[1])
	var a1, a2 any
	_ = json.Unmarshal(r1.Message, &a1)
	_ = json.Unmarshal(replayed, &a2)
	if !jsonEqual(a1, a2) || !strings.Contains(string(replayed), "sig-update") {
		t.Fatalf("progress update not replayed unchanged:\nstored   %s\nreplayed %s", r1.Message, replayed)
	}
}

// display "updates": a filled-in thinking block is the model's note to the
// owner and is shown; an empty one is hidden reasoning and is not.
func TestAnthropicProgressUpdateBecomesText(t *testing.T) {
	body, _ := os.ReadFile("testdata/anthropic_progress_update.json")
	seen := map[string]any{}
	srv := fakeAnthropic(t, body, &seen)
	defer srv.Close()
	a := NewAnthropic("k", srv.URL, "claude-opus-5-5", "high", 16000)
	u, _ := a.UserText("q")
	reply, err := a.Complete(context.Background(), ProviderRequest{History: []json.RawMessage{u}})
	if err != nil {
		t.Fatal(err)
	}
	if reply.Text != "TPS looks fine, checking the diagnostic next." {
		t.Fatalf("text = %q", reply.Text)
	}
	if th, _ := seen["thinking"].(map[string]any); th["display"] != "updates" {
		t.Fatalf("thinking = %v; want display=updates", seen["thinking"])
	}
	if !strings.Contains(seen["_beta"].(string), "thinking-display-updates-2026-08-18") {
		t.Fatalf("beta header missing thinking-display-updates: %v", seen["_beta"])
	}
}

func jsonEqual(a, b any) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return string(x) == string(y)
}

func TestOperatorNoteChannelDependsOnModel(t *testing.T) {
	a := NewAnthropic("k", "http://x", "claude-opus-5-5", "high", 16000)
	msgs, _ := a.ToolResults([]ToolResult{{CallID: "c", Content: "{}"}}, "note")
	if len(msgs) != 2 || !strings.Contains(string(msgs[1]), `"role":"system"`) {
		t.Fatalf("opus 5.5 note = %s, want a separate system message", msgs)
	}
	if !strings.Contains(string(msgs[1]), `"clear_at":"next_user_message"`) {
		t.Fatalf("opus 5.5 note = %s, want clear_at next_user_message so it does not outlive its turn", msgs[1])
	}
	s := NewAnthropic("k", "http://x", "claude-sonnet-5", "high", 16000)
	msgs, _ = s.ToolResults([]ToolResult{{CallID: "c", Content: "{}"}}, "note")
	if len(msgs) != 1 || !strings.Contains(string(msgs[0]), "[operator note] note") {
		t.Fatalf("sonnet 5 note = %s, want it inside the tool-result user message", msgs)
	}
}

// AssistantText must build a message that survives the same Complete()
// history unmarshal path as everything else in ProviderRequest.History
// (spec §4: History is provider-native JSON replayed byte-for-byte).
func TestAssistantTextRoundTripsThroughComplete(t *testing.T) {
	body, _ := os.ReadFile("testdata/anthropic_tool_use.json")
	seen := map[string]any{}
	srv := fakeAnthropic(t, body, &seen)
	defer srv.Close()
	a := NewAnthropic("k", srv.URL, "claude-opus-5-5", "high", 16000)
	u, _ := a.UserText("q")
	asst, err := a.AssistantText("previously said this")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(asst), `"role":"assistant"`) || !strings.Contains(string(asst), "previously said this") {
		t.Fatalf("assistant message = %s", asst)
	}
	if _, err := a.Complete(context.Background(), ProviderRequest{History: []json.RawMessage{u, asst}}); err != nil {
		t.Fatalf("Complete with an AssistantText message in history: %v", err)
	}
	msgs := seen["messages"].([]any)
	if len(msgs) != 2 {
		t.Fatalf("messages sent = %v, want 2 (user + assistant)", msgs)
	}
}

// Fix round 1, finding 1 (Critical): strict tool use does not support
// numerical/length/array constraints (so.md, "JSON Schema limitations" ->
// "Not supported"). get_tick_history (hours: minimum 1, maximum 24) and
// get_logs (lines: minimum 1, maximum 300) carry exactly this, so every
// real request 400s unless the adapter strips them before sending.
func TestStrictToolsStripUnsupportedSchemaKeywords(t *testing.T) {
	body, _ := os.ReadFile("testdata/anthropic_tool_use.json")
	seen := map[string]any{}
	srv := fakeAnthropic(t, body, &seen)
	defer srv.Close()
	a := NewAnthropic("k", srv.URL, "claude-opus-5-5", "high", 16000)
	reg := NewRegistry(nil, ReadTools()...)
	u, _ := a.UserText("q")
	if _, err := a.Complete(context.Background(), ProviderRequest{Tools: reg.Specs(), History: []json.RawMessage{u}}); err != nil {
		t.Fatal(err)
	}
	toolsRaw, ok := seen["tools"].([]any)
	if !ok || len(toolsRaw) == 0 {
		t.Fatalf("no tools sent: %v", seen["tools"])
	}
	full, _ := json.Marshal(seen["tools"])
	for _, forbidden := range []string{"minimum", "maximum", "exclusiveMinimum", "exclusiveMaximum", "multipleOf", "minLength", "maxLength", "maxItems"} {
		if strings.Contains(string(full), `"`+forbidden+`"`) {
			t.Fatalf("tools carry %q, a keyword strict tool use rejects: %s", forbidden, full)
		}
	}
	var sawNumeric bool
	for _, tv := range toolsRaw {
		tm, ok := tv.(map[string]any)
		if !ok {
			t.Fatalf("tool entry is not an object: %v", tv)
		}
		schema, ok := tm["input_schema"].(map[string]any)
		if !ok {
			t.Fatalf("tool %v missing input_schema", tm["name"])
		}
		// Strict exactly where there is input to validate (the API caps strict
		// tools at MaxStrictTools per request; empty schemas gain nothing).
		props, _ := schema["properties"].(map[string]any)
		if wantStrict := len(props) > 0; (tm["strict"] == true) != wantStrict {
			t.Fatalf("tool %v strict=%v, want %v (properties: %d)", tm["name"], tm["strict"], wantStrict, len(props))
		}
		if schema["additionalProperties"] != false {
			t.Fatalf("tool %v input_schema.additionalProperties = %v, want false", tm["name"], schema["additionalProperties"])
		}
		if tm["name"] == "get_tick_history" || tm["name"] == "get_logs" {
			sawNumeric = true
		}
	}
	if !sawNumeric {
		t.Fatal("get_tick_history/get_logs (the tools this finding is about) were not in the outgoing request at all")
	}
}

// strictSchema must never mutate the registry's shared spec: ReadTools()
// specs are reused across requests and read concurrently by Specs().
func TestStrictSchemaDoesNotMutateInput(t *testing.T) {
	props := map[string]any{"hours": map[string]any{"type": "integer", "minimum": 1, "maximum": 24}}
	_ = strictSchema(props)
	inner := props["hours"].(map[string]any)
	if _, has := inner["minimum"]; !has {
		t.Fatal("strictSchema mutated the caller's map: minimum was removed from the original")
	}
}

// Fix round 1, finding 2: a refusal before any output (rf.md: "content": []
// on a declined request) must come back as Message == nil, not a stored
// {"content":[],"role":"assistant"} the loop would replay verbatim.
func TestRefusalWithEmptyContentHasNilMessage(t *testing.T) {
	body, _ := os.ReadFile("testdata/anthropic_refusal_empty.json")
	seen := map[string]any{}
	srv := fakeAnthropic(t, body, &seen)
	defer srv.Close()
	a := NewAnthropic("k", srv.URL, "claude-fable-5", "high", 16000)
	u, _ := a.UserText("q")
	reply, err := a.Complete(context.Background(), ProviderRequest{History: []json.RawMessage{u}})
	if err != nil {
		t.Fatal(err)
	}
	if reply.Stop != StopRefusal {
		t.Fatalf("stop = %v, want StopRefusal", reply.Stop)
	}
	if reply.Message != nil {
		t.Fatalf("message = %s, want nil", reply.Message)
	}
}

// Fix round 1, finding 4(a): rf.md "How refusals are billed" — a refusal
// that arrives before any output is not billed, although usage carries
// nonzero token counts (the fixture's input_tokens: 412).
func TestRefusalWithEmptyContentIsNotBilled(t *testing.T) {
	body, _ := os.ReadFile("testdata/anthropic_refusal_empty.json")
	seen := map[string]any{}
	srv := fakeAnthropic(t, body, &seen)
	defer srv.Close()
	a := NewAnthropic("k", srv.URL, "claude-fable-5", "high", 16000)
	u, _ := a.UserText("q")
	reply, err := a.Complete(context.Background(), ProviderRequest{History: []json.RawMessage{u}})
	if err != nil {
		t.Fatal(err)
	}
	if reply.Usage != (Usage{}) {
		t.Fatalf("usage = %+v, want zero (a refusal before output is not billed)", reply.Usage)
	}
}

// Fix round 1, finding 4(b): rf.md "Billing and rate limits" — the
// top-level usage only covers the attempt that produced the returned
// message; an earlier declined attempt in the same fallback chain that
// itself produced output is billed too but would otherwise be dropped.
// The adapter must sum every billed entry of usage.iterations and refuse
// to pick one model's price for the mixture (Model == "").
func TestFallbackIterationsAreSummedAndUnpriced(t *testing.T) {
	body, _ := os.ReadFile("testdata/anthropic_fallback_iterations.json")
	seen := map[string]any{}
	srv := fakeAnthropic(t, body, &seen)
	defer srv.Close()
	a := NewAnthropic("k", srv.URL, "claude-opus-5-5", "high", 16000)
	u, _ := a.UserText("q")
	reply, err := a.Complete(context.Background(), ProviderRequest{History: []json.RawMessage{u}})
	if err != nil {
		t.Fatal(err)
	}
	// Fixture: iterations[0] (declined primary, 100 in / 5 out) +
	// iterations[1] (fallback that served, 110 in / 20 out) = 210 / 25.
	// Top-level usage alone (110/20) would under-count the declined
	// attempt's billed tokens.
	want := Usage{InputTokens: 210, OutputTokens: 25}
	if reply.Usage != want {
		t.Fatalf("usage = %+v, want %+v (sum of every billed iteration)", reply.Usage, want)
	}
	if reply.Model != "" {
		t.Fatalf("model = %q, want empty so the loop charges the most expensive configured price", reply.Model)
	}
}

// Fix round 2: Usage.Iterations is api:"required" in the SDK
// (betamessage.go:10791), and an ORDINARY reply — no fallback, no decline —
// still carries one entry, iterations:[{"type":"message",...}], matching
// the top-level usage exactly (SDK's own fixture,
// betamessageutil_test.go:306). len(Iterations) > 0 is therefore true on
// every reply, not just a fallback one: the fallback-summing path must
// fire only when an entry is actually type "fallback_message", or every
// normal reply loses its served model (Model == "") and gets billed at the
// most expensive configured price instead of its own.
func TestOrdinaryReplyWithIterationsKeepsModelAndTopLevelUsage(t *testing.T) {
	body, _ := os.ReadFile("testdata/anthropic_ordinary_with_iterations.json")
	seen := map[string]any{}
	srv := fakeAnthropic(t, body, &seen)
	defer srv.Close()
	a := NewAnthropic("k", srv.URL, "claude-opus-5-5", "high", 16000)
	u, _ := a.UserText("q")
	reply, err := a.Complete(context.Background(), ProviderRequest{History: []json.RawMessage{u}})
	if err != nil {
		t.Fatal(err)
	}
	if reply.Model != "claude-opus-5-5" {
		t.Fatalf("model = %q, want the served model (no fallback ran)", reply.Model)
	}
	want := Usage{InputTokens: 50, OutputTokens: 8}
	if reply.Usage != want {
		t.Fatalf("usage = %+v, want %+v (the top-level usage fields, unsummed)", reply.Usage, want)
	}
}
