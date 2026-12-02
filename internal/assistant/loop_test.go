package assistant_test

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"mchost/internal/assistant"
	"mchost/internal/assistant/assistanttest"
	pb "mchost/internal/genpb/controlplane/v1"
)

type diagAPI struct {
	assistant.ServerAPI
	diag     *pb.Diagnostic
	listDiag *pb.ListServerDiagnosticsResponse
}

func (a *diagAPI) RunServerDiagnostic(context.Context, *pb.RunServerDiagnosticRequest) (*pb.Diagnostic, error) {
	return a.diag, nil
}

func (a *diagAPI) ListServerDiagnostics(context.Context, *pb.ListServerDiagnosticsRequest) (*pb.ListServerDiagnosticsResponse, error) {
	return a.listDiag, nil
}

var scope = assistant.Scope{AccountID: "acc", UserID: "u", ServerID: "srv"}
var prices = map[string]assistant.Prices{"fake-model": {InputPerMTok: 1_000_000, OutputPerMTok: 1_000_000}}

func newLoop(p assistant.Provider, st *assistanttest.Store, api assistant.ServerAPI) *assistant.Loop {
	return &assistant.Loop{Provider: p, Tools: assistant.NewRegistry(api, assistant.ReadTools()...), Store: st,
		Prices: prices, System: assistant.SystemPrompt, MaxToolCalls: 25}
}

func collect() (*[]assistant.Event, func(assistant.Event)) {
	var ev []assistant.Event
	return &ev, func(e assistant.Event) { ev = append(ev, e) }
}

func TestTurnAnswersAndCharges(t *testing.T) {
	p := &assistanttest.Provider{Replies: []assistant.ProviderReply{{Text: "Hello.", Stop: assistant.StopEnd, Usage: assistant.Usage{InputTokens: 1000, OutputTokens: 10}}}}
	st := assistanttest.NewStore()
	ev, emit := collect()
	if err := newLoop(p, st, &diagAPI{}).RunTurn(context.Background(), assistant.TurnInput{Scope: scope, ThreadID: "t", UserText: "hi", BudgetMicros: 1_000_000}, emit); err != nil {
		t.Fatal(err)
	}
	if st.Spent["acc"] != 1010 {
		t.Fatalf("spent = %d, want 1010 µ$", st.Spent["acc"])
	}
	last := (*ev)[len(*ev)-1]
	if last.Type != "done" {
		t.Fatalf("last event = %+v, want done", last)
	}
}

func TestExhaustedBudgetEscalatesWithoutCallingTheModel(t *testing.T) {
	p := &assistanttest.Provider{}
	st := assistanttest.NewStore()
	st.Spent["acc"] = 500_000
	ev, emit := collect()
	_ = newLoop(p, st, &diagAPI{}).RunTurn(context.Background(), assistant.TurnInput{Scope: scope, ThreadID: "t", UserText: "hi", BudgetMicros: 500_000}, emit)
	if len(p.Requests) != 0 {
		t.Fatal("model called with an exhausted budget")
	}
	if (*ev)[0].Type != "escalation" || (*ev)[0].Reason != assistant.EscalateBudget {
		t.Fatalf("events = %+v, want a budget escalation first", *ev)
	}
}

type platformSpend int64

func (p platformSpend) PlatformMonthCost(context.Context) (int64, error) { return int64(p), nil }

// The platform cap stops a turn even when the owner's own budget has room,
// and does not claim the owner's budget is gone.
func TestPlatformCapEscalatesWithoutCallingTheModel(t *testing.T) {
	p := &assistanttest.Provider{}
	st := assistanttest.NewStore()
	l := newLoop(p, st, &diagAPI{})
	l.PlatformCapMicros, l.PlatformSpend = 150_000_000, platformSpend(150_000_000)
	ev, emit := collect()
	if err := l.RunTurn(context.Background(), assistant.TurnInput{Scope: scope, ThreadID: "t", UserText: "hi", BudgetMicros: 1_000_000}, emit); err != nil {
		t.Fatal(err)
	}
	if len(p.Requests) != 0 {
		t.Fatal("model called over the platform cap")
	}
	first, last := (*ev)[0], (*ev)[len(*ev)-1]
	if first.Type != "escalation" || first.Reason != assistant.EscalatePlatformBudget || first.BudgetLeftPct != nil {
		t.Fatalf("first event = %+v, want a platform escalation without an account meter", first)
	}
	if last.Type != "done" || last.BudgetLeftPct != nil {
		t.Fatalf("last event = %+v, want done without an account meter", last)
	}
}

// The platform cap is re-read before every model call: spend that crosses it
// mid-turn stops the turn before the next call.
type risingSpend struct{ n, after, total int64 }

func (r *risingSpend) PlatformMonthCost(context.Context) (int64, error) {
	r.n++
	if r.n > r.after {
		return r.total, nil
	}
	return 0, nil
}

func TestPlatformCapStopsMidTurn(t *testing.T) {
	api := &diagAPI{diag: &pb.Diagnostic{}}
	p := &assistanttest.Provider{Replies: []assistant.ProviderReply{
		{ToolCalls: []assistant.ToolCall{{ID: "c1", Name: "run_diagnostic", Input: json.RawMessage(`{}`)}}, Stop: assistant.StopToolUse},
		{Text: "never sent", Stop: assistant.StopEnd},
	}}
	l := newLoop(p, assistanttest.NewStore(), api)
	l.PlatformCapMicros, l.PlatformSpend = 150_000_000, &risingSpend{after: 2, total: 150_000_000}
	ev, emit := collect()
	if err := l.RunTurn(context.Background(), assistant.TurnInput{Scope: scope, ThreadID: "t", UserText: "lag?", BudgetMicros: 1_000_000}, emit); err != nil {
		t.Fatal(err)
	}
	if len(p.Requests) != 1 {
		t.Fatalf("model calls = %d, want 1 (the cap crossed before the second)", len(p.Requests))
	}
	var stopped bool
	for _, e := range *ev {
		stopped = stopped || (e.Type == "escalation" && e.Reason == assistant.EscalatePlatformBudget)
	}
	if !stopped {
		t.Fatalf("events = %+v, want a platform escalation", *ev)
	}
}

// Review I4: an unpaid account stops at half the platform cap; a paying one
// keeps the rest.
func TestUnpaidAccountsStopAtHalfThePlatformCap(t *testing.T) {
	for _, c := range []struct {
		unpaid bool
		calls  int
	}{{true, 0}, {false, 1}} {
		p := &assistanttest.Provider{Replies: []assistant.ProviderReply{{Text: "Hello.", Stop: assistant.StopEnd}}}
		l := newLoop(p, assistanttest.NewStore(), &diagAPI{})
		l.PlatformCapMicros, l.PlatformSpend = 150_000_000, platformSpend(75_000_000)
		_, emit := collect()
		if err := l.RunTurn(context.Background(), assistant.TurnInput{Scope: scope, ThreadID: "t", UserText: "hi", BudgetMicros: 1_000_000, Unpaid: c.unpaid}, emit); err != nil {
			t.Fatal(err)
		}
		if len(p.Requests) != c.calls {
			t.Fatalf("unpaid=%v: model calls = %d, want %d", c.unpaid, len(p.Requests), c.calls)
		}
	}
}

func TestUnderPlatformCapAnswers(t *testing.T) {
	p := &assistanttest.Provider{Replies: []assistant.ProviderReply{{Text: "Hello.", Stop: assistant.StopEnd}}}
	l := newLoop(p, assistanttest.NewStore(), &diagAPI{})
	l.PlatformCapMicros, l.PlatformSpend = 150_000_000, platformSpend(149_999_999)
	_, emit := collect()
	if err := l.RunTurn(context.Background(), assistant.TurnInput{Scope: scope, ThreadID: "t", UserText: "hi", BudgetMicros: 1_000_000}, emit); err != nil {
		t.Fatal(err)
	}
	if len(p.Requests) != 1 {
		t.Fatalf("model calls = %d, want 1 under the platform cap", len(p.Requests))
	}
}

// Spec §3: an unmeasured platform block escalates by CODE, whatever the model says.
func TestUnmeasuredPlatformEscalatesByCode(t *testing.T) {
	api := &diagAPI{diag: &pb.Diagnostic{PlatformAbsent: "node did not answer"}}
	p := &assistanttest.Provider{Replies: []assistant.ProviderReply{
		{ToolCalls: []assistant.ToolCall{{ID: "c1", Name: "run_diagnostic", Input: json.RawMessage(`{}`)}}, Stop: assistant.StopToolUse},
		{Text: "Everything looks fine on our side.", Stop: assistant.StopEnd},
	}}
	st := assistanttest.NewStore()
	ev, emit := collect()
	_ = newLoop(p, st, api).RunTurn(context.Background(), assistant.TurnInput{Scope: scope, ThreadID: "t", UserText: "why lag", BudgetMicros: 1_000_000}, emit)
	var escalated bool
	for _, e := range *ev {
		if e.Type == "escalation" && e.Reason == assistant.EscalatePlatformUnmeasured {
			escalated = true
		}
	}
	if !escalated {
		t.Fatalf("no platform_unmeasured escalation in %+v", *ev)
	}
	// The operator note travelled with the tool results into the next request.
	hist := p.Requests[1].History
	if !strings.Contains(string(hist[len(hist)-1]), "cannot be ruled out") {
		t.Fatalf("operator note missing from history tail: %s", hist[len(hist)-1])
	}
}

// Review round 1, finding 5: this test ignored the RunTurn error and never
// asserted the tool actually ran (a broken tool that never got called would
// also produce zero escalations and pass).
func TestHighThrottlingIsNotAnEscalation(t *testing.T) {
	pct := 100.0
	api := &diagAPI{diag: &pb.Diagnostic{ThrottledPct: &pct}}
	p := &assistanttest.Provider{Replies: []assistant.ProviderReply{
		{ToolCalls: []assistant.ToolCall{{ID: "c1", Name: "run_diagnostic", Input: json.RawMessage(`{}`)}}, Stop: assistant.StopToolUse},
		{Text: "The server hit its own burst cap.", Stop: assistant.StopEnd},
	}}
	ev, emit := collect()
	err := newLoop(p, assistanttest.NewStore(), api).RunTurn(context.Background(), assistant.TurnInput{Scope: scope, ThreadID: "t", UserText: "lag", BudgetMicros: 1_000_000}, emit)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Requests) != 2 {
		t.Fatalf("model called %d times, want 2", len(p.Requests))
	}
	var ranTool bool
	for _, e := range *ev {
		if e.Type == "escalation" {
			t.Fatalf("throttling at the server's own cap escalated: %+v", e)
		}
		if e.Type == "tool_result" && !e.IsError {
			ranTool = true
		}
	}
	if !ranTool {
		t.Fatal("run_diagnostic never produced a non-error tool_result event")
	}
}

func TestRefusalEscalates(t *testing.T) {
	p := &assistanttest.Provider{Replies: []assistant.ProviderReply{{Stop: assistant.StopRefusal}}}
	ev, emit := collect()
	_ = newLoop(p, assistanttest.NewStore(), &diagAPI{}).RunTurn(context.Background(), assistant.TurnInput{Scope: scope, ThreadID: "t", UserText: "x", BudgetMicros: 1_000_000}, emit)
	found := false
	for _, e := range *ev {
		found = found || (e.Type == "escalation" && e.Reason == assistant.EscalateRefusal)
	}
	if !found {
		t.Fatalf("events = %+v", *ev)
	}
}

// Review Focus 3: a turn cut after a tool_use left no tool_result. The next
// turn must repair the history first, by APPENDING, or the API 400s forever.
func TestDanglingToolUseIsRepairedByAppend(t *testing.T) {
	st := assistanttest.NewStore()
	dangling, _ := json.Marshal(map[string]any{"role": "assistant", "calls": []map[string]string{{"id": "c9", "name": "get_metrics"}}})
	_ = st.AppendMessage(context.Background(), assistant.StoredMessage{ThreadID: "t", Seq: 0, Role: "user", Raw: json.RawMessage(`{"role":"user","text":"a"}`)})
	_ = st.AppendMessage(context.Background(), assistant.StoredMessage{ThreadID: "t", Seq: 1, Role: "assistant", Raw: dangling,
		Display: []assistant.Event{{Type: "tool_call", Tool: "get_metrics", CallID: "c9"}}})
	p := &assistanttest.Provider{Replies: []assistant.ProviderReply{{Text: "ok", Stop: assistant.StopEnd}}}
	_, emit := collect()
	if err := newLoop(p, st, &diagAPI{}).RunTurn(context.Background(), assistant.TurnInput{Scope: scope, ThreadID: "t", UserText: "again", BudgetMicros: 1_000_000}, emit); err != nil {
		t.Fatal(err)
	}
	hist := p.Requests[0].History
	if len(hist) != 4 || !strings.Contains(string(hist[2]), "interrupted") || !strings.Contains(string(hist[2]), "c9") {
		t.Fatalf("history = %s, want user, assistant(c9), tool(c9 interrupted), user", hist)
	}
	if string(hist[1]) != string(dangling) {
		t.Fatal("repair edited an earlier message instead of appending")
	}
}

func TestToolCallCapStopsTheTurn(t *testing.T) {
	var replies []assistant.ProviderReply
	for i := 0; i < 40; i++ {
		replies = append(replies, assistant.ProviderReply{ToolCalls: []assistant.ToolCall{{ID: "c", Name: "search_docs", Input: json.RawMessage(`{"query":"wake"}`)}}, Stop: assistant.StopToolUse})
	}
	p := &assistanttest.Provider{Replies: replies}
	ev, emit := collect()
	_ = newLoop(p, assistanttest.NewStore(), &diagAPI{}).RunTurn(context.Background(), assistant.TurnInput{Scope: scope, ThreadID: "t", UserText: "x", BudgetMicros: 100_000_000}, emit)
	if len(p.Requests) > 28 {
		t.Fatalf("model called %d times, hard stop is 28", len(p.Requests))
	}
	last := (*ev)[len(*ev)-1]
	if last.Type != "done" || !strings.Contains(last.Text, "limit") {
		t.Fatalf("last event = %+v, want done naming the limit", last)
	}
}

func TestDoneCarriesUntracedNumbers(t *testing.T) {
	p := &assistanttest.Provider{Replies: []assistant.ProviderReply{{Text: "TPS is 13.5.", Stop: assistant.StopEnd}}}
	ev, emit := collect()
	_ = newLoop(p, assistanttest.NewStore(), &diagAPI{}).RunTurn(context.Background(), assistant.TurnInput{Scope: scope, ThreadID: "t", UserText: "tps?", BudgetMicros: 1_000_000}, emit)
	last := (*ev)[len(*ev)-1]
	if len(last.UntracedNumbers) != 1 || last.UntracedNumbers[0] != "13.5" {
		t.Fatalf("done = %+v, want untraced [13.5]", last)
	}
}

// A note the owner saw between tool rounds is checked like the final answer.
func TestDoneCoversProgressNotes(t *testing.T) {
	p := &assistanttest.Provider{Replies: []assistant.ProviderReply{
		{Text: "Heap sits at 47.25 now, checking the docs.", ToolCalls: []assistant.ToolCall{{ID: "c", Name: "search_docs", Input: json.RawMessage(`{"query":"wake"}`)}}, Stop: assistant.StopToolUse},
		{Text: "Nothing else looks wrong.", Stop: assistant.StopEnd},
	}}
	ev, emit := collect()
	_ = newLoop(p, assistanttest.NewStore(), &diagAPI{}).RunTurn(context.Background(), assistant.TurnInput{Scope: scope, ThreadID: "t", UserText: "lag?", BudgetMicros: 100_000_000}, emit)
	last := (*ev)[len(*ev)-1]
	if last.Type != "done" || len(last.UntracedNumbers) != 1 || last.UntracedNumbers[0] != "47.25" {
		t.Fatalf("done = %+v, want untraced [47.25] from the progress note", last)
	}
}

// Review round 1, finding 2: the tool cap must grant the model exactly one
// more call to wrap up (with the cap note) instead of running dozens more
// rounds answered only by capped-error results. At most MaxToolCalls (25)
// tools ever actually run, and the LAST model request made carries the cap
// note at the tail of its history.
func TestToolCapGrantsOneWrapupCall(t *testing.T) {
	var replies []assistant.ProviderReply
	for i := 0; i < 40; i++ {
		replies = append(replies, assistant.ProviderReply{ToolCalls: []assistant.ToolCall{{ID: "c", Name: "search_docs", Input: json.RawMessage(`{"query":"wake"}`)}}, Stop: assistant.StopToolUse})
	}
	p := &assistanttest.Provider{Replies: replies}
	ev, emit := collect()
	_ = newLoop(p, assistanttest.NewStore(), &diagAPI{}).RunTurn(context.Background(), assistant.TurnInput{Scope: scope, ThreadID: "t", UserText: "x", BudgetMicros: 100_000_000}, emit)

	realRuns := 0
	for _, e := range *ev {
		if e.Type == "tool_result" && !e.IsError {
			realRuns++
		}
	}
	if realRuns > 25 {
		t.Fatalf("ran %d tools for real, want at most 25", realRuns)
	}

	last := p.Requests[len(p.Requests)-1].History
	if len(last) == 0 {
		t.Fatal("last model request carried no history")
	}
	var tail struct {
		Role string `json:"role"`
		Text string `json:"text"`
	}
	_ = json.Unmarshal(last[len(last)-1], &tail)
	if tail.Role != "operator" || !strings.Contains(tail.Text, "limit") {
		t.Fatalf("last model request's history should end with the cap note, got %s", last[len(last)-1])
	}
}

// Review round 1, finding 1c: across a cap stop and a following turn on the
// same thread, an operator note must never be the message directly before a
// user message — the Anthropic adapter 400s that shape forever.
func TestNoOperatorThenUserAcrossTurns(t *testing.T) {
	var replies []assistant.ProviderReply
	for i := 0; i < 60; i++ {
		replies = append(replies, assistant.ProviderReply{ToolCalls: []assistant.ToolCall{{ID: "c", Name: "search_docs", Input: json.RawMessage(`{"query":"wake"}`)}}, Stop: assistant.StopToolUse})
	}
	p := &assistanttest.Provider{Replies: replies}
	st := assistanttest.NewStore()
	_, emit := collect()
	l := newLoop(p, st, &diagAPI{})
	if err := l.RunTurn(context.Background(), assistant.TurnInput{Scope: scope, ThreadID: "t", UserText: "first", BudgetMicros: 100_000_000}, emit); err != nil {
		t.Fatal(err)
	}
	if err := l.RunTurn(context.Background(), assistant.TurnInput{Scope: scope, ThreadID: "t", UserText: "second", BudgetMicros: 100_000_000}, emit); err != nil {
		t.Fatal(err)
	}
	if len(p.Requests) == 0 {
		t.Fatal("no model requests recorded")
	}
	hist := p.Requests[len(p.Requests)-1].History
	for i := 0; i+1 < len(hist); i++ {
		var a, b struct {
			Role string `json:"role"`
		}
		_ = json.Unmarshal(hist[i], &a)
		_ = json.Unmarshal(hist[i+1], &b)
		if a.Role == "operator" && b.Role == "user" {
			t.Fatalf("operator note at index %d directly followed by a user message: %s -> %s", i, hist[i], hist[i+1])
		}
	}
}

// Review round 1, finding 1b: a thread whose last PERSISTED message is an
// operator note (a crash between persisting the note and the assistant
// reply meant to follow it) must be repaired with a bridge assistant
// message before the new user message, not left to 400 on the next request.
func TestOperatorNoteAtThreadEndGetsBridgeRepair(t *testing.T) {
	st := assistanttest.NewStore()
	userRaw, _ := json.Marshal(map[string]any{"role": "user", "text": "a"})
	toolRaw, _ := json.Marshal(map[string]any{"role": "tool", "results": []assistant.ToolResult{{CallID: "c1", Name: "search_docs", Content: "hit"}}})
	noteRaw, _ := json.Marshal(map[string]any{"role": "operator", "text": "orphaned note"})
	_ = st.AppendMessage(context.Background(), assistant.StoredMessage{ThreadID: "t", Seq: 0, Role: "user", Raw: userRaw, Display: []assistant.Event{{Type: "user", Text: "a"}}})
	_ = st.AppendMessage(context.Background(), assistant.StoredMessage{ThreadID: "t", Seq: 1, Role: "tool", Raw: toolRaw})
	_ = st.AppendMessage(context.Background(), assistant.StoredMessage{ThreadID: "t", Seq: 2, Role: "operator", Raw: noteRaw})
	p := &assistanttest.Provider{Replies: []assistant.ProviderReply{{Text: "ok", Stop: assistant.StopEnd}}}
	_, emit := collect()
	if err := newLoop(p, st, &diagAPI{}).RunTurn(context.Background(), assistant.TurnInput{Scope: scope, ThreadID: "t", UserText: "again", BudgetMicros: 1_000_000}, emit); err != nil {
		t.Fatal(err)
	}
	hist := p.Requests[0].History
	if len(hist) != 5 {
		t.Fatalf("history = %s, want 5 messages: user, tool, operator, bridge assistant, new user", hist)
	}
	var bridge struct {
		Role string `json:"role"`
		Text string `json:"text"`
	}
	_ = json.Unmarshal(hist[3], &bridge)
	if bridge.Role != "assistant" || !strings.Contains(bridge.Text, "interrupted") {
		t.Fatalf("hist[3] = %s, want the bridge assistant message", hist[3])
	}
	var newUser struct {
		Role string `json:"role"`
	}
	_ = json.Unmarshal(hist[4], &newUser)
	if newUser.Role != "user" {
		t.Fatalf("hist[4] = %s, want the new user message", hist[4])
	}
}

// Review round 1, finding 5: provider error escalates and charges nothing.
func TestProviderErrorEscalatesAndChargesNothing(t *testing.T) {
	p := &assistanttest.Provider{Err: fmt.Errorf("boom")}
	st := assistanttest.NewStore()
	ev, emit := collect()
	if err := newLoop(p, st, &diagAPI{}).RunTurn(context.Background(), assistant.TurnInput{Scope: scope, ThreadID: "t", UserText: "hi", BudgetMicros: 1_000_000}, emit); err != nil {
		t.Fatal(err)
	}
	if st.Spent["acc"] != 0 {
		t.Fatalf("spent = %d, want 0", st.Spent["acc"])
	}
	var escalated bool
	for _, e := range *ev {
		if e.Type == "escalation" && e.Reason == assistant.EscalateProviderError {
			escalated = true
		}
	}
	if !escalated {
		t.Fatalf("events = %+v, want a provider_error escalation", *ev)
	}
	last := (*ev)[len(*ev)-1]
	if last.Type != "done" {
		t.Fatalf("last event = %+v, want done", last)
	}
}

// Review round 1, finding 5 (covers ruling 3): a budget that runs out from
// the FIRST call's own charge must stop the turn before the second Complete
// call, using a fresh store read rather than a stale local total.
func TestBudgetExhaustedMidTurnStopsSecondCall(t *testing.T) {
	p := &assistanttest.Provider{Replies: []assistant.ProviderReply{
		{ToolCalls: []assistant.ToolCall{{ID: "c1", Name: "search_docs", Input: json.RawMessage(`{"query":"wake"}`)}}, Stop: assistant.StopToolUse, Usage: assistant.Usage{InputTokens: 1_000_000, OutputTokens: 1}},
		{Text: "should not be reached", Stop: assistant.StopEnd},
	}}
	st := assistanttest.NewStore()
	ev, emit := collect()
	if err := newLoop(p, st, &diagAPI{}).RunTurn(context.Background(), assistant.TurnInput{Scope: scope, ThreadID: "t", UserText: "x", BudgetMicros: 500_000}, emit); err != nil {
		t.Fatal(err)
	}
	if len(p.Requests) != 1 {
		t.Fatalf("model called %d times, want 1 (budget exhausted before the second call)", len(p.Requests))
	}
	var escalated bool
	for _, e := range *ev {
		if e.Type == "escalation" && e.Reason == assistant.EscalateBudget {
			escalated = true
		}
	}
	if !escalated {
		t.Fatalf("events = %+v, want a budget escalation", *ev)
	}
}

// Review round 1, finding 5: list_diagnostics (not just run_diagnostic) must
// also escalate by code when its newest entry was not measured.
func TestListDiagnosticsUnmeasuredEscalates(t *testing.T) {
	api := &diagAPI{listDiag: &pb.ListServerDiagnosticsResponse{Diagnostics: []*pb.Diagnostic{{PlatformAbsent: "node did not answer"}}}}
	p := &assistanttest.Provider{Replies: []assistant.ProviderReply{
		{ToolCalls: []assistant.ToolCall{{ID: "c1", Name: "list_diagnostics", Input: json.RawMessage(`{}`)}}, Stop: assistant.StopToolUse},
		{Text: "Everything looks fine on our side.", Stop: assistant.StopEnd},
	}}
	ev, emit := collect()
	_ = newLoop(p, assistanttest.NewStore(), api).RunTurn(context.Background(), assistant.TurnInput{Scope: scope, ThreadID: "t", UserText: "why lag", BudgetMicros: 1_000_000}, emit)
	var escalated bool
	for _, e := range *ev {
		if e.Type == "escalation" && e.Reason == assistant.EscalatePlatformUnmeasured {
			escalated = true
		}
	}
	if !escalated {
		t.Fatalf("no platform_unmeasured escalation in %+v", *ev)
	}
}

// Review round 1, finding 5: a second, ordinary turn on an already-completed
// healthy thread (last message a finished assistant reply, no dangling
// tool_call) must not trigger the dangling-tool-use repair.
func TestSecondTurnOnHealthyThreadSkipsRepair(t *testing.T) {
	st := assistanttest.NewStore()
	userRaw, _ := json.Marshal(map[string]any{"role": "user", "text": "a"})
	asstRaw, _ := json.Marshal(map[string]any{"role": "assistant", "text": "ok"})
	_ = st.AppendMessage(context.Background(), assistant.StoredMessage{ThreadID: "t", Seq: 0, Role: "user", Raw: userRaw, Display: []assistant.Event{{Type: "user", Text: "a"}}})
	_ = st.AppendMessage(context.Background(), assistant.StoredMessage{ThreadID: "t", Seq: 1, Role: "assistant", Raw: asstRaw, Display: []assistant.Event{{Type: "text", Text: "ok"}}})
	p := &assistanttest.Provider{Replies: []assistant.ProviderReply{{Text: "again", Stop: assistant.StopEnd}}}
	_, emit := collect()
	if err := newLoop(p, st, &diagAPI{}).RunTurn(context.Background(), assistant.TurnInput{Scope: scope, ThreadID: "t", UserText: "more", BudgetMicros: 1_000_000}, emit); err != nil {
		t.Fatal(err)
	}
	hist := p.Requests[0].History
	if len(hist) != 3 {
		t.Fatalf("history = %s, want exactly [user, assistant, new user] with no repair injected", hist)
	}
	if string(hist[0]) != string(userRaw) || string(hist[1]) != string(asstRaw) {
		t.Fatal("repair mutated or reordered existing healthy history")
	}
}

// ctxCheckingStore fails a bookkeeping write if the context handed to it is
// already cancelled/expired, so it can tell a genuine context.WithoutCancel
// from a plain pass-through of the turn's ctx.
type ctxCheckingStore struct {
	*assistanttest.Store
}

func (s *ctxCheckingStore) AppendMessage(ctx context.Context, m assistant.StoredMessage) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return s.Store.AppendMessage(ctx, m)
}

func (s *ctxCheckingStore) AddUsage(ctx context.Context, acc string, u assistant.Usage, cost int64, turns int32) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return s.Store.AddUsage(ctx, acc, u, cost, turns)
}

// cancelAfterComplete cancels the turn's own context right after a reply
// arrives, simulating a client disconnect between the model answering and
// the loop finishing its bookkeeping for that round.
type cancelAfterComplete struct {
	*assistanttest.Provider
	cancel context.CancelFunc
}

func (p *cancelAfterComplete) Complete(ctx context.Context, req assistant.ProviderRequest) (assistant.ProviderReply, error) {
	r, err := p.Provider.Complete(ctx, req)
	p.cancel()
	return r, err
}

// Review round 1, finding 4: AddUsage and AppendMessage for a round whose
// reply already arrived must survive the turn's ctx cancelling right after —
// they must run on a context.WithoutCancel, not the (now-cancelled) ctx.
func TestBookkeepingSurvivesContextCancelAfterReply(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	fp := &assistanttest.Provider{Replies: []assistant.ProviderReply{{Text: "ok", Stop: assistant.StopEnd, Usage: assistant.Usage{InputTokens: 10, OutputTokens: 1}}}}
	p := &cancelAfterComplete{Provider: fp, cancel: cancel}
	st := &ctxCheckingStore{Store: assistanttest.NewStore()}
	l := &assistant.Loop{Provider: p, Tools: assistant.NewRegistry(&diagAPI{}, assistant.ReadTools()...), Store: st,
		Prices: prices, System: assistant.SystemPrompt, MaxToolCalls: 25}
	_, emit := collect()
	if err := l.RunTurn(ctx, assistant.TurnInput{Scope: scope, ThreadID: "t", UserText: "hi", BudgetMicros: 1_000_000}, emit); err != nil {
		t.Fatal(err)
	}
	if st.Spent["acc"] == 0 {
		t.Fatal("the charge for this round was lost when ctx cancelled right after Complete returned")
	}
	msgs, _ := st.ListMessages(context.Background(), "t")
	if len(msgs) == 0 || msgs[len(msgs)-1].Role != "assistant" {
		t.Fatalf("the assistant reply was lost when ctx cancelled right after Complete returned: %+v", msgs)
	}
}

// tinyProvider is a minimal Provider double for fix round 1, finding 2:
// unlike assistanttest.Provider it does not synthesize a Message when the
// script leaves it nil, so a test can assert the loop's handling of a real
// empty-content reply (a refusal before output, or the documented empty
// end_turn after tool results — sr.md "Empty responses with end_turn").
type tinyProvider struct {
	replies []assistant.ProviderReply
}

func (p *tinyProvider) Name() string  { return "tiny" }
func (p *tinyProvider) Model() string { return "fake-model" }

func (p *tinyProvider) Complete(context.Context, assistant.ProviderRequest) (assistant.ProviderReply, error) {
	if len(p.replies) == 0 {
		return assistant.ProviderReply{}, fmt.Errorf("tinyProvider: script exhausted")
	}
	r := p.replies[0]
	p.replies = p.replies[1:]
	return r, nil
}

func (p *tinyProvider) UserText(text string) (json.RawMessage, error) {
	return json.Marshal(map[string]any{"role": "user", "text": text})
}

func (p *tinyProvider) AssistantText(text string) (json.RawMessage, error) {
	return json.Marshal(map[string]any{"role": "assistant", "text": text})
}

func (p *tinyProvider) ToolResults(results []assistant.ToolResult, note string) ([]json.RawMessage, error) {
	b, err := json.Marshal(map[string]any{"role": "tool", "results": results})
	if err != nil {
		return nil, err
	}
	out := []json.RawMessage{b}
	if note != "" {
		n, _ := json.Marshal(map[string]any{"role": "operator", "text": note})
		out = append(out, n)
	}
	return out, nil
}

// Fix round 1, finding 2: a provider reply with a nil Message (the
// adapter's real shape for an empty-content response — refusal before
// output, or empty end_turn) must not be appended: persisting
// {"content":[],...} would 400 the next request that echoes it back.
func TestNilMessageReplyIsNotAppended(t *testing.T) {
	p := &tinyProvider{replies: []assistant.ProviderReply{{Message: nil, Stop: assistant.StopRefusal, Model: "fake-model"}}}
	st := assistanttest.NewStore()
	ev, emit := collect()
	if err := newLoop(p, st, &diagAPI{}).RunTurn(context.Background(), assistant.TurnInput{Scope: scope, ThreadID: "t", UserText: "hi", BudgetMicros: 1_000_000}, emit); err != nil {
		t.Fatal(err)
	}
	msgs, _ := st.ListMessages(context.Background(), "t")
	for _, m := range msgs {
		if m.Role == "assistant" {
			t.Fatalf("an assistant message was appended for a nil-Message reply: %+v", msgs)
		}
	}
	var escalated bool
	for _, e := range *ev {
		if e.Type == "escalation" && e.Reason == assistant.EscalateRefusal {
			escalated = true
		}
	}
	if !escalated {
		t.Fatalf("no refusal escalation in %+v", *ev)
	}

	// A following turn on the same thread must not choke replaying an
	// empty assistant entry, because there is none: history is just the
	// one persisted user message.
	if err := newLoop(&tinyProvider{replies: []assistant.ProviderReply{{Message: nil, Stop: assistant.StopRefusal, Model: "fake-model"}}}, st, &diagAPI{}).
		RunTurn(context.Background(), assistant.TurnInput{Scope: scope, ThreadID: "t", UserText: "again", BudgetMicros: 1_000_000}, emit); err != nil {
		t.Fatal(err)
	}
	msgs, _ = st.ListMessages(context.Background(), "t")
	for _, m := range msgs {
		if m.Role == "assistant" {
			t.Fatalf("an assistant message was appended across turns for a nil-Message reply: %+v", msgs)
		}
	}
}

// Fix round 1, finding 3: clear_at "next_user_message" clears a
// system-channel note as soon as any later user message exists — and a
// user message carrying only tool_result blocks counts (mcs.md,
// "Turn-scoped system messages"). So a note attached only on the round it
// was detected would already be cleared by the time the model gets around
// to answering, if it calls another tool first. The loop must resend it on
// every later round of the same turn.
func TestPlatformNoteReattachedAcrossToolRounds(t *testing.T) {
	api := &diagAPI{diag: &pb.Diagnostic{PlatformAbsent: "node did not answer"}}
	p := &assistanttest.Provider{Replies: []assistant.ProviderReply{
		{ToolCalls: []assistant.ToolCall{{ID: "c1", Name: "run_diagnostic", Input: json.RawMessage(`{}`)}}, Stop: assistant.StopToolUse},
		{ToolCalls: []assistant.ToolCall{{ID: "c2", Name: "search_docs", Input: json.RawMessage(`{"query":"wake"}`)}}, Stop: assistant.StopToolUse},
		{Text: "Here is what I found.", Stop: assistant.StopEnd},
	}}
	st := assistanttest.NewStore()
	_, emit := collect()
	if err := newLoop(p, st, api).RunTurn(context.Background(), assistant.TurnInput{Scope: scope, ThreadID: "t", UserText: "why lag", BudgetMicros: 1_000_000}, emit); err != nil {
		t.Fatal(err)
	}
	if len(p.Requests) != 3 {
		t.Fatalf("model calls = %d, want 3", len(p.Requests))
	}
	// The third request's history tail is the second round's ToolResults
	// message — a plain tool_result-only round that found nothing new to
	// flag. Without re-attaching, clear_at would already have cleared the
	// first round's note by here.
	hist := p.Requests[2].History
	if !strings.Contains(string(hist[len(hist)-1]), "cannot be ruled out") {
		t.Fatalf("platform note missing from round-3 history tail: %s", hist[len(hist)-1])
	}
}

// Fix round 1, finding 3: when a round both is the one that first hits the
// tool-call cap AND still carries a live platform-unmeasured note, its
// operator note must contain both texts, joined.
func TestPlatformAndCapNotesCombineInOneRound(t *testing.T) {
	api := &diagAPI{diag: &pb.Diagnostic{PlatformAbsent: "node did not answer"}}
	p := &assistanttest.Provider{Replies: []assistant.ProviderReply{
		{ToolCalls: []assistant.ToolCall{{ID: "c1", Name: "run_diagnostic", Input: json.RawMessage(`{}`)}}, Stop: assistant.StopToolUse},
		{ToolCalls: []assistant.ToolCall{{ID: "c2", Name: "search_docs", Input: json.RawMessage(`{"query":"wake"}`)}}, Stop: assistant.StopToolUse},
		{Text: "wrap up", Stop: assistant.StopEnd},
	}}
	st := assistanttest.NewStore()
	_, emit := collect()
	l := newLoop(p, st, api)
	l.MaxToolCalls = 1
	if err := l.RunTurn(context.Background(), assistant.TurnInput{Scope: scope, ThreadID: "t", UserText: "why lag", BudgetMicros: 1_000_000}, emit); err != nil {
		t.Fatal(err)
	}
	// Round 1's single call already used up MaxToolCalls=1, so round 2 is
	// the round that first hits the cap — while round 1's platform note is
	// still live.
	hist := p.Requests[2].History
	tail := string(hist[len(hist)-1])
	if !strings.Contains(tail, "cannot be ruled out") {
		t.Fatalf("round-2 note missing platform text: %s", tail)
	}
	if !strings.Contains(tail, "tool-call limit for this turn has been reached") {
		t.Fatalf("round-2 note missing cap text: %s", tail)
	}
}

// MonthCost fails on a cancelled ctx too (final review M4): the spend read
// after a reply arrived feeds that reply's own done event and must use the
// same WithoutCancel context as the rest of the round's bookkeeping.
func (s *ctxCheckingStore) MonthCost(ctx context.Context, acc string) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	return s.Store.MonthCost(ctx, acc)
}

// Final review M5: a tool_use stop with zero tool calls must end the turn
// like an end stop — never persist an empty tool-results message (which the
// next request would replay) and never make another model call.
func TestToolUseStopWithoutCallsEndsTheTurn(t *testing.T) {
	p := &assistanttest.Provider{Replies: []assistant.ProviderReply{{Text: "Checked.", Stop: assistant.StopToolUse}}}
	st := assistanttest.NewStore()
	ev, emit := collect()
	if err := newLoop(p, st, &diagAPI{}).RunTurn(context.Background(), assistant.TurnInput{Scope: scope, ThreadID: "t", UserText: "hi", BudgetMicros: 1_000_000}, emit); err != nil {
		t.Fatal(err)
	}
	if len(p.Requests) != 1 {
		t.Fatalf("model calls = %d, want 1", len(p.Requests))
	}
	msgs, _ := st.ListMessages(context.Background(), "t")
	for _, m := range msgs {
		if m.Role == "tool" {
			t.Fatalf("an empty tool-results message was persisted: %+v", msgs)
		}
	}
	for _, e := range *ev {
		if e.Type == "escalation" {
			t.Fatalf("unexpected escalation: %+v", e)
		}
	}
	if last := (*ev)[len(*ev)-1]; last.Type != "done" || last.BudgetLeftPct == nil {
		t.Fatalf("last event = %+v, want done with budget", last)
	}
}
