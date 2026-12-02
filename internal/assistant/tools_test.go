package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"google.golang.org/grpc/metadata"

	pb "mchost/internal/genpb/controlplane/v1"
)

// fakeAPI records the metadata every call carried and answers GetServer.
type fakeAPI struct {
	ServerAPI  // nil: any method a test did not stub panics, loudly
	seen       []metadata.MD
	server     *pb.Server
	metrics    *pb.ServerMetrics
	diagnostic *pb.Diagnostic
}

func (f *fakeAPI) GetServer(ctx context.Context, r *pb.GetServerRequest) (*pb.Server, error) {
	md, _ := metadata.FromIncomingContext(ctx)
	f.seen = append(f.seen, md)
	return f.server, nil
}

func (f *fakeAPI) GetServerMetrics(ctx context.Context, r *pb.GetServerMetricsRequest) (*pb.ServerMetrics, error) {
	return f.metrics, nil
}

func (f *fakeAPI) RunServerDiagnostic(ctx context.Context, r *pb.RunServerDiagnosticRequest) (*pb.Diagnostic, error) {
	return f.diagnostic, nil
}

var sc = Scope{AccountID: "acc-1", UserID: "user-1", ServerID: "srv-1"}

// The whole point of the registry: identity comes from Scope, never from the
// model. No schema may even offer an id field to fill.
func TestNoToolSchemaCarriesAnIdentity(t *testing.T) {
	for _, tool := range ReadTools() {
		for name := range tool.Spec.Properties {
			l := strings.ToLower(name)
			if strings.Contains(l, "server") || strings.Contains(l, "account") || strings.Contains(l, "user") || l == "id" {
				t.Errorf("tool %s exposes identity-shaped input %q", tool.Spec.Name, name)
			}
		}
	}
}

// S1 is read-only by construction: the registry must not contain a tool whose
// name says it writes. Checked by absence, not by a refusal at call time.
func TestReadToolsContainNoWriter(t *testing.T) {
	banned := []string{"write", "delete", "set_", "add_", "remove", "restore", "power", "restart", "stop", "start"}
	for _, tool := range ReadTools() {
		for _, b := range banned {
			if strings.Contains(tool.Spec.Name, b) {
				t.Errorf("S1 registry contains %q (matches %q)", tool.Spec.Name, b)
			}
		}
	}
}

func TestToolCallCarriesScopeAsCallerMetadata(t *testing.T) {
	api := &fakeAPI{server: &pb.Server{Id: "srv-1", State: "running", Properties: map[string]string{"rcon.password": "hunter2", "view-distance": "10"}}}
	r := NewRegistry(api, ReadTools()...)
	res := r.Run(context.Background(), sc, ToolCall{ID: "c1", Name: "get_server", Input: json.RawMessage(`{}`)})
	if res.IsError {
		t.Fatalf("get_server failed: %s", res.Content)
	}
	md := api.seen[0]
	if md.Get("x-account-id")[0] != "acc-1" || md.Get("x-user-id")[0] != "user-1" || md.Get("x-actor-kind")[0] != ActorKindAssistant {
		t.Fatalf("metadata = %v, want account/user from scope and actor kind assistant", md)
	}
	if strings.Contains(res.Content, "hunter2") {
		t.Fatal("get_server leaked rcon.password into the model's context")
	}
	if !strings.Contains(res.Content, `"view-distance":"10"`) {
		t.Fatalf("ordinary property missing: %s", res.Content)
	}
}

func TestUnknownToolIsAnErrorResultNotAPanic(t *testing.T) {
	r := NewRegistry(&fakeAPI{}, ReadTools()...)
	res := r.Run(context.Background(), sc, ToolCall{ID: "c1", Name: "delete_server", Input: json.RawMessage(`{}`)})
	if !res.IsError || !strings.Contains(res.Content, "not available") {
		t.Fatalf("unknown tool = %+v, want an error result", res)
	}
}

// A real proto3 zero (no ticks yet, but the window measured 45s of them) must
// reach the model as the zero value, not vanish as if unpopulated — that would
// invert NULL vs 0 the other way (a real zero read as absence). get_metrics's
// own description tells the model to check tpsSource for
// TPS_SOURCE_UNSPECIFIED, which EmitUnpopulated:false made unreachable: the
// enum's own zero value never serialized.
func TestGetMetricsEmitsRealZerosNotAbsence(t *testing.T) {
	api := &fakeAPI{metrics: &pb.ServerMetrics{Live: true, HeadlineWindowSeconds: 45}}
	r := NewRegistry(api, ReadTools()...)
	res := r.Run(context.Background(), sc, ToolCall{ID: "c1", Name: "get_metrics", Input: json.RawMessage(`{}`)})
	if res.IsError {
		t.Fatalf("get_metrics failed: %s", res.Content)
	}
	if !strings.Contains(res.Content, `"headlineTps":0`) {
		t.Fatalf("headlineTps: 0 over a measured window must still appear: %s", res.Content)
	}
	if !strings.Contains(res.Content, `"tpsSource":"TPS_SOURCE_UNSPECIFIED"`) {
		t.Fatalf("tpsSource's own zero value (the absence marker the model is told to check) is missing: %s", res.Content)
	}
}

// proto3 `optional` fields keep presence semantics regardless of
// EmitUnpopulated: an unset Diagnostic measurement must stay absent, not turn
// into a fabricated 0.0 that would read as a measured, perfectly clean value.
func TestRunDiagnosticOmitsUnsetOptionalFields(t *testing.T) {
	api := &fakeAPI{diagnostic: &pb.Diagnostic{Id: "d1", PlatformAbsent: "rate limited"}}
	r := NewRegistry(api, ReadTools()...)
	res := r.Run(context.Background(), sc, ToolCall{ID: "c1", Name: "run_diagnostic", Input: json.RawMessage(`{}`)})
	if res.IsError {
		t.Fatalf("run_diagnostic failed: %s", res.Content)
	}
	if strings.Contains(res.Content, "throttledPct") {
		t.Fatalf("unset optional ThrottledPct must stay absent, not a fabricated zero: %s", res.Content)
	}
}

// Final review F4(a): every successful tool result is capped at
// MaxToolOutputBytes. An uncapped result (get_tick_history over days of
// one-minute rows, list_files on world/region) is re-sent on every later
// model call of the turn.
func TestRunCapsOversizedToolOutputWithAVisibleMarker(t *testing.T) {
	big := strings.Repeat("é", 100<<10) // 200 KiB of two-byte runes
	huge := Tool{Spec: spec("huge", "returns 200 KiB", noInput()), Run: func(context.Context, ServerAPI, Scope, json.RawMessage) (string, error) {
		return big, nil
	}}
	res := NewRegistry(&fakeAPI{}, huge).Run(context.Background(), sc, ToolCall{ID: "c", Name: "huge", Input: json.RawMessage(`{}`)})
	if res.IsError {
		t.Fatalf("a capped result is still a success: %+v", res.Content[:80])
	}
	marker := fmt.Sprintf("\n[truncated: showing the first %d of %d bytes of this tool result]", MaxToolOutputBytes, len(big))
	if !strings.HasSuffix(res.Content, marker) {
		t.Fatalf("missing marker %q; tail = %q", marker, res.Content[len(res.Content)-120:])
	}
	body := strings.TrimSuffix(res.Content, marker)
	if len(body) != MaxToolOutputBytes || !utf8.ValidString(body) {
		t.Fatalf("body len = %d (want %d), valid UTF-8 = %v", len(body), MaxToolOutputBytes, utf8.ValidString(body))
	}
}

// The cap must never split a rune: 3-byte runes do not divide 64 KiB evenly.
func TestRunCapCutsAtARuneBoundary(t *testing.T) {
	big := strings.Repeat("日", 30_000) // 90,000 bytes
	tool := Tool{Spec: spec("cjk", "", noInput()), Run: func(context.Context, ServerAPI, Scope, json.RawMessage) (string, error) {
		return big, nil
	}}
	res := NewRegistry(&fakeAPI{}, tool).Run(context.Background(), sc, ToolCall{ID: "c", Name: "cjk", Input: json.RawMessage(`{}`)})
	i := strings.Index(res.Content, "\n[truncated: showing the first ")
	if i < 0 || !utf8.ValidString(res.Content[:i]) || i > MaxToolOutputBytes || i%3 != 0 {
		t.Fatalf("cut at %d bytes, valid=%v", i, i >= 0 && utf8.ValidString(res.Content[:i]))
	}
}

// Small results pass through untouched.
func TestRunLeavesSmallToolOutputAlone(t *testing.T) {
	tool := Tool{Spec: spec("small", "", noInput()), Run: func(context.Context, ServerAPI, Scope, json.RawMessage) (string, error) {
		return `{"ok":true}`, nil
	}}
	res := NewRegistry(&fakeAPI{}, tool).Run(context.Background(), sc, ToolCall{ID: "c", Name: "small", Input: json.RawMessage(`{}`)})
	if res.Content != `{"ok":true}` {
		t.Fatalf("content = %q", res.Content)
	}
}

type tickAPI struct {
	ServerAPI
	hours int32
}

func (a *tickAPI) GetServerTickHistory(_ context.Context, r *pb.GetServerTickHistoryRequest) (*pb.GetServerTickHistoryResponse, error) {
	a.hours = r.Hours
	return &pb.GetServerTickHistoryResponse{}, nil
}

// Final review F4(b): get_tick_history is limited to 1-24 hours (design cap).
func TestTickHistoryIsLimitedToADay(t *testing.T) {
	api := &tickAPI{}
	r := NewRegistry(api, ReadTools()...)
	res := r.Run(context.Background(), sc, ToolCall{ID: "c", Name: "get_tick_history", Input: json.RawMessage(`{"hours":25}`)})
	if !res.IsError || api.hours != 0 || !strings.Contains(res.Content, "1 to 24") {
		t.Fatalf("hours 25: sent=%d res=%+v, want a refusal naming 1 to 24", api.hours, res)
	}
	res = r.Run(context.Background(), sc, ToolCall{ID: "c", Name: "get_tick_history", Input: json.RawMessage(`{"hours":24}`)})
	if res.IsError || api.hours != 24 {
		t.Fatalf("hours 24: sent=%d res=%+v", api.hours, res)
	}
	for _, s := range ReadTools() {
		if s.Spec.Name == "get_tick_history" {
			h := s.Spec.Properties["hours"].(map[string]any)
			if h["maximum"] != 24 || !strings.Contains(s.Spec.Description, "1-24") {
				t.Fatalf("schema/description not at 24: %v / %q", h, s.Spec.Description)
			}
		}
	}
}
