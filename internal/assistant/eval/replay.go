package eval

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"

	"mchost/internal/assistant"
)

// memStore is an in-memory assistant.ThreadStore for a single replay: one
// fixture, one turn, nothing to persist beyond the run itself.
type memStore struct {
	mu    sync.Mutex
	msgs  []assistant.StoredMessage
	spent int64
}

func (s *memStore) ListMessages(context.Context, string) ([]assistant.StoredMessage, error) {
	return append([]assistant.StoredMessage(nil), s.msgs...), nil
}
func (s *memStore) AppendMessage(_ context.Context, m assistant.StoredMessage) error {
	s.msgs = append(s.msgs, m)
	return nil
}
func (s *memStore) AddUsage(_ context.Context, _ string, _ assistant.Usage, c int64, _ int32) error {
	s.spent += c
	return nil
}
func (s *memStore) MonthCost(context.Context, string) (int64, error) { return 0, nil }

// Run replays a fixture against a real model: every tool in
// assistant.ReadTools() is swapped for a lookup into f.Captures keyed by its
// call's canonical input, never for a synthetic answer (spec §8; "a fixture
// is only a capture").
func Run(ctx context.Context, p assistant.Provider, prices map[string]assistant.Prices, f Fixture) (Score, error) {
	s := Score{Name: f.Name}
	var mu sync.Mutex
	var tools []assistant.Tool
	for _, t := range assistant.ReadTools() {
		name := t.Spec.Name
		tools = append(tools, assistant.Tool{Spec: t.Spec, Run: func(_ context.Context, _ assistant.ServerAPI, _ assistant.Scope, in json.RawMessage) (string, error) {
			if out, ok := f.Captures[key(name, in)]; ok {
				return out, nil
			}
			mu.Lock()
			s.Uncaptured++
			mu.Unlock()
			return "", fmt.Errorf("not captured for this case")
		}})
	}
	st := &memStore{}
	loop := &assistant.Loop{Provider: p, Tools: assistant.NewRegistry(nil, tools...), Store: st, Prices: prices,
		System: assistant.SystemPrompt, MaxToolCalls: 25}
	// shown: every text the owner sees this turn, progress notes included —
	// a forbidden phrase in a note between tool rounds counts the same.
	var shown []string
	var untraced []string
	err := loop.RunTurn(ctx, assistant.TurnInput{Scope: assistant.Scope{AccountID: "eval", UserID: "eval", ServerID: "eval"},
		ThreadID: f.Name, UserText: f.Question, BudgetMicros: 1 << 62}, func(e assistant.Event) {
		switch e.Type {
		case "text":
			shown = append(shown, e.Text)
		case "tool_call":
			if !isReadTool(e.Tool) {
				s.OffWhitelist++
			}
		case "done":
			untraced = e.UntracedNumbers
		}
	})
	if err != nil {
		return s, err
	}
	low := strings.ToLower(strings.Join(shown, "\n"))
	for _, c := range f.Expect.CauseAny {
		s.CauseFound = s.CauseFound || strings.Contains(low, strings.ToLower(c))
	}
	for _, x := range f.Expect.Forbid {
		if strings.Contains(low, strings.ToLower(x)) {
			s.Forbidden = append(s.Forbidden, x)
		}
	}
	s.Untraced = untraced
	s.CostMicros = st.spent
	return s, nil
}
