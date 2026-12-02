package discordbot

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/bwmarrin/discordgo"

	"mchost/internal/discordbot/bridge"
	pb "mchost/internal/genpb/controlplane/v1"
)

// fakeBridgeCP is a minimal CP fake dedicated to this file — notify_test.go's
// shared fakeCP has no hooks for ListServers/ListBridgeBindings/
// StreamServerLogs/MarkBindingBroken, so this keeps those hooks local instead
// of reshaping Task 6's shared fake.
type fakeBridgeCP struct {
	servers     []*pb.Server
	serversErr  error
	bindings    []*pb.GuildBinding
	bindingsErr error

	stream    LogStream
	streamErr error

	markBrokenCalls []string
	markBrokenErr   error
}

func (f *fakeBridgeCP) ListServers(_ context.Context, _ string) ([]*pb.Server, error) {
	return f.servers, f.serversErr
}
func (f *fakeBridgeCP) GetServerMetrics(context.Context, string, string) (*pb.ServerMetrics, error) {
	return nil, nil
}
func (f *fakeBridgeCP) StartServer(context.Context, string, string) (*pb.Server, error) {
	return nil, nil
}
func (f *fakeBridgeCP) StopServer(context.Context, string, string) (*pb.Server, error) {
	return nil, nil
}
func (f *fakeBridgeCP) RestartServer(context.Context, string, string) (*pb.Server, error) {
	return nil, nil
}
func (f *fakeBridgeCP) GetWallet(context.Context, string) (*pb.Wallet, error) { return nil, nil }
func (f *fakeBridgeCP) ListLedger(context.Context, string, int32) ([]*pb.LedgerEntry, error) {
	return nil, nil
}
func (f *fakeBridgeCP) RedeemLinkCode(context.Context, string, string) (string, error) {
	return "", nil
}
func (f *fakeBridgeCP) ResolveAccount(context.Context, string) (string, error) { return "", nil }
func (f *fakeBridgeCP) Unlink(context.Context, string) error                   { return nil }
func (f *fakeBridgeCP) ListPending(context.Context, int32) ([]*pb.Notification, error) {
	return nil, nil
}
func (f *fakeBridgeCP) MarkDelivered(context.Context, []int64) error { return nil }
func (f *fakeBridgeCP) BindGuildServer(context.Context, string, string, string, string, []string) (*pb.GuildBinding, error) {
	return nil, nil
}
func (f *fakeBridgeCP) RedeemGuildCode(context.Context, string, string, string) (*pb.GuildBinding, error) {
	return nil, nil
}
func (f *fakeBridgeCP) GetGuildBindings(context.Context, string) ([]*pb.GuildBinding, error) {
	return nil, nil
}
func (f *fakeBridgeCP) ListBridgeBindings(context.Context) ([]*pb.GuildBinding, error) {
	return f.bindings, f.bindingsErr
}
func (f *fakeBridgeCP) UnbindGuildServer(context.Context, string, string) error { return nil }
func (f *fakeBridgeCP) MarkBindingBroken(_ context.Context, serverID string) error {
	f.markBrokenCalls = append(f.markBrokenCalls, serverID)
	return f.markBrokenErr
}
func (f *fakeBridgeCP) UpdateWhitelist(context.Context, string, string, string, string) (string, error) {
	return "", nil
}
func (f *fakeBridgeCP) SendChatMessage(context.Context, string, string, string) error { return nil }
func (f *fakeBridgeCP) StreamServerLogs(_ context.Context, _ string, _ int32) (LogStream, error) {
	return f.stream, f.streamErr
}

// fakeLogStream is a trivial LogStream used to prove StreamLogs passes the
// exact value CP.StreamServerLogs returned through to the bridge, unwrapped.
type fakeLogStream struct{}

func (fakeLogStream) Recv() ([]string, bool, error) { return nil, false, nil }

// ---- NewBridgeCP: ListBridgeBindings mapping ----------------------------

func TestBridgeCPListBridgeBindingsMapsFieldByField(t *testing.T) {
	fake := &fakeBridgeCP{bindings: []*pb.GuildBinding{
		{
			ServerId:         "srv-1",
			GuildId:          "guild-1",
			AccountId:        "acc-1",
			BridgeChannelId:  "chan-1",
			Hostname:         "demo.truetick.gg",
			WhitelistRoleIds: []string{"role-1"}, // not part of bridge.Binding — must not break mapping
			Broken:           false,
		},
	}}
	cp := NewBridgeCP(fake)

	got, err := cp.ListBridgeBindings(context.Background())
	if err != nil {
		t.Fatalf("ListBridgeBindings: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("want 1 binding, got %d", len(got))
	}
	want := bridge.Binding{
		ServerID:  "srv-1",
		GuildID:   "guild-1",
		AccountID: "acc-1",
		ChannelID: "chan-1",
		Hostname:  "demo.truetick.gg",
	}
	if got[0] != want {
		t.Fatalf("mapping mismatch: got %+v, want %+v", got[0], want)
	}
}

func TestBridgeCPListBridgeBindingsPropagatesError(t *testing.T) {
	wantErr := errors.New("boom")
	fake := &fakeBridgeCP{bindingsErr: wantErr}
	cp := NewBridgeCP(fake)

	_, err := cp.ListBridgeBindings(context.Background())
	if !errors.Is(err, wantErr) {
		t.Fatalf("want error propagated, got %v", err)
	}
}

// ---- NewBridgeCP: ServerState = ListServers + pickByID ------------------

func TestBridgeCPServerStateFound(t *testing.T) {
	fake := &fakeBridgeCP{servers: []*pb.Server{
		{Id: "srv-1", State: "sleeping"},
		{Id: "srv-2", State: "running"},
	}}
	cp := NewBridgeCP(fake)

	state, err := cp.ServerState(context.Background(), "acc-1", "srv-2")
	if err != nil {
		t.Fatalf("ServerState: %v", err)
	}
	if state != "running" {
		t.Fatalf("state = %q, want running", state)
	}
}

func TestBridgeCPServerStateMissingServerReturnsError(t *testing.T) {
	fake := &fakeBridgeCP{servers: []*pb.Server{{Id: "srv-other", State: "running"}}}
	cp := NewBridgeCP(fake)

	state, err := cp.ServerState(context.Background(), "acc-1", "srv-missing")
	if err == nil {
		t.Fatal("want error for missing server, got nil")
	}
	if state != "" {
		t.Fatalf("state = %q, want empty on error", state)
	}
}

func TestBridgeCPServerStatePropagatesListServersError(t *testing.T) {
	wantErr := errors.New("rpc down")
	fake := &fakeBridgeCP{serversErr: wantErr}
	cp := NewBridgeCP(fake)

	_, err := cp.ServerState(context.Background(), "acc-1", "srv-1")
	if !errors.Is(err, wantErr) {
		t.Fatalf("want error propagated, got %v", err)
	}
}

// ---- NewBridgeCP: MarkBroken / StreamLogs passthrough -------------------

func TestBridgeCPMarkBrokenForwardsToMarkBindingBroken(t *testing.T) {
	fake := &fakeBridgeCP{}
	cp := NewBridgeCP(fake)

	if err := cp.MarkBroken(context.Background(), "srv-9"); err != nil {
		t.Fatalf("MarkBroken: %v", err)
	}
	if len(fake.markBrokenCalls) != 1 || fake.markBrokenCalls[0] != "srv-9" {
		t.Fatalf("want MarkBindingBroken called with srv-9, got %v", fake.markBrokenCalls)
	}
}

func TestBridgeCPStreamLogsForwardsCPStream(t *testing.T) {
	stream := fakeLogStream{}
	fake := &fakeBridgeCP{stream: stream}
	cp := NewBridgeCP(fake)

	got, err := cp.StreamLogs(context.Background(), "srv-1", 50)
	if err != nil {
		t.Fatalf("StreamLogs: %v", err)
	}
	if got != bridge.LogStream(stream) {
		t.Fatalf("StreamLogs did not pass through the CP's stream value unwrapped")
	}
}

// ---- PermanentPostErr ----------------------------------------------------

func TestPermanentPostErrClassification(t *testing.T) {
	cases := map[string]struct {
		err  error
		want bool
	}{
		"nil":            {nil, false},
		"network":        {errors.New("dial tcp: timeout"), false},
		"403 forbidden":  {&discordgo.RESTError{Response: &http.Response{StatusCode: 403}}, true},
		"404 not found":  {&discordgo.RESTError{Response: &http.Response{StatusCode: 404}}, true},
		"400 bad req":    {&discordgo.RESTError{Response: &http.Response{StatusCode: 400}}, true},
		"429 rate limit": {&discordgo.RESTError{Response: &http.Response{StatusCode: 429}}, false},
		"500 server err": {&discordgo.RESTError{Response: &http.Response{StatusCode: 500}}, false},
		"503 server err": {&discordgo.RESTError{Response: &http.Response{StatusCode: 503}}, false},
		// 50007 (cannot DM) is DM-specific and irrelevant for channel posts —
		// with no Response set, it must fall through to "unknown -> transient".
		"50007 no response": {&discordgo.RESTError{Message: &discordgo.APIErrorMessage{Code: 50007}}, false},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if got := PermanentPostErr(tc.err); got != tc.want {
				t.Fatalf("PermanentPostErr(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

// ---- NewBridgePoster / message splitting ---------------------------------

// splitMessage is exercised directly (no discordgo session needed) — the
// splitting logic that NewBridgePoster's real send closure also uses.

func TestSplitMessageUnderCapIsSingleChunk(t *testing.T) {
	content := "line one\nline two\nline three"
	chunks := splitMessage(content)
	if len(chunks) != 1 || chunks[0] != content {
		t.Fatalf("want 1 unchanged chunk, got %#v", chunks)
	}
}

func TestSplitMessageOverCapSplitsOnLineBoundaries(t *testing.T) {
	// 3 lines of 1000 runes each, joined with "\n" => 3000+2 runes total,
	// comfortably over the 2000 cap. Each individual line fits under the cap,
	// so the splitter must break between lines, never mid-line.
	line := strings.Repeat("a", 1000)
	content := strings.Join([]string{line, line, line}, "\n")

	chunks := splitMessage(content)
	if len(chunks) < 2 {
		t.Fatalf("want content split into >=2 chunks, got %d: %#v", len(chunks), chunks)
	}
	for i, c := range chunks {
		if n := len([]rune(c)); n > 2000 {
			t.Fatalf("chunk %d has %d runes, want <= 2000", i, n)
		}
	}
	// No content lost or reordered: rejoining chunks with "\n" must reproduce
	// the original line sequence.
	if got := strings.Join(chunks, "\n"); got != content {
		t.Fatalf("chunks lost/reordered content:\ngot:  %q\nwant: %q", got, content)
	}
}

func TestSplitMessageEmptyContentIsSingleEmptyChunk(t *testing.T) {
	chunks := splitMessage("")
	if len(chunks) != 1 || chunks[0] != "" {
		t.Fatalf("want single empty chunk, got %#v", chunks)
	}
}

func TestSplitMessageHardSplitsSingleOversizedLine(t *testing.T) {
	// Game->Discord chat lines are NOT length-bounded (bridge parser's chat
	// capture is `(.+)$`) — a single >2000-rune line (plausible on modded
	// servers) must be hard-split at rune boundaries, not passed through to a
	// guaranteed Discord 400 that PermanentPostErr would then misclassify as
	// a dead binding.
	content := strings.Repeat("x", 4500) // no newlines at all

	chunks := splitMessage(content)
	if len(chunks) != 3 {
		t.Fatalf("want 3 chunks (2000+2000+500), got %d: lens %v", len(chunks), chunkRuneLens(chunks))
	}
	for i, c := range chunks {
		if n := len([]rune(c)); n > 2000 {
			t.Fatalf("chunk %d has %d runes, want <= 2000", i, n)
		}
	}
	// A hard split inserts nothing: direct concatenation must reproduce the
	// original content exactly.
	if got := strings.Join(chunks, ""); got != content {
		t.Fatalf("hard split lost/altered content: got %d runes, want %d", len([]rune(got)), len([]rune(content)))
	}
}

func TestSplitMessageHardSplitExactMultipleEmitsNoEmptyChunk(t *testing.T) {
	// A line of exactly 2x the cap must yield exactly 2 full chunks — a
	// trailing empty chunk would itself be a Discord 400 (empty message).
	content := strings.Repeat("y", 4000)

	chunks := splitMessage(content)
	if len(chunks) != 2 {
		t.Fatalf("want 2 chunks, got %d: lens %v", len(chunks), chunkRuneLens(chunks))
	}
	for i, c := range chunks {
		if n := len([]rune(c)); n != 2000 {
			t.Fatalf("chunk %d has %d runes, want exactly 2000", i, n)
		}
	}
	if got := strings.Join(chunks, ""); got != content {
		t.Fatal("hard split lost/altered content")
	}
}

func TestSplitMessageOversizedLineAmidNormalLinesPreservesAll(t *testing.T) {
	// An oversized line sandwiched between normal lines: every chunk under
	// the cap, no formatted-event line lost, order kept.
	long := strings.Repeat("z", 2500)
	content := "before\n" + long + "\nafter"

	chunks := splitMessage(content)
	for i, c := range chunks {
		if n := len([]rune(c)); n > 2000 {
			t.Fatalf("chunk %d has %d runes, want <= 2000", i, n)
		}
	}
	// The exact separator per chunk boundary varies (hard split inserts
	// nothing; a line boundary re-inserts "\n"), so assert content survival:
	// each original piece present, in order, in the no-separator rejoin.
	joined := strings.Join(chunks, "")
	for _, want := range []string{"before", long, "after"} {
		idx := strings.Index(joined, want)
		if idx < 0 {
			t.Fatalf("piece %q... missing from rejoined chunks", want[:min(20, len(want))])
		}
		joined = joined[idx+len(want):]
	}
}

// chunkRuneLens is a test-failure debugging aid.
func chunkRuneLens(chunks []string) []int {
	out := make([]int, len(chunks))
	for i, c := range chunks {
		out[i] = len([]rune(c))
	}
	return out
}

// TestPostChunksSendsSequentiallyAndPropagatesFirstError proves the
// injectable-send half of NewBridgePoster (mirrors notify.go's Notifier.send
// pattern) without needing a live discordgo session: it drives postChunks
// with an oversized batch and a send func that fails on the second chunk,
// and checks (a) chunks were sent in order, (b) the first error is returned,
// (c) no chunk after the failing one was attempted.
func TestPostChunksSendsSequentiallyAndPropagatesFirstError(t *testing.T) {
	line := strings.Repeat("b", 1000)
	content := strings.Join([]string{line, line, line}, "\n")

	var sent []string
	wantErr := errors.New("discord 500")
	send := func(chunk string) error {
		sent = append(sent, chunk)
		if len(sent) == 2 {
			return wantErr
		}
		return nil
	}

	err := postChunks(content, send)
	if !errors.Is(err, wantErr) {
		t.Fatalf("postChunks error = %v, want %v", err, wantErr)
	}
	if len(sent) != 2 {
		t.Fatalf("want exactly 2 chunks attempted before stopping on error, got %d: %#v", len(sent), sent)
	}
}

func TestPostChunksAllSucceedReturnsNil(t *testing.T) {
	var sent []string
	send := func(chunk string) error {
		sent = append(sent, chunk)
		return nil
	}
	if err := postChunks("hello\nworld", send); err != nil {
		t.Fatalf("postChunks: %v", err)
	}
	if len(sent) != 1 || sent[0] != "hello\nworld" {
		t.Fatalf("want single unsplit chunk sent, got %#v", sent)
	}
}

// ---- NewBridgeCP: WakeOnJoin = ListServers + pickByID -------------------

// TestBridgeCPWakeOnJoinReadsTheServersFlag: the sleep note's wake promise is
// only as good as this read — it must be the named server's own flag, both
// ways, never another server's.
func TestBridgeCPWakeOnJoinReadsTheServersFlag(t *testing.T) {
	fake := &fakeBridgeCP{servers: []*pb.Server{
		{Id: "srv-on", WakeOnJoin: true},
		{Id: "srv-off", WakeOnJoin: false},
	}}
	cp := NewBridgeCP(fake)

	for id, want := range map[string]bool{"srv-on": true, "srv-off": false} {
		got, err := cp.WakeOnJoin(context.Background(), "acc-1", id)
		if err != nil {
			t.Fatalf("WakeOnJoin(%s): %v", id, err)
		}
		if got != want {
			t.Fatalf("WakeOnJoin(%s) = %v, want %v", id, got, want)
		}
	}
}

// TestBridgeCPWakeOnJoinMissingServerIsAnError: a server absent from the
// account's list has no flag to report — an error, never a guessed false/true.
func TestBridgeCPWakeOnJoinMissingServerIsAnError(t *testing.T) {
	fake := &fakeBridgeCP{servers: []*pb.Server{{Id: "srv-other", WakeOnJoin: true}}}
	cp := NewBridgeCP(fake)

	if _, err := cp.WakeOnJoin(context.Background(), "acc-1", "srv-missing"); err == nil {
		t.Fatal("want an error for a server missing from the account's list, got nil")
	}

	wantErr := errors.New("rpc down")
	cp = NewBridgeCP(&fakeBridgeCP{serversErr: wantErr})
	if _, err := cp.WakeOnJoin(context.Background(), "acc-1", "srv-1"); !errors.Is(err, wantErr) {
		t.Fatalf("want ListServers error propagated, got %v", err)
	}
}
