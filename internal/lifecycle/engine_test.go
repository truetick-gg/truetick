package lifecycle

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/docker/go-connections/nat"
)

func TestNewDockerEngineDefaultStopTimeout(t *testing.T) {
	e, err := NewDockerEngine()
	if err != nil {
		t.Fatalf("NewDockerEngine: %v", err)
	}
	if e.stopTimeout != 30*time.Second {
		t.Fatalf("stopTimeout = %v, want 30s", e.stopTimeout)
	}
}

func TestFakeEngineRecordsCalls(t *testing.T) {
	e := NewFakeEngine()
	if err := e.Start(context.Background(), "mc_s1"); err != nil {
		t.Fatal(err)
	}
	if !e.IsRunning("mc_s1") {
		t.Fatal("expected mc_s1 running after Start")
	}
	if err := e.Stop(context.Background(), "mc_s1"); err != nil {
		t.Fatal(err)
	}
	if e.IsRunning("mc_s1") {
		t.Fatal("expected mc_s1 stopped after Stop")
	}
}

func TestFakeEngineCreateRemove(t *testing.T) {
	e := NewFakeEngine()
	ctx := context.Background()
	spec := ContainerSpec{Name: "mc_s1", Image: "itzg/minecraft-server", HostPort: 25600, MemoryMB: 4096, CPUs: 1}
	if err := e.Create(ctx, spec); err != nil {
		t.Fatal(err)
	}
	got, ok := e.Created("mc_s1")
	if !ok || got.HostPort != 25600 || got.MemoryMB != 4096 {
		t.Fatalf("created = %+v ok=%v", got, ok)
	}
	if err := e.Remove(ctx, "mc_s1"); err != nil {
		t.Fatal(err)
	}
	if !e.Removed("mc_s1") {
		t.Fatal("not removed")
	}
}

func TestFakeEngineStatus(t *testing.T) {
	eng := NewFakeEngine()
	ctx := context.Background()

	if st, err := eng.Status(ctx, "ghost"); err != nil || st != ContainerMissing {
		t.Fatalf("never-created: st=%v err=%v, want missing", st, err)
	}
	_ = eng.Create(ctx, ContainerSpec{Name: "c1"})
	if st, _ := eng.Status(ctx, "c1"); st != ContainerStopped {
		t.Fatalf("created: st=%v, want stopped", st)
	}
	_ = eng.Start(ctx, "c1")
	if st, _ := eng.Status(ctx, "c1"); st != ContainerRunning {
		t.Fatalf("started: st=%v, want running", st)
	}
	_ = eng.Stop(ctx, "c1")
	if st, _ := eng.Status(ctx, "c1"); st != ContainerStopped {
		t.Fatalf("stopped: st=%v, want stopped", st)
	}
	_ = eng.Remove(ctx, "c1")
	if st, _ := eng.Status(ctx, "c1"); st != ContainerMissing {
		t.Fatalf("removed: st=%v, want missing", st)
	}

	_ = eng.Create(ctx, ContainerSpec{Name: "c1"}) // re-create after remove
	if st, _ := eng.Status(ctx, "c1"); st != ContainerStopped {
		t.Fatalf("re-created: st=%v, want stopped", st)
	}

	eng.SetStatusErr("c2", errors.New("boom"))
	if _, err := eng.Status(ctx, "c2"); err == nil {
		t.Fatal("expected injected status error")
	}
}

func TestFakeEngineWaitLogsEnv(t *testing.T) {
	e := NewFakeEngine()
	ctx := context.Background()

	// Create a container with known env.
	spec := ContainerSpec{
		Name: "mc_t1",
		Env:  map[string]string{"EULA": "TRUE", "MEMORY": "2G"},
	}
	if err := e.Create(ctx, spec); err != nil {
		t.Fatal(err)
	}
	_ = e.Start(ctx, "mc_t1")
	if !e.IsRunning("mc_t1") {
		t.Fatal("expected running before Wait")
	}

	// SetWaitResult + Wait: returns injected code and marks not-running.
	e.SetWaitResult("mc_t1", 42, nil)
	code, err := e.Wait(ctx, "mc_t1")
	if err != nil {
		t.Fatalf("Wait error: %v", err)
	}
	if code != 42 {
		t.Fatalf("Wait code = %d, want 42", code)
	}
	if e.IsRunning("mc_t1") {
		t.Fatal("expected not-running after Wait")
	}

	// Wait with injected error.
	injected := errors.New("container gone")
	e.SetWaitResult("mc_t1", -1, injected)
	_, err = e.Wait(ctx, "mc_t1")
	if !errors.Is(err, injected) {
		t.Fatalf("Wait err = %v, want injected error", err)
	}

	// Env: returns env from ContainerSpec.
	env, err := e.Env(ctx, "mc_t1")
	if err != nil {
		t.Fatalf("Env error: %v", err)
	}
	if env["EULA"] != "TRUE" || env["MEMORY"] != "2G" {
		t.Fatalf("Env = %v, want EULA=TRUE MEMORY=2G", env)
	}

	// Env: error for unknown container.
	if _, err := e.Env(ctx, "no_such"); err == nil {
		t.Fatal("expected error for unknown container")
	}

	// Logs: returns canned string.
	e.SetLogs("mc_t1", "Server started\nDone!")
	out, err := e.Logs(ctx, "mc_t1", 50)
	if err != nil {
		t.Fatalf("Logs error: %v", err)
	}
	if out != "Server started\nDone!" {
		t.Fatalf("Logs = %q, want canned string", out)
	}

	// Logs: empty string for container with no canned logs.
	out, err = e.Logs(ctx, "other", 50)
	if err != nil {
		t.Fatalf("Logs error for unknown: %v", err)
	}
	if out != "" {
		t.Fatalf("Logs for unknown = %q, want empty", out)
	}
}

func TestFakeEngineWaitUnknown(t *testing.T) {
	fe := NewFakeEngine()
	_, err := fe.Wait(context.Background(), "nonexistent")
	if err == nil {
		t.Fatal("expected error waiting on unknown container, got nil")
	}
}

func TestFakeEngineStats(t *testing.T) {
	e := NewFakeEngine()
	e.SetStats("mc_s1", ContainerStats{CPUUsageNanos: 5_000_000_000, MemUsageBytes: 1 << 30}, nil)

	got, err := e.Stats(context.Background(), "mc_s1")
	if err != nil {
		t.Fatalf("Stats: %v", err)
	}
	if got.CPUUsageNanos != 5_000_000_000 || got.MemUsageBytes != 1<<30 {
		t.Fatalf("got %+v", got)
	}

	if _, err := e.Stats(context.Background(), "nope"); err == nil {
		t.Fatal("want error for unknown container")
	}
}

// TestBuildPortBindings_ExtraPortsCannotOverwriteLoopback verifies that an ExtraPorts
// entry targeting container port 25575 (RCON) or 25565 (game) cannot overwrite the
// loopback-bound host binding — the skip-on-collision guard in buildPortBindings.
func TestBuildPortBindings_ExtraPortsCannotOverwriteLoopback(t *testing.T) {
	spec := ContainerSpec{
		HostPort:     25601,
		RconHostPort: 26601,
		ExtraPorts: []PortMapping{
			// Attempt to re-bind RCON to 0.0.0.0 (the attack vector).
			{ContainerPort: 25575, Proto: "tcp", HostPort: 27601, HostIP: "0.0.0.0"},
		},
	}
	_, m := buildPortBindings(spec)

	rcon := nat.Port("25575/tcp")
	if b, ok := m[rcon]; !ok || len(b) == 0 {
		t.Fatal("25575/tcp binding missing entirely")
	} else if b[0].HostIP != "127.0.0.1" {
		t.Fatalf("25575/tcp HostIP = %q, want 127.0.0.1 (extra port must not overwrite loopback)", b[0].HostIP)
	}

	game := nat.Port("25565/tcp")
	if b, ok := m[game]; !ok || len(b) == 0 {
		t.Fatal("25565/tcp binding missing entirely")
	} else if b[0].HostIP != "127.0.0.1" {
		t.Fatalf("25565/tcp HostIP = %q, want 127.0.0.1", b[0].HostIP)
	}
}

// gameHostPort must read back exactly what buildPortBindings wrote, under the
// same key: a mismatch reads "not published" and EnsureCurrent recreates the
// container on every wake (a proxy's game port is 25577/tcp, not 25565/tcp).
func TestGameHostPortReadsBackBuildPortBindings(t *testing.T) {
	cases := []struct {
		name     string
		spec     ContainerSpec
		askPort  int
		wantPort int
	}{
		{"default game port", ContainerSpec{HostPort: 25710, RconHostPort: 26710}, 0, 25710},
		{"default asked explicitly", ContainerSpec{HostPort: 25710, RconHostPort: 26710}, 25565, 25710},
		{"proxy on 25577", ContainerSpec{HostPort: 25720, GamePort: 25577, NoRcon: true}, 25577, 25720},
		{"proxy asked under the wrong key", ContainerSpec{HostPort: 25720, GamePort: 25577, NoRcon: true}, 0, 0},
		{"extra port on the game port cannot win", ContainerSpec{
			HostPort: 25710, RconHostPort: 26710,
			ExtraPorts: []PortMapping{{ContainerPort: 25565, Proto: "tcp", HostPort: 27710, HostIP: "0.0.0.0"}},
		}, 0, 25710},
	}
	for _, c := range cases {
		_, m := buildPortBindings(c.spec)
		if got := gameHostPort(m, c.askPort); got != c.wantPort {
			t.Errorf("%s: gameHostPort = %d, want %d", c.name, got, c.wantPort)
		}
	}
}

func TestBuildPortBindingsIncludesExtraUDP(t *testing.T) {
	spec := ContainerSpec{
		HostPort: 25601, RconHostPort: 26601,
		ExtraPorts: []PortMapping{
			{ContainerPort: 19132, Proto: "udp", HostPort: 27601, HostIP: "0.0.0.0"},
		},
	}
	set, m := buildPortBindings(spec)
	udp := nat.Port("19132/udp")
	if _, ok := set[udp]; !ok {
		t.Fatal("exposed set missing 19132/udp")
	}
	b, ok := m[udp]
	if !ok || len(b) != 1 || b[0].HostPort != "27601" || b[0].HostIP != "0.0.0.0" {
		t.Fatalf("binding wrong: %+v", b)
	}
	// game + rcon still present and loopback.
	if m[nat.Port("25565/tcp")][0].HostIP != "127.0.0.1" {
		t.Fatal("game port must stay loopback")
	}
}

// Bedrock NetherNet: 19132 over udp and tcp on one host port, plus an owner's
// own tcp/19132 row on another host port — all three must be bound.
func TestBuildPortBindingsSameContainerPortTwice(t *testing.T) {
	spec := ContainerSpec{
		HostPort: 25718, RconHostPort: 26718,
		ExtraPorts: []PortMapping{
			{ContainerPort: 19132, Proto: "tcp", HostPort: 27718, HostIP: "0.0.0.0"}, // owner's row, slot 0
			{ContainerPort: 19132, Proto: "udp", HostPort: 28218, HostIP: "0.0.0.0"},
			{ContainerPort: 19132, Proto: "tcp", HostPort: 28218, HostIP: "0.0.0.0"}, // bundle's twin
		},
	}
	_, m := buildPortBindings(spec)
	if b := m[nat.Port("19132/udp")]; len(b) != 1 || b[0].HostPort != "28218" {
		t.Fatalf("udp binding wrong: %+v", b)
	}
	tcp := m[nat.Port("19132/tcp")]
	if len(tcp) != 2 || tcp[0].HostPort != "27718" || tcp[1].HostPort != "28218" {
		t.Fatalf("both tcp bindings must survive: %+v", tcp)
	}
}

func TestContainerSpecDefaults(t *testing.T) {
	s := ContainerSpec{}
	if got := s.gamePortOrDefault(); got != "25565/tcp" {
		t.Errorf("gamePortOrDefault = %q, want 25565/tcp", got)
	}
	if got := s.dataMountOrDefault(); got != "/data" {
		t.Errorf("dataMountOrDefault = %q, want /data", got)
	}
	s = ContainerSpec{GamePort: 25577, DataMount: "/server", NoRcon: true}
	if got := s.gamePortOrDefault(); got != "25577/tcp" {
		t.Errorf("gamePortOrDefault = %q, want 25577/tcp", got)
	}
	if got := s.dataMountOrDefault(); got != "/server" {
		t.Errorf("dataMountOrDefault = %q, want /server", got)
	}
}

func TestParseTimestampedLogs_FirstLoad(t *testing.T) {
	raw := "2026-06-28T12:00:00.000000001Z [Server] Starting\n" +
		"2026-06-28T12:00:01.000000002Z [Server] Done (3.0s)!\n"
	lines, cursor := parseTimestampedLogs(raw, "", 2000)
	if len(lines) != 2 || lines[0] != "[Server] Starting" || lines[1] != "[Server] Done (3.0s)!" {
		t.Fatalf("lines = %#v", lines)
	}
	if cursor != "2026-06-28T12:00:01.000000002Z" {
		t.Fatalf("cursor = %q", cursor)
	}
}

func TestParseTimestampedLogs_SinceDropsCursorLineAndOlder(t *testing.T) {
	raw := "2026-06-28T12:00:01.000000002Z old-boundary\n" +
		"2026-06-28T12:00:02.000000003Z new-line\n"
	// since == the first line's ts: that line (and anything <=) must be dropped.
	lines, cursor := parseTimestampedLogs(raw, "2026-06-28T12:00:01.000000002Z", 2000)
	if len(lines) != 1 || lines[0] != "new-line" {
		t.Fatalf("lines = %#v (should drop the boundary line)", lines)
	}
	if cursor != "2026-06-28T12:00:02.000000003Z" {
		t.Fatalf("cursor = %q", cursor)
	}
}

func TestParseTimestampedLogs_NoNewKeepsCursor(t *testing.T) {
	raw := "2026-06-28T12:00:01.000000002Z only\n"
	lines, cursor := parseTimestampedLogs(raw, "2026-06-28T12:00:01.000000002Z", 2000)
	if len(lines) != 0 {
		t.Fatalf("expected no new lines, got %#v", lines)
	}
	if cursor != "2026-06-28T12:00:01.000000002Z" {
		t.Fatalf("cursor should stay at input since, got %q", cursor)
	}
}

func TestParseTimestampedLogs_CapsToLast(t *testing.T) {
	raw := ""
	for i := 0; i < 10; i++ {
		raw += "2026-06-28T12:00:0" + string(rune('0'+i)) + ".000000000Z line\n"
	}
	lines, _ := parseTimestampedLogs(raw, "", 3)
	if len(lines) != 3 {
		t.Fatalf("expected cap 3, got %d", len(lines))
	}
}

func TestBuildPortBindingsPublishesHeapPortOnLoopback(t *testing.T) {
	_, m := buildPortBindings(ContainerSpec{HostPort: 25601, RconHostPort: 27601, HeapHostPort: 29601})
	b, ok := m[nat.Port(fmt.Sprintf("%d/tcp", HeapExporterPort))]
	if !ok {
		t.Fatalf("heap exporter port not published: %v", m)
	}
	if b[0].HostIP != "127.0.0.1" || b[0].HostPort != "29601" {
		t.Fatalf("heap binding = %+v, want 127.0.0.1:29601", b[0])
	}
}

func TestBuildPortBindingsOmitsHeapPortWhenUnset(t *testing.T) {
	set, m := buildPortBindings(ContainerSpec{HostPort: 25601, RconHostPort: 27601})
	p := nat.Port(fmt.Sprintf("%d/tcp", HeapExporterPort))
	if _, ok := m[p]; ok {
		t.Fatalf("heap port published with HeapHostPort=0")
	}
	if _, ok := set[p]; ok {
		t.Fatalf("heap port exposed with HeapHostPort=0")
	}
}

// The host's /etc/resolv.conf on our OVH/Ubuntu boxes carries `search .`
// (systemd-resolved). Docker copies the host search list into the container
// verbatim, and netty's DNS resolver — used by the itzg installer to fetch
// NeoForge/Fabric — cannot parse it: appending the root domain yields an empty
// label and IDN.toASCII throws `Empty label is not a legal name`. The install
// step then dies with `Failed to install NeoForge` and the container exits 1,
// so a modded server fails to boot even though every file it needs is already
// on disk. Measured on eu-3 2026-08-04: 6 such failures for one server in a day.
//
// Docker's documented way to publish NO search list is the single-label value
// "." — verified live on eu-3 (Docker 29.7.1) and dev (29.6.1): with the flag
// the container's resolv.conf has no `search` line at all, without it the
// host's `search .` is copied through.
func TestBuildHostConfigDisablesDNSSearch(t *testing.T) {
	h := buildHostConfig(ContainerSpec{}, nil)
	if len(h.DNSSearch) != 1 || h.DNSSearch[0] != "." {
		t.Fatalf("DNSSearch = %v, want [\".\"] so the container inherits no search list", h.DNSSearch)
	}
}

// The DNS fix must not disturb the resource caps or the restart policy that
// admission and the crash-recovery reconciler depend on.
func TestBuildHostConfigKeepsResourcesAndRestartPolicy(t *testing.T) {
	h := buildHostConfig(ContainerSpec{MemoryMB: 2048, CPUs: 1.5, CPUShares: 512}, nil)
	if h.Memory != 2048*1024*1024 {
		t.Fatalf("Memory = %d, want %d", h.Memory, 2048*1024*1024)
	}
	if h.NanoCPUs != int64(1.5*1e9) {
		t.Fatalf("NanoCPUs = %d, want %d", h.NanoCPUs, int64(1.5*1e9))
	}
	if h.CPUShares != 512 {
		t.Fatalf("CPUShares = %d, want 512", h.CPUShares)
	}
	if h.RestartPolicy.Name != "no" {
		t.Fatalf("RestartPolicy = %q, want \"no\"", h.RestartPolicy.Name)
	}
}

// TestDockerStatsCarriesThrottlingCounters: the CFS counters Docker already
// sends must survive into ContainerStats. Before this task they were decoded
// and dropped.
func TestDockerStatsCarriesThrottlingCounters(t *testing.T) {
	body := `{"cpu_stats":{"cpu_usage":{"total_usage":1234},"throttling_data":{"periods":3529,"throttled_periods":42}},"memory_stats":{"usage":100}}`
	st, err := decodeContainerStats([]byte(body))
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !st.Throttle.Known {
		t.Fatal("Known=false with periods reported — a real measurement was recorded as unknown")
	}
	if st.Throttle.Periods != 3529 || st.Throttle.ThrottledPeriods != 42 {
		t.Fatalf("got %d/%d, want 42/3529", st.Throttle.ThrottledPeriods, st.Throttle.Periods)
	}
}

// TestDockerStatsZeroPeriodsIsUnknownNotClean: a container with no CPU quota
// reports zero periods. That is "we cannot tell", NOT "no throttling" — the
// second would clear the platform of blame on a measurement never taken.
func TestDockerStatsZeroPeriodsIsUnknownNotClean(t *testing.T) {
	body := `{"cpu_stats":{"cpu_usage":{"total_usage":1},"throttling_data":{"periods":0,"throttled_periods":0}},"memory_stats":{"usage":1}}`
	st, err := decodeContainerStats([]byte(body))
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if st.Throttle.Known {
		t.Fatal("zero periods reported as a known-clean measurement")
	}
}

func TestConsoleExecSpecRequiresPipe(t *testing.T) {
	if _, err := consoleExecSpec(map[string]string{"UID": "1000"}, "lp info"); !errors.Is(err, ErrConsoleUnsupported) {
		t.Fatalf("no CREATE_CONSOLE_IN_PIPE: want ErrConsoleUnsupported, got %v", err)
	}
	if _, err := consoleExecSpec(map[string]string{"CREATE_CONSOLE_IN_PIPE": "false", "UID": "1000"}, "lp info"); !errors.Is(err, ErrConsoleUnsupported) {
		t.Fatalf("pipe disabled: want ErrConsoleUnsupported, got %v", err)
	}
	// The shim refuses to run as root ("Exec needs to be run with user ID 1000"),
	// so a container that does not name its user is unsupported, NOT a root exec.
	if _, err := consoleExecSpec(map[string]string{"CREATE_CONSOLE_IN_PIPE": "true"}, "lp info"); !errors.Is(err, ErrConsoleUnsupported) {
		t.Fatalf("missing UID: want ErrConsoleUnsupported, got %v", err)
	}
}

func TestConsoleExecSpecPassesCommandAsOneArg(t *testing.T) {
	opts, err := consoleExecSpec(map[string]string{"CREATE_CONSOLE_IN_PIPE": "true", "UID": "1000"}, "lp user Notch info")
	if err != nil {
		t.Fatalf("consoleExecSpec: %v", err)
	}
	if opts.User != "1000" {
		t.Errorf("User = %q, want %q", opts.User, "1000")
	}
	// timeout wraps the shim in-container (verified present on both
	// itzg/minecraft-server:java21 and :java8) so a reader-less FIFO does not
	// leak a blocked process; the owner's command still stays ONE argv element.
	// The value must be consoleShimTimeout, strictly below consoleExecTimeout
	// (the Go context deadline) so the shim's exit code is actually observed.
	want := []string{"timeout", "3", "mc-send-to-console", "lp user Notch info"}
	if len(opts.Cmd) != len(want) {
		t.Fatalf("Cmd = %q, want %q", opts.Cmd, want)
	}
	for i := range want {
		if opts.Cmd[i] != want[i] {
			t.Errorf("Cmd[%d] = %q, want %q (command must stay ONE argv element — no shell)", i, opts.Cmd[i], want[i])
		}
	}
}

func TestConsoleExecErrorMapsShimDiagnosticExitsToUnsupported(t *testing.T) {
	// Exit 1 (FIFO missing) and exit 2 (wrong user) are the shim's own
	// diagnostic exits — the panel's fallback to RCON must still fire, so
	// these must wrap ErrConsoleUnsupported (errors.Is-matchable).
	for _, code := range []int{1, 2} {
		err := consoleExecError("mc_s1", code, "diagnostic output")
		if !errors.Is(err, ErrConsoleUnsupported) {
			t.Errorf("exit %d: want errors.Is(err, ErrConsoleUnsupported), got %v", code, err)
		}
	}
}

func TestConsoleExecErrorMapsTimeoutExitToUnsupported(t *testing.T) {
	// Exit 124 is what `timeout` (consoleShimTimeout) returns when it kills
	// mc-send-to-console for still blocking on the FIFO open(2) — i.e. no
	// reader ever showed up. Nothing was written to the console in that case,
	// so falling back to RCON cannot double-execute the command: map it onto
	// the same sentinel as the shim's own diagnostic exits so the panel falls
	// back instead of surfacing "Command failed".
	err := consoleExecError("mc_s1", 124, "")
	if !errors.Is(err, ErrConsoleUnsupported) {
		t.Errorf("exit 124: want errors.Is(err, ErrConsoleUnsupported), got %v", err)
	}
}

func TestConsoleExecErrorArbitraryExitIsNotUnsupported(t *testing.T) {
	// A genuine exec/daemon failure (e.g. OOM-killed) must surface as a real
	// error, NOT be silently swallowed into the RCON-fallback sentinel.
	err := consoleExecError("mc_s1", 137, "killed")
	if errors.Is(err, ErrConsoleUnsupported) {
		t.Errorf("exit 137 should NOT satisfy errors.Is(err, ErrConsoleUnsupported), got %v", err)
	}
	if err == nil || !strings.Contains(err.Error(), "137") {
		t.Errorf("error should mention the exit code, got %v", err)
	}
}

func TestConsoleTimeoutsOrdered(t *testing.T) {
	// consoleShimTimeout (the in-container timeout) must be strictly less than
	// consoleExecTimeout (the Go context deadline). If they are equal or inverted,
	// the Go deadline always fires first, making the shim's exit code (124, which
	// signals "FIFO had no reader") permanently unreachable. This breaks the
	// fallback-to-RCON path for unreadable console pipes.
	if consoleShimTimeout >= consoleExecTimeout {
		t.Fatalf(
			"consoleShimTimeout (%v) must be strictly less than consoleExecTimeout (%v): "+
				"if the shim timeout fires after the Go deadline, exit 124 is never observed "+
				"and console-pipe failures fall through without RCON fallback",
			consoleShimTimeout, consoleExecTimeout,
		)
	}
}
