// Package assistant is the in-panel AI assistant (ADR-0099): a provider-
// agnostic loop whose tools are bound to the signed session's
// (account, user, server) and call the same *api.Service methods the panel
// does. S1 reads; S2 (writes.go) changes the server inside a whitelist,
// journaled for undo.
package assistant

import (
	"context"
	"encoding/json"
)

// Scope is who acts on what. Fixed at the loop's entry from the signed panel
// session; no tool schema carries these, so the model can never name others.
type Scope struct {
	AccountID string
	UserID    string
	ServerID  string
}

type ToolSpec struct {
	Name        string
	Description string
	Properties  map[string]any
	Required    []string
}

type ToolCall struct {
	ID    string
	Name  string
	Input json.RawMessage
}

// ToolResult.Content is exactly what the model reads and exactly what the
// panel's "Measured by" drawer shows — one string, so the two can't diverge.
type ToolResult struct {
	CallID  string
	Name    string
	Content string
	IsError bool
}

type Usage struct {
	InputTokens      int64
	OutputTokens     int64
	CacheWriteTokens int64
	CacheReadTokens  int64
}

type StopKind string

const (
	StopEnd       StopKind = "end"
	StopToolUse   StopKind = "tool_use"
	StopRefusal   StopKind = "refusal"
	StopMaxTokens StopKind = "max_tokens"
)

// ProviderRequest.History is provider-native JSON, one element per message,
// replayed byte-for-byte: Opus 5.5 binds thinking blocks to the prefix, so an
// edited history is a 400 (spec §4).
type ProviderRequest struct {
	System  string
	Tools   []ToolSpec
	History []json.RawMessage
}

type ProviderReply struct {
	Message   json.RawMessage // assistant message to append verbatim
	Text      string
	ToolCalls []ToolCall
	Stop      StopKind
	Usage     Usage
	Model     string // model that actually served (a fallback may differ)
}

type Provider interface {
	Name() string
	Model() string
	Complete(ctx context.Context, req ProviderRequest) (ProviderReply, error)
	UserText(text string) (json.RawMessage, error)
	// AssistantText builds a plain assistant message. The loop uses it only
	// for its defensive bridge repair (review round 1, finding 1b): a thread
	// must never end on a mid-conversation operator note with no assistant
	// turn after it, or the provider 400s the next request's user message.
	AssistantText(text string) (json.RawMessage, error)
	// ToolResults builds the message(s) that answer every tool call of the
	// previous reply. A non-empty operatorNote travels on the operator channel
	// where the model has one (mid-conversation system message) and as a
	// labelled text block in the same user message where it does not.
	ToolResults(results []ToolResult, operatorNote string) ([]json.RawMessage, error)
}

// Escalation reasons the LOOP raises by code (spec §6). A model suggesting a
// human is prose, not one of these.
const (
	EscalateBudget             = "budget_exhausted"
	EscalateRefusal            = "refusal"
	EscalateProviderError      = "provider_error"
	EscalatePlatformUnmeasured = "platform_unmeasured"
	// EscalatePlatformBudget: every account together reached the platform's
	// monthly cap — the owner's own budget may still have room.
	EscalatePlatformBudget = "platform_budget_exhausted"
)

// Event is one SSE frame to the panel and one element of a message's stored
// display list.
type Event struct {
	Type            string          `json:"type"` // user | status | text | tool_call | tool_result | action | escalation | error | done
	Text            string          `json:"text,omitempty"`
	Tool            string          `json:"tool,omitempty"`
	CallID          string          `json:"callId,omitempty"`
	Input           json.RawMessage `json:"input,omitempty"`
	Result          string          `json:"result,omitempty"`
	IsError         bool            `json:"isError,omitempty"`
	Reason          string          `json:"reason,omitempty"`
	BudgetLeftPct   *int            `json:"budgetLeftPct,omitempty"`
	UntracedNumbers []string        `json:"untracedNumbers,omitempty"`
	// action events (S2): one write the assistant made or proposed. Status is
	// its state when the event was written; GET /thread returns the current
	// one, which the panel prefers.
	ActionID string `json:"actionId,omitempty"`
	TurnID   string `json:"turnId,omitempty"`
	Status   string `json:"status,omitempty"`
	Diff     string `json:"diff,omitempty"`
}
