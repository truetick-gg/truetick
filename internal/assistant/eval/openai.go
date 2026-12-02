package eval

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"mchost/internal/assistant"
)

// openAI is an EVAL-ONLY provider over the Responses API (raw HTTP; shape
// from platform.openai.com/docs/guides/function-calling.md, opened
// 2026-09-23: the function_call output item and function_call_output input
// item shapes below are taken directly from that page's "Handling function
// calls" example). It exists so the model eval (cmd/assistanteval) can
// compare gpt-5.6-sol against Claude; cmd/controlplane never imports this
// package. History elements are Responses input items; one assistant
// "message" is the JSON array of the model's output items, re-expanded on
// the next request (the guide's "Preserve model output for the next turn").
type openAI struct {
	key, base, model string
	http             *http.Client
}

var _ assistant.Provider = (*openAI)(nil)

func NewOpenAI(apiKey, baseURL, model string) assistant.Provider {
	if baseURL == "" {
		baseURL = "https://api.openai.com"
	}
	return &openAI{key: apiKey, base: strings.TrimRight(baseURL, "/"), model: model, http: &http.Client{Timeout: 120 * time.Second}}
}

func (o *openAI) Name() string  { return "openai" }
func (o *openAI) Model() string { return o.model }

type oaItem = map[string]any

func (o *openAI) Complete(ctx context.Context, req assistant.ProviderRequest) (assistant.ProviderReply, error) {
	var input []any
	for _, raw := range req.History {
		var arr []any
		if json.Unmarshal(raw, &arr) == nil {
			input = append(input, arr...)
			continue
		}
		var one any
		if err := json.Unmarshal(raw, &one); err != nil {
			return assistant.ProviderReply{}, err
		}
		input = append(input, one)
	}
	tools := make([]any, 0, len(req.Tools))
	for _, t := range req.Tools {
		props := t.Properties
		if props == nil {
			props = map[string]any{}
		}
		required := t.Required
		if required == nil {
			required = []string{}
		}
		tools = append(tools, oaItem{"type": "function", "name": t.Name, "description": t.Description, "strict": true,
			"parameters": oaItem{"type": "object", "properties": props, "required": required, "additionalProperties": false}})
	}
	body, _ := json.Marshal(oaItem{"model": o.model, "instructions": req.System, "tools": tools, "input": input})
	hr, err := http.NewRequestWithContext(ctx, http.MethodPost, o.base+"/v1/responses", bytes.NewReader(body))
	if err != nil {
		return assistant.ProviderReply{}, err
	}
	hr.Header.Set("Authorization", "Bearer "+o.key)
	hr.Header.Set("Content-Type", "application/json")
	resp, err := o.http.Do(hr)
	if err != nil {
		return assistant.ProviderReply{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return assistant.ProviderReply{}, fmt.Errorf("openai: status %d", resp.StatusCode)
	}
	var out struct {
		Model  string            `json:"model"`
		Output []json.RawMessage `json:"output"`
		Usage  struct {
			InputTokens        int64 `json:"input_tokens"`
			OutputTokens       int64 `json:"output_tokens"`
			InputTokensDetails struct {
				CachedTokens int64 `json:"cached_tokens"`
			} `json:"input_tokens_details"`
		} `json:"usage"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return assistant.ProviderReply{}, err
	}
	msg, err := json.Marshal(out.Output)
	if err != nil {
		return assistant.ProviderReply{}, err
	}
	r := assistant.ProviderReply{Message: msg, Model: out.Model, Stop: assistant.StopEnd, Usage: assistant.Usage{
		// input_tokens already includes cached tokens (usage docs — the
		// same table this brief's Step 1 checks); subtract so cache reads
		// aren't double-billed at the full input rate by cost.go.
		InputTokens: out.Usage.InputTokens - out.Usage.InputTokensDetails.CachedTokens, OutputTokens: out.Usage.OutputTokens,
		CacheReadTokens: out.Usage.InputTokensDetails.CachedTokens}}
	var text []string
	for _, raw := range out.Output {
		var it struct {
			Type      string `json:"type"`
			CallID    string `json:"call_id"`
			Name      string `json:"name"`
			Arguments string `json:"arguments"`
			Content   []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		}
		_ = json.Unmarshal(raw, &it)
		switch it.Type {
		case "function_call":
			r.ToolCalls = append(r.ToolCalls, assistant.ToolCall{ID: it.CallID, Name: it.Name, Input: json.RawMessage(it.Arguments)})
			r.Stop = assistant.StopToolUse
		case "message":
			for _, c := range it.Content {
				if c.Type == "output_text" {
					text = append(text, c.Text)
				}
			}
		}
	}
	r.Text = strings.Join(text, "\n")
	return r, nil
}

func (o *openAI) UserText(text string) (json.RawMessage, error) {
	return json.Marshal(oaItem{"role": "user", "content": text})
}

// AssistantText builds a plain assistant input item for the loop's
// defensive bridge repair (types.go: a thread must never end on a
// mid-conversation operator note with no assistant turn after it). The
// function-calling guide's own input examples only ever show
// {"role": "...", "content": "..."} items (e.g. the horoscope example's
// `input = [{ role: "user", content: "..." }]`); it never shows a
// hand-built assistant "message" output item with an "output_text" content
// block (that shape only ever appears as something the model *returns*,
// re-spread verbatim via response.output — never something a caller
// constructs). Lacking a page that shows the hand-built form, we use the
// documented-safe plain shape per carry item 1's fallback.
func (o *openAI) AssistantText(text string) (json.RawMessage, error) {
	return json.Marshal(oaItem{"role": "assistant", "content": text})
}

// ToolResults answers every tool call of the previous reply. The Responses
// API has no mid-conversation operator/system channel documented for this
// path (unlike Anthropic's operatorChannel models), so a non-empty note
// rides as a labelled user item after the outputs, same as Anthropic's
// non-operator-channel fallback.
func (o *openAI) ToolResults(results []assistant.ToolResult, note string) ([]json.RawMessage, error) {
	items := make([]any, 0, len(results)+1)
	for _, r := range results {
		items = append(items, oaItem{"type": "function_call_output", "call_id": r.CallID, "output": r.Content})
	}
	if note != "" {
		items = append(items, oaItem{"role": "user", "content": "[operator note] " + note})
	}
	b, err := json.Marshal(items)
	if err != nil {
		return nil, err
	}
	return []json.RawMessage{b}, nil
}
