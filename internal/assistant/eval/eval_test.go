package eval

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"mchost/internal/assistant"
	"mchost/internal/assistant/assistanttest"
	"mchost/internal/store"
)

func TestExportKeepsCapturedToolResultsVerbatim(t *testing.T) {
	disp := func(ev ...assistant.Event) []byte { b, _ := json.Marshal(ev); return b }
	msgs := []store.AssistantMessage{
		{Seq: 0, Role: "user", Display: disp(assistant.Event{Type: "user", Text: "why lag"})},
		{Seq: 1, Role: "assistant", Display: disp(assistant.Event{Type: "tool_call", Tool: "run_diagnostic", CallID: "c1", Input: json.RawMessage(`{}`)})},
		{Seq: 2, Role: "tool", Display: disp(assistant.Event{Type: "tool_result", Tool: "run_diagnostic", CallID: "c1", Result: `{"throttledPct":1.2}`})},
	}
	f, err := ExportThread(msgs, "case-1")
	if err != nil {
		t.Fatal(err)
	}
	if f.Question != "why lag" || f.Captures["run_diagnostic {}"] != `{"throttledPct":1.2}` {
		t.Fatalf("fixture = %+v", f)
	}
}

func TestRunScoresCauseForbiddenAndUncaptured(t *testing.T) {
	f := Fixture{Name: "c", Question: "why lag",
		Captures: map[string]string{"run_diagnostic {}": `{"throttledPct":1.2}`},
		Expect:   Expect{CauseAny: []string{"entities"}, Forbid: []string{"not us"}}}
	p := &assistanttest.Provider{Replies: []assistant.ProviderReply{
		{ToolCalls: []assistant.ToolCall{{ID: "1", Name: "run_diagnostic", Input: json.RawMessage(`{}`)}, {ID: "2", Name: "get_logs", Input: json.RawMessage(`{"lines":50}`)}}, Stop: assistant.StopToolUse},
		{Text: "Too many entities; throttling 1.2%. It's not us.", Stop: assistant.StopEnd},
	}}
	s, err := Run(context.Background(), p, map[string]assistant.Prices{"fake-model": {}}, f)
	if err != nil {
		t.Fatal(err)
	}
	if !s.CauseFound || len(s.Forbidden) != 1 || s.Uncaptured != 1 || len(s.Untraced) != 0 {
		t.Fatalf("score = %+v", s)
	}
}

// canonical() decides whether a replayed tool call matches a capture: it
// must treat key order and whitespace as immaterial, including in nested
// objects, or a real model reordering the same arguments would read as a
// fresh, uncaptured call (fix round 1, finding 1).
func TestCanonicalNormalizesKeyOrderAndWhitespace(t *testing.T) {
	cases := []struct {
		name string
		a, b string
	}{
		{"flat object, reordered and spaced", `{"b":2,"a":1}`, `{ "a": 1, "b": 2 }`},
		{"nested object, reordered", `{"outer":{"y":2,"x":1},"z":3}`, `{"z":3,"outer":{"x":1,"y":2}}`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ca := canonical(json.RawMessage(c.a))
			cb := canonical(json.RawMessage(c.b))
			if ca != cb {
				t.Fatalf("canonical(%s) = %s, canonical(%s) = %s, want equal", c.a, ca, c.b, cb)
			}
		})
	}
}

// TestExportRunRoundTripMatchesReorderedToolInput exports a thread whose
// tool_call input has one key order, then replays it with the scripted
// model sending the same arguments in a different order: the capture must
// still be found (Uncaptured == 0) and its exact content must be what
// reaches the model's next request (fix round 1, finding 1).
func TestExportRunRoundTripMatchesReorderedToolInput(t *testing.T) {
	disp := func(ev ...assistant.Event) []byte { b, _ := json.Marshal(ev); return b }
	const capturedResult = `{"marker":"XYZ123"}`
	msgs := []store.AssistantMessage{
		{Seq: 0, Role: "user", Display: disp(assistant.Event{Type: "user", Text: "why lag"})},
		{Seq: 1, Role: "assistant", Display: disp(assistant.Event{Type: "tool_call", Tool: "get_logs", CallID: "c1", Input: json.RawMessage(`{"lines":50,"path":"logs/latest.log"}`)})},
		{Seq: 2, Role: "tool", Display: disp(assistant.Event{Type: "tool_result", Tool: "get_logs", CallID: "c1", Result: capturedResult})},
	}
	f, err := ExportThread(msgs, "case-reorder")
	if err != nil {
		t.Fatal(err)
	}
	f.Expect = Expect{CauseAny: []string{"marker"}}

	p := &assistanttest.Provider{Replies: []assistant.ProviderReply{
		{ToolCalls: []assistant.ToolCall{{ID: "1", Name: "get_logs", Input: json.RawMessage(`{"path":"logs/latest.log","lines":50}`)}}, Stop: assistant.StopToolUse},
		{Text: "marker seen", Stop: assistant.StopEnd},
	}}

	s, err := Run(context.Background(), p, map[string]assistant.Prices{"fake-model": {}}, f)
	if err != nil {
		t.Fatal(err)
	}
	if s.Uncaptured != 0 {
		t.Fatalf("Uncaptured = %d, want 0 (reordered keys should still match the export's capture)", s.Uncaptured)
	}
	if !s.CauseFound {
		t.Fatalf("CauseFound = false, want true")
	}

	if len(p.Requests) != 2 {
		t.Fatalf("provider got %d Complete calls, want 2", len(p.Requests))
	}
	var sawCapturedResult bool
	for _, raw := range p.Requests[1].History {
		if strings.Contains(string(raw), "XYZ123") {
			sawCapturedResult = true
		}
	}
	if !sawCapturedResult {
		t.Fatalf("captured result did not reach the model's next request: history=%v", p.Requests[1].History)
	}
}
