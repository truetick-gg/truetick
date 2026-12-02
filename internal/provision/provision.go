package provision

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"mchost/internal/levelnbt"
	"mchost/internal/lifecycle"
	"mchost/internal/mcver"
	"mchost/internal/rcon"
	"mchost/internal/serverprops"
	"mchost/internal/store"
)

// ensureCreateBackoff is the pause before EnsureCurrent retries a transient
// post-Remove Create failure once. Overridable in tests to keep them fast.
var ensureCreateBackoff = 500 * time.Millisecond

// ModsLister supplies the managed mods for a server (satisfied by *store.Store).
type ModsLister interface {
	ListServerMods(ctx context.Context, serverID string) ([]store.ServerMod, error)
}

type Config struct {
	Image          string
	DefaultVersion string
	// RconPassword is the node-wide dataPlane.rconPassword. With RconKey set it
	// is only the LEGACY password: containers created before per-server
	// passwords still carry it (the dialer falls back to it, rcon.DialServer),
	// and no new container gets it. BuildEnv writes whatever this field holds
	// into RCON_PASSWORD verbatim, which is why Spec hands BuildEnv a copy
	// carrying the server's own password (serverCfg).
	RconPassword string
	// RconKey is the node RCON key (rcon.LoadOrCreateKey) every container's own
	// RCON password is derived from (api-01), together with the salt of its RCON
	// port's current assignment, kept under DataRoot (rcon.SaltPath). Empty
	// keeps the node-wide RconPassword for every container, exactly as before,
	// and records no salts.
	RconKey       []byte
	CpusPerServer float64
	// CPUTiers right-sizes --cpus by the server's RAM (revises ADR-0011 §2).
	// nil → every server gets CpusPerServer (backward compatible).
	CPUTiers lifecycle.CPUTiers
	// BurstFactor/BurstCapCores arm model-B CPU mechanics (strategy W3): see
	// cpuPlan. A zero factor with no Burst column in CPUTiers means burst is
	// off, so the desired plan for every server is (tier baseline, docker's
	// default weight). It does NOT mean the reconcile stands down: both
	// EnsureCurrent and the reconcile ticker always read the live caps and
	// write only on drift, which is precisely what makes turning burst off a
	// rollback — running containers come back to baseline within one tick,
	// with no restart. A node whose config never carried burst therefore finds
	// no drift and issues no update.
	//
	// BurstCapCores is the node's usable cores (ceiling for the burst cap,
	// 0 = uncapped beyond the factor); wired from the node's Capacity (Task 4).
	BurstFactor    float64
	BurstCapCores  float64
	RconPortOffset int
	DataRoot       string
	BackupRoot     string
	CFAPIKey       string
	// CFAPIBase overrides the CurseForge API base URL for the itzg container
	// (ADR-0021 Worker proxy); "" → itzg's default api.curseforge.com.
	CFAPIBase string
	// ProxyProtocolToBackend enables PROXY protocol v2 on Paper/Purpur backends
	// (ADR-0023): BuildEnv emits PATCH_DEFINITIONS and Provision writes the patch file.
	ProxyProtocolToBackend bool
	// Extra-port derivation (extra-ports feature). See cmd/controlplane/config.go.
	ExtraPortBaseOffset    int
	ExtraPortStride        int
	MaxExtraPortsPerServer int
	// BedrockAdvertiseIP is the public IPv4 Bedrock players reach this node on,
	// announced by Geyser's NetherNet signaling (bedrock.go). Empty = Geyser is
	// left to find it itself, which behind Docker's port mapping gets the port
	// wrong.
	BedrockAdvertiseIP string
	// Profiles resolves a server's Type to a non-standard-Minecraft image
	// profile (proxy types like VELOCITY): ok=false means Type has no profile
	// and the server gets the legacy itzg/minecraft-server path unchanged. A
	// function rather than a map so provision doesn't need to know about
	// cmd/controlplane's YAML-override-over-builtin-defaults precedence
	// (config.profileFor) — it just asks. nil is treated the same as a func
	// that always returns ok=false.
	Profiles func(serverType string) (ImageProfile, bool)
	// HeapMetrics mounts a read-only JMX exporter into game containers so the
	// panel can show live heap usage instead of container RSS (which is a
	// constant under Aikar's AlwaysPreTouch). Disabled = today's behavior.
	HeapMetrics HeapMetricsConfig
	// SkipFatalMods drops install-fatal entries when building the container env.
	// Load-bearing ONLY for servers on the control node: on an agent the mods
	// arrive from the cluster spec already filtered, and every InstallState
	// there is "" (the verdict is not carried), so this is a no-op. Do not
	// "de-duplicate" it with the cluster.SpecFromStore filter — they cover
	// different paths.
	SkipFatalMods bool
}

// HeapMountPath is where the node's agent directory is mounted read-only
// inside the container. Outside the customer-writable data dir on purpose.
const HeapMountPath = "/mchost-agent"

// HeapMetricsConfig controls the optional read-only JMX heap exporter
// (assets/heap-exporter.yaml) mounted into game containers. AgentJar and
// ConfigFile must live in the SAME host directory — the Provisioner mounts
// that one directory read-only at HeapMountPath (see heapAgent).
type HeapMetricsConfig struct {
	Enabled    bool
	AgentJar   string // host path to jmx_prometheus_javaagent-<ver>.jar
	ConfigFile string // host path to the exporter yaml
	PortOffset int    // host port = server base port + PortOffset
}

// heapAgent returns the container-side agent description and the host port to
// publish, or (nil, 0) when heap metrics are off or the node's files are not
// in place. The disk check is deliberate: the exporter fails JVM STARTUP on an
// unreadable jar or yaml, so a half-rolled-out node must degrade to "no heap
// tile", never to "server will not boot".
func (p *Provisioner) heapAgent(basePort int) (*HeapAgent, int) {
	c := p.cfg.HeapMetrics
	if !c.Enabled || c.AgentJar == "" || c.ConfigFile == "" || c.PortOffset <= 0 {
		return nil, 0
	}
	for _, f := range []string{c.AgentJar, c.ConfigFile} {
		if _, err := os.Stat(f); err != nil {
			log.Printf("heap metrics: %s unreadable (%v) — running without the JMX exporter", f, err)
			return nil, 0
		}
	}
	return &HeapAgent{
		JarPath:    path.Join(HeapMountPath, filepath.Base(c.AgentJar)),
		ConfigPath: path.Join(HeapMountPath, filepath.Base(c.ConfigFile)),
	}, basePort + c.PortOffset
}

// ImageProfile mirrors cmd/controlplane's ImageProfile (config.go): how to run
// a non-standard-Minecraft container image for a server type. Duplicated here
// (rather than importing cmd/controlplane, which provision can't — main
// packages aren't importable) so provision.Config.Profiles has a concrete
// return type without a dependency inversion.
type ImageProfile struct {
	Image           string
	GamePort        int
	DataMount       string
	NoRcon          bool
	DefaultMemoryMB int
	PinEnv          map[string]string
}

// RconAddr derives the RCON host address from a server's game addr + offset.
func RconAddr(gameAddr string, offset int) (string, error) {
	i := strings.LastIndex(gameAddr, ":")
	if i < 0 {
		return "", fmt.Errorf("bad addr %q", gameAddr)
	}
	port, err := strconv.Atoi(gameAddr[i+1:])
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("127.0.0.1:%d", port+offset), nil
}

// rconSalt draws the salt of a new RCON port assignment. A variable only so
// tests can pin it and compare against passwords computed outside this code;
// production always draws 16 bytes from crypto/rand (rcon.NewSalt).
var rconSalt = rcon.NewSalt

// assignRconPort starts a NEW assignment of the RCON port that game port
// gamePort maps to, to server serverID: it records a fresh salt for it, named
// for serverID, replacing whatever the port's previous holder left
// (rcon.AssignSalt). Provision calls it for every port it hands out — create,
// re-provision and move-in all go through Provision, the only caller of the
// allocator — so a reused port never carries its previous holder's password
// (api-01, fix round 1). A port that reaches a server some other way is caught
// at that server's next start, where the salt's recorded server does not match
// (rconPassword). A node without a key records nothing.
func (p *Provisioner) assignRconPort(serverID string, gamePort int) error {
	if len(p.cfg.RconKey) == 0 {
		return nil
	}
	salt, err := rconSalt()
	if err != nil {
		return err
	}
	return rcon.AssignSalt(p.cfg.DataRoot, gamePort+p.cfg.RconPortOffset, serverID, salt)
}

// forgetRconSalts removes the RCON salts drawn for serverID on this node once
// its container is gone (rcon.ForgetSalts), so nothing it was given is left for
// whoever its port goes to next (delta review, rcon-stale-salt-reuse). By id,
// not by port: every production caller of Deprovision passes only the id and
// the container name. Best effort, like the dir removals: a salt left behind is
// harmless — EnsureSalt never hands a salt to a server it was not drawn for —
// so a failure is logged, not returned. A node without a key never touches
// .rcon (as in assignRconPort).
func (p *Provisioner) forgetRconSalts(serverID string) {
	if len(p.cfg.RconKey) == 0 {
		return
	}
	if _, err := rcon.ForgetSalts(p.cfg.DataRoot, serverID); err != nil {
		log.Printf("deprovision %s: forget rcon salt: %v (left in place; never handed to another server)", serverID, err)
	}
}

// rconPassword is the RCON password of server serverID on game port gamePort:
// on a node with a key, its own, derived from the salt of its RCON port's
// current assignment (rcon.ServerPassword); on a node without one, the
// node-wide RconPassword exactly as before per-server passwords existed. A port
// with no salt drawn for serverID — none yet (a container created before
// per-server passwords, at its first start after the release), or one drawn for
// a previous holder of the port that reached serverID without Provision — gets
// a fresh one here (rcon.EnsureSalt), which is what moves that server to a
// password of its own. The dialer derives the same value from the same salt
// file (rcon.DialServer), so the two can only agree.
func (p *Provisioner) rconPassword(serverID string, gamePort int) (string, error) {
	if len(p.cfg.RconKey) == 0 {
		return p.cfg.RconPassword, nil
	}
	rconPort := gamePort + p.cfg.RconPortOffset
	salt, err := rcon.EnsureSalt(p.cfg.DataRoot, rconPort, serverID, rconSalt)
	if err != nil {
		return "", fmt.Errorf("rcon password for port %d: %w", rconPort, err)
	}
	return rcon.ServerPassword(p.cfg.RconKey, rconPort, salt), nil
}

// serverCfg is the node config as one server's container env and Pumpkin
// config see it: RconPassword replaced by that server's own RCON password (for
// the RCON host port its game port maps to). BuildEnv and the Pumpkin config
// writers read the password from Config.RconPassword, so this is how they get
// the right one without a per-server parameter.
func (p *Provisioner) serverCfg(serverID string, gamePort int) (Config, error) {
	pw, err := p.rconPassword(serverID, gamePort)
	if err != nil {
		return Config{}, err
	}
	c := p.cfg
	c.RconPassword = pw
	return c, nil
}

// ExtraHostPort derives the host port for a server's slot-i extra port from its
// game host port, mirroring the RCON derivation (RconAddr). Never allocated.
func ExtraHostPort(gamePort, slot, baseOffset, stride int) int {
	return gamePort + baseOffset + slot*stride
}

// PortAllocator hands out free host ports from [from, to]. It reserves each
// allocated port until Release is called, so two concurrent provisions reading
// the same persisted-`used` snapshot can't both pick the same port (the TOCTOU
// between ListServers and the addr being committed).
type PortAllocator struct {
	mu       sync.Mutex
	from, to int
	reserved map[int]bool
}

func NewPortAllocator(from, to int) *PortAllocator {
	return &PortAllocator{from: from, to: to, reserved: map[int]bool{}}
}

// Allocate returns a free port not in `used` and not already reserved by an
// in-flight Allocate, and marks it reserved. The caller must Release it once
// the chosen port is either persisted (covered by future `used` snapshots) or
// the provision failed.
func (p *PortAllocator) Allocate(used []int) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	inUse := map[int]bool{}
	for _, u := range used {
		inUse[u] = true
	}
	for port := p.from; port <= p.to; port++ {
		if !inUse[port] && !p.reserved[port] {
			p.reserved[port] = true
			return port, nil
		}
	}
	return 0, fmt.Errorf("no free port in [%d,%d]", p.from, p.to)
}

// Release drops an in-flight reservation made by Allocate.
func (p *PortAllocator) Release(port int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.reserved, port)
}

// UsedPorts parses host ports out of server addrs ("host:port").
func UsedPorts(servers []store.Server) []int {
	out := []int{}
	for _, s := range servers {
		if s.Addr == "" {
			continue
		}
		if i := strings.LastIndex(s.Addr, ":"); i >= 0 {
			if port, err := strconv.Atoi(s.Addr[i+1:]); err == nil {
				out = append(out, port)
			}
		}
	}
	return out
}

// UsedPortsExcept returns UsedPorts minus the named server's own addr: on
// re-provision the server's stale port is actually free, and counting it
// would walk the allocation forward on every recreation.
func UsedPortsExcept(servers []store.Server, exceptID string) []int {
	others := make([]store.Server, 0, len(servers))
	for _, s := range servers {
		if s.ID != exceptID {
			others = append(others, s)
		}
	}
	return UsedPorts(others)
}

type Provisioner struct {
	eng   lifecycle.Engine
	ports *PortAllocator
	cfg   Config
	mods  ModsLister
	// now is overridable in tests; production always uses time.Now.
	now func() time.Time
	// removeAll is Clear's directory removal: os.RemoveAll, overridable in
	// tests to make one path fail.
	removeAll func(path string) error
}

func New(eng lifecycle.Engine, ports *PortAllocator, cfg Config, mods ModsLister) *Provisioner {
	return &Provisioner{eng: eng, ports: ports, cfg: cfg, mods: mods, now: time.Now, removeAll: os.RemoveAll}
}

// cpuPlan returns the container's hard cap and shares for a tier baseline and
// its burst cap. burst<=0: model-B off for this server — cap=baseline, shares 0
// (docker default), bit-identical to pre-W3. burst>0: cap=min(burst, capCores
// when capCores>0), shares=baseline*1024 (contention guarantee ∝ baseline).
//
// The 0 here means "docker's default weight", NOT "weight zero", and it must
// never be sent to the daemon verbatim — see dockerDefaultCPUShares.
func cpuPlan(baseline, burst, capCores float64) (float64, int64) {
	if burst <= 0 {
		return baseline, 0
	}
	cpus := burst
	if capCores > 0 && cpus > capCores {
		cpus = capCores
	}
	return cpus, int64(baseline * 1024)
}

// dockerDefaultCPUShares is the CpuShares weight docker gives a container that
// was created without an explicit one. It matters twice in the reconcile:
//
//  1. A partial `docker update` applies only NON-ZERO Resources fields (see
//     dockerEngine.UpdateResources), so sending CPUShares: 0 to roll a server
//     back to the default weight is a no-op the daemon silently swallows. The
//     inspect then reads the old weight back, the next tick sees the same
//     drift and re-issues the same dead update — forever, logging "cpu updated
//     in place" every tick while the shares half of the rollback never
//     happens. A rollback to the default must therefore be SENT as this value.
//  2. Because of (1), "running at the default weight" has TWO inspect
//     representations: a container nobody ever updated reads back
//     HostConfig.CpuShares == 0 (it was created without one), while a
//     container this reconcile has already rolled back reads back the 1024 we
//     wrote. Both are the same cgroup weight. cpuPlan's desired 0 must
//     therefore compare equal to EITHER, or the first pass after a rollback
//     would keep finding drift against its own write.
const dockerDefaultCPUShares int64 = 1024

// normalizeCPUShares folds "no explicit weight" (0 — both what cpuPlan returns
// with burst off and what an inspect reports for a container that was created
// without one) onto the weight docker actually runs such a container at. Used
// on BOTH sides of the drift compare and on the value sent to the daemon — see
// dockerDefaultCPUShares.
func normalizeCPUShares(shares int64) int64 {
	if shares == 0 {
		return dockerDefaultCPUShares
	}
	return shares
}

// cpuFor returns the CPU cap (cores) and CpuShares weight srv must run with
// under this node's CURRENT config: tier baseline, the tier's burst column or
// baseline×factor, the per-type burst opt-out, then cpuPlan.
//
// The one place those meet, called from both Spec (container create) and
// reconcileCPUFor (live drift), so a create and a reconcile can never disagree
// about the numbers. It is also why the reconcile needs no Spec: the CPU plan
// depends on nothing but srv.RamMB, srv.Type and cfg — no DB read, no disk
// read, no mod list.
func (p *Provisioner) cpuFor(srv store.Server) (float64, int64) {
	baseline := p.cfg.CPUTiers.CPUsForRAM(srv.RamMB, p.cfg.CpusPerServer)
	burst := p.cfg.CPUTiers.BurstForRAM(srv.RamMB, baseline, burstFactorFor(srv.Type, p.cfg.BurstFactor))
	if noBurstTypes[srv.Type] {
		burst = 0 // pinned to baseline whatever the table says (see noBurstTypes)
	}
	return cpuPlan(baseline, burst, p.cfg.BurstCapCores)
}

// noBurstTypes are server cores pinned to their tier baseline with no burst
// headroom, whatever dataPlane.burstFactor says.
//
// PUMPKIN is here because of a measurement, not a preference: on 2026-07-26 a
// Pumpkin container on DEV sat at ~100% of its CPU quota with zero players and
// no chunks loaded, sustained across repeated samples. Model B hands burst
// capacity to whoever is willing to use it, so a burst-eligible Pumpkin server
// would hold every idle core the cap allows, around the clock, taking the
// headroom that paying servers on the same node burst into. A hard cap keeps
// the anti-overselling invariant honest for its neighbours.
//
// ⚠️ That measurement describes sha-faf8c50 and no longer describes the image
// we run: on 2026-09-05, in the same container shape, sha-8d0d0d3 idled at
// 0.49–0.53% of one core (upstream PR #2524 stopped the TTY-less stdin task
// from busy-looping). The entry is kept deliberately — nothing has yet measured
// what a Pumpkin server does UNDER LOAD with burst available, and the community
// build shares nodes with paying servers — but the original reason is gone, so
// removing it is a capacity decision to take on a new measurement, not a
// cleanup to do in passing.
var noBurstTypes = map[string]bool{"PUMPKIN": true}

// burstFactorFor returns the burst multiplier to apply to a server of this
// type: 0 (hard cap at baseline) for a no-burst core, otherwise the node's
// configured factor.
func burstFactorFor(serverType string, configured float64) float64 {
	if noBurstTypes[serverType] {
		return 0
	}
	return configured
}

// logDroppedMods is the only instrument for a switched-on drop on the local
// path (review round 1, I1) — see cluster.logDroppedMods's doc for why the
// mod-verdict Discord alert alone cannot answer "did THIS boot drop
// anything, and what". One line, only when something was actually dropped:
// server id, count, and project ids. No account/customer PII.
func logDroppedMods(serverID string, dropped []store.ServerMod) {
	if len(dropped) == 0 {
		return
	}
	ids := make([]string, len(dropped))
	for i, m := range dropped {
		ids[i] = m.ProjectID
	}
	log.Printf("mod-skip %s: dropped %d install-fatal entry(s) from the container env: %s", serverID, len(dropped), strings.Join(ids, ","))
}

// Spec builds the container spec for srv at the given host port. setupOnly
// produces the SETUP_ONLY install-pass variant.
func (p *Provisioner) Spec(ctx context.Context, srv store.Server, port int, setupOnly bool) (lifecycle.ContainerSpec, error) {
	var mods []store.ServerMod
	if p.mods != nil {
		var err error
		mods, err = p.mods.ListServerMods(ctx, srv.ID)
		if err != nil {
			return lifecycle.ContainerSpec{}, fmt.Errorf("list mods: %w", err)
		}
	}
	// ListServerMods stays unfiltered (the panel's ListServerMods call goes
	// through the same lister) — this is the ONE place the container env is
	// built, so filtering here can never make an owner lose the ability to
	// see and remove the entry we are hiding from their container.
	if p.cfg.SkipFatalMods {
		var dropped []store.ServerMod
		mods, dropped = store.InstallableMods(mods)
		logDroppedMods(srv.ID, dropped)
	}
	ver := serverVersion(srv, p.cfg)
	dataDir := filepath.Join(p.cfg.DataRoot, srv.ID)
	// A profiled type (VELOCITY, …) gets BuildEnv's proxyEnv short-circuit
	// (env.go), which never consumes a heap agent — no -javaagent flag is ever
	// emitted for it. Resolve the profile BEFORE deciding whether to wire heap
	// metrics, so a profiled server never ends up with a mount/port and no
	// corresponding agent (mirrors NoRcon/GamePort/DataMount, which are already
	// profile-aware below).
	var profile ImageProfile
	profiled := false
	if p.cfg.Profiles != nil {
		profile, profiled = p.cfg.Profiles(srv.Type)
	}
	var heap *HeapAgent
	var heapPort int
	if !profiled {
		heap, heapPort = p.heapAgent(port)
	}
	// Each container gets its own RCON password, never the node-wide one
	// (api-01; serverCfg).
	sc, err := p.serverCfg(srv.ID, port)
	if err != nil {
		return lifecycle.ContainerSpec{}, err
	}
	env, err := BuildEnv(srv, mods, sc, setupOnly, p.installedFor(srv, ver), heap)
	if err != nil {
		return lifecycle.ContainerSpec{}, err
	}
	p.skipModrinthRun(srv, dataDir, env)
	// Image's JRE must match the MC version (itzg pins Java per tag).
	var extra []lifecycle.PortMapping
	for _, sp := range srv.Ports {
		extra = append(extra, lifecycle.PortMapping{
			ContainerPort: sp.ContainerPort,
			Proto:         sp.Proto,
			HostPort:      ExtraHostPort(port, sp.Slot, p.cfg.ExtraPortBaseOffset, p.cfg.ExtraPortStride),
			HostIP:        "0.0.0.0",
		})
	}
	extra = applyBedrockNetherNet(srv, p.cfg, env, extra)
	cpus, shares := p.cpuFor(srv)
	spec := lifecycle.ContainerSpec{
		Name: srv.Container, Image: imageForVersion(p.cfg.Image, ver), HostPort: port,
		RconHostPort: port + p.cfg.RconPortOffset,
		MemoryMB:     srv.RamMB, CPUs: cpus, CPUShares: shares,
		DataDir:    dataDir,
		Env:        env,
		ExtraPorts: extra,
	}
	if heap != nil {
		spec.HeapHostPort = heapPort
		// One mount covers both files: heapAgent only returns non-nil after
		// confirming both live on disk, and config validation (cmd/controlplane)
		// rejects a config where they don't share a directory.
		spec.ROMounts = []lifecycle.ROMount{{
			HostPath:      filepath.Dir(p.cfg.HeapMetrics.AgentJar),
			ContainerPath: HeapMountPath,
		}}
	}
	// A profiled type (VELOCITY, …) runs a different image entirely — swap it in
	// whole, not layered on top of imageForVersion's MC-JRE-tag logic, which
	// doesn't apply to a non-Minecraft image. GamePort/DataMount/NoRcon come
	// straight from the profile; provision adds no defaults of its own on top
	// (a partial/wrong profile should fail loudly via config validation, not get
	// silently patched here). profile/profiled were already resolved above (they
	// also gate whether heap metrics get wired), so this just applies them.
	if profiled {
		spec.Image = profile.Image
		spec.GamePort = profile.GamePort
		spec.DataMount = profile.DataMount
		spec.NoRcon = profile.NoRcon
	}
	return spec, nil
}

// HostPort parses the host port out of srv.Addr ("127.0.0.1:25601").
func HostPort(addr string) (int, error) {
	i := strings.LastIndex(addr, ":")
	if i < 0 {
		return 0, fmt.Errorf("bad addr %q", addr)
	}
	return strconv.Atoi(addr[i+1:])
}

// Provision allocates a port, creates the (stopped) container, and returns its
// addr. The chosen port stays reserved on success; the caller must
// ReleasePort(port) once the addr is persisted (so future `used` snapshots
// cover it). On any failure the reservation is released here.
//
// An existing <dataRoot>/<id> is taken as the server's own, as it is: that is
// right for every caller of this method — a re-provision after the container
// went missing, a move's target whose data was just imported. It is wrong for
// a server being CREATED, which must go through ProvisionFresh instead.
func (p *Provisioner) Provision(ctx context.Context, srv store.Server, usedPorts []int) (string, error) {
	port, err := p.ports.Allocate(usedPorts)
	if err != nil {
		return "", err
	}
	// Release the reservation on any error path below; on success it is the
	// caller's job (after the addr is committed).
	ok := false
	defer func() {
		if !ok {
			p.ports.Release(port)
		}
	}()
	// A port handed out here is a NEW assignment — to a new server, to this one
	// again (re-provision), or to one moving in — so it gets a new RCON password:
	// record a fresh salt now, while the port is reserved and before anything
	// renders the password (the Pumpkin seed below, the container env in Spec).
	// Until moments ago the port may have been another tenant's (api-01, fix
	// round 1).
	if err := p.assignRconPort(srv.ID, port); err != nil {
		return "", fmt.Errorf("rcon salt: %w", err)
	}
	dataDir := filepath.Join(p.cfg.DataRoot, srv.ID)
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return "", fmt.Errorf("data dir: %w", err)
	}
	if err := writeProxyProtocolPatch(p.cfg, srv, dataDir); err != nil {
		return "", fmt.Errorf("proxy-protocol patch: %w", err)
	}
	if err := writeGeyserConfigSeed(srv, p.cfg, dataDir); err != nil {
		return "", fmt.Errorf("seed geyser config: %w", err)
	}
	pumpkinCfg, err := p.serverCfg(srv.ID, port)
	if err != nil {
		return "", err
	}
	if err := writePumpkinConfigSeed(srv, pumpkinCfg, dataDir); err != nil {
		return "", fmt.Errorf("seed pumpkin config: %w", err)
	}
	if err := writeAcceptsTransfers(srv, dataDir); err != nil {
		return "", fmt.Errorf("accepts-transfers: %w", err)
	}
	if err := writeNetworkConfig(srv, p.cfg, dataDir); err != nil {
		return "", err
	}
	if err := writePresetSeed(srv, dataDir); err != nil {
		return "", fmt.Errorf("perf-preset seed: %w", err)
	}
	// A modpack server that hasn't finished installing gets its SETUP_ONLY
	// installer container; the install flow swaps it for the runnable one.
	setupOnly := srv.ModpackPlatform != "" && (srv.State == lifecycle.StateInstalling.DBString() || srv.State == lifecycle.StateInstallFailed.DBString())
	spec, err := p.Spec(ctx, srv, port, setupOnly)
	if err != nil {
		return "", err
	}
	if err := p.eng.Create(ctx, spec); err != nil {
		return "", err
	}
	ok = true
	return fmt.Sprintf("127.0.0.1:%d", port), nil
}

// ProvisionFresh is Provision for a server that is being CREATED — CreateServer
// is its only caller (through cluster.Router.ProvisionFresh, and on an agent
// node NodeService.Provision with StartRequest.fresh). Everything else stays on
// Provision: re-provision, a move's target, anything that already owns its
// data dir.
//
// For a brand-new id, whatever already sits at <dataRoot>/<id> belongs to
// somebody else: a deleted server whose dir survived, a failed move's
// half-copied target, an ops copy. Provision would boot the new server on it —
// their world, their plugins, their configs (prod audit 2026-09-23: eight such
// dirs, two of them customers' data from failed moves). The same goes for
// <backupRoot>/<id> (see claimFreshDirs). So before anything is allocated,
// both paths are made safe (planOrphanMove): an empty directory is reused, a
// non-empty one is moved aside to <root>/.orphans/<id>-<UTC time> with an
// ALERT, and anything that is not a plain directory refuses the create, with
// an ALERT, and nothing on either path is moved — both are checked before the
// first rename. Then it is an ordinary Provision.
//
// If that Provision fails, the data dir goes too. Provision seeds it
// (server.properties, config patches) before it creates the container, and
// CreateServer's rollback deletes only the row — so the seeds used to stay, and
// the next create of the id met a non-empty dir and raised a real ALERT over
// data that was nobody's (orphan-guard review, M-2). The claim left the dir
// absent, empty or moved aside, so everything in it now is this create's own.
func (p *Provisioner) ProvisionFresh(ctx context.Context, srv store.Server, usedPorts []int) (string, error) {
	if err := p.claimFreshDirs(srv.ID); err != nil {
		return "", err
	}
	addr, err := p.Provision(ctx, srv, usedPorts)
	if err != nil {
		if rerr := removeUnder(p.cfg.DataRoot, srv.ID); rerr != nil {
			log.Printf("fresh provision %s: the create failed (%v) and its data dir could not be removed: %v", srv.ID, err, rerr)
		}
		return "", err
	}
	return addr, nil
}

// ReleasePort frees the reservation held for a successfully-provisioned port,
// once its addr has been persisted (and is thus covered by future `used`
// snapshots). Safe to call with a port that was never reserved.
func (p *Provisioner) ReleasePort(port int) { p.ports.Release(port) }

func (p *Provisioner) Deprovision(ctx context.Context, srv store.Server) error {
	return p.deprovision(ctx, srv, false)
}

// DeprovisionKeepBackup removes the container and the data dir exactly like
// Deprovision, but does NOT remove the backup dir. It exists for the
// free-tier reaper (Task B5), which calls CreateAndRecordBackup immediately
// before deprovisioning: the old Deprovision wiped the whole backup
// directory in the same call, destroying the snapshot before the nightly
// offsite-mirror cron (which scans the backup directory on disk, not the
// DB) ever got a chance to copy it to R2 — a genuine data-loss bug. Any
// other caller that truly wants the backup gone too (e.g. the user's own
// "delete server" action) keeps using plain Deprovision.
//
// The kept dir leaves the id's path, though: it moves to
// <BackupRoot>/.orphans/<id>-reaped-<UTC stamp> (setAsideReapedBackup), which
// the offsite mirror uploads once to R2 orphans/<name>. Left at
// <BackupRoot>/<id> it went to worlds/<id> every night, and once the id was
// created again on another node, the reaped owner's world overwrote the new
// owner's off-box copy. A set-aside that fails is an ALERT and the returned
// error, and the dir stays where it was.
func (p *Provisioner) DeprovisionKeepBackup(ctx context.Context, srv store.Server) error {
	return p.deprovision(ctx, srv, true)
}

// serverDirs lists every directory on this node that belongs to serverID.
//
// It is more than the data dir: Restore and world-import extract into
// <dataRoot>/<id>.restore and <dataRoot>/<id>.import, which are SIBLINGS of
// the data dir, not children. A crash mid-extraction (OOM, agent restart,
// SIGKILL) leaves one behind, and deprovision used to remove only the data
// dir — so the leftover survived the server's deletion and became
// unreclaimable: nothing else in the repo references those suffixes, and the
// quota sweep measures strictly <dataRoot>/<serverID> (audit 2026-08-27).
//
// The data dir is first: its removal is what defines success, and a failure
// cleaning a leftover must not prevent it.
func serverDirs(dataRoot, serverID string) []string {
	base := filepath.Join(dataRoot, serverID)
	return []string{base, base + ".restore", base + ".import"}
}

// deprovision joins the id onto both roots and removes what it names, so the
// directories are touched only for an id that passes the server-id rule
// (checkServerID): an empty id is the data root itself — every server on the
// node — and ".." its parent. No caller is known to pass one — on 2026-09-24
// all 102 server rows in prod passed (read-only query on na-1 for ids that
// are empty, dot-led, "cluster", or hold anything but [a-z0-9-]: 0 rows) —
// which is why the refusal is here and not trusted to the callers.
//
// The refusal comes before the container too, and is an ALERT. The container
// name is built from the same id ("mc_"+id), and it is not safe either: the
// Docker SDK joins it into the request path, so an id like "a/../x" is a
// force-remove of container x — another tenant's, or the platform's own
// (orphan-guard review 4, I-2). Every caller deletes the row whatever
// deprovision answers (DeleteServer logs the error, the reaper pages it only
// in its half-done cases, the agent's handler discards it), so a refused id's
// container keeps running with nothing billing it — which is what the ALERT is
// for.
func (p *Provisioner) deprovision(ctx context.Context, srv store.Server, keepBackup bool) error {
	if err := checkServerID("deprovision", srv.ID); err != nil {
		orphanAlert(fmt.Errorf("%w — nothing removed, not even container %q: stop and remove it, and what is left of it under %s and %s, by hand", err, srv.Container, p.cfg.DataRoot, p.cfg.BackupRoot))
		return err
	}
	if err := p.eng.Remove(ctx, srv.Container); err != nil {
		return err
	}
	// Data dir first, then any staging leftovers a crashed restore/import left
	// beside it — those are siblings of the data dir and were surviving the
	// delete, invisible to the quota sweep and unreclaimable.
	dirs := serverDirs(p.cfg.DataRoot, srv.ID)
	if err := os.RemoveAll(dirs[0]); err != nil {
		log.Printf("deprovision %s: remove data dir: %v (disk may leak)", srv.ID, err)
	}
	for _, d := range dirs[1:] {
		if err := os.RemoveAll(d); err != nil {
			log.Printf("deprovision %s: remove staging %s: %v (disk may leak)", srv.ID, d, err)
		}
	}
	p.forgetRconSalts(srv.ID)
	if keepBackup {
		if err := p.setAsideReapedBackup(srv.ID); err != nil {
			// Not a plain directory was ALERTed where it was found
			// (planOrphanMove). Anything else is said here: the agent's RPC
			// handler discards this error, and the reaper keeps it only for its
			// half-done pages.
			if !errors.Is(err, errReapPathNotDir) {
				orphanAlert(fmt.Errorf("deprovision %s: the kept backup dir was not set aside and stays at %s, where the nightly offsite mirror keeps writing it to worlds/%s — move it into %s by hand: %w",
					srv.ID, filepath.Join(p.cfg.BackupRoot, srv.ID), srv.ID, filepath.Join(p.cfg.BackupRoot, OrphansDir), err))
			}
			return err
		}
		return nil
	}
	if err := os.RemoveAll(filepath.Join(p.cfg.BackupRoot, srv.ID)); err != nil {
		log.Printf("deprovision %s: remove backup dir: %v (disk may leak)", srv.ID, err)
	}
	return nil
}

// Clear removes everything this node holds under srv, like Deprovision, for
// the one caller that has to know it all went: a server move clearing its
// TARGET before it copies anything there, and taking its copy back after a
// failure (servermove.Deps.ClearTarget, through cluster.Router.ClearOnNode).
// Deprovision logs a directory it could not remove and reports success — right
// for DeleteServer and the free-tier reaper, whose delete must go through
// whatever the disk says, and wrong here: an archive left on the target sits
// next to the ones the move imports, and the backup sweep adopts it as a
// restore point (orphan-guard review, M-3). So Clear:
//
//   - refuses, touching nothing, while srv's container RUNS, or when the engine
//     cannot say whether it does. A move only takes a server the database says
//     is asleep, so a container running under its name on the target is not a
//     leftover the platform knows of: something started it around the
//     platform, and an operator has to look. This is NOT the guard against the
//     store and the routing cache naming different nodes (orphan-guard review,
//     I-1): the server is asleep then too, its container is stopped wherever it
//     lives, and this refusal does not fire. That move is refused by
//     servermove.Deps.NodeOf's agreement check (cmd/controlplane);
//   - returns the container removal's error;
//   - tries every directory — the data dir with its .restore/.import siblings,
//     and the backup dir — and returns each one it could not remove.
//
// The id is joined onto both roots, so it must pass the server-id rule first
// (checkServerID) — never the platform's own state beside the data.
func (p *Provisioner) Clear(ctx context.Context, srv store.Server) error {
	if err := checkServerID("clear", srv.ID); err != nil {
		return err
	}
	st, err := p.eng.Status(ctx, srv.Container)
	if err != nil {
		return fmt.Errorf("clear %s: cannot tell whether container %s is running: %w", srv.ID, srv.Container, err)
	}
	if st == lifecycle.ContainerRunning {
		return fmt.Errorf("clear %s: container %s is running — a running server is not a leftover, refusing to remove it", srv.ID, srv.Container)
	}
	if err := p.eng.Remove(ctx, srv.Container); err != nil {
		return fmt.Errorf("clear %s: remove container %s: %w", srv.ID, srv.Container, err)
	}
	dirs := serverDirs(p.cfg.DataRoot, srv.ID)
	if p.cfg.BackupRoot != "" {
		dirs = append(dirs, filepath.Join(p.cfg.BackupRoot, srv.ID))
	}
	var errs []error
	for _, d := range dirs {
		if err := p.removeAll(d); err != nil {
			errs = append(errs, fmt.Errorf("clear %s: remove %s: %w", srv.ID, d, err))
		}
	}
	p.forgetRconSalts(srv.ID)
	return errors.Join(errs...)
}

// ResetWorld deletes srv's world directories so itzg regenerates them from the
// current LEVEL_TYPE/GENERATOR_SETTINGS on the next start. Other data (mods,
// configs, server.properties) is left intact; missing dirs are a no-op. The
// caller must ensure the server is stopped. ctx is unused (kept for symmetry
// with Provision/Deprovision).
func (p *Provisioner) ResetWorld(_ context.Context, srv store.Server) error {
	dir := filepath.Join(p.cfg.DataRoot, srv.ID)
	// Reset the world the server ACTUALLY loads, not the default name. This used
	// to be hardcoded to the "world" family, which on a server with any other
	// level-name did two wrong things at once (audit 2026-08-27): it left the
	// active world untouched — so nothing regenerated while the panel reported
	// success — and it deleted `world/`, which on an imported server is the
	// previous world the import deliberately kept.
	level := srv.Properties["level-name"]
	if level == "" {
		level = "world"
	}
	// level-name is tenant-controlled (serverprops KindText historically checked
	// only length and newlines). A separator or a "."/".." segment would turn the
	// RemoveAll below into an escape out of the data dir — level-name=".." wiped
	// the whole data root (every server on the node), "../victim" a sibling
	// tenant's dir. serverprops.Validate now rejects such values at the API, and
	// applyHardcoreFlag guards the same way; refuse here too so a stale row or a
	// non-API path cannot reach the delete (defense in depth for the most
	// destructive op in the product).
	if serverprops.PathLikeLevelName(level) {
		return fmt.Errorf("reset world: refusing path-like level-name %q", level)
	}
	// Run every delete through the jail (os.OpenRoot): even a single-segment
	// level-name whose directory a tenant replaced with a symlink escaping the
	// data dir is refused ("path escapes from parent") instead of followed. A
	// missing data dir (server lives on another node, or nothing provisioned yet)
	// is a no-op, exactly as the pre-jail os.RemoveAll on a missing path was.
	j, err := openJail(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	defer j.close()
	for _, w := range levelnbt.WorldDirs(level) {
		if err := j.root.RemoveAll(w); err != nil {
			return fmt.Errorf("reset world %s: %w", w, err)
		}
	}
	return nil
}

// EnsureCurrent compares the desired container spec with the live container's
// env and recreates the container on drift (mods changed, version changed, …)
// — or when its data bind still names a directory a rename moved away
// (ADR-0083). Cheap (<1s) because /data is bind-mounted and survives
// recreation. Called from the lifecycle PreStart hook so every wake applies
// pending changes.
//
// Recreate is necessarily Remove-then-Create (Docker container names are
// unique), so a failure between the two leaves the server with no container;
// the reconciler's ContainerMissing→Reprovision path heals that on the next
// tick (ADR-0016).
func (p *Provisioner) EnsureCurrent(ctx context.Context, srv store.Server) error {
	port, err := HostPort(srv.Addr)
	if err != nil {
		return err
	}
	desired, err := p.Spec(ctx, srv, port, false)
	if err != nil {
		return err
	}
	dataDir := filepath.Join(p.cfg.DataRoot, srv.ID)

	// Decide the data-bind drift BEFORE any seed writer runs. This first
	// mattered because the pre-jail seed writers MkdirAll'd <dataRoot>/<id>
	// themselves, which made "the desired dir exists" true unconditionally and
	// hid a genuinely gone rename target (ADR-0083, fix round 1). Since B01/B02
	// every writer below opens the data dir as an os.Root, which cannot create
	// it, so none of them recreates a vanished dir; deciding first still gives a
	// gone rename target its own refusal instead of the first writer's "no such
	// file" (rename_test pins that ordering by message). What a vanished dir
	// does to each writer now: writeProxyProtocolPatch (Paper/Purpur >=1.19, not
	// a modpack, proxyProtocolToBackend on), writeGeyserConfigSeed (Bedrock on),
	// writeAcceptsTransfers (where it applies) and a network backend's render
	// (once its network's auth mode is known) RETURN an error, and EnsureCurrent
	// refuses the start rather than silently booting an empty world — the
	// project's stated preference (databind.go, service.go); the voice chat
	// config logs and the start continues; the hardcore patch, a VELOCITY
	// proxy's render and both network unwires are no-ops. The pre-jail proxy-
	// protocol patch, Geyser seed and voice chat seed recreated the dir as a
	// side effect instead.
	binds, err := p.eng.Binds(ctx, srv.Container)
	if err != nil {
		return fmt.Errorf("inspect binds: %w", err)
	}
	moved, err := dataBindAction(srv.ID, binds, desired)
	if err != nil {
		return err
	}

	if err := writeProxyProtocolPatch(p.cfg, srv, dataDir); err != nil {
		return fmt.Errorf("proxy-protocol patch: %w", err)
	}
	if err := writeGeyserConfigSeed(srv, p.cfg, dataDir); err != nil {
		return fmt.Errorf("seed geyser config: %w", err)
	}

	// Голосовой чат: доводим три ключа конфига SVC до значений, которые могут
	// работать (ADR-0070). Здесь же, где остальные сиды — контейнер ещё не
	// запущен, плагин выгружен. Ошибки внутри логируются и старт не роняют.
	applyVoiceChatConfig(srv, dataDir, desired.ExtraPorts)

	if err := writeAcceptsTransfers(srv, dataDir); err != nil {
		return fmt.Errorf("accepts-transfers: %w", err)
	}

	// Флаг хардкора живёт внутри мира, а не в server.properties, поэтому его
	// применяем здесь же, где и остальные сиды: контейнер ещё не запущен.
	// Ошибки внутри — логируются, старт не роняют (см. applyHardcoreFlag).
	applyHardcoreFlag(srv, dataDir)

	if err := writeNetworkConfig(srv, p.cfg, dataDir); err != nil {
		return err
	}
	// Pumpkin reads its RCON password from the seed-once pumpkin.toml, not the
	// env, so the env drift below can never move it to its own password (api-01)
	// — that happens here, before Pumpkin reads the file. Only on a node with a
	// key: without one there is no per-server password to move to.
	if len(p.cfg.RconKey) > 0 && srv.Type == "PUMPKIN" {
		pw, err := p.rconPassword(srv.ID, port)
		if err != nil {
			return fmt.Errorf("pumpkin rcon password: %w", err)
		}
		if err := syncPumpkinRconPassword(srv, pw, dataDir); err != nil {
			return fmt.Errorf("pumpkin rcon password: %w", err)
		}
	}
	actual, err := p.eng.Env(ctx, srv.Container)
	if err != nil {
		return fmt.Errorf("inspect env: %w", err)
	}
	// A profiled server's PinEnv keys (e.g. VELOCITY_VERSION) are dynamic and
	// not in the static managedEnvKeys list (env.go), so they're passed in
	// explicitly here rather than relying on that static list alone (F3).
	// desired.Env above already carries every key the CURRENT profile pins
	// (proxyEnv copies profile.PinEnv unconditionally), so this mainly makes
	// the check explicit for anyone reading/testing envDrift; it does not
	// reach a key a config edit dropped from PinEnv entirely, since that name
	// is no longer obtainable from "current" config once it's gone (see the
	// managedEnvKeys doc comment in env.go for the residual gap).
	var extraManaged []string
	if p.cfg.Profiles != nil {
		if profile, ok := p.cfg.Profiles(srv.Type); ok {
			for k := range profile.PinEnv {
				extraManaged = append(extraManaged, k)
			}
		}
	}
	// CPU cap/shares drift is fixed IN PLACE via docker update — never a
	// recreate (the data-bind decision above, envDrift and portDrift below are
	// the only recreate triggers). Independent of
	// the env-drift check (and so lives above its early return) since a
	// config-only burst rollout or rollback must reach every already-running
	// server without an env change to key off of. The compare runs
	// unconditionally, model B on or off: with it off the desired plan is
	// (tier baseline, docker default weight), so a node whose config never
	// carried burst finds no drift and issues no update, while a node that is
	// BEING disarmed rolls its containers back. The same helper runs from the
	// reconcile ticker for RUNNING servers (ReconcileCPUAll) — that is the
	// rollback button of spec 2026-09-09 §3.3: revert the table and every
	// server is back on the old caps within a tick, no restart.
	if _, err := p.reconcileCPUFor(ctx, srv, desired.CPUs, desired.CPUShares); err != nil {
		log.Printf("ensure-current %s: cpu reconcile failed (will retry next pass): %v", srv.ID, err)
	}
	if !moved && !envDrift(desired.Env, actual, extraManaged...) && !p.portDrift(ctx, srv, desired) {
		return nil
	}
	if err := p.eng.Remove(ctx, srv.Container); err != nil {
		return fmt.Errorf("remove for recreate: %w", err)
	}
	// The window between Remove and Create is the dangerous one: a Create
	// failure here leaves the server with no container mid-wake, so retry once
	// after a short backoff. A double failure still falls back to the
	// reconciler's ContainerMissing→Reprovision path (ADR-0016).
	if err := p.eng.Create(ctx, desired); err != nil {
		time.Sleep(ensureCreateBackoff)
		if err2 := p.eng.Create(ctx, desired); err2 != nil {
			return fmt.Errorf("ensure-current recreate %s: %w (reconciler will repair)", srv.ID, err2)
		}
	}
	return nil
}

// portDrift reports whether the container publishes its game port somewhere
// other than desired.HostPort (the port srv.Addr names, which the readiness
// probe and the edge dial). Env can match exactly while the port does not —
// a re-provision that moved the addr, or a container left over from before an
// agent restart — and then the server boots fine where nobody is looking. An
// unreadable binding is NOT drift: recreating on a guess is worse than keeping
// a container that is most likely right.
func (p *Provisioner) portDrift(ctx context.Context, srv store.Server, desired lifecycle.ContainerSpec) bool {
	got, err := p.eng.HostPort(ctx, srv.Container, desired.GamePort)
	if err != nil {
		log.Printf("ensure-current %s: read game port binding: %v (skipping port check)", srv.ID, err)
		return false
	}
	if got != desired.HostPort {
		log.Printf("ensure-current %s: container publishes :%d, addr wants :%d — recreating", srv.ID, got, desired.HostPort)
		return true
	}
	return false
}

// ReconcileCPU brings srv's live CPU cap/shares to what this node's current
// config says they must be, in place (docker update, never a recreate).
// Returns changed=true when an update was actually issued.
//
// Runs whether or not model B is armed: the desired plan with burst off is
// (tier baseline, docker default weight), so an unarmed node that never had
// burst finds no drift and writes nothing, while a node being DISARMED rolls
// its running containers back within one tick. The cost of that guarantee is
// one docker inspect per server per pass.
//
// Needs no Spec and no port: cpuFor depends only on srv.RamMB, srv.Type and
// cfg. Errors are returned, not logged — ReconcileCPUAll decides.
func (p *Provisioner) ReconcileCPU(ctx context.Context, srv store.Server) (bool, error) {
	cpus, shares := p.cpuFor(srv)
	return p.reconcileCPUFor(ctx, srv, cpus, shares)
}

// reconcileCPUFor is the single place CPU drift is compared and fixed — shared
// by EnsureCurrent (which passes the values from its already-built spec) and
// ReconcileCPU (which gets them from cpuFor). Never recreates the container.
func (p *Provisioner) reconcileCPUFor(ctx context.Context, srv store.Server, wantCPUs float64, wantShares int64) (bool, error) {
	curCPUs, curShares, err := p.eng.CPUResources(ctx, srv.Container)
	if err != nil {
		return false, err
	}
	// Compare the cap in integer nanos, not float cores: a fractional burst
	// could otherwise differ by an ULP after the NanoCPUs round-trip and fire
	// an idempotent update every pass. Compare the weight normalised, so
	// cpuPlan's 0 ("no explicit weight") and the 1024 an inspect reports for
	// it are one value on both sides — see dockerDefaultCPUShares.
	sendShares := normalizeCPUShares(wantShares)
	if int64(curCPUs*1e9) == int64(wantCPUs*1e9) && normalizeCPUShares(curShares) == sendShares {
		return false, nil
	}
	// sendShares, never wantShares: a literal 0 means "leave the weight alone"
	// to the daemon, which would make a rollback to the default weight loop
	// forever (dockerDefaultCPUShares, point 1).
	if err := p.eng.UpdateResources(ctx, srv.Container, wantCPUs, sendShares); err != nil {
		return false, err
	}
	log.Printf("ensure-current %s: cpu updated in place: %.2f cores / %d shares", srv.ID, wantCPUs, sendShares)
	return true, nil
}

// ReconcileCPUAll runs ReconcileCPU over servers (the caller passes only the
// RUNNING ones of this node) and returns how many were updated. A failure on
// one server is logged and does not stop the pass — a missing container is a
// normal race with hibernate.
func (p *Provisioner) ReconcileCPUAll(ctx context.Context, servers []store.Server) int {
	changed := 0
	for _, srv := range servers {
		ok, err := p.ReconcileCPU(ctx, srv)
		if err != nil {
			log.Printf("cpu-reconcile %s: %v", srv.ID, err)
			continue
		}
		if ok {
			changed++
		}
	}
	return changed
}

// proxyProtocolPatchJSON is the itzg patch payload that enables Paper's
// proxies.proxy-protocol flag (ADR-0023). PATCH_DEFINITIONS points at the
// .mchost-patches DIRECTORY, so each file must be a single PatchDefinition
// ({file, ops}) — NOT a PatchSet ({"patches":[...]}), which mc-image-helper only
// accepts when PATCH_DEFINITIONS names a single file. A PatchSet here makes
// mc-image-helper fail with `Unrecognized field "patches"` and the container
// crash-loops. Verified against the real itzg image's `mc-image-helper patch`
// (dot-path handles the hyphen in proxy-protocol). Package-level const so tests
// compare against it exactly.
const proxyProtocolPatchJSON = `{"file":"/data/config/paper-global.yml","ops":[{"$set":{"path":"$.proxies.proxy-protocol","value":true}}]}`

// buildUpdateWindow is how long an owner-initiated start keeps itzg's networked
// install path open. A time box rather than a flag someone clears: a failed
// install boot must never leave later PLAYER wakes depending on a vendor API,
// and a DB-less agent has no way to write a clear back. Generous against
// control<->agent clock skew and WatchServers sync lag; if the marker misses its
// window the update simply lands on the next owner start, which is not a failure.
const buildUpdateWindow = 2 * time.Minute

// installedFor reports the on-disk jar to boot from, or nil to let itzg run its
// normal networked install. nil inside the owner's update window is what lets a
// deliberate start pick up a newer build.
func (p *Provisioner) installedFor(srv store.Server, version string) *Installed {
	if JarUpdatable(srv) && p.inUpdateWindow(srv) {
		return nil
	}
	return ReadInstalled(filepath.Join(p.cfg.DataRoot, srv.ID), srv, version)
}

// inUpdateWindow reports whether the owner's update window (buildUpdateWindow)
// is open for srv right now: the one time a boot may depend on vendor APIs to
// pick up newer builds — the server jar's, and unpinned Modrinth projects'.
func (p *Provisioner) inUpdateWindow(srv store.Server) bool {
	at := srv.BuildUpdateRequestedAt
	return at != nil && !at.After(p.now()) && p.now().Sub(*at) < buildUpdateWindow
}

// skipModrinthRun drops MODRINTH_PROJECTS from env when the boot does not need
// mc-image-helper's modrinth run: outside the owner's update window, with the
// exact list already installed on disk (ModrinthOnDisk). itzg runs that command
// only while the variable exists (start-setupModpack: `[[ -v MODRINTH_PROJECTS ]]`),
// so its absence is the lever — the Modrinth counterpart of PAPER_CUSTOM_JAR.
// envDrift compares its presence, not only its value, so flipping between
// present and absent recreates the container, the same way the jar lever does.
//
// When the run is not skipped, the context it will resolve in is recorded, so
// a later boot can tell whether the manifest on disk came from this context.
func (p *Provisioner) skipModrinthRun(srv store.Server, dataDir string, env map[string]string) {
	list, ok := env["MODRINTH_PROJECTS"]
	if !ok || len(refSet(list)) == 0 {
		return
	}
	rc := modrinthContextOf(srv, env, serverVersion(srv, p.cfg))
	if !p.inUpdateWindow(srv) && ModrinthOnDisk(dataDir, list, rc) {
		delete(env, "MODRINTH_PROJECTS")
		return
	}
	if err := recordModrinthContext(dataDir, rc, p.now()); err != nil && !errors.Is(err, os.ErrNotExist) {
		log.Printf("provision: %s: record modrinth context: %v", srv.ID, err)
	}
}

// modrinthContextOf is the context a modrinth run for srv resolves in. Type
// is the server's own type rather than env's TYPE, which the installed-jar
// lever rewrites to CUSTOM without changing what itzg resolves for.
func modrinthContextOf(srv store.Server, env map[string]string, version string) modrinthContext {
	typ := srv.Type
	if typ == "" {
		typ = "PAPER"
	}
	rc := modrinthContext{Type: typ, Version: version}
	if srv.ModpackPlatform != "" {
		rc.Type, rc.Version = "", ""
		rc.Modpack = srv.ModpackPlatform + ":" + srv.ModpackRef + ":" + srv.ModpackVersion
		return rc
	}
	// The world only matters where itzg installs into it: datapacks, the
	// VANILLA family's loader. A plugin or mod server switching worlds keeps
	// its jars exactly where they were.
	if typ == "VANILLA" {
		rc.Level = env["LEVEL"]
		if rc.Level == "" {
			rc.Level = "world" // itzg's --world-directory default
		}
	}
	return rc
}

// InstalledJar reports the server jar already on this node's disk for srv, or
// ("", "") when nothing provably matches srv's version. Deliberately
// string-only so the cluster package can depend on it through a narrow
// interface without importing provision (see cluster.LocalProvisioner).
//
// Unlike installedFor, this ignores the owner's update window: it answers "what
// is on disk right now", which is what the panel prints. The window only ever
// decides how the NEXT boot behaves.
func (p *Provisioner) InstalledJar(srv store.Server) (build, jar string) {
	inst := ReadInstalled(filepath.Join(p.cfg.DataRoot, srv.ID), srv, serverVersion(srv, p.cfg))
	if inst == nil {
		return "", ""
	}
	return inst.Build, inst.Jar
}

// serverVersion resolves the Minecraft version for srv: its own, else the
// configured default. Single source shared by BuildEnv's VERSION, Spec's image
// pick and ReadInstalled's manifest check, so the three can never disagree
// about which version this server is supposed to be running.
func serverVersion(srv store.Server, cfg Config) string {
	if srv.Version != "" {
		return srv.Version
	}
	return cfg.DefaultVersion
}

// proxyProtoMinMajor/Minor pin the oldest Paper that HAS config/paper-global.yml
// — the file our patch targets and the only place proxies.proxy-protocol lives.
// On older builds itzg logs "/data/config/paper-global.yml is not an existing
// file" and the patch is a silent no-op, so those backends must not be told to
// expect a PROXY v2 header either (tealsmp, PAPER 1.8.8, 2026-08-26).
const (
	proxyProtoMinMajor = 1
	proxyProtoMinMinor = 19
)

// ProxyProtoCapable reports whether a backend can actually READ a PROXY v2
// header: a non-modpack Paper-family core (Paper/Purpur/empty) on 1.19+.
// Exported because the edge's per-server emit flag and the readiness probe
// (cmd/controlplane) must answer this exact question the same way the patch
// writer does — a second copy of the predicate is how patch, probe and emit
// drift apart, and a drift here costs a total connection failure, not a
// degraded one.
func ProxyProtoCapable(typ, modpackPlatform, version string) bool {
	return paperFamilyPlain(typ, modpackPlatform) &&
		mcver.AtLeast(version, proxyProtoMinMajor, proxyProtoMinMinor, 0)
}

// paperFamilyProxyProto reports whether srv should get the Paper proxy-protocol
// patch: feature enabled, not a modpack, and a Paper-family type (Paper, Purpur,
// or empty which defaults to Paper). Single source of truth shared by BuildEnv's
// PATCH_DEFINITIONS emit and writeProxyProtocolPatch (ADR-0023).
func paperFamilyProxyProto(cfg Config, srv store.Server) bool {
	return cfg.ProxyProtocolToBackend && ProxyProtoCapable(srv.Type, srv.ModpackPlatform, serverVersion(srv, cfg))
}

// writeProxyProtocolPatch drops an itzg PATCH_DEFINITIONS file enabling Paper's
// proxies.proxy-protocol so the backend reads the real client IP from the proxy's
// outbound PROXY v2 header (ADR-0023). No-op unless enabled and the server type is
// Paper/Purpur (empty type defaults to Paper); modpacks and other types are skipped
// because they have no paper-global.yml.
func writeProxyProtocolPatch(cfg Config, srv store.Server, dataDir string) error {
	if !paperFamilyProxyProto(cfg, srv) {
		return nil
	}
	// Through the jail (os.OpenRoot): a tenant who symlinks .mchost-patches out
	// of their data dir can no longer make our root-owned MkdirAll/WriteFile/
	// chown land in another tenant's dir or on a platform file (finding sec-01).
	// Unlike the pre-jail MkdirAll, opening the root does NOT create a missing
	// data dir — so a vanished dir surfaces as an explicit "data dir missing"
	// error and EnsureCurrent refuses the start rather than booting an empty
	// world (see the ordering note in EnsureCurrent).
	j, err := openJail(dataDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("data dir %s is missing: %w", dataDir, err)
		}
		return err
	}
	defer j.close()
	// We run as root; the game container runs as the game uid. This also runs on
	// EnsureCurrent, i.e. on servers that have booted before — and itzg only
	// chowns /data recursively while its top level is still root, so anything we
	// create there afterwards stays root-owned forever (root-owned dirs under
	// /data are the 2026-07-29 titanevents class). Hand it over, same as
	// writeGeyserConfigSeed.
	o := j.ownerOf(".")
	if err := j.mkdirAllOwned(".mchost-patches", o); err != nil {
		return err
	}
	return j.writeOwnedTrunc(".mchost-patches/proxy-protocol.json", []byte(proxyProtocolPatchJSON), 0o644, o)
}

// presenceManagedEnvKeys are managed keys where present-and-empty differs from
// absent (see envDrift).
var presenceManagedEnvKeys = []string{"MODRINTH_PROJECTS"}

// envDrift reports whether the live env diverges from desired on any managed
// key. Unmanaged keys the runtime may inject (PATH, …) are ignored.
// extraManaged adds keys to the "must disappear when no longer desired" check
// beyond the static managedEnvKeys list — used for a server's current profile
// PinEnv keys (e.g. VELOCITY_VERSION), which vary per profile and so can't be
// listed statically in managedEnvKeys (see its doc comment).
func envDrift(desired, actual map[string]string, extraManaged ...string) bool {
	for k, v := range desired {
		if actual[k] != v {
			return true
		}
	}
	// Keys whose PRESENCE is the signal, empty value included: itzg runs the
	// modrinth reconcile only while MODRINTH_PROJECTS exists, so a container
	// booted without it (skipModrinthRun) must be recreated when the owner
	// removes the last row — desired then carries it empty, which the value
	// comparisons here read as equal to absent, and the removed row's jars
	// would stay loaded (the orphaned-jar crash loop BuildEnv keeps it for).
	for _, k := range presenceManagedEnvKeys {
		_, d := desired[k]
		_, a := actual[k]
		if d != a {
			return true
		}
	}
	// keys that must disappear when no longer desired
	for _, k := range managedEnvKeys {
		if _, ok := desired[k]; !ok && actual[k] != "" {
			return true
		}
	}
	for _, k := range extraManaged {
		if _, ok := desired[k]; !ok && actual[k] != "" {
			return true
		}
	}
	return false
}
