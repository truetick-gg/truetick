package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"

	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	"mchost/internal/assistant/helpdocs"
	pb "mchost/internal/genpb/controlplane/v1"
)

// ActorKindAssistant marks calls the assistant makes. Unlike actorKindAccount
// (internal/api/caller.go) it is NOT owner-equivalent: requireMemberOfRole
// only short-circuits on "account", so this caller takes the acting-user
// path and resolves to exactly the chatting person's membership role — with
// one carve-out requireMemberOfRole enforces on this value specifically
// (internal/api/caller.go, actorKindAssistant): the platform-admin/staff
// override is skipped for this actor kind, so a platform admin driving the
// assistant on an account they are not a member of gets the ordinary
// non-member result (NotFound), not an admin's owner-equivalent access. The
// assistant acts only for real members (ADR-0099).
const ActorKindAssistant = "assistant"

// ServerAPI is the slice of *api.Service the read tools call. Every method
// runs its own ownServer gate against the metadata ScopedContext sets.
type ServerAPI interface {
	GetServer(context.Context, *pb.GetServerRequest) (*pb.Server, error)
	GetServerBuild(context.Context, *pb.GetServerBuildRequest) (*pb.GetServerBuildResponse, error)
	GetServerMetrics(context.Context, *pb.GetServerMetricsRequest) (*pb.ServerMetrics, error)
	GetServerTickHistory(context.Context, *pb.GetServerTickHistoryRequest) (*pb.GetServerTickHistoryResponse, error)
	RunServerDiagnostic(context.Context, *pb.RunServerDiagnosticRequest) (*pb.Diagnostic, error)
	ListServerDiagnostics(context.Context, *pb.ListServerDiagnosticsRequest) (*pb.ListServerDiagnosticsResponse, error)
	GetServerLogs(context.Context, *pb.GetServerLogsRequest) (*pb.GetServerLogsResponse, error)
	ListFiles(context.Context, *pb.ListFilesRequest) (*pb.ListFilesResponse, error)
	ReadFile(context.Context, *pb.ReadFileRequest) (*pb.ReadFileResponse, error)
	StatPath(context.Context, *pb.StatPathRequest) (*pb.StatPathResponse, error)
	ListServerMods(context.Context, *pb.ListServerModsRequest) (*pb.ListServerModsResponse, error)
	SearchProjects(context.Context, *pb.SearchProjectsRequest) (*pb.SearchProjectsResponse, error)
	RunCommand(context.Context, *pb.RunCommandRequest) (*pb.RunCommandResponse, error)
}

type Tool struct {
	Spec ToolSpec
	Run  func(ctx context.Context, api ServerAPI, sc Scope, input json.RawMessage) (string, error)
}

type Registry struct {
	api   ServerAPI
	tools map[string]Tool
}

func NewRegistry(api ServerAPI, tools ...Tool) *Registry {
	r := &Registry{api: api, tools: make(map[string]Tool, len(tools))}
	for _, t := range tools {
		r.tools[t.Spec.Name] = t
	}
	return r
}

// Specs are sorted: a stable tool list is part of the cached prompt prefix.
func (r *Registry) Specs() []ToolSpec {
	out := make([]ToolSpec, 0, len(r.tools))
	for _, t := range r.tools {
		out = append(out, t.Spec)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// ScopedContext is the panel's trusted-gateway identity, rebuilt from Scope.
func ScopedContext(ctx context.Context, sc Scope) context.Context {
	md := metadata.Pairs("x-account-id", sc.AccountID, "x-user-id", sc.UserID, "x-actor-kind", ActorKindAssistant)
	return metadata.NewIncomingContext(ctx, md)
}

// MaxToolOutputBytes caps every successful tool result the model sees. A
// design cap, not a measurement (final review F4): a result is re-sent on
// every later model call of the same turn, so one unbounded result
// (get_tick_history over many one-minute rows, list_files on world/region)
// multiplies across the whole turn's cost.
const MaxToolOutputBytes = 64 << 10

// maxTickHistoryHours bounds get_tick_history (design cap, final review F4):
// 72 hours of one-minute buckets is up to 4,320 rows in one result.
const maxTickHistoryHours = 24

// Run never panics and never returns a Go error: a failed tool is a result the
// model reads, so a stopped server or a denied path ends as one line of text,
// not a broken turn.
func (r *Registry) Run(ctx context.Context, sc Scope, call ToolCall) ToolResult {
	t, ok := r.tools[call.Name]
	if !ok {
		return ToolResult{CallID: call.ID, Name: call.Name, Content: fmt.Sprintf("tool %q is not available", call.Name), IsError: true}
	}
	out, err := t.Run(ScopedContext(ctx, sc), r.api, sc, call.Input)
	if err != nil {
		return ToolResult{CallID: call.ID, Name: call.Name, Content: toolError(err), IsError: true}
	}
	return ToolResult{CallID: call.ID, Name: call.Name, Content: capOutput(out)}
}

// capOutput truncates out to MaxToolOutputBytes at a rune boundary and says so
// in a visible marker, so the model never mistakes a cut result for a whole
// one.
func capOutput(out string) string {
	if len(out) <= MaxToolOutputBytes {
		return out
	}
	n := MaxToolOutputBytes
	// Never split a rune: back up to the start of the rune straddling the
	// cap. (Not a utf8.ValidString loop — a stray invalid byte earlier in a
	// log line would make that loop eat the whole result.)
	for n > 0 && !utf8.RuneStart(out[n]) {
		n--
	}
	cut := out[:n]
	return fmt.Sprintf("%s\n[truncated: showing the first %d of %d bytes of this tool result]", cut, len(cut), len(out))
}

// EmitUnpopulated is true: proto3 scalar zero is a real value (headlineTps
// 0.0 over a nonzero window, players: 0, tpsSource:
// TPS_SOURCE_UNSPECIFIED — which callers are told to check for), so a
// zero-valued field must still reach the model, not vanish and read as
// absence. proto3 `optional` fields (Diagnostic's measurements,
// TickMinute.mspt_p95) keep their own presence semantics under protojson
// regardless of this flag — an unset one is still omitted.
var pj = protojson.MarshalOptions{UseProtoNames: false, EmitUnpopulated: true}

func marshalPB(m proto.Message) (string, error) {
	b, err := pj.Marshal(m)
	return string(b), err
}

// relPathDesc / relFileDesc are the path contract of the read-side file
// tools: files.CleanRel rejects an absolute path and any ".." component.
// (The write tools normalise a leading "/" themselves — configPath.)
const relPathDesc = "Relative to the server's folder: \"\" or \".\" for its root, \"plugins\", \"world/region\". No leading \"/\" (\"/data/plugins\" is refused) and no \"..\"."
const relFileDesc = "A file relative to the server's folder: \"server.properties\", \"logs/latest.log\", \"plugins/X/config.yml\". No leading \"/\" (\"/data/server.properties\" is refused) and no \"..\"."

func noInput() ToolSpec { return ToolSpec{Properties: map[string]any{}} }

func spec(name, desc string, s ToolSpec) ToolSpec {
	s.Name, s.Description = name, desc
	return s
}

// redactProps: server.properties values the model must never see.
func redactProps(in map[string]string) map[string]string {
	out := make(map[string]string, len(in))
	for k, v := range in {
		l := strings.ToLower(k)
		if strings.Contains(l, "password") || strings.Contains(l, "secret") || strings.Contains(l, "token") {
			out[k] = "<redacted>"
			continue
		}
		out[k] = v
	}
	return out
}

// serverView is what get_server shows: no webhook URL, no internal address,
// no account id, secrets redacted.
type serverView struct {
	ID                   string            `json:"id"`
	Hostname             string            `json:"hostname"`
	State                string            `json:"state"`
	Type                 string            `json:"type"`
	Version              string            `json:"version"`
	Plan                 string            `json:"plan"`
	RamMB                int32             `json:"ramMb"`
	Region               string            `json:"region"`
	Motd                 string            `json:"motd"`
	IdleTimeoutMinutes   int32             `json:"idleTimeoutMinutes"`
	WakeOnJoin           bool              `json:"wakeOnJoin"`
	DiskUsageMB          *int64            `json:"diskUsageMb,omitempty"`
	DiskQuotaMB          int64             `json:"diskQuotaMb"`
	StartupPhase         string            `json:"startupPhase,omitempty"`
	StartErrorSummary    string            `json:"startErrorSummary,omitempty"`
	StartErrorSuggestion string            `json:"startErrorSuggestion,omitempty"`
	StartErrorTail       string            `json:"startErrorTail,omitempty"`
	InstallErrorSummary  string            `json:"installErrorSummary,omitempty"`
	JavaRuntime          string            `json:"javaRuntime,omitempty"`
	NetworkMember        bool              `json:"networkMember"`
	Properties           map[string]string `json:"properties"`
	// ExtraPorts: published extra ports; players reach hostname:hostPort,
	// the plugin listens on containerPort.
	ExtraPorts []portRow `json:"extraPorts"`
}

func getServer(ctx context.Context, api ServerAPI, sc Scope, _ json.RawMessage) (string, error) {
	s, err := api.GetServer(ctx, &pb.GetServerRequest{Id: sc.ServerID})
	if err != nil {
		return "", err
	}
	v := serverView{ID: s.Id, Hostname: s.Hostname, State: s.State, Type: s.Type, Version: s.Version, Plan: s.Plan,
		RamMB: s.RamMb, Region: s.Region, Motd: s.Motd, IdleTimeoutMinutes: s.IdleTimeoutMinutes, WakeOnJoin: s.WakeOnJoin,
		DiskQuotaMB: s.DiskQuotaEffectiveMb, StartupPhase: s.StartupPhase, StartErrorSummary: s.StartErrorSummary,
		StartErrorSuggestion: s.StartErrorSuggestion, StartErrorTail: s.StartError, InstallErrorSummary: s.InstallErrorSummary,
		JavaRuntime: s.JavaRuntime, NetworkMember: s.NetworkId != "", Properties: redactProps(s.Properties), ExtraPorts: []portRow{}}
	for _, p := range s.Ports {
		v.ExtraPorts = append(v.ExtraPorts, portRowOf(p))
	}
	if s.DiskUsageKnown { // unknown disk is absent, never 0 (ADR-0074 rule 3)
		d := s.DiskUsageMb
		v.DiskUsageMB = &d
	}
	b, err := json.Marshal(v)
	return string(b), err
}

// ReadTools is the S1 whitelist. Task 7 adds its tools here.
func ReadTools() []Tool {
	base := []Tool{
		{Spec: spec("get_server", "Current state, core, version, plan, RAM, region, MOTD, idle timeout, extra ports and server.properties of THIS server (secrets redacted).", noInput()), Run: getServer},
		{Spec: spec("get_build", "Installed and latest build of this server's core.", noInput()), Run: func(ctx context.Context, api ServerAPI, sc Scope, _ json.RawMessage) (string, error) {
			r, err := api.GetServerBuild(ctx, &pb.GetServerBuildRequest{Id: sc.ServerID})
			if err != nil {
				return "", err
			}
			return marshalPB(r)
		}},
		{Spec: spec("get_metrics", "Live TPS/MSPT/players. Read tps together with tpsSource: TPS_SOURCE_UNSPECIFIED means no reading exists and tps is a zero value there, not zero performance.", noInput()), Run: func(ctx context.Context, api ServerAPI, sc Scope, _ json.RawMessage) (string, error) {
			r, err := api.GetServerMetrics(ctx, &pb.GetServerMetricsRequest{Id: sc.ServerID})
			if err != nil {
				return "", err
			}
			return marshalPB(r)
		}},
		{Spec: spec("get_tick_history", "One-minute buckets of tick health for the last N hours (1-24). A minute the server slept through has no row: a gap is a gap, never a zero.",
			ToolSpec{Properties: map[string]any{"hours": map[string]any{"type": "integer", "minimum": 1, "maximum": maxTickHistoryHours}}, Required: []string{"hours"}}),
			Run: func(ctx context.Context, api ServerAPI, sc Scope, in json.RawMessage) (string, error) {
				var p struct {
					Hours int32 `json:"hours"`
				}
				if err := json.Unmarshal(in, &p); err != nil || p.Hours < 1 || p.Hours > maxTickHistoryHours {
					return "", fmt.Errorf("hours must be an integer from 1 to %d", maxTickHistoryHours)
				}
				r, err := api.GetServerTickHistory(ctx, &pb.GetServerTickHistoryRequest{Id: sc.ServerID, Hours: p.Hours})
				if err != nil {
					return "", err
				}
				return marshalPB(r)
			}},
		{Spec: spec("run_diagnostic", "Take a lag diagnosis now: platform block (CPU throttling at the server's own burst cap, GC, heap) and, on Paper/Purpur, an entity census. Rate-limited by the platform; an unmeasured block names why.", noInput()), Run: func(ctx context.Context, api ServerAPI, sc Scope, _ json.RawMessage) (string, error) {
			r, err := api.RunServerDiagnostic(ctx, &pb.RunServerDiagnosticRequest{Id: sc.ServerID})
			if err != nil {
				return "", err
			}
			return marshalPB(r)
		}},
		{Spec: spec("list_diagnostics", "Recent lag diagnoses of this server (newest first), including automatic ones taken during dips.", noInput()), Run: func(ctx context.Context, api ServerAPI, sc Scope, _ json.RawMessage) (string, error) {
			r, err := api.ListServerDiagnostics(ctx, &pb.ListServerDiagnosticsRequest{Id: sc.ServerID})
			if err != nil {
				return "", err
			}
			return marshalPB(r)
		}},
		{Spec: spec("list_files", "List one directory of this server's folder (/data): each entry's name, whether it is a directory, its size and modification time. Not recursive; use stat_path for totals.", ToolSpec{Properties: map[string]any{"path": map[string]any{"type": "string", "description": relPathDesc}}, Required: []string{"path"}}),
			Run: func(ctx context.Context, api ServerAPI, sc Scope, in json.RawMessage) (string, error) {
				var p struct {
					Path string `json:"path"`
				}
				if err := json.Unmarshal(in, &p); err != nil {
					return "", fmt.Errorf("path is required")
				}
				r, err := api.ListFiles(ctx, &pb.ListFilesRequest{Id: sc.ServerID, Path: p.Path})
				if err != nil {
					return "", err
				}
				return marshalPB(r)
			}},
		{Spec: spec("stat_path", "Count files, directories and bytes under a path of this server's folder (/data), recursively. On a very large tree, or when part of it cannot be read, it reports truncated: true; the counts are then a lower bound.", ToolSpec{Properties: map[string]any{"path": map[string]any{"type": "string", "description": relPathDesc}}, Required: []string{"path"}}),
			Run: func(ctx context.Context, api ServerAPI, sc Scope, in json.RawMessage) (string, error) {
				var p struct {
					Path string `json:"path"`
				}
				if err := json.Unmarshal(in, &p); err != nil {
					return "", fmt.Errorf("path is required")
				}
				r, err := api.StatPath(ctx, &pb.StatPathRequest{Id: sc.ServerID, Path: p.Path})
				if err != nil {
					return "", err
				}
				return marshalPB(r)
			}},
		{Spec: spec("list_mods", "Plugins and mods installed through the platform, with install state.", noInput()), Run: func(ctx context.Context, api ServerAPI, sc Scope, _ json.RawMessage) (string, error) {
			r, err := api.ListServerMods(ctx, &pb.ListServerModsRequest{Id: sc.ServerID})
			if err != nil {
				return "", err
			}
			return marshalPB(r)
		}},
		{Spec: spec("search_projects", "Search the Modrinth (default) or CurseForge catalog for plugins or mods compatible with this server's core and version. To install a hit with add_mod, pass its id as projectId and its platform in lowercase as source.",
			ToolSpec{Properties: map[string]any{"query": map[string]any{"type": "string"}, "platform": map[string]any{"type": "string", "enum": []string{"modrinth", "curseforge"}}}, Required: []string{"query"}}),
			Run: func(ctx context.Context, api ServerAPI, sc Scope, in json.RawMessage) (string, error) {
				var p struct {
					Query    string `json:"query"`
					Platform string `json:"platform"`
				}
				if err := json.Unmarshal(in, &p); err != nil || strings.TrimSpace(p.Query) == "" {
					return "", fmt.Errorf("query is required")
				}
				// The catalog picks the provider by platform and answers an
				// empty one with NotFound — the S1 tool sent none, so every
				// search the assistant ran came back "not found" (live stand,
				// 2026-09-24).
				platform := "MODRINTH"
				if strings.EqualFold(p.Platform, "curseforge") {
					platform = "CURSEFORGE"
				}
				srv, err := api.GetServer(ctx, &pb.GetServerRequest{Id: sc.ServerID})
				if err != nil {
					return "", err
				}
				r, err := api.SearchProjects(ctx, &pb.SearchProjectsRequest{Query: p.Query, Platform: platform, ServerType: srv.Type, McVersion: srv.Version})
				if err != nil {
					return "", err
				}
				return marshalPB(r)
			}},
		{Spec: spec("search_docs", "Search the truetick Help Center. Use it for any claim about how the PLATFORM behaves (wake, billing, ports, backups, networks) and cite the returned URL.",
			ToolSpec{Properties: map[string]any{"query": map[string]any{"type": "string"}}, Required: []string{"query"}}),
			Run: func(_ context.Context, _ ServerAPI, _ Scope, in json.RawMessage) (string, error) {
				var p struct {
					Query string `json:"query"`
				}
				if err := json.Unmarshal(in, &p); err != nil || strings.TrimSpace(p.Query) == "" {
					return "", fmt.Errorf("query is required")
				}
				hits := helpdocs.Search(p.Query, 3)
				if len(hits) == 0 {
					return `{"hits":[],"note":"no Help Center article matches; say so instead of answering from memory"}`, nil
				}
				b, err := json.Marshal(map[string]any{"hits": hits})
				return string(b), err
			}},
	}
	return append(base, guardedTools()...)
}
