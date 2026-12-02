package assistant

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/anthropics/anthropic-sdk-go"
	"github.com/anthropics/anthropic-sdk-go/option"
)

// operatorChannel: models with mid-conversation system messages (the
// operator channel that is not confused with text from logs). Sonnet 5 has
// none — whats-new-opus-5-5 / pricing docs, opened 2026-09-22.
var operatorChannel = map[string]bool{"claude-opus-5-5": true, "claude-opus-5": true, "claude-fable-5-1": true}

func SupportsOperatorChannel(model string) bool { return operatorChannel[model] }

type Anthropic struct {
	client    anthropic.Client
	model     string
	effort    string
	maxTokens int64
}

var _ Provider = (*Anthropic)(nil)

func NewAnthropic(apiKey, baseURL, model, effort string, maxTokens int64) *Anthropic {
	opts := []option.RequestOption{option.WithAPIKey(apiKey)}
	if baseURL != "" {
		opts = append(opts, option.WithBaseURL(baseURL))
	}
	return &Anthropic{client: anthropic.NewClient(opts...), model: model, effort: effort, maxTokens: maxTokens}
}

func (a *Anthropic) Name() string  { return "anthropic" }
func (a *Anthropic) Model() string { return a.model }

// schemaKeysStrictRejects are JSON Schema keywords strict tool use (and
// structured outputs, which share the same validator) do not support —
// so.md "JSON Schema limitations" / "Not supported": "Numerical constraints
// (such as minimum, maximum, multipleOf)", "String constraints (minLength,
// maxLength)", "Array constraints beyond minItems of 0 or 1". Sending one
// 400s the request, so review round 1 finding 1 (Critical): every one of
// our tools with a numeric field (get_tick_history's hours, get_logs's
// lines) tripped this on every real call.
var schemaKeysStrictRejects = map[string]bool{
	"minimum": true, "maximum": true, "exclusiveMinimum": true, "exclusiveMaximum": true,
	"multipleOf": true, "minLength": true, "maxLength": true, "maxItems": true,
}

// MaxStrictTools is the API's per-request cap on strict tools (400 above it).
const MaxStrictTools = 20

// strictSchema returns a deep copy of a tool's input-schema properties with
// every keyword strict tool use rejects stripped, recursively into nested
// objects and arrays (a "items"/"properties"/"anyOf" schema can nest
// arbitrarily). It never mutates props: the registry's specs are shared and
// reused across requests and tests.
func strictSchema(props map[string]any) map[string]any {
	out, _ := stripUnsupportedSchemaKeywords(props).(map[string]any)
	return out
}

func stripUnsupportedSchemaKeywords(v any) any {
	switch t := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, val := range t {
			if schemaKeysStrictRejects[k] {
				continue
			}
			// minItems is supported, but only 0 or 1 (so.md); anything
			// higher is the same unsupported "array constraint" class.
			if k == "minItems" {
				if n, ok := schemaNumber(val); ok && n > 1 {
					continue
				}
			}
			out[k] = stripUnsupportedSchemaKeywords(val)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, val := range t {
			out[i] = stripUnsupportedSchemaKeywords(val)
		}
		return out
	default:
		return v
	}
}

func schemaNumber(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	}
	return 0, false
}

func (a *Anthropic) Complete(ctx context.Context, req ProviderRequest) (ProviderReply, error) {
	msgs := make([]anthropic.BetaMessageParam, 0, len(req.History))
	for _, raw := range req.History {
		var m anthropic.BetaMessageParam
		if err := json.Unmarshal(raw, &m); err != nil {
			return ProviderReply{}, err
		}
		msgs = append(msgs, m)
	}
	tools := make([]anthropic.BetaToolUnionParam, 0, len(req.Tools))
	for _, t := range req.Tools {
		tp := anthropic.BetaToolParam{
			Name:        t.Name,
			Description: anthropic.String(t.Description),
			InputSchema: anthropic.BetaToolInputSchemaParam{Properties: strictSchema(t.Properties), Required: t.Required,
				ExtraFields: map[string]any{"additionalProperties": false}},
			// Strict only where there is input to validate: the API caps strict
			// tools at 20 per request (400 "Too many strict tools (21)", live
			// stand 2026-09-24, S2), and strict does nothing for an empty schema.
			Strict: anthropic.Bool(len(t.Properties) > 0),
		}
		tools = append(tools, anthropic.BetaToolUnionParam{OfTool: &tp})
	}
	params := anthropic.BetaMessageNewParams{
		Model:     anthropic.Model(a.model),
		MaxTokens: a.maxTokens,
		Messages:  msgs,
		Tools:     tools,
		Betas: []anthropic.AnthropicBeta{
			anthropic.AnthropicBetaServerSideFallback2026_07_01,
			// Operator-note system messages (ToolResults, below) carry
			// clear_at so a note doesn't outlive the turn it was written
			// for; the beta header is required for the server to accept
			// clear_at at all, so every request carries it, not just the
			// ones that currently hold an operator note.
			anthropic.AnthropicBetaMidConversationSystemClearAt2026_08_21,
		},
		Fallbacks: anthropic.BetaFallbacksParamOfDefault(),
		// Top-level cache control: the server puts the marker on the last
		// cacheable block of this request (SDK doc on the field), so each
		// tool round reads the thread so far from cache instead of paying
		// the full input rate for it again. The system breakpoint below
		// stays: it keeps tools+system warm across threads.
		CacheControl: anthropic.NewBetaCacheControlEphemeralParam(),
	}
	if req.System != "" {
		params.System = []anthropic.BetaTextBlockParam{{Text: req.System, CacheControl: anthropic.NewBetaCacheControlEphemeralParam()}}
	}
	// Long threads: the server clears old tool results instead of us editing
	// the history (an edited prefix is a 400 on Opus 5.5 — spec §4).
	params.Betas = append(params.Betas, anthropic.AnthropicBetaContextManagement2025_06_27)
	params.ContextManagement = anthropic.BetaContextManagementConfigParam{
		Edits: []anthropic.BetaContextManagementConfigEditUnionParam{
			{OfClearToolUses20250919: &anthropic.BetaClearToolUses20250919EditParam{}},
		},
	}
	// A replayed thinking block is valid only under the exact system prompt,
	// tool list and history it was produced with. openThread keeps a thread
	// while provider and model match, so a deploy that edits SystemPrompt or a
	// tool description, or flips `writes`, changes that prefix under every
	// open thread. Accounts created on or after 2026-08-31 enforce the check
	// by default ("error": a 400 on every turn until the owner starts a new
	// thread); older ones opt in by sending block_binding. Either way, drop
	// the stale blocks instead of failing. Measured 2026-09-28 from dev-dedic
	// with our key: without block_binding an edited system prompt is accepted
	// (the account is not enforced by default); with "error" the same request
	// is a 400 ("bound to a different conversation"); with "drop_block" it is a
	// 200 with input_transformations thinking_dropped. So sending the field at
	// all opts us in, and drop_block is the only safe value. claude-opus-5 (the
	// fallback target) accepts this thinking object and both beta headers.
	params.Betas = append(params.Betas, anthropic.AnthropicBetaThinkingBindingControls2026_08_01)
	// Opus 5.5 returns its notes between tool calls as thinking blocks, empty
	// under the default display; "updates" fills them in (see Complete below)
	// so the drawer is not silent through a long tool round.
	params.Betas = append(params.Betas, anthropic.AnthropicBetaThinkingDisplayUpdates2026_08_18)
	params.Thinking = anthropic.BetaThinkingConfigParamUnion{OfAdaptive: &anthropic.BetaThinkingConfigAdaptiveParam{
		Display:      anthropic.BetaThinkingConfigAdaptiveDisplayUpdates,
		BlockBinding: anthropic.BetaThinkingBlockBindingParam{PrefixMismatchBehavior: anthropic.BetaThinkingPrefixMismatchBehaviorDropBlock},
	}}
	if a.effort != "" {
		params.OutputConfig = anthropic.BetaOutputConfigParam{Effort: anthropic.BetaOutputConfigEffort(a.effort)}
	}
	resp, err := a.client.Beta.Messages.New(ctx, params)
	if err != nil {
		return ProviderReply{}, err
	}
	out := ProviderReply{Model: string(resp.Model)}
	switch resp.StopReason {
	case anthropic.BetaStopReasonToolUse:
		out.Stop = StopToolUse
	case anthropic.BetaStopReasonRefusal:
		out.Stop = StopRefusal
	case anthropic.BetaStopReasonMaxTokens:
		out.Stop = StopMaxTokens
	default:
		out.Stop = StopEnd
	}

	// Fix round 1, finding 2: an empty-content reply — a refusal before any
	// output (rf.md: `"content": []` on a declined request) or the
	// documented empty end_turn after tool results (sr.md, "Empty
	// responses with end_turn": "exactly 2-3 tokens with no content") —
	// must not be replayed as a stored {"content":[],"role":"assistant"}
	// message. Message stays nil; the loop (loop.go) treats a nil Message
	// as nothing to append.
	if len(resp.Content) > 0 {
		msg, err := json.Marshal(resp.ToParam())
		if err != nil {
			return ProviderReply{}, err
		}
		out.Message = msg
		var text []string
		for _, b := range resp.Content {
			switch v := b.AsAny().(type) {
			case anthropic.BetaTextBlock:
				text = append(text, v.Text)
			case anthropic.BetaThinkingBlock:
				// display "updates": the model's notes between tool calls
				// (what it found, what it checks next) arrive here, not as
				// text; the reasoning itself stays hidden (empty string).
				if v.Thinking != "" {
					text = append(text, v.Thinking)
				}
			case anthropic.BetaToolUseBlock:
				out.ToolCalls = append(out.ToolCalls, ToolCall{ID: v.ID, Name: v.Name, Input: json.RawMessage(v.JSON.Input.Raw())})
			}
		}
		out.Text = strings.Join(text, "\n")
	}

	// Fix round 1, finding 4: usage/billing.
	switch {
	case out.Stop == StopRefusal && len(resp.Content) == 0:
		// rf.md "How refusals are billed": a refusal that arrives before
		// any output is not billed — usage carries token counts but they
		// are not charged. rf.md "Non-streaming responses": on our
		// non-streaming path, a decline (even one that happened mid-output
		// on a declined earlier attempt) presents the same way — content
		// empty, no partial text — so this is the only shape a refusal
		// reaches Complete in.
		out.Usage = Usage{}
	case hasFallbackIteration(resp.Usage.Iterations):
		// Fix round 2: Usage.Iterations is api:"required" (SDK
		// betamessage.go:10791) and an ORDINARY reply — no fallback, no
		// decline — still carries one entry,
		// iterations:[{"type":"message",...}], matching the top-level
		// usage exactly (SDK's own fixture, betamessageutil_test.go:306).
		// len(Iterations) > 0 is therefore true on every reply, not just a
		// fallback one; taking the summed path unconditionally zeroed
		// Model and mis-priced every normal call. Only a "fallback_message"
		// entry means a fallback chain actually ran (rf.md
		// "usage.iterations": "the model that served the turn appears as a
		// fallback_message entry"; that never appears on a plain reply).
		//
		// rf.md "Billing and rate limits" / "usage.iterations": the
		// top-level usage counts only the attempt that produced the
		// returned message. An earlier declined attempt in the same
		// fallback chain that itself produced output before declining is
		// billed too (rf.md: "every attempt that produced output... is
		// billed") but would otherwise be silently dropped since it never
		// reaches the top-level usage field. Sum every billed attempt
		// instead. The sum can span more than one model's rate, so refuse
		// to pick one: Model stays "" and the loop's price() (loop.go)
		// charges the most expensive configured price rather than
		// under-count.
		out.Usage = sumBilledIterations(resp.Usage.Iterations)
		out.Model = ""
	default:
		out.Usage = Usage{InputTokens: resp.Usage.InputTokens, OutputTokens: resp.Usage.OutputTokens,
			CacheWriteTokens: resp.Usage.CacheCreationInputTokens, CacheReadTokens: resp.Usage.CacheReadInputTokens}
	}
	return out, nil
}

// hasFallbackIteration reports whether a fallback chain actually ran: a
// plain reply's Iterations always has exactly one "message" entry mirroring
// the top-level usage (fix round 2 — see the comment at the call site), so
// only a "fallback_message" entry (rf.md: "the model that served the turn
// appears as a fallback_message entry") is a reliable signal that more than
// one attempt happened.
func hasFallbackIteration(iters anthropic.BetaIterationsUsage) bool {
	for _, it := range iters {
		if it.Type == "fallback_message" {
			return true
		}
	}
	return false
}

// sumBilledIterations sums every billed per-attempt entry of
// usage.iterations (rf.md "Billing and rate limits"): an attempt that
// declined before producing any output is not billed at all, so an entry
// with zero output tokens is skipped entirely (input tokens included).
// "compaction" and "advisor_message" entries are a different feature's
// bookkeeping, not a model-attempt billing record (rf.md: a compaction
// entry's tokens are "not included in the top-level usage fields" either),
// so only "message" (a declined attempt) and "fallback_message" (the
// attempt that served, or the last hop of an all-declined chain) count.
func sumBilledIterations(iters anthropic.BetaIterationsUsage) Usage {
	var u Usage
	for _, it := range iters {
		if it.Type != "message" && it.Type != "fallback_message" {
			continue
		}
		if it.OutputTokens == 0 {
			continue
		}
		u.InputTokens += it.InputTokens
		u.OutputTokens += it.OutputTokens
		u.CacheWriteTokens += it.CacheCreationInputTokens
		u.CacheReadTokens += it.CacheReadInputTokens
	}
	return u
}

func (a *Anthropic) UserText(text string) (json.RawMessage, error) {
	return json.Marshal(anthropic.NewBetaUserMessage(anthropic.NewBetaTextBlock(text)))
}

// AssistantText builds a plain assistant message for the loop's defensive
// bridge repair (types.go: a thread must never end on a mid-conversation
// operator note with no assistant turn after it). The SDK has no
// NewBetaAssistantMessage helper, so the message is built directly.
func (a *Anthropic) AssistantText(text string) (json.RawMessage, error) {
	return json.Marshal(anthropic.BetaMessageParam{
		Role:    anthropic.BetaMessageParamRoleAssistant,
		Content: []anthropic.BetaContentBlockParamUnion{anthropic.NewBetaTextBlock(text)},
	})
}

func (a *Anthropic) ToolResults(results []ToolResult, note string) ([]json.RawMessage, error) {
	blocks := make([]anthropic.BetaContentBlockParamUnion, 0, len(results)+1)
	for _, r := range results {
		blocks = append(blocks, anthropic.NewBetaToolResultBlock(r.CallID, r.Content, r.IsError))
	}
	if note != "" && !SupportsOperatorChannel(a.model) {
		blocks = append(blocks, anthropic.NewBetaTextBlock("[operator note] "+note))
	}
	first, err := json.Marshal(anthropic.NewBetaUserMessage(blocks...))
	if err != nil {
		return nil, err
	}
	out := []json.RawMessage{first}
	if note != "" && SupportsOperatorChannel(a.model) {
		// Turn-scoped: cleared once a later role:"user" message exists in
		// messages (carry.md #2) — and mcs.md is explicit that "a user
		// message that carries only tool_result blocks counts as a user
		// message here", i.e. this exact kind of message. So a note is
		// only visible to the model for the one request immediately after
		// it; a caller that wants it seen again after another tool round
		// must send a fresh copy (loop.go, fix round 1 finding 3, re-sends
		// the platform-unmeasured note on every later ToolResults call of
		// the turn instead of relying on one copy surviving). Fallback
		// caveat: with fallbacks:"default" a refused request may be
		// re-served by a model without the operator channel; if history
		// holds a system entry that fallback call can itself fail, and the
		// loop treats that as a refusal/escalation. The next request still
		// targets the configured model.
		sysMsg := anthropic.NewBetaSystemMessage(anthropic.BetaSystemMessageOutputConfigParam{}, anthropic.NewBetaTextBlock(note))
		sysMsg.ClearAt = anthropic.BetaMessageParamClearAtNextUserMessage
		sys, err := json.Marshal(sysMsg)
		if err != nil {
			return nil, err
		}
		out = append(out, sys)
	}
	return out, nil
}
