package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"google.golang.org/grpc"

	"mchost/internal/backup"
	"mchost/internal/capwatch"
	"mchost/internal/cluster"
	"mchost/internal/clustersvc"
	"mchost/internal/diagnose"
	"mchost/internal/edgesvc"
	"mchost/internal/files"
	clusterv1 "mchost/internal/genpb/cluster/v1"
	"mchost/internal/idle"
	"mchost/internal/install"
	"mchost/internal/lifecycle"
	"mchost/internal/obs"
	"mchost/internal/provision"
	"mchost/internal/rcon"
	"mchost/internal/servericon"
	"mchost/internal/serverstats"
	"mchost/internal/store"
)

// agentModsLister supplies a server's managed mods from the agent's in-memory
// store (the spec is carried over the cluster RPC; see cluster.StoreFromSpec).
// This lets the DB-less agent's EnsureCurrent rebuild the full container env
// without dropping MODRINTH_PROJECTS/CURSEFORGE_FILES.
type agentModsLister struct{ store *clustersvc.AgentStore }

func (l agentModsLister) ListServerMods(_ context.Context, serverID string) ([]store.ServerMod, error) {
	if srv, ok := l.store.Spec(serverID); ok {
		return srv.Mods, nil
	}
	return nil, nil
}

// agentRconConsole dials the server's RCON port and runs a single command,
// mirroring the rconConsole type in main.go.
type agentRconConsole struct {
	creds   rcon.Credentials
	offset  int
	timeout time.Duration
}

func (c *agentRconConsole) Run(_ context.Context, gameAddr, command string) (string, error) {
	ra, err := provision.RconAddr(gameAddr, c.offset)
	if err != nil {
		return "", err
	}
	conn, err := rcon.DialServer(ra, c.creds, c.timeout)
	if err != nil {
		return "", err
	}
	defer conn.Close()
	return conn.Exec(command)
}

// runAgent builds the data-plane agent and serves NodeService over mTLS.
// Agent mode is DB-less: state is held in-memory by AgentStore. Balance/email
// verification are delegated to the control node via AuthorizeWake RPC.
func runAgent(ctx context.Context, cfg config) error {
	log.Printf("agent: starting node=%s region=%s listen=%s peer=%s",
		cfg.NodeID, cfg.Region, cfg.ClusterListen, cfg.Cluster.PeerEndpoint)

	// ── Cluster transport credentials ──────────────────────────────────────
	serverCreds, err := cluster.ServerCreds(cfg.Cluster.CACert, cfg.Cluster.Cert, cfg.Cluster.Key)
	if err != nil {
		return fmt.Errorf("agent: server creds: %w", err)
	}
	peerName := cfg.Cluster.PeerServerName
	if peerName == "" {
		// default to the hostname portion of the peer endpoint
		host, _, err := net.SplitHostPort(cfg.Cluster.PeerEndpoint)
		if err != nil {
			return fmt.Errorf("agent: parse peerEndpoint %q: %w", cfg.Cluster.PeerEndpoint, err)
		}
		peerName = host
	}
	clientCreds, err := cluster.ClientCreds(cfg.Cluster.CACert, cfg.Cluster.Cert, cfg.Cluster.Key, peerName)
	if err != nil {
		return fmt.Errorf("agent: client creds: %w", err)
	}

	// ── Dial control's ControlService ─────────────────────────────────────
	ctlConn, err := grpc.NewClient(cfg.Cluster.PeerEndpoint,
		grpc.WithTransportCredentials(clientCreds),
		grpc.WithDefaultCallOptions(
			grpc.MaxCallRecvMsgSize(cluster.MaxMsgBytes),
			grpc.MaxCallSendMsgSize(cluster.MaxMsgBytes),
		),
	)
	if err != nil {
		return fmt.Errorf("agent: dial control %q: %w", cfg.Cluster.PeerEndpoint, err)
	}
	ctlClient := clusterv1.NewControlServiceClient(ctlConn)

	// ── Data-plane: engine + provisioner + in-memory registry ─────────────
	eng, err := lifecycle.NewDockerEngine()
	if err != nil {
		return fmt.Errorf("agent: docker engine: %w", err)
	}

	// Health endpoint. The agent is otherwise HTTP-less, so a deploy to an agent
	// box had nothing to check: the ssh block ended in `docker compose ps`, which
	// exits 0 on a crash-looping container (audit 2026-08-27). restListen is
	// already required by config validation and unused in this mode, so the
	// loopback listener costs no new port or firewall rule.
	go func() {
		mux := http.NewServeMux()
		mux.HandleFunc("GET /healthz", healthzHandler(healthzTimeout, []healthProbe{
			{name: "docker", fn: eng.Ping},
			controlLinkProbe(ctlConn.GetState),
		}))
		srv := &http.Server{Addr: cfg.RESTListen, Handler: mux, ReadHeaderTimeout: 10 * time.Second}
		log.Printf("agent: healthz on %s", cfg.RESTListen)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Printf("agent: healthz listener stopped: %v", err)
		}
	}()
	cpuTiers := cfg.cpuTiers()
	agentStore := clustersvc.NewAgentStore()
	provCfg := newProvisionConfig(cfg)
	provr := provision.New(eng,
		provision.NewPortAllocator(cfg.DataPlane.PortFrom, cfg.DataPlane.PortTo),
		provCfg,
		agentModsLister{store: agentStore}, // reads mods from the carried-over spec
	)

	// Installer: async modpack install worker (DB-less States over agentStore).
	// Built BEFORE the controller config: reconcile must see live installs via
	// InstallActive below, or it declares every install orphaned within one
	// tick and kills the installer container (2026-07-03: this wiring existed
	// only in control mode — no modpack install ever survived on an agent node).
	maxConcurrentInstalls := cfg.DataPlane.MaxConcurrentInstalls
	if maxConcurrentInstalls <= 0 {
		maxConcurrentInstalls = 1
	}
	// The install failure text goes to the control node, the same way
	// RecordStartError below ships a start failure — without it the panel
	// showed an agent node's install_failed with no reason (2026-09-25).
	installStates := clustersvc.NewAgentInstallStates(agentStore, func(id, msg string) {
		rctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := ctlClient.ReportInstallError(rctx, &clusterv1.ReportInstallErrorRequest{ServerId: id, Message: msg}); err != nil {
			log.Printf("agent: ReportInstallError %s: %v", id, err)
		}
	})
	installer := install.New(eng, provr, installStates, maxConcurrentInstalls, 30*time.Minute)

	// ── Controller config: capacity + disk + AuthorizeWake bridge ─────────
	// One AuthorizeWake closure serves both gates: the PreStart wake gate and
	// the bake loop's pre-check (BakeAuthorize) — both fail closed.
	wakeAuthz := authorizeWakeGate(ctlClient)
	// Operator alert rail. The agent had none: a node filling up refused starts
	// and told only the customer, and healthcheck-cron does not run on the EU
	// boxes at all (docs/ops/fleet.md) — so a full agent node was invisible
	// until someone opened a ticket (audit 2026-08-27). Same channel and env
	// var the control node uses; empty webhook = no-op.
	agentNotify := capwatch.NewNotifier(os.Getenv("ALERT_DISCORD_WEBHOOK"), nil, log.Printf)

	// Watch the leaf's clock. Nothing renews these certs and nothing was
	// watching the date; eu-2's leaf expires 2026-10-22 (audit 2026-08-27).
	watchLeafExpiry(ctx, cfg.NodeID, cfg.Cluster.Cert, agentNotify)

	// statsCollector holds the stats collector for ctlCfg.Contention below.
	// Atomic, not a plain variable: the collector is built much later in
	// start-up (serverstats.New, further down), while the NodeService gRPC
	// server and the heartbeat ticker started in between both reach
	// CapacitySnapshot -> Contention — and the control node can call
	// GetCapacity at any instant.
	var statsCollector atomic.Pointer[serverstats.Collector]

	ctlCfg := lifecycle.ControllerConfig{
		NodeID:             cfg.NodeID,
		StartTimeout:       cfg.StartTimeout.Duration,
		StartTimeoutModded: cfg.StartTimeoutModded.Duration,
		PollInterval:       cfg.PollInterval.Duration,
		Cap: lifecycle.Capacity{
			Cores:         cfg.DataPlane.Cores,
			RAMMB:         cfg.DataPlane.RAMMB,
			HeadroomCores: cfg.DataPlane.HeadroomCores,
			FreePoolCores: cfg.DataPlane.FreePoolCores,
		},
		CpusPerServer: cfg.DataPlane.CpusPerServer,
		CPUTiers:      cpuTiers,
		// CurseForgeEnabled (ADR-0079) mirrors the SAME provision config this
		// agent's own provisioner was built from (provCfg above) — not a
		// second os.Getenv("CF_API_KEY") read. This is the field GetCapacity
		// (internal/clustersvc/nodeserver.go) puts on the wire for a control
		// node picking a cross-region move target, so an agent node with no
		// key must report false here, not just fail later at Provision.
		CurseForgeEnabled: provCfg.CFAPIKey != "",
		// Contention feeds the node's MEASURED cpu usage into the capacity
		// snapshot (spec 2026-09-09 §3.1.3), alongside the reserved figures.
		// The collector does not exist yet at this point in start-up, so the
		// hook reads it through statsCollector above; a nil collector reports
		// ok=false — NO READING, never a fabricated idle node.
		Contention: func() (float64, float64, time.Time, bool) {
			sc := statsCollector.Load()
			if sc == nil {
				return 0, 0, time.Time{}, false
			}
			return sc.Contention()
		},
		MinFreeDiskMB: cfg.DataPlane.MinFreeDiskMB,
		OnLowDisk: newLowDiskAlerter(lowDiskCooldown, time.Now, func(subject, body string) {
			go agentNotify(cfg.NodeID+": "+subject, body)
		}),
		FreeDiskMB:    provision.FreeDiskMB,
		DataRoot:      cfg.DataPlane.DataRoot,
		InstallActive: installer.Active,
		// AuthorizeWake bridge (Task 9b) + EnsureCurrent drift-apply (Task 5):
		// Moving: the agent's only local "an operation owns this id" signal is
		// the rename freeze (ADR-0083, Task 16 fix C1) — ids whose rename left
		// this node unconfirmed. The reconciler skips them (no ContainerMissing →
		// Reprovision into an empty world) and every wake path refuses them.
		// Node moves are gated on the control node (AuthorizeWake), not here.
		Moving: agentStore.RenameFrozen,
		// The agent has no local DB/billing — all money/email/quota verdicts come
		// from the control node via AuthorizeWake RPC.
		// We hook PreStart instead of BalanceOK/EmailVerifiedOK because
		// AuthorizeWake uses serverID directly (control can look up account+quota
		// from its own store), while the balance/email gate callbacks receive
		// only an accountID which the agent doesn't have mapped.
		// After authorization, EnsureCurrent applies any desired-state drift
		// (extra ports, version, MOTD, mods) by recreating the container if needed.
		PreStart: composeAgentPreStart(
			wakeAuthz,
			func(ctx context.Context, id string) error {
				srv, ok := agentStore.Spec(id)
				if !ok {
					return fmt.Errorf("ensure-current: unknown server %q", id)
				}
				return provr.EnsureCurrent(ctx, srv)
			},
		),
		// WantsProxyHeader tells the readiness prober to connect with a PROXY protocol
		// header so Paper-family servers see the real player IP instead of the proxy's
		// loopback address. Dormant when toBackend is false (the default); enabled at
		// rollout by flipping dataPlane.proxyProtocol.toBackend in config.
		WantsProxyHeader: func(id string) bool {
			srv, ok := agentStore.Spec(id)
			return ok && proxyHeaderWanted(cfg.DataPlane.ProxyProtocol.ToBackend, srv, cfg.DataPlane.DefaultVersion)
		},
		// Graceful world-save before stop (agent-node counterpart of main.go's
		// PreStop, cluster-aware-backups Task 3): flush chunks via RCON so the
		// engine's stop-grace doesn't SIGKILL mid-save. This closes a real gap —
		// the agent previously had no PreStop at all and relied entirely on each
		// core's own graceful shutdown; 2026-07-26 measurement found Pumpkin
		// never exits on SIGTERM, so its containers rode out the full grace
		// window and got SIGKILLed on every stop. Best-effort: see
		// agentPreStopFlush.
		PreStop: agentPreStopFlush(
			agentStore.Get,
			func(addr string) (rconConn, error) {
				return rcon.DialServer(addr, cfg.rconCredentials(), 3*time.Second)
			},
			cfg.DataPlane.RconPortOffset,
		),
		// Bake pre-check (agent-side pre-bake, spec 2026-07-05): ask the control
		// node before booting a bake candidate, so gated accounts are skipped
		// without a start attempt — no starting→hibernated flicker in the panel.
		BakeAuthorize: wakeAuthz,
		// Ship the raw start-failure tail to the control node so the panel's
		// "first boot failed" chip + StartFailure block work for agent regions.
		// Best-effort like OnTransition: a lost report only delays visibility;
		// the wake GATE (AuthorizeWake) stays fail-closed separately.
		RecordStartError: func(id, msg string) {
			rctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if _, err := ctlClient.ReportStartError(rctx, &clusterv1.ReportStartErrorRequest{ServerId: id, Message: msg}); err != nil {
				log.Printf("agent: ReportStartError %s: %v", id, err)
			}
		},
		StartFailLatchThreshold: 3,
		StartFailCooldown:       5 * time.Minute,
		// BalanceOK, EmailVerifiedOK, and FreeGrantOK left nil on the agent: the
		// balance/email/free-grant check runs through AuthorizeWake (PreStart
		// above). Leaving them nil avoids double-checking and keeps the agent
		// truly DB-less.
		// OnTransition reports every state change to the control node so the central
		// DB stays accurate. Best-effort: log on error, do NOT fail-closed (this is
		// state reporting, distinct from the AuthorizeWake gate which stays fail-closed).
		OnTransition: func(id string, to lifecycle.State) {
			rctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if _, err := ctlClient.ReportState(rctx, &clusterv1.ReportStateRequest{
				NodeId:   cfg.NodeID,
				ServerId: id,
				State:    to.DBString(),
			}); err != nil {
				log.Printf("agent: ReportState %s=%s: %v", id, to, err)
			}
		},
		// OnCrashDetected ships the repair to the control node IMMEDIATELY instead
		// of waiting up to a heartbeat interval, and carries the evidence (exit
		// code + log tail) as the operator-facing reason. Best-effort: on error
		// the local repair still stands and the next heartbeat reports the state.
		OnCrashDetected: func(id string, code int64, tail string) {
			reason := crashReason(code, tail)
			rctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if _, err := ctlClient.ReportState(rctx, &clusterv1.ReportStateRequest{
				NodeId:   cfg.NodeID,
				ServerId: id,
				State:    lifecycle.StateHibernated.DBString(),
				Reason:   reason,
			}); err != nil {
				log.Printf("agent: ReportState crash %s: %v", id, err)
			}
		},
	}

	// Every container stop this node's controller runs is bounded from the
	// moment it starts (clustersvc.BoundStops): the NodeService handlers detach
	// their stops from the control node's deadline, and a stop may first queue
	// behind the server's lifecycle lock, so only the stop itself knows when
	// its budget should begin.
	ctlEng := clustersvc.BoundStops(eng, cluster.AgentStopBudget)
	ctl := lifecycle.NewController(agentStore, ctlEng, lifecycle.NewMCStatusProber(2*time.Second), ctlCfg)

	// ── B2a local components ──────────────────────────────────────────────
	// Ensure the spool tmp dir exists so stream-spool operations have a landing
	// pad on this node (mirrors the .tmp mkdir in main.go ~line 984).
	if err := os.MkdirAll(filepath.Join(cfg.DataPlane.DataRoot, ".tmp"), 0o755); err != nil {
		return fmt.Errorf("agent: mkdir .tmp: %w", err)
	}

	// Files: path-jailed file access to each server's data dir.
	fileStore := clustersvc.NewFileOpsAdapter(files.NewWithReadCap(cfg.DataPlane.DataRoot, cfg.DataPlane.FileReadCapMB<<20))

	// Backups: DB-less backup manager with an in-memory metadata store.
	retention := cfg.DataPlane.BackupRetention
	if retention <= 0 {
		retention = 7
	}
	// Quiescer: for a RUNNING server, flush + pause world saves over RCON before
	// the snapshot so /data isn't tarred mid-write (torn region files). Mirrors
	// main.go's backups.SetQuiescer, reusing the same RCON path (provision.RconAddr
	// + rcon.DialServer). Unlike main.go's registry.Backend-derived cache record, which
	// never carries Type (forcing a second store-backed lookup there), AgentStore's
	// Get already populates Type straight from the spec, so a single lookup here
	// gives Addr, State, and Type together. Best-effort: not running, no addr, or
	// RCON failure => (nil, err) so Create proceeds with a live snapshot rather
	// than skipping the backup.
	backupQuiesce := func(serverID string) (func(), error) {
		rec, ok := agentStore.Get(serverID)
		if !ok || rec.State != lifecycle.StateRunning || rec.Addr == "" {
			return nil, fmt.Errorf("server not running")
		}
		ra, err := provision.RconAddr(rec.Addr, cfg.DataPlane.RconPortOffset)
		if err != nil {
			return nil, err
		}
		// Not the 3s the console/stats path uses: `save-all flush` blocks its RCON
		// reply until the save completes. See backupQuiesceTimeout (main.go) for
		// the eu-2 measurements that put ashsmp just past the old budget.
		conn, err := rcon.DialServer(ra, cfg.rconCredentials(), backupQuiesceTimeout)
		if err != nil {
			return nil, err
		}
		off, flush, on := saveCommands(rec.Type, rec.Version)
		// Pause autosave, then force a flush of pending chunks to disk.
		if _, err := conn.Exec(off); err != nil {
			_ = conn.Close()
			return nil, err
		}
		if _, err := conn.Exec(flush); err != nil {
			// save-off succeeded; make sure we re-enable saves before bailing.
			_, _ = conn.Exec(on)
			_ = conn.Close()
			return nil, err
		}
		return func() {
			_, _ = conn.Exec(on)
			_ = conn.Close()
		}, nil
	}
	backupOps := clustersvc.NewGuardedAgentBackupOps(cfg.DataPlane.DataRoot, cfg.DataPlane.BackupRoot, retention, backupQuiesce,
		backup.DiskGuard{MinFreeMB: cfg.DataPlane.MinFreeDiskMB, FreeMB: provision.FreeDiskMB})

	// Databases: optional MariaDB provisioner (Ф4). nil when not enabled.
	dbOps, err := buildDatabaseOps(cfg.DataPlane.Database)
	if err != nil {
		return fmt.Errorf("agent: database ops: %w", err)
	}

	// Console: dial RCON on demand, execute one command, close.
	agentConsole := &agentRconConsole{
		creds:   cfg.rconCredentials(),
		offset:  cfg.DataPlane.RconPortOffset,
		timeout: 3 * time.Second,
	}

	// ── NodeService gRPC server (mTLS) ────────────────────────────────────
	lis, err := net.Listen("tcp", cfg.ClusterListen)
	if err != nil {
		return fmt.Errorf("agent: listen %q: %w", cfg.ClusterListen, err)
	}
	// NodeService is control-only: reject any caller whose verified leaf CN is
	// not the control node (ADR-0041, H-2). Empty controlCN disables the check.
	if cfg.Cluster.ControlCN == "" {
		log.Printf("agent: WARNING cluster.controlCN unset — NodeService peer authz DISABLED; set it to the control leaf CN (e.g. na-control)")
	}
	nodeSrv := grpc.NewServer(
		grpc.Creds(serverCreds),
		grpc.MaxRecvMsgSize(cluster.MaxMsgBytes),
		grpc.MaxSendMsgSize(cluster.MaxMsgBytes),
		grpc.UnaryInterceptor(clustersvc.NodeAuthUnaryInterceptor(cfg.Cluster.ControlCN)),
		grpc.StreamInterceptor(clustersvc.NodeAuthStreamInterceptor(cfg.Cluster.ControlCN)),
	)
	nodeServerOpts := []clustersvc.Option{
		clustersvc.WithFileOps(fileStore),
		clustersvc.WithBackupOps(backupOps),
		clustersvc.WithConsoleOp(agentConsole),
		clustersvc.WithLogsOp(eng),
		clustersvc.WithConsolePipeOp(eng),
		clustersvc.WithInstallOp(installer),
		clustersvc.WithTmpDir(filepath.Join(cfg.DataPlane.DataRoot, ".tmp")),
		// Restore, reset world, world import and a move's data import refuse
		// a running container (bak-01): the check asks the same engine ctl
		// starts containers with, under ctl's own per-server lock.
		clustersvc.WithContainerStatus(ctlEng.Status),
		// Only this node can see its servers' bytes; the control node's
		// disk-quota sweep asks over DirSize (2026-07-26 fix).
		clustersvc.WithDirSize(func(id string) (int64, bool, error) {
			return provision.DirSizeMB(filepath.Join(cfg.DataPlane.DataRoot, id))
		}),
		// Lag-diagnosis probe for THIS agent's own servers (Task 8b — closes
		// the gap Task 8 left: nodeserver.go had no Diagnose method at all,
		// so every agent answered Unimplemented no matter what). Mirrors
		// main.go's SetDiagnoseProbe wiring for the control node's own
		// co-located servers — same production sources (eng.Stats,
		// HTTPGCSource/HTTPHeapSource, rcon.DialServer), same newDiagnoseProbe
		// composition, only the spec lookup differs: this node is DB-less,
		// so specOf reads the AgentStore's carried-over spec, not the DB.
		clustersvc.WithDiagnoseProbe(newDiagnoseProbe(diagnoseProbeDeps{
			nodeID: cfg.NodeID,
			specOf: agentStore.Spec,
			stats:  eng.Stats,
			gc:     diagnose.GCFunc(serverstats.HTTPGCSource(diagnoseGCTimeout)),
			heap:   diagnose.HeapFunc(serverstats.HTTPHeapSource(diagnoseHeapTimeout)),
			window: diagnoseProbeWindow,
			heapURLFor: func(serverType, addr string) string {
				return heapURLFor(cfg, serverType, addr)
			},
			quotaCoresFor: func(ramMB int) float64 {
				return cpuTiers.CPUsForRAM(ramMB, cfg.DataPlane.CpusPerServer)
			},
			rconAddrFor: func(gameAddr string) (string, error) {
				return provision.RconAddr(gameAddr, cfg.DataPlane.RconPortOffset)
			},
			rconDial: func(addr string) (serverstats.RCONConn, error) {
				return rcon.DialServer(addr, cfg.rconCredentials(), diagnoseRCONTimeout)
			},
			levelNameFor: func(id string) (string, error) {
				return provision.ReadLevelName(filepath.Join(cfg.DataPlane.DataRoot, id))
			},
		})),
	}
	if dbOps != nil {
		nodeServerOpts = append(nodeServerOpts, clustersvc.WithDatabaseOps(dbOps))
	}
	clusterv1.RegisterNodeServiceServer(nodeSrv, clustersvc.NewNodeServer(ctl, provr, agentStore, nodeServerOpts...))
	go func() { log.Fatal(nodeSrv.Serve(lis)) }()
	log.Printf("agent: NodeService listening on %s", cfg.ClusterListen)

	// ── Heartbeat ticker ──────────────────────────────────────────────────
	go func() {
		defer obs.Recover("agent-heartbeat")
		t := time.NewTicker(cluster.HeartbeatInterval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				snap := ctl.CapacitySnapshot()
				tctx, cancel := context.WithTimeout(ctx, 5*time.Second)
				// Build container-state list from agentStore so the Heartbeat-backstop
				// can reconcile crashed/locally-repaired servers into the central DB.
				// agentStore reflects real runtime state: the controller, reconciler,
				// and failStart all write to it directly.
				recs := agentStore.List()
				containers := make([]*clusterv1.ContainerState, 0, len(recs))
				for _, rec := range recs {
					containers = append(containers, &clusterv1.ContainerState{
						Id:    rec.ID,
						State: rec.State.DBString(),
					})
				}
				_, err := ctlClient.Heartbeat(tctx, &clusterv1.HeartbeatRequest{
					NodeId: cfg.NodeID,
					Capacity: &clusterv1.CapacitySnapshot{
						CoresUsable:   snap.CoresUsable,
						CoresUsed:     snap.CoresUsed,
						RamUsableMb:   int32(snap.RAMUsableMB),
						RamUsedMb:     int32(snap.RAMUsedMB),
						ActiveServers: int32(snap.ActiveServers),
						CpusPerServer: snap.CpusPerServer,
					},
					Containers: containers,
				})
				cancel()
				if err != nil {
					log.Printf("agent: heartbeat: %v", err)
				}
			}
		}
	}()

	// ── WatchServers sync ─────────────────────────────────────────────────────
	// Stream server-slice events from the control node and apply them to the
	// in-memory agentStore. Reconnects automatically on stream error.
	go func() { defer obs.Recover("agent-watch"); watchServers(ctx, ctlClient, agentStore, cfg.NodeID) }()

	// ── Agent idle monitor (created here so the reconciler goroutine below can
	// use it as the bake loop's ActivityChecker; seeded and started further down,
	// after the initial ReconcileAll settles states) ──────────────────────────
	mon := idle.New(ctl, cfg.IdleTimeout.Duration)
	// Edge-split: connection counts arrive from the edge via EdgeService snapshots,
	// not in-process Track. Grace bridges a cold wake→first-snapshot; a silent edge
	// pauses hibernation only where the RCON player count is unknown.
	mon.UseSnapshots(60*time.Second, 3*cfg.SessionReportInterval.Duration)
	// ── Agent reconciler ──────────────────────────────────────────────────────
	// Periodically force Docker state back into agreement with agentStore,
	// mirroring main.go's ReconcileAll ticker over the local registry cache.
	agentReprov := agentReprovisioner{store: agentStore, prov: provr, ask: func(ctx context.Context, id string) (*clusterv1.AuthorizeWakeResponse, error) {
		return ctlClient.AuthorizeWake(ctx, &clusterv1.AuthorizeWakeRequest{ServerId: id})
	}}
	ctl.ReconcileAll(ctx, agentStore.List(), agentReprov) // initial sync
	reconcileInterval := cfg.ReconcileInterval.Duration
	if reconcileInterval <= 0 {
		reconcileInterval = 30 * time.Second
	}
	go func() {
		defer obs.Recover("agent-reconcile")
		t := time.NewTicker(reconcileInterval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				ctl.ReconcileAll(ctx, agentStore.List(), agentReprov)
				// Re-seed every tick (mirrors main.go): without this a server
				// started from the panel after agent boot never enters the idle
				// monitor — it runs and bills forever — and per-server timeout /
				// plan switches never propagate (2026-07-12 EU incident).
				seedIdleMonitor(mon, agentStore.List(), "")
				// Model B (spec 2026-09-09 §3.1.2), mirroring main.go: keep
				// the CPU caps of RUNNING servers on the current tier table
				// without a restart, so reverting the table is a rollback and
				// not a redeploy. Compares every pass, writes only on drift.
				// agentStore.Spec is the spec the control node handed over,
				// which carries the only fields the CPU plan reads (Type,
				// RamMB, Container).
				var running []store.Server
				for _, rec := range agentStore.List() {
					if rec.State != lifecycle.StateRunning {
						continue
					}
					if srv, ok := agentStore.Spec(rec.ID); ok {
						running = append(running, srv)
					} else {
						log.Printf("cpu-reconcile %s: skipped (no spec)", rec.ID)
					}
				}
				if n := provr.ReconcileCPUAll(ctx, running); n > 0 {
					log.Printf("cpu-reconcile: %d running server(s) updated in place", n)
				}
				// BakeNext is NOT self-serializing — it must stay inline in this
				// single goroutine (mirrors main.go): parallel bakes would run
				// concurrent world-gens and degrade active servers (ADR-0018).
				ctl.BakeNext(ctx, agentStore.List(), mon)
			}
		}
	}()

	// ── Agent idle monitor ────────────────────────────────────────────────────
	// Monitor idle RUNNING servers and hibernate them when no players remain.
	// Seed is called for every server already in RUNNING state so a control-plane
	// restart doesn't leave running servers un-monitored.
	// (mon itself is created above the reconciler goroutine, which references it
	// as the bake loop's ActivityChecker.)
	seedIdleMonitor(mon, agentStore.List(), "")
	go func() { defer obs.Recover("agent-idle-monitor"); mon.Run(ctx, 10*time.Second) }()

	// Partial archives a tar left on this node's disk when the agent died
	// mid-write (restart, OOM). See sweepStaleBackupParts.
	go func() {
		defer obs.Recover("agent-backup-parts")
		runStaleBackupPartSweep(ctx, cfg.DataPlane.BackupRoot)
	}()

	// ── Agent EdgeService: resolve/wake/report for this node's edge proxy ─────────
	// Replaces the in-process proxy. The local edge process calls these RPCs over
	// loopback; splice traffic flows edge↔container, so an agent redeploy doesn't
	// sever live sessions. Resolves from the agent's local store, wakes via the
	// controller (PreStart AuthorizeWake stays fail-closed).
	// enrichSpec fills in the live addr/running/ppc/wakeBlocked/lc/favicon fields for a
	// server id already known to exist (found by hostname or by id) — the
	// enrichment step is identical for both lookup paths, only how the id was
	// found differs. wireSecret gates ForwardingSecret onto the ResolveID
	// (port-routed) caller only — server-networks phase 1c, see
	// networkMemberForwardingSecret's doc comment.
	icons := servericon.NewLoader()
	enrichSpec := func(id, motd string, maxPlayers int, wireSecret bool) edgesvc.Resolved {
		var addr string
		running := false
		rec, recOk := agentStore.Get(id)
		if recOk {
			addr, running = rec.Addr, rec.State == lifecycle.StateRunning
		}
		ppc := false
		wakeBlocked := false
		lc := false
		var secret []byte
		var favicon []byte
		if srv, ok := agentStore.Spec(id); ok {
			// Node decides whether the edge emits a PROXY header (toBackend &&
			// Paper-family). Delivered via Resolve so the edge config can't diverge.
			ppc = proxyHeaderWanted(cfg.DataPlane.ProxyProtocol.ToBackend, srv, cfg.DataPlane.DefaultVersion)
			st := lifecycle.StateHibernated // no runtime record = asleep
			if recOk {
				st = rec.State
			}
			wakeBlocked = wakeJoinBlocked(srv.WakeOnJoin, st)
			lc = limboCapable(srv.Type, srv.Version)
			favicon = sleepFavicon(icons, cfg.DataPlane.DataRoot, cfg.NodeID, srv.NodeID, id, running)
			if srv.NetworkID != "" {
				// The agent is DB-less: srv.ProxyServerID rode here on the
				// ServerSpec (control resolved it from Postgres once, at
				// WatchServers push time — see clustersvc/controlserver.go's
				// specForWatch), unlike main.go which queries the cache
				// directly.
				secret = networkMemberForwardingSecret(wireSecret, cfg.DataPlane.DataRoot, srv.ProxyServerID)
			}
		}
		return edgesvc.Resolved{
			ID: id, MOTD: motd, MaxPlayers: maxPlayers,
			Addr: addr, Running: running, ProxyProtoCapable: ppc,
			WakeBlocked:      wakeBlocked,
			LimboCapable:     lc,
			ForwardingSecret: secret,
			FaviconPNG:       favicon,
		}
	}
	edgeResolver := edgeResolverFuncs{
		resolveHost: func(host string) (edgesvc.Resolved, bool) {
			id, motd, maxPlayers, ok := agentStore.ResolveByHost(host)
			if !ok {
				return edgesvc.Resolved{}, false
			}
			return enrichSpec(id, motd, maxPlayers, false), true
		},
		resolveID: func(id string) (edgesvc.Resolved, bool) {
			// agentStore.ResolveByID does NOT gate on PublicJoinDisabled
			// (unlike ResolveByHost) — required here: this is the port-routed
			// lookup path (server-networks phase 1b) and a private network
			// member must still resolve by id (see edgesvc.Resolver.ResolveID).
			motd, maxPlayers, ok := agentStore.ResolveByID(id)
			if !ok {
				return edgesvc.Resolved{}, false
			}
			return enrichSpec(id, motd, maxPlayers, true), true
		},
		networkPortBindings: func() []edgesvc.PortBinding {
			bindings := agentStore.NetworkPortBindings()
			out := make([]edgesvc.PortBinding, len(bindings))
			for i, b := range bindings {
				out[i] = edgesvc.PortBinding{Port: b.Port, ServerID: b.ServerID, Public: b.Public}
			}
			return out
		},
	}
	edgeWaker := edgeWakerFuncs{
		ensure: func(c context.Context, id string) (string, error) {
			if srv, sok := agentStore.Spec(id); sok {
				st := lifecycle.StateHibernated
				if rec, rok := agentStore.Get(id); rok {
					st = rec.State
				}
				if wakeJoinBlocked(srv.WakeOnJoin, st) {
					return "", lifecycle.ErrWakeOnJoinDisabled
				}
			}
			return ctl.EnsureRunning(c, id)
		},
		wake: mon.Wake,
	}
	edgeSrv := grpc.NewServer()
	clusterv1.RegisterEdgeServiceServer(edgeSrv, edgesvc.NewServer(edgeResolver, edgeWaker, mon))
	edgeLn, err := net.Listen("tcp", cfg.EdgeListen)
	if err != nil {
		return fmt.Errorf("agent: edge service listen %s: %w", cfg.EdgeListen, err)
	}
	log.Printf("agent: EdgeService listening on %s", cfg.EdgeListen)
	go func() {
		if err := edgeSrv.Serve(edgeLn); err != nil {
			log.Printf("agent: edge service serve: %v", err)
		}
	}()

	if err := startSFTP(cfg.DataPlane.Sftp, cfg.DataPlane.DataRoot, func(id string) (bool, string, bool) {
		srv, ok := agentStore.Spec(id)
		if !ok {
			return false, "", false
		}
		return srv.SftpEnabled, srv.SftpPasswordHash, true
	}); err != nil {
		return fmt.Errorf("agent: sftp: %w", err)
	}

	// ── Stats collector + ReportStats pusher ─────────────────────────────────
	// Mirrors the control-plane collector in main.go (lines ~589-611).
	// Scrapes live TPS/MSPT/players from RUNNING servers on this node via RCON,
	// then pushes batched samples to the control node every statsInterval.
	agentRunning := func() []serverstats.ServerAddr {
		var out []serverstats.ServerAddr
		for _, rec := range agentStore.List() {
			if rec.State != lifecycle.StateRunning || rec.Addr == "" {
				continue
			}
			ra, err := provision.RconAddr(rec.Addr, cfg.DataPlane.RconPortOffset)
			if err != nil {
				continue
			}
			addr := serverstats.ServerAddr{
				ID: rec.ID, RconAddr: ra, Hostname: "",
				ContainerName: rec.Container,
				CPUQuota:      cpuTiers.CPUsForRAM(rec.RamMB, cfg.DataPlane.CpusPerServer),
				MemLimitMB:    float64(rec.RamMB),
				Type:          rec.Type,
				Version:       rec.Version,
			}
			// Shared with main.go via heapURLFor (provisioncfg.go): "" for a
			// profiled type, which never gets an exporter to poll.
			addr.HeapURL = heapURLFor(cfg, rec.Type, rec.Addr)
			out = append(out, addr)
		}
		return out
	}
	agentDial := func(addr string) (serverstats.RCONConn, error) {
		return rcon.DialServer(addr, cfg.rconCredentials(), 3*time.Second)
	}
	collector := serverstats.New(agentRunning, agentDial, 60, 3*cfg.StatsInterval.Duration)
	// Publish it to ctlCfg.Contention (declared before the controller, which
	// is built long before this line).
	statsCollector.Store(collector)
	collector.SetStatsSource(func(ctx context.Context, name string) (lifecycle.ContainerStats, error) {
		return eng.Stats(ctx, name)
	})
	if cfg.DataPlane.HeapMetrics.Enabled {
		collector.SetHeapSource(serverstats.HTTPHeapSource(1 * time.Second))
	}
	go func() { defer obs.Recover("agent-stats"); collector.Run(ctx, cfg.StatsInterval.Duration) }()

	// Gate idle hibernation on REAL players (RCON `list`), not raw connection
	// count: a held connection with no real player must not keep a server awake
	// and drain the owner's wallet (denial-of-wallet, ADR-0033). Unknown (stale
	// sample, or `list` didn't answer) → the monitor falls back to conns.
	mon.SetPlayerSource(playerSourceFor(collector.Latest))

	go func() {
		defer obs.Recover("agent-reportstats")
		t := time.NewTicker(cfg.StatsInterval.Duration)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				var samples []*clusterv1.StatsSample
				for _, rec := range agentStore.List() {
					if s, ok := collector.Latest(rec.ID); ok {
						samples = append(samples, toWireStatsSample(rec.ID, s))
					}
				}
				if len(samples) > 0 {
					rctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
					if _, err := ctlClient.ReportStats(rctx, &clusterv1.ReportStatsRequest{
						NodeId:  cfg.NodeID,
						Samples: samples,
					}); err != nil {
						log.Printf("agent: ReportStats: %v", err)
					}
					cancel()
				}
			}
		}
	}()

	// Block until context is cancelled.
	<-ctx.Done()
	nodeSrv.GracefulStop()
	_ = ctlConn.Close()
	return errors.New("agent: context cancelled")
}

// crashReasonMaxTailBytes caps the log tail kept in the operator-facing crash
// Reason string. capwatch.NewNotifier (internal/capwatch/notify.go) truncates
// the full subject+"\n"+body Discord payload at 1900 chars and appends an
// ellipsis, so this leaves headroom for the "crash: exit N\n" prefix and the
// subject line built on top of Reason.
const crashReasonMaxTailBytes = 1400

// toWireStatsSample is the agent node's serverstats.Sample → cluster wire
// conversion. It used to be an inline struct literal inside the ReportStats
// loop, which meant nothing tested it: an agent node's samples only exist in a
// live multi-node deployment, so dropping one assignment here compiled, passed
// every test, and simply removed that field from ~80% of the fleet's data
// while the control node's own servers kept working perfectly. TickCount is
// the sharpest example — delete `TickCount: s.TickCount` and the entire
// measured-TPS feature silently dies for every agent-node server, because the
// control node has no counter to subtract and falls back to no reading at all.
//
// Extracted so TestToWireStatsSampleCarriesEveryField can assert completeness
// by reflection rather than by a hand-written list that would drift the moment
// somebody adds a field. See that test for what "complete" means here.
func toWireStatsSample(id string, s serverstats.Sample) *clusterv1.StatsSample {
	return &clusterv1.StatsSample{
		ServerId:      id,
		Tps:           s.TPS,
		Mspt:          s.MSPT,
		Players:       int32(s.Players),
		AtUnix:        s.At.Unix(),
		CpuPercent:    s.CPUPercent,
		MemUsedMb:     s.MemUsedMB,
		MemLimitMb:    s.MemLimitMB,
		TickLive:      s.TickLive,
		TpsSource:     toWireTPSSource(s.TPSSource),
		TargetTps:     s.TargetTPS,
		MsptP95:       s.MSPTp95,
		TickStatus:    s.TickStatus,
		HeapUsedMb:    s.HeapUsedMB,
		HeapMaxMb:     s.HeapMaxMB,
		TickCount:     s.TickCount,
		TickCountLive: s.TickCountLive,
		PlayersLive:   s.PlayersLive,
	}
}

// toWireTPSSource maps the collector's own TPSSource onto the wire enum by
// name, not by numeric identity: an explicit switch survives either enum's
// ordinals being reordered/extended independently, where a bare int32 cast
// would silently start lying the moment they diverged.
func toWireTPSSource(s serverstats.TPSSource) clusterv1.TPSSource {
	switch s {
	case serverstats.TPSSourceCore:
		return clusterv1.TPSSource_TPS_SOURCE_CORE
	case serverstats.TPSSourceMeasured:
		return clusterv1.TPSSource_TPS_SOURCE_MEASURED
	default:
		return clusterv1.TPSSource_TPS_SOURCE_UNSPECIFIED
	}
}

// crashReason builds the operator-facing Reason string for a crashed
// container from its exit code and raw log tail (up to 30 lines from
// dockerEngine.Logs). Two things matter here:
//
//   - it keeps the END of tail, not the start. 30 Minecraft log lines
//     estimate to roughly 2000-3000+ bytes (~80-120 bytes/line), so a
//     start-anchored cap fires on essentially every crash — and a cgroup
//     OOM-kill's death is entirely in the final lines, which a
//     start-anchored cap would discard. This mirrors dockerEngine.Logs,
//     which already keeps the tail of the raw log for the same reason
//     (internal/lifecycle/engine.go).
//   - it forces the result to valid UTF-8. Reason is a proto3 string, and
//     google.golang.org/protobuf validates UTF-8 on marshal — a byte-index
//     cut at crashReasonMaxTailBytes can land mid multi-byte rune (colour
//     codes and unicode player names are routine in these logs), which
//     would fail the ENTIRE ReportState call before it reaches the wire.
//     The state still repairs via the heartbeat backstop in that case, so
//     nothing looks broken — but the operator alert silently never happens.
func crashReason(code int64, tail string) string {
	if len(tail) > crashReasonMaxTailBytes {
		tail = tail[len(tail)-crashReasonMaxTailBytes:] // keep the END — that is where the crash is
	}
	tail = strings.ToValidUTF8(tail, "")
	reason := fmt.Sprintf("crash: exit %d", code)
	if tail != "" {
		reason += "\n" + tail
	}
	return reason
}

// applyWatchEvent applies a single ServerSliceEvent from the WatchServers stream
// to the AgentStore. It is extracted as a free function so it can be unit-tested
// without a live gRPC stream.
//
//   - PUT   → store the full server spec (preserves existing runtime state);
//     its state applies only to an entry the PUT creates.
//   - REMOVE → evict the server record.
//   - STATE  → parse the state string and update runtime state (skip on parse error).
//   - ADDR   → update the server's runtime addr.
func applyWatchEvent(a *clustersvc.AgentStore, ev *clusterv1.ServerSliceEvent) {
	switch ev.Kind {
	case clusterv1.ServerSliceEvent_PUT:
		created := a.Put(cluster.StoreFromSpec(ev.Spec))
		// A PUT's state (ev.State, the control plane's copy) applies only to
		// an entry this PUT creates: an agent restart (the connect snapshot
		// fills an empty store), a new server, a node flip onto this node, a
		// rename's new id. Without it such an entry would start at
		// HIBERNATED, and the reconciler would stop a running server's
		// container as "rogue".
		//
		// For an id this node already holds, its own state stands. The
		// control plane's copy lags it: STARTING, a failed start and the
		// install states reach the control plane only with the next
		// heartbeat, and a RUNNING/HIBERNATED ReportState is best-effort and
		// can be lost. The connect snapshot, sent on every re-dial (every
		// control deploy, every stream blip), carried that lagging copy
		// here, and the reconciler then stopped a server a player had just
		// woken, or reported an idle stop as a crash (DELTA review
		// 2026-09-23, snapshot-state-rollback). The next heartbeat carries
		// this node's state to the control plane instead. A spec push for a
		// held id (registry.CacheEvent.SpecOnly) carries no state at all.
		if created && ev.State != "" {
			if st, err := lifecycle.ParseState(ev.State); err == nil {
				a.SetState(ev.Spec.Id, st)
			} else {
				log.Printf("applyWatchEvent: skip state on PUT for %s: parse %q: %v", ev.Spec.Id, ev.State, err)
			}
		}
	case clusterv1.ServerSliceEvent_REMOVE:
		a.Remove(ev.ServerId)
	case clusterv1.ServerSliceEvent_STATE:
		st, err := lifecycle.ParseState(ev.State)
		if err != nil {
			log.Printf("applyWatchEvent: skip STATE for %s: parse %q: %v", ev.ServerId, ev.State, err)
			return
		}
		a.SetState(ev.ServerId, st)
	case clusterv1.ServerSliceEvent_ADDR:
		a.SetAddr(ev.ServerId, ev.Addr)
	}
}

// watchServers streams server-slice events from the control node and applies
// them to agentStore. It reconnects automatically on stream error until ctx
// is cancelled.
func watchServers(ctx context.Context, ctlClient clusterv1.ControlServiceClient, agentStore *clustersvc.AgentStore, nodeID string) {
	for {
		stream, err := ctlClient.WatchServers(ctx, &clusterv1.WatchServersRequest{NodeId: nodeID})
		if err != nil {
			log.Printf("agent: WatchServers dial: %v", err)
		} else {
			for {
				ev, err := stream.Recv()
				if err != nil {
					log.Printf("agent: WatchServers recv: %v", err)
					break
				}
				applyWatchEvent(agentStore, ev)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(2 * time.Second):
		}
	}
}

// agentReprovisioner recreates a missing container for the agent (DB-less).
// It reads the server spec from AgentStore, gathers used ports from the store,
// and delegates creation to the Provisioner. SetAddr is called without a context
// because AgentStore.SetAddr is synchronous/in-memory.
//
// Per the Reprovisioner contract it is called with the server's per-server
// lifecycle mutex HELD and must not call back into the Controller.
//
// It first asks the control plane (ask = AuthorizeWake, which only reads —
// no wake recorded, no meter started, no state written) and reprovisions only
// if the id is neither latched ("moving": a node move or a held rename) nor
// unknown to it, and the control plane answered at all (ADR-0083, Task 16b
// fix round 1, I2). Without that, an agent restarted during a held rename —
// its in-memory rename freeze gone, the control plane's snapshot PUT for the
// OLD id, mc_<old> already renamed away — would recreate <old> into an empty
// world on a fresh port. Economic refusals (balance, email, quota, grant,
// spend_cap) and a frozen account do not stop it: recreating a container is
// not a wake. A skip is an error; the reconciler retries next tick.
type agentReprovisioner struct {
	store *clustersvc.AgentStore
	prov  *provision.Provisioner
	ask   func(ctx context.Context, id string) (*clusterv1.AuthorizeWakeResponse, error)
}

// reprovisionAskTimeout bounds the AuthorizeWake call a reprovision makes (the
// caller holds the server's lifecycle lock), the same budget as the wake gate.
const reprovisionAskTimeout = 10 * time.Second

func (r agentReprovisioner) Reprovision(ctx context.Context, id string) error {
	if err := r.controlAllowsReprovision(ctx, id); err != nil {
		return err
	}
	srv, ok := r.store.Spec(id)
	if !ok {
		return fmt.Errorf("unknown server %q", id)
	}
	usedPorts := r.store.UsedPorts()
	// Exclude the server's own port from the used set so re-provision normally
	// keeps the same port (mirrors main.go's reprovisioner using UsedPortsExcept).
	if ownPort, err := provision.HostPort(srv.Addr); err == nil && ownPort > 0 {
		filtered := make([]int, 0, len(usedPorts))
		for _, p := range usedPorts {
			if p != ownPort {
				filtered = append(filtered, p)
			}
		}
		usedPorts = filtered
	}
	addr, err := r.prov.Provision(ctx, srv, usedPorts)
	if err != nil {
		return err
	}
	// Release the in-flight port reservation after the addr is committed.
	if port, perr := provision.HostPort(addr); perr == nil {
		defer r.prov.ReleasePort(port)
	}
	// The control DB is not told (it keeps the old addr until an agent restart
	// re-seeds from it), so leave a trace of the move for whoever diagnoses it.
	if srv.Addr != "" && addr != srv.Addr {
		log.Printf("reprovision: server %s: port moved %s -> %s (own port was taken)", id, srv.Addr, addr)
	}
	r.store.SetAddr(id, addr)
	return nil
}

// controlAllowsReprovision is Reprovision's gate (see agentReprovisioner).
// It fails CLOSED: no control plane to ask, or no answer, means no
// reprovision — the safe side (an agent that cannot reach the control plane
// recreates nothing).
func (r agentReprovisioner) controlAllowsReprovision(ctx context.Context, id string) error {
	if r.ask == nil {
		return fmt.Errorf("reprovision %s skipped: no control plane to ask", id)
	}
	tctx, cancel := context.WithTimeout(ctx, reprovisionAskTimeout)
	defer cancel()
	resp, err := r.ask(tctx, id)
	if err != nil {
		return fmt.Errorf("reprovision %s skipped: the control plane did not answer AuthorizeWake (%w); retried next tick", id, err)
	}
	if !resp.Ok && (resp.Reason == "moving" || resp.Reason == "unknown") {
		return fmt.Errorf("reprovision %s skipped: the control plane says %q (a move or a held rename owns it, or it no longer exists)", id, resp.Reason)
	}
	return nil
}

// paperFamilyProxyCapable reports whether the server should receive Proxy Protocol
// bytes from the edge. Only Paper/Purpur/vanilla (empty type) support HAProxy
// Proxy Protocol out of the box; modpack-managed servers and other loaders
// (Forge, NeoForge, Fabric, …) do not. The VERSION half matters just as much:
// proxies.proxy-protocol lives in config/paper-global.yml, a file Paper only
// grew in 1.19 — see provision.ProxyProtoCapable, which this delegates to so
// the emit/probe decision can never disagree with the gate that writes the patch.
func paperFamilyProxyCapable(s store.Server) bool {
	return provision.ProxyProtoCapable(s.Type, s.ModpackPlatform, s.Version)
}

// composeAgentPreStart runs the wake-authorization gate, then EnsureCurrent — both
// fail-closed. On the agent, EnsureCurrent applies desired-state drift (ports,
// version, MOTD, mods) by recreating the container on the next wake.
func composeAgentPreStart(authz, ensure func(context.Context, string) error) func(context.Context, string) error {
	return func(ctx context.Context, id string) error {
		if err := authz(ctx, id); err != nil {
			return err
		}
		return ensure(ctx, id)
	}
}

// rconConn is the subset of *rcon.Conn used by agentPreStopFlush, narrowed to
// an interface so the hook is testable with a fake connection instead of a
// live TCP dial (mirrors serverstats.RCONConn's role for the stats collector).
type rconConn interface {
	Exec(cmd string) (string, error)
	Close() error
}

// agentPreStopFlush builds the agent-node PreStop hook (lifecycle.
// ControllerConfig.PreStop): a best-effort RCON world-save flush before the
// container is stopped, mirroring main.go's control-node PreStop. The agent
// has no local proxy cache, so get is AgentStore.Get — which, unlike registry.
// Cache.Get on the control node, already carries Type straight from the
// server's spec (see the savecmds.go comment on quiesceSaveCommands) — one
// lookup gives both Addr and Type. get and dial are parameters rather than
// closures over package state so the hook can be unit-tested without a live
// Docker/RCON stack.
//
// Best-effort per the PreStop contract: an unknown server, an asleep server
// (empty Addr), a failed dial, or a failed flush command are all logged and
// swallowed (nil), never returned as a blocking error — some cores (Pumpkin,
// measured 2026-07-26) never exit on SIGTERM at all, so the stop must proceed
// to the engine's SIGKILL grace fallback regardless of flush outcome.
func agentPreStopFlush(get func(string) (lifecycle.ServerRecord, bool), dial func(string) (rconConn, error), rconOffset int) func(context.Context, string) error {
	return func(_ context.Context, id string) error {
		rec, ok := get(id)
		if !ok || rec.Addr == "" {
			return nil
		}
		ra, err := provision.RconAddr(rec.Addr, rconOffset)
		if err != nil {
			log.Printf("agent PreStop %s: rcon addr: %v", id, err)
			return nil
		}
		conn, err := dial(ra)
		if err != nil {
			log.Printf("agent PreStop %s: dial: %v", id, err)
			return nil
		}
		defer conn.Close()
		_, flush, _ := saveCommands(rec.Type, rec.Version)
		if _, err := conn.Exec(flush); err != nil {
			log.Printf("agent PreStop %s %s: %v", flush, id, err)
		}
		return nil
	}
}

// authorizeWakeGate returns the PreStart hook that delegates balance/email/quota/
// free-grant/spend-cap verdicts to the control node via AuthorizeWake RPC. It FAILS CLOSED: if the
// RPC errors (network outage, timeout), the wake is DENIED — an unfunded server
// must not run just because the control node is temporarily unreachable.
func authorizeWakeGate(ctlClient clusterv1.ControlServiceClient) func(ctx context.Context, id string) error {
	return func(ctx context.Context, id string) error {
		tctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		resp, err := ctlClient.AuthorizeWake(tctx, &clusterv1.AuthorizeWakeRequest{ServerId: id})
		if err != nil {
			// Fail CLOSED: deny the wake when the control node is unreachable.
			// A temporary outage must not let unfunded servers slip through.
			log.Printf("agent: AuthorizeWake %s: RPC error (denying wake, failing closed): %v", id, err)
			return fmt.Errorf("authorize wake %s: %w", id, lifecycle.ErrAuthorizeWakeUnavailable)
		}
		if resp.Ok {
			return nil
		}
		// Map reason string → canonical lifecycle sentinel.
		switch resp.Reason {
		case "balance":
			return lifecycle.ErrInsufficientBalance
		case "email":
			return lifecycle.ErrEmailNotVerified
		case "quota":
			return lifecycle.ErrOverQuota
		case "grant":
			return lifecycle.ErrFreeGrantExhausted
		case "spend_cap":
			return lifecycle.ErrSpendCapReached
		case "moving":
			return lifecycle.ErrServerMoving
		case "frozen":
			// Control's AuthorizeWake has answered "frozen" since admin-ops
			// slice 3; as an anonymous error it reached the player as "Try
			// again shortly" (B19). bake.go already expects this sentinel.
			return lifecycle.ErrAccountFrozen
		default:
			// "unknown" or any future reason — refuse with a generic message.
			return fmt.Errorf("wake not authorized: %s", resp.Reason)
		}
	}
}
