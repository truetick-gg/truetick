package eval

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"mchost/internal/assistant"
)

// Only the request side is tested here. Parsing a reply needs a response
// body RECORDED from the real Responses API (a hand-written one would test
// our guess of the format, not the format) — that capture needs an
// OPENAI_API_KEY and is a founder step before the OpenAI column of the eval
// table is filled (plan Task 19). Until then the adapter's reply parsing is
// unverified, and no eval result from it may be quoted.
func TestOpenAISendsInstructionsModelAndTools(t *testing.T) {
	var sent map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &sent)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	p := NewOpenAI("k", srv.URL, "gpt-5.6-sol")
	u, _ := p.UserText("What is my TPS?")
	_, _ = p.Complete(context.Background(), assistant.ProviderRequest{System: "s", Tools: []assistant.ToolSpec{{Name: "get_metrics", Properties: map[string]any{}}}, History: []json.RawMessage{u}})
	if sent == nil {
		t.Fatal("no request reached the server")
	}
	if sent["instructions"] != "s" || sent["model"] != "gpt-5.6-sol" {
		t.Fatalf("instructions/model = %v / %v", sent["instructions"], sent["model"])
	}
	tools, _ := sent["tools"].([]any)
	if len(tools) != 1 || !json.Valid(mustJSON(tools[0])) || !containsName(tools[0], "get_metrics") {
		t.Fatalf("tools = %v", sent["tools"])
	}
}

func mustJSON(v any) []byte { b, _ := json.Marshal(v); return b }

func containsName(v any, name string) bool {
	m, ok := v.(map[string]any)
	return ok && m["name"] == name
}
