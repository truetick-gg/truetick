package lifecycle

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/image"
	"github.com/docker/docker/client"
	"github.com/docker/docker/pkg/stdcopy"
	"github.com/docker/go-connections/nat"
)

// PortMapping is one extra host→container port binding (extra-ports feature).
type PortMapping struct {
	ContainerPort int
	Proto         string // "tcp" | "udp"
	HostPort      int
	HostIP        string // "0.0.0.0" for player-facing extra ports
}

// HeapExporterPort is the container-side port the read-only JMX exporter
// listens on. Fixed like RCON's 25575: the host side is what varies.
const HeapExporterPort = 9404

// ROMount is a read-only bind mount. Used for node-owned assets the customer
// must not be able to replace (the JMX exporter jar and its config): unlike
// DataDir, these live outside the SFTP-visible data dir.
type ROMount struct {
	HostPath      string
	ContainerPath string
}

// ContainerSpec describes a container to create.
type ContainerSpec struct {
	Name         string
	Image        string
	HostPort     int
	RconHostPort int
	MemoryMB     int
	CPUs         float64
	// CPUShares is the relative cpu weight under contention (docker
	// CpuShares; 0 = leave docker's default 1024). Model-B mechanics set it
	// proportional to the tier baseline; the hard cap moves to CPUs (burst).
	CPUShares  int64
	Env        map[string]string
	DataDir    string
	ExtraPorts []PortMapping

	// GamePort is the container-side game port ("" profile default 25565). A proxy
	// image (itzg/mc-proxy) listens on 25577 instead. DataMount is the container
	// path the server's data dir is bound to (/data for itzg/minecraft-server,
	// /server for itzg/mc-proxy). NoRcon skips publishing the RCON port entirely —
	// a proxy has no RCON (ADR-0050 §7).
	GamePort  int
	DataMount string
	NoRcon    bool

	// HeapHostPort publishes the in-container JMX exporter on
	// 127.0.0.1:HeapHostPort. 0 = heap metrics off for this container.
	HeapHostPort int
	ROMounts     []ROMount
}

// gamePortOrDefault returns the container-side game port, defaulting to the
// standard Minecraft port 25565/tcp when GamePort is unset.
func (s ContainerSpec) gamePortOrDefault() nat.Port {
	if s.GamePort > 0 {
		return nat.Port(fmt.Sprintf("%d/tcp", s.GamePort))
	}
	return nat.Port("25565/tcp")
}

// dataMountOrDefault returns the container path the data dir is bound to,
// defaulting to /data (itzg/minecraft-server) when DataMount is unset.
func (s ContainerSpec) dataMountOrDefault() string {
	if s.DataMount != "" {
		return s.DataMount
	}
	return "/data"
}

// DataMountPath is the container path the data dir is bound to.
func (s ContainerSpec) DataMountPath() string { return s.dataMountOrDefault() }

// DataBind is the exact bind entry Create writes for s's data dir, "" when s
// has none. One function, so Create and EnsureCurrent's bind-drift check can
// never disagree on its form (absolute, forward-slashed — see Create).
func (s ContainerSpec) DataBind() string {
	if s.DataDir == "" {
		return ""
	}
	hostDir := s.DataDir
	if abs, err := filepath.Abs(hostDir); err == nil {
		hostDir = abs
	}
	return filepath.ToSlash(hostDir) + ":" + s.dataMountOrDefault()
}

// Throttling carries the container cgroup's CFS throttle counters.
//
// Known=false means the engine reported no periods at all — the container
// has no CPU quota, or the runtime does not report them. A caller MUST NOT
// record !Known as "zero throttling": "we did not measure" and "we measured
// and it was clean" are opposite claims, and only the second one clears us.
// Same trap DirSizeMB's exists=false exists to avoid.
type Throttling struct {
	ThrottledPeriods uint64
	Periods          uint64
	Known            bool
}

// ContainerStats is a point-in-time resource reading for a container. CPU is
// cumulative (compute a rate by diffing two readings over wall time); memory is
// the current working set in bytes.
type ContainerStats struct {
	CPUUsageNanos uint64 // cumulative container CPU time, nanoseconds
	MemUsageBytes uint64 // working set: MemoryStats.Usage - inactive_file
	Throttle      Throttling
}

// ContainerStatus is the actual container state as reported by the engine,
// used by the reconciler (ADR-0016).
type ContainerStatus int

const (
	ContainerMissing ContainerStatus = iota
	ContainerStopped
	ContainerRunning
)

func (s ContainerStatus) String() string {
	switch s {
	case ContainerMissing:
		return "missing"
	case ContainerStopped:
		return "stopped"
	case ContainerRunning:
		return "running"
	default:
		return "unknown"
	}
}

// ErrConsoleUnsupported means the container cannot take console input: it was
// created without itzg's CREATE_CONSOLE_IN_PIPE, or it does not name the user
// the shim insists on. Callers fall back to RCON — they never escalate to a
// root exec, which the shim rejects anyway (exit 2).
var ErrConsoleUnsupported = errors.New("lifecycle: container has no console-in pipe")

// consoleExecTimeout bounds the exec's own Go context
// (dockerEngine.SendToConsole) — the wall-clock budget for the whole
// ContainerExecCreate/Attach/Inspect round trip, measured from before Env()
// and ExecCreate are even called. It does NOT bound the in-container
// `timeout` wrapper on mc-send-to-console; that is consoleShimTimeout, which
// must stay strictly below this value (see its doc comment) or the shim's
// own exit code — the signal that tells us the FIFO had no reader — would
// never be observed. The RCON path this replaces always dialled with an
// explicit timeout; this keeps that floor.
const consoleExecTimeout = 5 * time.Second

// consoleShimTimeout bounds the shim INSIDE the container and must stay
// strictly below consoleExecTimeout: the Go deadline starts earlier (before
// Env and ExecCreate), so an equal value would always fire first and the
// shim's own exit code — the thing that tells us the FIFO had no reader —
// would never be observed.
const consoleShimTimeout = 3 * time.Second

// consoleExecSpec builds the exec for one console-in write, or
// ErrConsoleUnsupported. Split out of SendToConsole so the argv and user rules
// are testable without a Docker daemon. cmd is passed as a SINGLE argv element:
// the shim does `echo "$@" > fifo`, so no shell ever sees the owner's text —
// the in-container `timeout` (verified present on both
// itzg/minecraft-server:java21 and :java8) bounds the shim itself in case the
// exec's own context deadline is somehow not honored by the daemon, and it
// fires before consoleExecTimeout so its exit code is actually observed.
func consoleExecSpec(env map[string]string, cmd string) (container.ExecOptions, error) {
	if env["CREATE_CONSOLE_IN_PIPE"] != "true" {
		return container.ExecOptions{}, ErrConsoleUnsupported
	}
	uid := env["UID"]
	if uid == "" {
		return container.ExecOptions{}, ErrConsoleUnsupported
	}
	return container.ExecOptions{
		User:         uid,
		Cmd:          []string{"timeout", strconv.Itoa(int(consoleShimTimeout / time.Second)), "mc-send-to-console", cmd},
		AttachStdout: true,
		AttachStderr: true,
	}, nil
}

// Engine abstracts container lifecycle operations.
type Engine interface {
	Create(ctx context.Context, spec ContainerSpec) error
	Start(ctx context.Context, container string) error
	Stop(ctx context.Context, container string) error
	Remove(ctx context.Context, name string) error
	// Status reports the observed container state. A missing container is
	// (ContainerMissing, nil); a non-nil error means the state could not be
	// determined (do not treat it as missing).
	Status(ctx context.Context, name string) (ContainerStatus, error)
	// Wait blocks until the container exits and returns its exit code.
	Wait(ctx context.Context, name string) (int64, error)
	// Logs returns the last tail lines of the container's combined output.
	Logs(ctx context.Context, name string, tail int) (string, error)
	// TailLogs returns container log lines since the cursor (RFC3339Nano ts), or the
	// last `tail` lines when since=="". Returns display-ready lines (timestamp
	// stripped), the new cursor, and whether the container is missing. tail 0 with
	// since=="" returns no lines but a cursor at the newest line ("from now").
	TailLogs(ctx context.Context, name, since string, tail int) (lines []string, cursor string, missing bool, err error)
	// Env returns the env vars the container was created with (k=v parsed).
	Env(ctx context.Context, name string) (map[string]string, error)
	// HostPort returns the host port the container was created to publish for
	// containerPort (0 = the default game port 25565/tcp); 0 = not published.
	// Read from the create-time bindings, so it answers for stopped containers.
	HostPort(ctx context.Context, name string, containerPort int) (int, error)
	// SendToConsole writes cmd to the container's console-in pipe, i.e. runs it
	// on the server's REAL console rather than over RCON. Returns
	// ErrConsoleUnsupported when the container has no pipe. There is no output:
	// everything the command prints, including a plugin's asynchronous reply,
	// goes to the container log.
	SendToConsole(ctx context.Context, name, cmd string) error
	// Stats returns a point-in-time resource reading for a running container.
	// A non-nil error (e.g. container missing/stopped) means "no reading".
	Stats(ctx context.Context, name string) (ContainerStats, error)
	// CPUResources reports the container's current CPU limits: hard cap in
	// cores (NanoCPUs/1e9; 0 = unlimited) and CpuShares weight (0 = docker
	// default). Missing container is an error.
	CPUResources(ctx context.Context, name string) (cpus float64, shares int64, err error)
	// UpdateResources changes the container's CPU cap and shares IN PLACE
	// (docker update — no recreate, no restart; works on running and
	// stopped containers). Memory is not touched.
	UpdateResources(ctx context.Context, name string, cpus float64, shares int64) error
	// Rename renames a container in place (docker rename) — no recreate, so
	// its port bindings and filesystem are untouched. Renaming a missing
	// container, or onto a name that exists, is an error, as the daemon says.
	Rename(ctx context.Context, oldName, newName string) error
	// Binds returns the container's bind entries (HostConfig.Binds) as the
	// daemon holds them — a rename keeps them, which is why EnsureCurrent reads
	// them (ADR-0083).
	Binds(ctx context.Context, name string) ([]string, error)
}

// fakeEngine is an in-memory Engine for tests.
type fakeEngine struct {
	mu           sync.Mutex
	running      map[string]bool
	starts       map[string]int
	created      map[string]ContainerSpec
	removed      map[string]bool
	statusErr    map[string]error
	bindsErr     map[string]error
	stopErr      map[string]error
	hostPortErr  map[string]error
	waitCode     map[string]int64
	waitErr      map[string]error
	logs         map[string]string
	tailLogs     map[string]string
	createFailsN int            // Create returns an error for the next N calls, then succeeds
	creates      map[string]int // count of Create calls per container name
	stats        map[string]fakeStat
	cpuRes       map[string]fakeCPURes // live CPU cap/shares, set on Create and mutated in place by UpdateResources
	updateCalls  map[string]int        // count of UpdateResources calls per container name
	consolePipe  map[string]bool       // whether name's container has a console-in pipe (test hook)
	consoleSent  map[string][]string   // commands delivered to name's console pipe, in order
	renames      []string              // "old->new" for every successful Rename, in order (test hook)
}

// fakeCPURes is the fakeEngine's in-memory record of a container's current
// CPU cap (cores) and CpuShares weight — mirrors what dockerEngine reads back
// from ContainerInspect after a Create or UpdateResources.
type fakeCPURes struct {
	cpus   float64
	shares int64
}

func NewFakeEngine() *fakeEngine {
	return &fakeEngine{
		running:     map[string]bool{},
		starts:      map[string]int{},
		created:     map[string]ContainerSpec{},
		removed:     map[string]bool{},
		statusErr:   map[string]error{},
		bindsErr:    map[string]error{},
		stopErr:     map[string]error{},
		hostPortErr: map[string]error{},
		waitCode:    map[string]int64{},
		waitErr:     map[string]error{},
		logs:        map[string]string{},
		creates:     map[string]int{},
		stats:       map[string]fakeStat{},
		cpuRes:      map[string]fakeCPURes{},
		updateCalls: map[string]int{},
		consolePipe: map[string]bool{},
		consoleSent: map[string][]string{},
	}
}

func (e *fakeEngine) Create(_ context.Context, spec ContainerSpec) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.creates[spec.Name]++
	if e.createFailsN > 0 {
		e.createFailsN--
		return fmt.Errorf("create %q: transient failure (test hook)", spec.Name)
	}
	e.created[spec.Name] = spec
	e.cpuRes[spec.Name] = fakeCPURes{cpus: spec.CPUs, shares: spec.CPUShares}
	delete(e.removed, spec.Name)
	return nil
}

// CPUResources returns the container's current CPU cap/shares, as set by
// Create and possibly mutated since by UpdateResources.
func (e *fakeEngine) CPUResources(_ context.Context, name string) (float64, int64, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	r, ok := e.cpuRes[name]
	if !ok {
		return 0, 0, fmt.Errorf("no such container %q", name)
	}
	return r.cpus, r.shares, nil
}

// UpdateResources mutates the container's recorded CPU cap/shares in place —
// it does not touch the Create record (id/env), mirroring dockerEngine's
// no-recreate `docker update` semantics.
//
// Including the one daemon rule that bites: a partial Resources update applies
// only NON-ZERO fields, so CPUShares: 0 leaves the container's existing weight
// alone (see dockerEngine.UpdateResources). Modelled here deliberately — with
// the fake storing the 0 instead, a caller that tries to roll a server back to
// the default weight by SENDING 0 looks like it succeeded, and the real
// failure (same dead update re-issued every reconcile tick, forever, while the
// weight never moves) cannot be reproduced in a test.
func (e *fakeEngine) UpdateResources(_ context.Context, name string, cpus float64, shares int64) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	cur, ok := e.cpuRes[name]
	if !ok {
		return fmt.Errorf("no such container %q", name)
	}
	e.updateCalls[name]++
	if shares == 0 {
		shares = cur.shares // zero field = "unchanged", as the daemon treats it
	}
	e.cpuRes[name] = fakeCPURes{cpus: cpus, shares: shares}
	return nil
}

// UpdateResourcesCalls returns the number of UpdateResources calls made for
// the named container (test hook for asserting model-B's off switch touches
// nothing).
func (e *fakeEngine) UpdateResourcesCalls(name string) int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.updateCalls[name]
}

// Rename moves every record the fake keeps for oldName to newName — a
// faithful model of `docker rename`: nothing is removed or recreated, only
// the values keyed on the container's name are relabeled.
//
// `creates` (the count of historical Create calls) is deliberately left
// under the old name and NOT moved: Phase 3's provisioner tests assert
// Creates(newName) == 0 to prove the rename did not recreate the container,
// which is only a meaningful proof if the fake does not migrate that
// counter. `removed` is likewise untouched for oldName (a rename is not a
// removal — Removed(oldName) must stay false), though any stale removed
// mark on newName (a name that was removed once and is being reused) is
// cleared, mirroring the same reset Create does.
func (e *fakeEngine) Rename(_ context.Context, oldName, newName string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	exists := func(n string) bool {
		if e.removed[n] {
			return false
		}
		_, created := e.created[n]
		return created || e.running[n] || e.starts[n] > 0
	}
	if !exists(oldName) {
		return fmt.Errorf("no such container %q", oldName)
	}
	if exists(newName) {
		return fmt.Errorf("container name %q is already in use", newName)
	}
	if v, ok := e.created[oldName]; ok {
		v.Name = newName
		e.created[newName] = v
		delete(e.created, oldName)
	}
	if e.running[oldName] {
		e.running[newName] = true
		delete(e.running, oldName)
	}
	if n := e.starts[oldName]; n > 0 {
		e.starts[newName] = n
		delete(e.starts, oldName)
	}
	if r, ok := e.cpuRes[oldName]; ok {
		e.cpuRes[newName] = r
		delete(e.cpuRes, oldName)
	}
	if err, ok := e.statusErr[oldName]; ok {
		e.statusErr[newName] = err
		delete(e.statusErr, oldName)
	}
	if err, ok := e.bindsErr[oldName]; ok {
		e.bindsErr[newName] = err
		delete(e.bindsErr, oldName)
	}
	if err, ok := e.stopErr[oldName]; ok {
		e.stopErr[newName] = err
		delete(e.stopErr, oldName)
	}
	if err, ok := e.hostPortErr[oldName]; ok {
		e.hostPortErr[newName] = err
		delete(e.hostPortErr, oldName)
	}
	if code, ok := e.waitCode[oldName]; ok {
		e.waitCode[newName] = code
		delete(e.waitCode, oldName)
	}
	if err, ok := e.waitErr[oldName]; ok {
		e.waitErr[newName] = err
		delete(e.waitErr, oldName)
	}
	if v, ok := e.logs[oldName]; ok {
		e.logs[newName] = v
		delete(e.logs, oldName)
	}
	if v, ok := e.tailLogs[oldName]; ok {
		e.tailLogs[newName] = v
		delete(e.tailLogs, oldName)
	}
	if v, ok := e.stats[oldName]; ok {
		e.stats[newName] = v
		delete(e.stats, oldName)
	}
	if n, ok := e.updateCalls[oldName]; ok {
		e.updateCalls[newName] = n
		delete(e.updateCalls, oldName)
	}
	if v, ok := e.consolePipe[oldName]; ok {
		e.consolePipe[newName] = v
		delete(e.consolePipe, oldName)
	}
	if v, ok := e.consoleSent[oldName]; ok {
		e.consoleSent[newName] = v
		delete(e.consoleSent, oldName)
	}
	delete(e.removed, newName)
	e.renames = append(e.renames, oldName+"->"+newName)
	return nil
}

// Renames lists the renames performed, "old->new", in order (test hook).
func (e *fakeEngine) Renames() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]string(nil), e.renames...)
}

func (e *fakeEngine) Remove(_ context.Context, name string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.removed[name] = true
	delete(e.running, name)
	return nil
}

func (e *fakeEngine) Created(name string) (ContainerSpec, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	s, ok := e.created[name]
	return s, ok
}

func (e *fakeEngine) Removed(name string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.removed[name]
}

func (e *fakeEngine) Start(_ context.Context, c string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.running[c] = true
	e.starts[c]++
	return nil
}

func (e *fakeEngine) Stop(_ context.Context, c string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.stopErr[c]; err != nil {
		return err
	}
	e.running[c] = false
	return nil
}

func (e *fakeEngine) IsRunning(c string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.running[c]
}

func (e *fakeEngine) Starts(c string) int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.starts[c]
}

// SetCreateFails makes the next n Create calls return an error before
// subsequent calls succeed (test hook for transient-failure retry).
func (e *fakeEngine) SetCreateFails(n int) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.createFailsN = n
}

// Creates returns the number of Create calls made for the named container.
func (e *fakeEngine) Creates(name string) int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.creates[name]
}

// SetStatusErr makes Status fail for the named container (test hook).
func (e *fakeEngine) SetStatusErr(name string, err error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.statusErr[name] = err
}

// SetBindsErr makes Binds fail for the named container (test hook).
func (e *fakeEngine) SetBindsErr(name string, err error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.bindsErr[name] = err
}

// SetStopErr makes Stop fail for the named container (test hook).
func (e *fakeEngine) SetStopErr(name string, err error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.stopErr[name] = err
}

// SetHostPortErr makes HostPort fail for the named container (test hook).
func (e *fakeEngine) SetHostPortErr(name string, err error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.hostPortErr[name] = err
}

// HostPort returns the game host port the container was created with — but,
// like docker, only when asked under the container port it was published on
// (0 and 25565 are the same key); any other key is "not published" (0).
func (e *fakeEngine) HostPort(_ context.Context, name string, containerPort int) (int, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.hostPortErr[name]; err != nil {
		return 0, err
	}
	spec, ok := e.created[name]
	if !ok {
		return 0, fmt.Errorf("no such container %q", name)
	}
	if spec.gamePortOrDefault() != (ContainerSpec{GamePort: containerPort}).gamePortOrDefault() {
		return 0, nil
	}
	return spec.HostPort, nil
}

// SetWaitResult makes Wait return the given code/err for name (test hook).
func (e *fakeEngine) SetWaitResult(name string, code int64, err error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.waitCode[name] = code
	e.waitErr[name] = err
}

// SetLogs sets the canned Logs output for name (test hook).
func (e *fakeEngine) SetLogs(name, out string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.logs[name] = out
}

type fakeStat struct {
	st  ContainerStats
	err error
}

// SetStats programs the Stats reading for name (test hook).
func (e *fakeEngine) SetStats(name string, st ContainerStats, err error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.stats[name] = fakeStat{st: st, err: err}
}

func (e *fakeEngine) Stats(_ context.Context, name string) (ContainerStats, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	fs, ok := e.stats[name]
	if !ok {
		return ContainerStats{}, fmt.Errorf("no stats for container %q", name)
	}
	return fs.st, fs.err
}

func (e *fakeEngine) Wait(_ context.Context, name string) (int64, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if _, ok := e.created[name]; !ok && e.starts[name] == 0 {
		return -1, fmt.Errorf("wait: no such container %q", name)
	}
	e.running[name] = false // a waited-on container has exited
	return e.waitCode[name], e.waitErr[name]
}

func (e *fakeEngine) Logs(_ context.Context, name string, _ int) (string, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.logs[name], nil
}

// SetTailLogs sets the canned TailLogs raw output for name (test hook).
// raw must be docker --timestamps formatted text.
func (f *fakeEngine) SetTailLogs(name, raw string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.tailLogs == nil {
		f.tailLogs = map[string]string{}
	}
	f.tailLogs[name] = raw
}

func (f *fakeEngine) TailLogs(_ context.Context, name, since string, tail int) ([]string, string, bool, error) {
	f.mu.Lock()
	raw, ok := f.tailLogs[name]
	f.mu.Unlock()
	if !ok {
		return nil, since, true, nil // unknown container → missing
	}
	lines, cursor := parseTimestampedLogs(raw, since, tailLogsMaxLines)
	return lines, cursor, false, nil
}

func (e *fakeEngine) Env(_ context.Context, name string) (map[string]string, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	spec, ok := e.created[name]
	if !ok {
		return nil, fmt.Errorf("no such container %q", name)
	}
	out := map[string]string{}
	for k, v := range spec.Env {
		out[k] = v
	}
	return out, nil
}

// Binds mirrors the daemon: the created spec IS the container's config, and a
// rename moves it to the new name without touching DataDir — exactly what a
// real `docker rename` does to HostConfig.Binds.
func (e *fakeEngine) Binds(_ context.Context, name string) ([]string, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.bindsErr[name]; err != nil {
		return nil, err
	}
	spec, ok := e.created[name]
	if !ok || e.removed[name] {
		return nil, fmt.Errorf("no such container %q", name)
	}
	var out []string
	if b := spec.DataBind(); b != "" {
		out = append(out, b)
	}
	return out, nil
}

func (e *fakeEngine) SendToConsole(_ context.Context, name, cmd string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.consolePipe[name] {
		return ErrConsoleUnsupported
	}
	e.consoleSent[name] = append(e.consoleSent[name], cmd)
	return nil
}

func (e *fakeEngine) Status(_ context.Context, name string) (ContainerStatus, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.statusErr[name]; err != nil {
		return ContainerMissing, err
	}
	if e.removed[name] {
		return ContainerMissing, nil
	}
	if e.running[name] {
		return ContainerRunning, nil
	}
	if _, ok := e.created[name]; ok {
		return ContainerStopped, nil
	}
	if e.starts[name] > 0 {
		return ContainerStopped, nil
	}
	return ContainerMissing, nil
}

// dockerEngine is the real Docker-backed Engine.
type dockerEngine struct {
	cli         *client.Client
	stopTimeout time.Duration
}

func NewDockerEngine() (*dockerEngine, error) {
	cli, err := client.NewClientWithOpts(client.FromEnv, client.WithAPIVersionNegotiation())
	if err != nil {
		return nil, err
	}
	// 30s grace before SIGKILL: a populated Paper world needs more than docker's
	// default 10s to flush chunks on SIGTERM (QA saw Exited(137) mid-save). The
	// graceful save itself is the PreStop RCON `save-all flush` (lifecycle.Hibernate).
	return &dockerEngine{cli: cli, stopTimeout: 30 * time.Second}, nil
}

// Ping verifies the Docker daemon is reachable. Deliberately not part of the
// Engine interface: it is a health probe for the process, not a lifecycle
// operation, and adding it to the interface would force every fake to grow a
// method none of them exercise.
func (e *dockerEngine) Ping(ctx context.Context) error {
	_, err := e.cli.Ping(ctx)
	return err
}

// buildPortBindings assembles the exposed-port set and host bindings for a spec:
// the loopback-bound game + rcon ports plus any 0.0.0.0-bound extra ports (TCP/UDP).
func buildPortBindings(spec ContainerSpec) (nat.PortSet, nat.PortMap) {
	gamePort := spec.gamePortOrDefault()
	set := nat.PortSet{gamePort: struct{}{}}
	m := nat.PortMap{
		gamePort: []nat.PortBinding{{HostIP: "127.0.0.1", HostPort: strconv.Itoa(spec.HostPort)}},
	}
	if !spec.NoRcon {
		rconPort := nat.Port("25575/tcp")
		set[rconPort] = struct{}{}
		m[rconPort] = []nat.PortBinding{{HostIP: "127.0.0.1", HostPort: strconv.Itoa(spec.RconHostPort)}}
	}
	if spec.HeapHostPort > 0 {
		heapPort := nat.Port(fmt.Sprintf("%d/tcp", HeapExporterPort))
		set[heapPort] = struct{}{}
		m[heapPort] = []nat.PortBinding{{HostIP: "127.0.0.1", HostPort: strconv.Itoa(spec.HeapHostPort)}}
	}
	core := make(map[nat.Port]bool, len(m))
	for cp := range m {
		core[cp] = true
	}
	for _, p := range spec.ExtraPorts {
		proto := p.Proto
		if proto == "" {
			proto = "tcp"
		}
		cp := nat.Port(fmt.Sprintf("%d/%s", p.ContainerPort, proto))
		if core[cp] {
			// never let an extra port overwrite the loopback game/rcon bindings
			continue
		}
		hostIP := p.HostIP
		if hostIP == "" {
			hostIP = "0.0.0.0"
		}
		// Two extra ports on one container port both get bound: an owner's own
		// tcp/19132 row must not swallow the Bedrock bundle's signaling twin,
		// which has to sit on the UDP row's host port (provision/bedrock.go).
		set[cp] = struct{}{}
		m[cp] = append(m[cp], nat.PortBinding{HostIP: hostIP, HostPort: strconv.Itoa(p.HostPort)})
	}
	return set, m
}

// buildHostConfig assembles the container HostConfig: resource caps, restart
// policy and the DNS search list. Binds are appended by the caller, which owns
// the host-path normalization.
//
// DNSSearch is pinned to [.] rather than left empty. Empty means "copy the
// host's search list", and our boxes' /etc/resolv.conf (systemd-resolved on
// Ubuntu 24.04) carries `search .`. glibc handles that; netty does not — the
// itzg installer's DNS resolver appends the root domain, gets an empty label,
// and IDN.toASCII throws `Empty label is not a legal name`. That surfaces as
// `[init] [ERROR] Failed to install NeoForge` and the container exits 1, so a
// modded server cannot boot even with every file already on disk. The failure
// is intermittent: netty only walks the search list after the direct query
// fails, which is why servers start fine most of the time (eu-3, 2026-08-04:
// six such failures for one server between 11:04 and 12:27).
//
// "." is docker's documented value for "publish no search list" — with it the
// container's resolv.conf has no `search` line at all. Verified live on eu-3
// (Docker 29.7.1) and dev-dedic (29.6.1) before this change was written.
func buildHostConfig(spec ContainerSpec, bindings nat.PortMap) *container.HostConfig {
	return &container.HostConfig{
		PortBindings: bindings,
		Resources: container.Resources{
			Memory:    int64(spec.MemoryMB) * 1024 * 1024,
			NanoCPUs:  int64(spec.CPUs * 1e9),
			CPUShares: spec.CPUShares, // 0 = leave docker's default (1024) — today's behavior bit-for-bit
		},
		RestartPolicy: container.RestartPolicy{Name: "no"},
		DNSSearch:     []string{"."},
		// Cap the log a game container can write. docker's default json-file
		// driver is UNBOUNDED: prod has seen 1.73 GB / 19.4M lines in 33 seconds
		// from a single server whose core rejected a command in a loop
		// (tealsmp, 2026-08-27), and the partition is shared with every other
		// tenant's world. dockerd's daemon.json would also work but is box-local
		// and untracked, so it would not survive a rebuild — this ships with the
		// code and applies to every node. 50m x 3 keeps the panel console's tail
		// useful (a crash's stack trace is still there when the owner opens the
		// tab) while bounding the worst case at 150 MB per container.
		LogConfig: container.LogConfig{
			Type:   "json-file",
			Config: map[string]string{"max-size": "50m", "max-file": "3"},
		},
	}
}

func (e *dockerEngine) Create(ctx context.Context, spec ContainerSpec) error {
	if _, _, err := e.cli.ImageInspectWithRaw(ctx, spec.Image); err != nil {
		rc, perr := e.cli.ImagePull(ctx, spec.Image, image.PullOptions{})
		if perr != nil {
			return fmt.Errorf("pull %s: %w", spec.Image, perr)
		}
		_, _ = io.Copy(io.Discard, rc)
		_ = rc.Close()
	}
	env := make([]string, 0, len(spec.Env))
	for k, v := range spec.Env {
		env = append(env, k+"="+v)
	}
	exposed, bindings := buildPortBindings(spec)
	cfg := &container.Config{
		Image:        spec.Image,
		Env:          env,
		ExposedPorts: exposed,
	}
	host := buildHostConfig(spec, bindings)
	// Docker bind host paths must be absolute + forward-slashed. DataBind
	// normalizes that (filepath.Join yields OS-native, possibly relative paths
	// on Windows, which the daemon rejects; no-op on Linux, the production
	// target) — the exact same expression EnsureCurrent's bind-drift check
	// compares against (ADR-0083), now in one place so the two can never
	// disagree on its form.
	if b := spec.DataBind(); b != "" {
		host.Binds = append(host.Binds, b)
	}
	for _, mnt := range spec.ROMounts {
		hostPath := mnt.HostPath
		if abs, err := filepath.Abs(hostPath); err == nil {
			hostPath = abs
		}
		host.Binds = append(host.Binds, filepath.ToSlash(hostPath)+":"+mnt.ContainerPath+":ro")
	}
	_, err := e.cli.ContainerCreate(ctx, cfg, host, nil, nil, spec.Name)
	return err
}

func (e *dockerEngine) Remove(ctx context.Context, name string) error {
	// Idempotent: removing an already-gone container is success. Without this,
	// Deprovision's `if Remove != nil { return }` bailed before the data/backup
	// RemoveAll whenever the container was already absent (e.g. an install_failed
	// server whose setup container was removed) — leaking the data dir on disk.
	if err := e.cli.ContainerRemove(ctx, name, container.RemoveOptions{Force: true}); err != nil && !cerrdefs.IsNotFound(err) {
		return err
	}
	return nil
}

func (e *dockerEngine) Rename(ctx context.Context, oldName, newName string) error {
	return e.cli.ContainerRename(ctx, oldName, newName)
}

func (e *dockerEngine) Start(ctx context.Context, c string) error {
	return e.cli.ContainerStart(ctx, c, container.StartOptions{})
}

func (e *dockerEngine) Stop(ctx context.Context, c string) error {
	secs := int(e.stopTimeout.Seconds())
	return e.cli.ContainerStop(ctx, c, container.StopOptions{Timeout: &secs})
}

func (e *dockerEngine) Status(ctx context.Context, name string) (ContainerStatus, error) {
	insp, err := e.cli.ContainerInspect(ctx, name)
	if err != nil {
		if cerrdefs.IsNotFound(err) {
			return ContainerMissing, nil
		}
		return ContainerMissing, err
	}
	if insp.State != nil && insp.State.Running {
		return ContainerRunning, nil
	}
	return ContainerStopped, nil
}

func (e *dockerEngine) Wait(ctx context.Context, name string) (int64, error) {
	statusCh, errCh := e.cli.ContainerWait(ctx, name, container.WaitConditionNotRunning)
	select {
	case err := <-errCh:
		return -1, err
	case st := <-statusCh:
		if st.Error != nil {
			return st.StatusCode, fmt.Errorf("wait: %s", st.Error.Message)
		}
		return st.StatusCode, nil
	case <-ctx.Done():
		return -1, ctx.Err()
	}
}

func (e *dockerEngine) Logs(ctx context.Context, name string, tail int) (string, error) {
	rc, err := e.cli.ContainerLogs(ctx, name, container.LogsOptions{
		ShowStdout: true, ShowStderr: true, Tail: strconv.Itoa(tail),
	})
	if err != nil {
		return "", err
	}
	defer rc.Close()
	var buf bytes.Buffer
	// demux the docker stream so 8-byte frame headers never reach user-facing errors
	if _, err := stdcopy.StdCopy(&buf, &buf, rc); err != nil {
		return "", err
	}
	const maxBytes = 64 * 1024
	b := buf.Bytes()
	if len(b) > maxBytes {
		b = b[len(b)-maxBytes:] // keep the tail — the final lines carry the actual error
	}
	return string(b), nil
}

// errIsNotFound reports whether err is a Docker "not found" error (container
// missing). Uses the same check as dockerEngine.Status (cerrdefs.IsNotFound).
func errIsNotFound(err error) bool {
	return cerrdefs.IsNotFound(err)
}

// parseTimestampedLogs converts docker `--timestamps` output into display lines
// (timestamp stripped) and the cursor (RFC3339Nano ts of the last kept line).
// When since != "", only lines strictly after `since` are kept (docker's --since
// is inclusive of the boundary, so the cursor line would otherwise repeat). Lines
// without a parseable leading timestamp are kept verbatim but never advance the
// cursor. Output is capped to the last maxLines.
func parseTimestampedLogs(raw, since string, maxLines int) (lines []string, cursor string) {
	cursor = since
	var sinceT time.Time
	haveSince := false
	if since != "" {
		if t, err := time.Parse(time.RFC3339Nano, since); err == nil {
			sinceT = t
			haveSince = true
		}
	}
	for _, ln := range strings.Split(raw, "\n") {
		if ln == "" {
			continue
		}
		ts, rest, ok := strings.Cut(ln, " ")
		if !ok {
			lines = append(lines, ln)
			continue
		}
		t, err := time.Parse(time.RFC3339Nano, ts)
		if err != nil {
			lines = append(lines, ln) // not timestamped — keep verbatim
			continue
		}
		if haveSince && !t.After(sinceT) {
			continue // boundary line or older
		}
		lines = append(lines, rest)
		cursor = ts
	}
	if maxLines > 0 && len(lines) > maxLines {
		lines = lines[len(lines)-maxLines:]
	}
	return lines, cursor
}

// tailLogsMaxLines is the most lines one TailLogs call returns. It is also the
// tail an incremental read asks dockerd for, so the daemon's work and the
// parser's cap are one number and cannot drift apart.
const tailLogsMaxLines = 2000

func (e *dockerEngine) TailLogs(ctx context.Context, name, since string, tail int) ([]string, string, bool, error) {
	opts := container.LogsOptions{ShowStdout: true, ShowStderr: true, Timestamps: true}
	// A first load with tail 0 means "no backlog, follow from now" (the Discord
	// bridge's stream, SSE ?tail=0). dockerd answers tail=0 with NO lines, so the
	// cursor used to stay "" and every later poll was another tail-0 read: the
	// stream never delivered a line (live container 2026-09-23: 81 printed, 0
	// delivered). Read the newest line only, to anchor the cursor on the
	// daemon's own clock, and drop it.
	anchorOnly := since == "" && tail == 0
	switch {
	case since != "":
		// Incremental: everything after the cursor (the parser drops the
		// boundary), bounded. With no tail dockerd reads the whole log — every
		// rotated json-file from byte 0, each entry decoded before since= drops
		// it (moby daemon/logs.go, loggerutils getTailFiles and forwarder.Do):
		// up to max-size × max-file per poll, polled once a second for as long
		// as a bridged server runs or a console is open, on dockerd's CPU,
		// which no container's --cpus covers. A tail makes it read backwards
		// from the end instead. The parser keeps the newest tailLogsMaxLines
		// anyway, so the bound changes the cost of a poll, not its answer.
		opts.Since = since
		opts.Tail = strconv.Itoa(tailLogsMaxLines)
	case anchorOnly:
		opts.Tail = "1"
	default:
		opts.Tail = strconv.Itoa(tail) // first load: last N lines
	}
	rc, err := e.cli.ContainerLogs(ctx, name, opts)
	if err != nil {
		if errIsNotFound(err) {
			return nil, since, true, nil // container missing (never started / removed)
		}
		return nil, since, false, err
	}
	defer rc.Close()
	var buf bytes.Buffer
	if _, err := stdcopy.StdCopy(&buf, &buf, rc); err != nil {
		return nil, since, false, err
	}
	lines, cursor := parseTimestampedLogs(buf.String(), since, tailLogsMaxLines)
	if anchorOnly {
		lines = nil
	}
	return lines, cursor, false, nil
}

func (e *dockerEngine) Env(ctx context.Context, name string) (map[string]string, error) {
	insp, err := e.cli.ContainerInspect(ctx, name)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	if insp.Config != nil {
		for _, kv := range insp.Config.Env {
			if i := strings.Index(kv, "="); i > 0 {
				out[kv[:i]] = kv[i+1:]
			}
		}
	}
	return out, nil
}

func (e *dockerEngine) HostPort(ctx context.Context, name string, containerPort int) (int, error) {
	insp, err := e.cli.ContainerInspect(ctx, name)
	if err != nil {
		return 0, err
	}
	// No HostConfig means we could not read the bindings — an error, so the
	// caller's "unreadable is not drift" rule applies, never a bogus 0.
	if insp.HostConfig == nil {
		return 0, fmt.Errorf("inspect %q: no host config", name)
	}
	// HostConfig bindings, not NetworkSettings.Ports: the latter is empty while
	// the container is stopped, which is exactly when EnsureCurrent asks.
	return gameHostPort(insp.HostConfig.PortBindings, containerPort), nil
}

// gameHostPort reads the host port bound for containerPort (0 = the default
// game port) out of bindings built by buildPortBindings; 0 = not published.
func gameHostPort(m nat.PortMap, containerPort int) int {
	key := ContainerSpec{GamePort: containerPort}.gamePortOrDefault()
	for _, b := range m[key] {
		if p, err := strconv.Atoi(b.HostPort); err == nil && p > 0 {
			return p
		}
	}
	return 0
}

// Binds returns the container's live HostConfig.Binds (a rename keeps them —
// ADR-0083). insp.ContainerJSONBase is the InspectResponse's embedded pointer
// (docker/docker v28.5.2's container.InspectResponse); guarded here since
// only Config/State are guaranteed present on every response shape.
func (e *dockerEngine) Binds(ctx context.Context, name string) ([]string, error) {
	insp, err := e.cli.ContainerInspect(ctx, name)
	if err != nil {
		return nil, err
	}
	if insp.ContainerJSONBase == nil || insp.HostConfig == nil {
		return nil, nil
	}
	return append([]string(nil), insp.HostConfig.Binds...), nil
}

func (e *dockerEngine) SendToConsole(ctx context.Context, name, cmd string) error {
	// Bound the whole exec: mc-send-to-console's `echo "$@" > fifo` blocks
	// forever on a reader-less FIFO, and an abandoned Docker exec is not
	// killed on its own when the caller gives up (consoleExecTimeout doc).
	ctx, cancel := context.WithTimeout(ctx, consoleExecTimeout)
	defer cancel()

	env, err := e.Env(ctx, name)
	if err != nil {
		return err
	}
	opts, err := consoleExecSpec(env, cmd)
	if err != nil {
		return err
	}
	created, err := e.cli.ContainerExecCreate(ctx, name, opts)
	if err != nil {
		return err
	}
	resp, err := e.cli.ContainerExecAttach(ctx, created.ID, container.ExecAttachOptions{})
	if err != nil {
		return err
	}
	defer resp.Close()
	var out bytes.Buffer
	if _, err := stdcopy.StdCopy(&out, &out, resp.Reader); err != nil {
		return err
	}
	insp, err := e.cli.ContainerExecInspect(ctx, created.ID)
	if err != nil {
		return err
	}
	if insp.ExitCode == 0 {
		return nil
	}
	return consoleExecError(name, int(insp.ExitCode), out.String())
}

// consoleExecError turns mc-send-to-console's non-zero exit code into the
// error SendToConsole returns. Split out so the mapping is testable without a
// Docker daemon. Exit 1 (FIFO missing — env said the pipe is on but the
// container has not reached start-finalExec yet, or was restarted
// out-of-band) and exit 2 (wrong user) are the shim's OWN diagnostic exits,
// independent of our CREATE_CONSOLE_IN_PIPE env check in consoleExecSpec.
// Exit 124 is what the in-container `timeout` (consoleShimTimeout) returns
// when it kills the shim for still blocking on the FIFO's open(2) — i.e. no
// reader ever showed up. That means nothing was written to the console, so
// the RCON fallback cannot double-execute the command: it is safe to map
// alongside the shim's own diagnostic exits. A Go context.DeadlineExceeded
// (consoleExecTimeout firing first, before the shim's own timeout can) is
// deliberately NOT given the same treatment anywhere in this package — there
// the write's fate is unknown, and falling back could run the command twice.
// Map these onto the same sentinel so the existing RCON fallback fires
// instead of a hard "Command failed" — today's (RCON-only) behavior is the
// floor. This wraps the sentinel (errors.Is-matchable): internal/cluster/node.go
// and internal/clustersvc/nodeserver.go both dispatch on errors.Is(err,
// ErrConsoleUnsupported). Any other exit code is a genuine exec/daemon error
// and surfaces unwrapped.
func consoleExecError(name string, exitCode int, out string) error {
	if exitCode == 1 || exitCode == 2 || exitCode == 124 {
		return fmt.Errorf("%w: mc-send-to-console on %s: exit %d: %s",
			ErrConsoleUnsupported, name, exitCode, strings.TrimSpace(out))
	}
	return fmt.Errorf("mc-send-to-console on %s: exit %d: %s", name, exitCode, strings.TrimSpace(out))
}

// decodeContainerStats turns one Docker stats body into our reading. Split out
// of Stats so the mapping is testable without a daemon.
func decodeContainerStats(body []byte) (ContainerStats, error) {
	var s container.StatsResponse
	if err := json.Unmarshal(body, &s); err != nil {
		return ContainerStats{}, err
	}
	mem := s.MemoryStats.Usage
	if inactive, ok := s.MemoryStats.Stats["inactive_file"]; ok && inactive <= mem {
		mem -= inactive // working set, excluding reclaimable page cache
	}
	return ContainerStats{
		CPUUsageNanos: s.CPUStats.CPUUsage.TotalUsage,
		MemUsageBytes: mem,
		Throttle: Throttling{
			ThrottledPeriods: s.CPUStats.ThrottlingData.ThrottledPeriods,
			Periods:          s.CPUStats.ThrottlingData.Periods,
			// Periods==0 means the cgroup reported no CFS periods at all.
			// Recording that as a clean zero would be an unmeasured alibi.
			Known: s.CPUStats.ThrottlingData.Periods > 0,
		},
	}, nil
}

func (e *dockerEngine) Stats(ctx context.Context, name string) (ContainerStats, error) {
	resp, err := e.cli.ContainerStatsOneShot(ctx, name)
	if err != nil {
		return ContainerStats{}, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return ContainerStats{}, err
	}
	return decodeContainerStats(raw)
}

func (e *dockerEngine) CPUResources(ctx context.Context, name string) (float64, int64, error) {
	info, err := e.cli.ContainerInspect(ctx, name)
	if err != nil {
		return 0, 0, err
	}
	if info.HostConfig == nil {
		return 0, 0, fmt.Errorf("inspect %q: missing host config", name)
	}
	return float64(info.HostConfig.NanoCPUs) / 1e9, info.HostConfig.CPUShares, nil
}

// UpdateResources changes the container's CPU cap and shares in place via
// `docker update` — no recreate, no restart, works on running and stopped
// containers.
//
// Memory contingency: docker's daemon-side merge for a partial Resources
// update is "apply only non-zero fields" (a bare CPU-only update should
// leave the existing memory limit untouched on a normally-behaved daemon).
// But the brief flags at least one observed SDK/daemon combination that
// rejected a CPU-only update on a container carrying a memory limit. Rather
// than assume the lenient merge behavior, we read the container's current
// Memory back from a fresh Inspect and pass it through unchanged on every
// update — one extra Inspect call, but it removes this whole risk class
// without needing to trust daemon-version-specific merge semantics. This
// path (not the bare alternative) is what Task 6's live DEV test verifies.
func (e *dockerEngine) UpdateResources(ctx context.Context, name string, cpus float64, shares int64) error {
	info, err := e.cli.ContainerInspect(ctx, name)
	if err != nil {
		return err
	}
	var mem int64
	if info.HostConfig != nil {
		mem = info.HostConfig.Memory
	}
	_, err = e.cli.ContainerUpdate(ctx, name, container.UpdateConfig{
		Resources: container.Resources{
			Memory:    mem,
			NanoCPUs:  int64(cpus * 1e9),
			CPUShares: shares,
		},
	})
	return err
}
