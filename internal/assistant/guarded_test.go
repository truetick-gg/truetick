package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
)

func TestRconWhitelistIsExact(t *testing.T) {
	allowed := []string{"list", "tps", "mspt", "plugins", "version", "paper mobcaps", "paper entity list", "worldborder get", "gamerule randomTickSpeed", "  TPS  "}
	// review round 1, finding 2: strings.Fields already strips \r\n\t\u0085,
	// so a check on the NORMALISED string never sees them — these must be
	// caught on the raw string before any normalising happens.
	denied := []string{"op Steve", "stop", "kill @a", "gamerule randomTickSpeed 3", "paper", "list; op Steve", "spark profiler open", "say hi", "whitelist off", "gamerule",
		"gamerule\nstop", "gamerule\rstop", "gamerule\u0085stop", "gamerule\tx", "gamerule x\x00y"}
	for _, c := range allowed {
		if !RconReadAllowed(c) {
			t.Errorf("%q must be allowed", c)
		}
	}
	for _, c := range denied {
		if RconReadAllowed(c) {
			t.Errorf("%q must be denied", c)
		}
	}
}

type cmdAPI struct {
	ServerAPI
	err  error
	sent string
}

func (a *cmdAPI) RunCommand(_ context.Context, r *pb.RunCommandRequest) (*pb.RunCommandResponse, error) {
	a.sent = r.Command
	if a.err != nil {
		return nil, a.err
	}
	return &pb.RunCommandResponse{Output: "There are 3 of a max of 20 players online"}, nil
}

// Review Focus 4: a sleeping server answers FailedPrecondition; the model must
// get one clean line, and the turn must go on.
func TestRconOnStoppedServerIsACleanErrorResult(t *testing.T) {
	api := &cmdAPI{err: status.Error(codes.FailedPrecondition, "start the server first")}
	r := NewRegistry(api, ReadTools()...)
	res := r.Run(context.Background(), sc, ToolCall{ID: "c", Name: "rcon_read", Input: json.RawMessage(`{"command":"list"}`)})
	if !res.IsError || res.Content != "server is not running: start the server first" {
		t.Fatalf("result = %+v", res)
	}
}

func TestRconDeniedCommandNeverReachesTheServer(t *testing.T) {
	api := &cmdAPI{}
	r := NewRegistry(api, ReadTools()...)
	res := r.Run(context.Background(), sc, ToolCall{ID: "c", Name: "rcon_read", Input: json.RawMessage(`{"command":"op Steve"}`)})
	if !res.IsError || api.sent != "" {
		t.Fatalf("denied command reached RunCommand (%q) or was not an error: %+v", api.sent, res)
	}
}

type fileAPI struct {
	ServerAPI
	content   []byte
	truncated bool
}

func (a *fileAPI) ReadFile(context.Context, *pb.ReadFileRequest) (*pb.ReadFileResponse, error) {
	return &pb.ReadFileResponse{Content: a.content, Truncated: a.truncated}, nil
}

// Review Focus 5.
func TestReadFileRefusesBinary(t *testing.T) {
	r := NewRegistry(&fileAPI{content: []byte{0x00, 0x01, 0xff, 0xfe, 'P', 'K'}}, ReadTools()...)
	res := r.Run(context.Background(), sc, ToolCall{ID: "c", Name: "read_file", Input: json.RawMessage(`{"path":"world/region/r.0.0.mca"}`)})
	if !res.IsError || !strings.Contains(res.Content, "not a text file") {
		t.Fatalf("binary read = %+v", res)
	}
}

func TestReadFileTruncatesWithAVisibleMarker(t *testing.T) {
	big := strings.Repeat("a", MaxFileBytes+1000)
	r := NewRegistry(&fileAPI{content: []byte(big)}, ReadTools()...)
	res := r.Run(context.Background(), sc, ToolCall{ID: "c", Name: "read_file", Input: json.RawMessage(`{"path":"logs/latest.log"}`)})
	want := fmt.Sprintf("\n[truncated: showing the first %d of %d bytes]", MaxFileBytes, MaxFileBytes+1000)
	if res.IsError || !strings.HasSuffix(res.Content, want) {
		t.Fatalf("truncated read: len=%d err=%v tail=%q", len(res.Content), res.IsError, res.Content[len(res.Content)-80:])
	}
	// Final review F4: read_file's own cut leaves room for its marker under
	// the generic tool-output cap, so Registry.Run never cuts that marker off
	// and replaces it with a less informative one.
	if len(res.Content) > MaxToolOutputBytes || strings.Contains(res.Content, "of this tool result]") {
		t.Fatalf("read_file result was re-truncated by the generic cap: len=%d tail=%q", len(res.Content), res.Content[len(res.Content)-80:])
	}
}

// Final review M1: when the NODE truncated the file but what came back fits
// under MaxFileBytes, "first N of N bytes" was false — it read as the whole
// file. The marker must say the platform cut it, without inventing a total.
func TestReadFileNodeTruncatedSaysThePlatformCutIt(t *testing.T) {
	r := NewRegistry(&fileAPI{content: []byte("line one\nline two\n"), truncated: true}, ReadTools()...)
	res := r.Run(context.Background(), sc, ToolCall{ID: "c", Name: "read_file", Input: json.RawMessage(`{"path":"logs/latest.log"}`)})
	want := "line one\nline two\n\n[the platform truncated this file; showing the first 18 bytes]"
	if res.IsError || res.Content != want {
		t.Fatalf("node-truncated read = %q, want %q", res.Content, want)
	}
}

type logAPI struct {
	ServerAPI
	tail int32
}

func (a *logAPI) GetServerLogs(_ context.Context, r *pb.GetServerLogsRequest) (*pb.GetServerLogsResponse, error) {
	a.tail = r.Tail
	return &pb.GetServerLogsResponse{Lines: []string{"[12:00:00 INFO]: Done"}}, nil
}

func TestLogsTailIsCapped(t *testing.T) {
	api := &logAPI{}
	r := NewRegistry(api, ReadTools()...)
	_ = r.Run(context.Background(), sc, ToolCall{ID: "c", Name: "get_logs", Input: json.RawMessage(`{"lines":5000}`)})
	if api.tail != MaxLogLines {
		t.Fatalf("tail sent = %d, want %d", api.tail, MaxLogLines)
	}
}

// --- Fix round 1 ---

// Finding 2: a raw control character or non-space whitespace embedded in the
// command must never reach RunCommand, even wrapped in an otherwise-allowed
// verb — the whitelist check runs on the RAW string before normalising.
func TestRconControlCharsNeverReachRunCommand(t *testing.T) {
	api := &cmdAPI{}
	r := NewRegistry(api, ReadTools()...)
	for _, c := range []string{"gamerule\nstop", "gamerule\rstop", "gamerule\u0085stop", "gamerule\tx", "gamerule x\x00y"} {
		res := r.Run(context.Background(), sc, ToolCall{ID: "c", Name: "rcon_read", Input: json.RawMessage(`{"command":` + strconv.Quote(c) + `}`)})
		if !res.IsError || api.sent != "" {
			t.Fatalf("command %q reached RunCommand (%q) or was not refused: %+v", c, api.sent, res)
		}
	}
}

// Finding 2: the command actually sent is whitespace-collapsed but keeps its
// case — gamerule argument names are case-sensitive.
func TestRconSendsCanonicalCasePreservedCommand(t *testing.T) {
	api := &cmdAPI{}
	r := NewRegistry(api, ReadTools()...)
	res := r.Run(context.Background(), sc, ToolCall{ID: "c", Name: "rcon_read", Input: json.RawMessage(`{"command":"  gamerule   randomTickSpeed  "}`)})
	if res.IsError {
		t.Fatalf("gamerule randomTickSpeed refused: %+v", res)
	}
	if api.sent != "gamerule randomTickSpeed" {
		t.Fatalf("sent = %q, want the canonical, case-preserved form", api.sent)
	}
}

type internalErrAPI struct {
	ServerAPI
}

func (a *internalErrAPI) GetServerLogs(context.Context, *pb.GetServerLogsRequest) (*pb.GetServerLogsResponse, error) {
	return nil, status.Error(codes.Internal, "dial tcp 10.0.0.5:7443: connection refused")
}

// Finding 3: an Internal/Unknown/Unavailable/DeadlineExceeded/DataLoss status
// can carry the agent node's own address; the model must get a fixed line,
// never the raw message.
func TestInternalErrorHidesNodeAddress(t *testing.T) {
	r := NewRegistry(&internalErrAPI{}, ReadTools()...)
	res := r.Run(context.Background(), sc, ToolCall{ID: "c", Name: "get_logs", Input: json.RawMessage(`{"lines":10}`)})
	if !res.IsError || strings.Contains(res.Content, "10.0.0.5") {
		t.Fatalf("internal error leaked the node address: %+v", res)
	}
}

type nodeUpdatingAPI struct {
	ServerAPI
}

func (a *nodeUpdatingAPI) ReadFile(context.Context, *pb.ReadFileRequest) (*pb.ReadFileResponse, error) {
	return nil, status.Error(codes.FailedPrecondition, "this node is updating, try again shortly")
}

// Finding 4: FailedPrecondition is overloaded across the API; only rconRead's
// OWN FailedPrecondition means "server is not running" (console.go:47-48).
// read_file's FailedPrecondition (e.g. a node mid-update) must not borrow
// that label.
func TestReadFileFailedPreconditionIsNotMislabeledNotRunning(t *testing.T) {
	r := NewRegistry(&nodeUpdatingAPI{}, ReadTools()...)
	res := r.Run(context.Background(), sc, ToolCall{ID: "c", Name: "read_file", Input: json.RawMessage(`{"path":"server.properties"}`)})
	if !res.IsError || strings.Contains(res.Content, "not running") || !strings.Contains(res.Content, "this node is updating") {
		t.Fatalf("read_file FailedPrecondition = %+v", res)
	}
}

type truncatedEmptyAPI struct {
	ServerAPI
}

func (a *truncatedEmptyAPI) ReadFile(context.Context, *pb.ReadFileRequest) (*pb.ReadFileResponse, error) {
	return &pb.ReadFileResponse{Content: nil, Truncated: true}, nil
}

// Finding 1: FileStore.Read returns (nil, Truncated: true) for a file over
// the node's inline read cap — that must not read back as a clean, empty
// file.
func TestReadFileOverNodeCapIsAnErrorNotAnEmptyFile(t *testing.T) {
	r := NewRegistry(&truncatedEmptyAPI{}, ReadTools()...)
	res := r.Run(context.Background(), sc, ToolCall{ID: "c", Name: "read_file", Input: json.RawMessage(`{"path":"world/region/r.0.0.mca"}`)})
	if !res.IsError || !strings.Contains(res.Content, "larger than the platform reads inline") {
		t.Fatalf("over-cap read = %+v", res)
	}
}

// Finding 5: secrets in server.properties / config text must never reach the
// model, the transcript store or the panel drawer.
func TestReadFileRedactsPropertiesSecret(t *testing.T) {
	content := []byte("rcon.password=hunter2\nview-distance=10\n")
	r := NewRegistry(&fileAPI{content: content}, ReadTools()...)
	res := r.Run(context.Background(), sc, ToolCall{ID: "c", Name: "read_file", Input: json.RawMessage(`{"path":"server.properties"}`)})
	if res.IsError {
		t.Fatalf("read_file failed: %s", res.Content)
	}
	if strings.Contains(res.Content, "hunter2") {
		t.Fatalf("secret leaked: %s", res.Content)
	}
	if !strings.Contains(res.Content, "view-distance=10") {
		t.Fatalf("unrelated property was redacted too: %s", res.Content)
	}
	if !strings.Contains(res.Content, "rcon.password=<redacted>") {
		t.Fatalf("key/assignment prefix not preserved: %s", res.Content)
	}
}

func TestReadFileRedactsYamlSecret(t *testing.T) {
	content := []byte("velocity:\n  secret: abc\n  enabled: true\n")
	r := NewRegistry(&fileAPI{content: content}, ReadTools()...)
	res := r.Run(context.Background(), sc, ToolCall{ID: "c", Name: "read_file", Input: json.RawMessage(`{"path":"config/paper-global.yml"}`)})
	if res.IsError {
		t.Fatalf("read_file failed: %s", res.Content)
	}
	if strings.Contains(res.Content, "abc") {
		t.Fatalf("yaml secret leaked: %s", res.Content)
	}
	if !strings.Contains(res.Content, "enabled: true") {
		t.Fatalf("unrelated yaml key was redacted too: %s", res.Content)
	}
}

func TestReadFileRefusesForwardingSecret(t *testing.T) {
	r := NewRegistry(&fileAPI{content: []byte("some-secret-value")}, ReadTools()...)
	res := r.Run(context.Background(), sc, ToolCall{ID: "c", Name: "read_file", Input: json.RawMessage(`{"path":"config/forwarding.secret"}`)})
	if !res.IsError || !strings.Contains(res.Content, "forwarding.secret") {
		t.Fatalf("forwarding.secret read = %+v", res)
	}
}
