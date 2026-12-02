// Package eval chooses the assistant's model by measurement: real questions,
// tool results CAPTURED from real servers, and a score anyone can recompute.
package eval

import (
	"bytes"
	"encoding/json"
	"fmt"

	"mchost/internal/assistant"
	"mchost/internal/store"
)

type Expect struct {
	CauseAny []string `json:"causeAny"`
	Forbid   []string `json:"forbid"`
}

type Fixture struct {
	Name     string            `json:"name"`
	Question string            `json:"question"`
	Captures map[string]string `json:"captures"`
	Expect   Expect            `json:"expect"`
}

func canonical(in json.RawMessage) string {
	if len(bytes.TrimSpace(in)) == 0 {
		return "{}"
	}
	var v any
	if json.Unmarshal(in, &v) != nil {
		return string(in)
	}
	b, _ := json.Marshal(v) // map keys sorted by encoding/json
	return string(b)
}

func key(tool string, in json.RawMessage) string { return tool + " " + canonical(in) }

// ExportThread turns a stored thread into a fixture: the first user message is
// the question, every tool result is a capture keyed by its call's input.
// Expect is left empty — a human writes it from the proven root cause.
func ExportThread(msgs []store.AssistantMessage, name string) (Fixture, error) {
	f := Fixture{Name: name, Captures: map[string]string{}}
	inputs := map[string]string{} // call id -> key
	for _, m := range msgs {
		var ev []assistant.Event
		if err := json.Unmarshal(m.Display, &ev); err != nil {
			return f, fmt.Errorf("message %d: %w", m.Seq, err)
		}
		for _, e := range ev {
			switch e.Type {
			case "user":
				if f.Question == "" {
					f.Question = e.Text
				}
			case "tool_call":
				inputs[e.CallID] = key(e.Tool, e.Input)
			case "tool_result":
				if k, ok := inputs[e.CallID]; ok && !e.IsError {
					f.Captures[k] = e.Result
				}
			}
		}
	}
	if f.Question == "" {
		return f, fmt.Errorf("thread has no user question")
	}
	return f, nil
}
