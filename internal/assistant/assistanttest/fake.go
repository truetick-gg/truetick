// Package assistanttest holds deterministic doubles for the assistant loop:
// a scripted provider and an in-memory thread store.
package assistanttest

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"

	"mchost/internal/assistant"
)

// Provider replays Replies in order. Each request's history is recorded so a
// test can assert append-only behaviour and dangling-tool repair.
type Provider struct {
	mu       sync.Mutex
	Replies  []assistant.ProviderReply
	Err      error
	Requests []assistant.ProviderRequest
	ModelID  string
}

func (p *Provider) Name() string { return "fake" }
func (p *Provider) Model() string {
	if p.ModelID == "" {
		return "fake-model"
	}
	return p.ModelID
}

func (p *Provider) Complete(_ context.Context, req assistant.ProviderRequest) (assistant.ProviderReply, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.Requests = append(p.Requests, req)
	if p.Err != nil {
		return assistant.ProviderReply{}, p.Err
	}
	if len(p.Replies) == 0 {
		return assistant.ProviderReply{}, fmt.Errorf("fake provider: script exhausted")
	}
	r := p.Replies[0]
	p.Replies = p.Replies[1:]
	if r.Message == nil {
		b, _ := json.Marshal(map[string]any{"role": "assistant", "text": r.Text, "calls": r.ToolCalls})
		r.Message = b
	}
	if r.Model == "" {
		r.Model = p.Model()
	}
	return r, nil
}

func (p *Provider) UserText(text string) (json.RawMessage, error) {
	return json.Marshal(map[string]any{"role": "user", "text": text})
}

func (p *Provider) AssistantText(text string) (json.RawMessage, error) {
	return json.Marshal(map[string]any{"role": "assistant", "text": text})
}

func (p *Provider) ToolResults(results []assistant.ToolResult, note string) ([]json.RawMessage, error) {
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

type Store struct {
	mu       sync.Mutex
	Messages map[string][]assistant.StoredMessage
	Spent    map[string]int64
}

func NewStore() *Store {
	return &Store{Messages: map[string][]assistant.StoredMessage{}, Spent: map[string]int64{}}
}

func (s *Store) ListMessages(_ context.Context, id string) ([]assistant.StoredMessage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]assistant.StoredMessage(nil), s.Messages[id]...), nil
}

func (s *Store) AppendMessage(_ context.Context, m assistant.StoredMessage) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if int(m.Seq) != len(s.Messages[m.ThreadID]) {
		return fmt.Errorf("seq %d taken", m.Seq)
	}
	s.Messages[m.ThreadID] = append(s.Messages[m.ThreadID], m)
	return nil
}

func (s *Store) AddUsage(_ context.Context, acc string, _ assistant.Usage, cost int64, _ int32) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Spent[acc] += cost
	return nil
}

func (s *Store) MonthCost(_ context.Context, acc string) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.Spent[acc], nil
}
