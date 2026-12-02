package cluster

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"strings"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"mchost/internal/backup"
	"mchost/internal/diagnose"
	clusterv1 "mchost/internal/genpb/cluster/v1"
	"mchost/internal/lifecycle"
	"mchost/internal/store"
)

// chunkSize is the size of data chunks used in streaming RPCs (256 KiB).
const chunkSize = 256 * 1024

// sendFailure resolves a client-streaming Send error into the error the SERVER
// actually returned.
//
// gRPC reports a stream the server has already terminated as io.EOF from Send
// — by contract the real status is left on the stream and only RecvMsg/
// CloseAndRecv surfaces it. Returning that bare io.EOF is not a cosmetic loss:
// every branch the callers map on (ResourceExhausted for a cap, DataLoss for a
// truncated upload, Unavailable for a node that went away) is unreachable once
// the code is gone, so the panel showed "internal error" for a plainly
// client-attributable refusal. That is exactly what happened in prod on
// 2026-09-06 — eleven uploads of the same archive, eleven
// "file upload beechsmp …: EOF" lines, and an owner with no idea the file was
// simply over the limit.
//
// CloseAndRecv's error wins when there is one; if the server somehow closed
// cleanly, the original Send error is still returned rather than nil, so a
// failed send can never read as a completed upload.
func sendFailure[Req, Res any](stream grpc.ClientStreamingClient[Req, Res], sendErr error) error {
	if !errors.Is(sendErr, io.EOF) {
		return sendErr
	}
	if _, err := stream.CloseAndRecv(); err != nil {
		return err
	}
	return sendErr
}

// ErrRemoteEnsureUnsupported is returned by remoteNode.EnsureRunning because
// the blocking wake path is handled locally by the proxy; remote nodes use
// StartAsyncSpec instead.
var ErrRemoteEnsureUnsupported = errors.New("EnsureRunning not supported on remote node (use StartAsyncSpec)")

// ErrRenameUnsupported: the node's agent predates the RenameServer RPC.
// The rename is refused before anything is touched (ADR-0083, spec §9).
var ErrRenameUnsupported = errors.New("cluster: node does not support rename yet")

// remoteNode implements NodeClient over a gRPC NodeServiceClient.
type remoteNode struct{ cli clusterv1.NodeServiceClient }

// NewRemoteNode returns a NodeClient that delegates to a remote agent over gRPC.
func NewRemoteNode(cli clusterv1.NodeServiceClient) *remoteNode {
	return &remoteNode{cli: cli}
}

// rpcCtx returns a context derived from the caller ctx with a 30s RPC timeout.
func rpcCtx(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, 30*time.Second)
}

// AgentStopBudget bounds one container stop on an agent node, counted from
// the moment the engine's stop starts (clustersvc.BoundStops). It covers the
// engine's SIGTERM grace — 30 s before the SIGKILL (lifecycle dockerEngine
// .stopTimeout), which a core that ignores SIGTERM always rides out (Pumpkin,
// cmd/controlplane agent.go) — with room to spare; what it guards against is a
// docker stop that never returns.
const AgentStopBudget = 90 * time.Second

// AgentStartBudget bounds the start half of a Restart on an agent node
// (clustersvc NodeServer.Restart): the synchronous admit — the start gates,
// the AuthorizeWake round trip, EnsureCurrent, the engine start — that a
// StartAsync call gets 30 s for (rpcCtx). The readiness wait runs in the
// background, as for any start.
const AgentStartBudget = 30 * time.Second

// agentPreStopWorst is the longest the agent's PreStop — the RCON save flush
// before a stop (cmd/controlplane agentPreStopFlush) — can take: each RCON
// dial, write and read there waits at most 3 s, so a dial with its
// legacy-password fallback (rcon.DialServer, 2 × 9 s) and the flush command
// (6 s) come to 24 s at worst.
const agentPreStopWorst = 24 * time.Second

// hibernateCallTimeout bounds a Hibernate call to an agent node. It outlasts
// the agent's whole stop — agentPreStopWorst, then AgentStopBudget, 1m54s —
// with a few seconds for the call itself, so the caller gets the stop's real
// outcome. At rpcCtx's 30 s the call gave up on every stop that outlasted
// PreStop plus the 30 s SIGTERM grace (a core that ignores SIGTERM, a big
// world's shutdown save), which the agent then completed anyway: the billers'
// "$0, server stopped", spend-cap and free-grant notices were skipped, and the
// quota sweep saw only "unconfirmed" (DELTA review 2026-09-23).
//
// It does not cover a wait for the server's lifecycle lock behind a boot
// (up to the agent's start timeout): such a stop still completes on the
// agent after this call has given up, and the caller sees DeadlineExceeded —
// an unconfirmed stop, which the quota sweep and the billers' notices handle.
const hibernateCallTimeout = 2 * time.Minute

// restartCallTimeout bounds a Restart call to an agent node: the stop above,
// then the start's synchronous half (AgentStartBudget).
const restartCallTimeout = hibernateCallTimeout + AgentStartBudget

// backupCreateTimeout bounds a remote CreateBackup RPC. Unlike every other
// remoteNode call, which is a short control-plane request, CreateBackup runs a
// synchronous quiesce + targz of the server's ENTIRE /data dir on the agent —
// for a multi-GB world that can take minutes, not seconds. Sharing rpcCtx's
// 30s budget here (C2, cluster-aware backups review 2026-07-26) meant the
// central row silently failed to write for any world too big to tar in 30s,
// while the agent kept taring anyway (targz never observes ctx) and the only
// trace was a log line.
//
// This was size-dependent, not a systemic outage: two real remote backups
// (~309 MB) completed inside the old 30s budget before the review, while one
// EU server's world was measured at 1.52 GB (docs/STATUS.md, EU-бокс DR/ops
// card) — comfortably over what 30s buys at that throughput.
//
// 30 minutes is a generous ceiling, not a measured bound — there is no
// large-world timing data yet, so this errs toward "never times out a
// legitimate backup" over "tightly bound the wait". It mirrors
// DownloadBackup/ImportWorld below, which already skip rpcCtx entirely for
// the same reason (a long-running node-side operation, not a quick call) —
// CreateBackup is synchronous rather than streamed, but belongs to the same
// class.
const backupCreateTimeout = 30 * time.Minute

// backupCreateCtx returns a context derived from ctx with backupCreateTimeout.
// Used only for CreateBackup — see backupCreateTimeout's doc comment.
func backupCreateCtx(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, backupCreateTimeout)
}

// extractTimeout bounds a remote ExtractArchive RPC. Like CreateBackup, it
// runs synchronously on the agent, and — unlike CreateBackup — the write
// lands IN PLACE with no rollback: a deadline firing mid-extraction leaves the
// destination half-extracted, not cleanly failed. The 10-minute ceiling is
// not a measured bound (no large-archive timing data exists yet, same caveat
// as backupCreateTimeout/diagnoseTimeout above) — it is a generous margin
// sized well above any expected duration, so a legitimate extraction is never
// the thing that times out.
const extractTimeout = 10 * time.Minute

// backupRestoreTimeout bounds a remote RestoreBackup RPC, for the same reason
// backupCreateTimeout bounds the create leg: the agent extracts the whole
// archive and swaps the world in synchronously, which for a multi-GB world
// takes minutes, not seconds.
//
// Restore never got the equivalent when CreateBackup did, and until this branch
// that was invisible: untargz ignored its context entirely, so the control
// plane gave up at rpcCtx's 30s while the agent finished the extraction and
// swapped the world in anyway — the customer saw "Restore failed" and got their
// world back. Now that untargzLimited checks ctx.Err() per entry and gRPC
// propagates the client deadline into the agent handler, a 30s budget really
// does ABORT the extraction at 30s and remove staging: every server on an agent
// node — most of the fleet — would lose large-world restore, and that is a
// data-recovery path (whole-branch review C1, 2026-08-05).
//
// Same 30 minutes as the create side, and for the same reason: a generous
// ceiling, not a measured bound — there is no large-world restore timing data,
// so this errs toward "never times out a legitimate restore".
const backupRestoreTimeout = 30 * time.Minute

// backupRestoreCtx returns a context derived from ctx with
// backupRestoreTimeout. Used only for RestoreBackup — see backupRestoreTimeout's
// doc comment.
func backupRestoreCtx(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, backupRestoreTimeout)
}

func (r *remoteNode) EnsureRunning(_ context.Context, _ string) (string, error) {
	return "", ErrRemoteEnsureUnsupported
}

func (r *remoteNode) StartAsyncSpec(ctx context.Context, spec store.Server) error {
	tctx, cancel := rpcCtx(ctx)
	defer cancel()
	_, err := r.cli.StartAsync(tctx, &clusterv1.StartRequest{Spec: SpecFromStore(spec)})
	return remapStatusErr(err)
}

// HibernateID stops id on the agent and waits for the outcome, up to
// hibernateCallTimeout.
func (r *remoteNode) HibernateID(ctx context.Context, id string) error {
	tctx, cancel := context.WithTimeout(ctx, hibernateCallTimeout)
	defer cancel()
	_, err := r.cli.Hibernate(tctx, &clusterv1.IdRequest{Id: id})
	return err
}

// RestartSpec restarts spec on the agent (stop, then start) and waits for the
// outcome, up to restartCallTimeout.
func (r *remoteNode) RestartSpec(ctx context.Context, spec store.Server) error {
	tctx, cancel := context.WithTimeout(ctx, restartCallTimeout)
	defer cancel()
	_, err := r.cli.Restart(tctx, &clusterv1.StartRequest{Spec: SpecFromStore(spec)})
	return remapStatusErr(err)
}

// HibernateAsyncID submits the async stop RPC; an old agent that predates it
// answers Unimplemented, in which case we fall back to the blocking Hibernate
// so a control<->agent deploy skew never breaks the panel stop button.
func (r *remoteNode) HibernateAsyncID(ctx context.Context, id string) error {
	tctx, cancel := rpcCtx(ctx)
	defer cancel()
	_, err := r.cli.HibernateAsync(tctx, &clusterv1.IdRequest{Id: id})
	if status.Code(err) == codes.Unimplemented {
		_, err = r.cli.Hibernate(tctx, &clusterv1.IdRequest{Id: id})
	}
	return err
}

// RestartAsyncSpec mirrors HibernateAsyncID's deploy-skew fallback.
func (r *remoteNode) RestartAsyncSpec(ctx context.Context, spec store.Server) error {
	tctx, cancel := rpcCtx(ctx)
	defer cancel()
	_, err := r.cli.RestartAsync(tctx, &clusterv1.StartRequest{Spec: SpecFromStore(spec)})
	if status.Code(err) == codes.Unimplemented {
		_, err = r.cli.Restart(tctx, &clusterv1.StartRequest{Spec: SpecFromStore(spec)})
	}
	return remapStatusErr(err)
}

func (r *remoteNode) ProvisionSpec(ctx context.Context, spec store.Server, _ []int) (string, error) {
	return r.provision(ctx, spec, false)
}

// ProvisionFreshSpec sends StartRequest.fresh, which only the create path
// sets. An agent that predates the field ignores it and provisions as before
// (keeping whatever is at the data dir): the guard is live on a node once its
// agent runs a release that reads it.
func (r *remoteNode) ProvisionFreshSpec(ctx context.Context, spec store.Server, _ []int) (string, error) {
	return r.provision(ctx, spec, true)
}

func (r *remoteNode) provision(ctx context.Context, spec store.Server, fresh bool) (string, error) {
	tctx, cancel := rpcCtx(ctx)
	defer cancel()
	resp, err := r.cli.Provision(tctx, &clusterv1.StartRequest{Spec: SpecFromStore(spec), Fresh: fresh})
	if err != nil {
		return "", remapStatusErr(err)
	}
	return resp.Addr, nil
}

func (r *remoteNode) DeprovisionID(ctx context.Context, id string) error {
	tctx, cancel := rpcCtx(ctx)
	defer cancel()
	_, err := r.cli.Deprovision(tctx, &clusterv1.IdRequest{Id: id})
	return err
}

// DeprovisionKeepBackupID mirrors DeprovisionID but calls the
// DeprovisionKeepBackup RPC, preserving the backup directory on the agent
// (Task B5's free-tier reaper).
func (r *remoteNode) DeprovisionKeepBackupID(ctx context.Context, id string) error {
	tctx, cancel := rpcCtx(ctx)
	defer cancel()
	_, err := r.cli.DeprovisionKeepBackup(tctx, &clusterv1.IdRequest{Id: id})
	return err
}

// ClearID on an agent: its Deprovision RPC is best effort — the handler logs a
// directory it could not remove and discards even the container's error
// (clustersvc.NodeServer.Deprovision) — and has to stay that way for
// DeleteServer and the free-tier reaper. So what went is VERIFIED afterwards,
// over the two RPCs that look at this node's disk: DirSize must find no
// <dataRoot>/<id>, and ListBackups no archive under the id (Deprovision drops
// the agent's in-memory backup index, so what it lists then is the disk scan).
// An answer that is missing — an agent too old for DirSize, backups not
// configured — is an error too: unknown is not clean.
//
// Not covered from here: whether mc_<id> was RUNNING on the agent before
// Deprovision force-removed it. No NodeService RPC reports a container's state
// by id; the in-process leg (localNode.ClearID) refuses that case, an agent
// needs a new RPC to.
func (r *remoteNode) ClearID(ctx context.Context, id string) error {
	if err := r.DeprovisionID(ctx, id); err != nil {
		return fmt.Errorf("deprovision %s: %w", id, err)
	}
	_, exists, err := r.DirSizeMB(ctx, id)
	if err != nil {
		return fmt.Errorf("verify the data dir of %s is gone: %w", id, err)
	}
	if exists {
		return fmt.Errorf("the data dir of %s is still on the node after Deprovision", id)
	}
	bs, err := r.ListBackups(ctx, id)
	if err != nil {
		return fmt.Errorf("verify the backup archives of %s are gone: %w", id, err)
	}
	if len(bs) > 0 {
		return fmt.Errorf("%d backup archive(s) of %s still on the node after Deprovision", len(bs), id)
	}
	return nil
}

// RenameServer calls the RenameServer RPC on the remote agent. An
// Unimplemented agent (predates the RPC) maps to ErrRenameUnsupported so the
// control side can refuse cleanly before touching anything (ADR-0083).
// Every other code is remapped back onto the shared lifecycle.ErrRename*
// sentinels (fix round 1, I2) so errors.Is works identically whether the
// server that ran RenameServer was local or remote.
func (r *remoteNode) RenameServer(ctx context.Context, oldID, newID string) error {
	tctx, cancel := rpcCtx(ctx)
	defer cancel()
	_, err := r.cli.RenameServer(tctx, &clusterv1.RenameServerRequest{OldId: oldID, NewId: newID})
	return remapRenameStatusErr(err)
}

// remapRenameStatusErr translates a RenameServer gRPC status error back onto
// the lifecycle.ErrRename* sentinels the agent handler (internal/clustersvc)
// mapped FROM — same pattern as remapStatusErr's code->sentinel mapping
// above (ProvisionSpec's ResourceExhausted -> lifecycle.ErrNodeAtCapacity),
// applied to RenameServer's own distinct code set. Wrapping with %w (rather
// than returning the bare sentinel) keeps the agent's own message text
// (which names the actual conflicting path/dir) visible in logs while still
// satisfying errors.Is against the sentinel.
func remapRenameStatusErr(err error) error {
	if err == nil {
		return nil
	}
	switch status.Code(err) {
	case codes.Unimplemented:
		return ErrRenameUnsupported
	case codes.FailedPrecondition:
		return fmt.Errorf("%w: %v", lifecycle.ErrRenameRunning, err)
	case codes.AlreadyExists:
		return fmt.Errorf("%w: %v", lifecycle.ErrRenameConflict, err)
	case codes.DataLoss:
		// The conflict found after a mutation (Task 16b item 6): the pair may
		// be split, unlike the pre-check conflict above.
		return fmt.Errorf("%w: %v", lifecycle.ErrRenameConflictMidway, err)
	case codes.Aborted:
		return fmt.Errorf("%w: %v", lifecycle.ErrRenameStaging, err)
	case codes.NotFound:
		return fmt.Errorf("%w: %v", lifecycle.ErrRenameNotFound, err)
	default:
		return err
	}
}

// CapacityTimeout bounds one capacity read of a remote node.
//
// The agent answers GetCapacity from memory (clustersvc.NodeServer.GetCapacity
// → lifecycle controller.CapacitySnapshot: the AgentStore's maps and the stats
// collector's cached samples — no Docker or disk call on that path), so a
// healthy node costs one network round-trip. The budget is for the node that
// does not answer at all: a half-open connection or a box that died without
// closing its sockets. This read used to be the one remoteNode call on
// context.Background() with no deadline, so such a node held every caller —
// ListRegions, GetFleetStats, a sleeping server's page, capwatch — for as long
// as the kernel kept retransmitting.
//
// 2 s is not a measured bound. It leaves room for a trans-Atlantic round-trip
// plus a reconnect handshake, and stays under the 3 s the B21 acceptance test
// allows a caller to wait. A reading that misses it is "no answer"
// (Router.CapacityForNode ok=false), which every caller already treats as
// unknown rather than full.
const CapacityTimeout = 2 * time.Second

// CapacitySnapshot reads the agent's capacity within CapacityTimeout (or the
// caller's own deadline, if that is sooner). A failed or timed-out read returns
// the error — never a zero snapshot, which a caller cannot tell apart from a
// machine with nothing free.
func (r *remoteNode) CapacitySnapshot(ctx context.Context) (lifecycle.CapacitySnapshot, error) {
	tctx, cancel := context.WithTimeout(ctx, CapacityTimeout)
	defer cancel()
	resp, err := r.cli.GetCapacity(tctx, &clusterv1.Empty{})
	if err != nil {
		return lifecycle.CapacitySnapshot{}, err
	}
	return lifecycle.CapacitySnapshot{
		CoresUsable:        resp.CoresUsable,
		CoresUsed:          resp.CoresUsed,
		RAMUsableMB:        int(resp.RamUsableMb),
		RAMUsedMB:          int(resp.RamUsedMb),
		ActiveServers:      int(resp.ActiveServers),
		CpusPerServer:      resp.CpusPerServer,
		FreeWakeAttempts:   resp.FreeWakeAttempts,
		FreeWakeBusy:       resp.FreeWakeBusy,
		PaidWakeAttempts:   resp.PaidWakeAttempts,
		PaidWakeBusy:       resp.PaidWakeBusy,
		PaidCoresUsed:      resp.PaidCoresUsed,
		FreeCoresUsed:      resp.FreeCoresUsed,
		FreePoolCores:      resp.FreePoolCores,
		RecentPaidRefusals: paidRefusalsFromWire(resp.RecentPaidRefusals),
		// Contention (spec 2026-09-09 §3.1.3) — the inverse of
		// clustersvc.GetCapacity's mapping. timeFromUnix is the matching
		// decoder for the "0/negative = unknown" wire contract: an agent
		// predating these fields, or one with nothing fresh to report, sends
		// 0, and that must become a ZERO ContentionAt — no reading — rather
		// than 1970, which downstream staleness checks would read as a real
		// scrape. MaxThrottlePct is copied unchanged so a -1 ("CPU measured,
		// no throttle figure") stays distinguishable from a measured 0%.
		BusyCores:      resp.BusyCores,
		MaxThrottlePct: resp.MaxThrottlePct,
		ContentionAt:   timeFromUnix(resp.ContentionAtUnix),
		// CurseForgeEnabled (ADR-0079): an agent predating this field sends the
		// proto3 zero, which arrives here as false — "not confirmed" — and a
		// move-target picker must refuse on that, never treat it as permission.
		CurseForgeEnabled: resp.CurseforgeEnabled,
	}, nil
}

// paidRefusalsFromWire is clustersvc.toWirePaidRefusals' inverse. An agent
// that predates the field sends none, and the control side then falls back to
// its counter-only alert text — rolling-safe in either deploy order.
func paidRefusalsFromWire(in []*clusterv1.PaidRefusal) []lifecycle.PaidRefusal {
	if len(in) == 0 {
		return nil
	}
	out := make([]lifecycle.PaidRefusal, 0, len(in))
	for _, r := range in {
		if r == nil {
			continue
		}
		out = append(out, lifecycle.PaidRefusal{
			Seq:      r.Seq,
			ServerID: r.ServerId,
			Plan:     r.Plan,
			RamMB:    int(r.RamMb),
			CPUs:     r.Cpus,
			Reason:   r.Reason,
			At:       timeFromUnix(r.AtUnix),
		})
	}
	return out
}

func (r *remoteNode) ListFiles(ctx context.Context, id, path string) ([]FileEntry, error) {
	tctx, cancel := rpcCtx(ctx)
	defer cancel()
	resp, err := r.cli.ListFiles(tctx, &clusterv1.FilesListRequest{ServerId: id, Path: path})
	if err != nil {
		return nil, err
	}
	out := make([]FileEntry, 0, len(resp.Entries))
	for _, e := range resp.Entries {
		out = append(out, FileEntry{Name: e.Name, IsDir: e.IsDir, Size: e.Size, ModTime: timeFromUnix(e.ModTime)})
	}
	return out, nil
}

func (r *remoteNode) ReadFile(ctx context.Context, id, path string) ([]byte, bool, error) {
	tctx, cancel := rpcCtx(ctx)
	defer cancel()
	resp, err := r.cli.ReadFile(tctx, &clusterv1.FileRefRequest{ServerId: id, Path: path})
	if err != nil {
		return nil, false, err
	}
	return resp.Content, resp.Truncated, nil
}

// GetServerBuild reports the jar installed on the owning agent's disk. Only
// that node can see it, so this routes per-server like the file RPCs.
//
// The spec is carried on the wire (like StartAsyncSpec/RestartSpec) rather
// than re-resolved agent-side: the agent's own AgentStore copy of the spec is
// written only by Provision/StartAsync/Restart/BeginInstall, and
// UpdateServerVersion never pushes one (it's a pure DB write — the agent
// picks up the drift on the next start's PreStart hook). Re-resolving
// agent-side would validate the disk manifest against a version the DB no
// longer agrees with for as long as the server stays stopped (Task 5 review
// Finding 1).
func (r *remoteNode) GetServerBuild(ctx context.Context, spec store.Server) (ServerBuild, error) {
	tctx, cancel := rpcCtx(ctx)
	defer cancel()
	resp, err := r.cli.GetServerBuild(tctx, &clusterv1.StartRequest{Spec: SpecFromStore(spec)})
	if err != nil {
		return ServerBuild{}, err
	}
	return ServerBuild{Build: resp.Build, Jar: resp.Jar}, nil
}

func (r *remoteNode) WriteFile(ctx context.Context, id, path string, content []byte) error {
	tctx, cancel := rpcCtx(ctx)
	defer cancel()
	_, err := r.cli.WriteFile(tctx, &clusterv1.WriteFileRequest{ServerId: id, Path: path, Content: content})
	return err
}

// CreateFile is WriteFile's exclusive-create twin. An agent older than this
// RPC answers Unimplemented — passed through unchanged, never translated
// into a call to WriteFile: falling back would silently overwrite exactly
// the collision this RPC exists to refuse (see the doc comment on the
// CreateFile RPC in proto/cluster/v1/cluster.proto).
func (r *remoteNode) CreateFile(ctx context.Context, id, path string, content []byte) error {
	tctx, cancel := rpcCtx(ctx)
	defer cancel()
	_, err := r.cli.CreateFile(tctx, &clusterv1.CreateFileRequest{ServerId: id, Path: path, Content: content})
	return err
}

func (r *remoteNode) DeleteFile(ctx context.Context, id, path string) error {
	tctx, cancel := rpcCtx(ctx)
	defer cancel()
	_, err := r.cli.DeleteFile(tctx, &clusterv1.FileRefRequest{ServerId: id, Path: path})
	return err
}

func (r *remoteNode) RunCommand(ctx context.Context, id, cmd string) (string, error) {
	tctx, cancel := rpcCtx(ctx)
	defer cancel()
	resp, err := r.cli.RunCommand(tctx, &clusterv1.RunCommandReq{ServerId: id, Command: cmd})
	if err != nil {
		return "", err
	}
	return resp.Output, nil
}

func (r *remoteNode) RunConsoleCommand(ctx context.Context, id, cmd string) (string, string, error) {
	tctx, cancel := rpcCtx(ctx)
	defer cancel()
	resp, err := r.cli.RunCommand(tctx, &clusterv1.RunCommandReq{ServerId: id, Command: cmd, PreferConsole: true})
	if err != nil {
		return "", "", err
	}
	// An agent older than the field leaves Delivery empty. That agent answered
	// over RCON, so say RCON — never "console", never "unknown".
	delivery := resp.Delivery
	if delivery == "" {
		delivery = DeliveryRCON
	}
	return resp.Output, delivery, nil
}

func (r *remoteNode) ServerLogs(ctx context.Context, id, cursor string, tail int) ([]string, string, bool, error) {
	tctx, cancel := rpcCtx(ctx)
	defer cancel()
	resp, err := r.cli.ServerLogs(tctx, &clusterv1.ServerLogsReq{ServerId: id, Cursor: cursor, Tail: int32(tail)})
	if err != nil {
		return nil, cursor, false, err
	}
	return resp.Lines, resp.Cursor, resp.ContainerMissing, nil
}

// ResetWorld sends only the id: the agent looks the spec up in its own store
// (clustersvc.NodeServer.ResetWorld), which already carried level-name
// correctly — the remote path was never the broken one.
func (r *remoteNode) ResetWorld(ctx context.Context, spec store.Server) error {
	id := spec.ID
	tctx, cancel := rpcCtx(ctx)
	defer cancel()
	_, err := r.cli.ResetWorld(tctx, &clusterv1.IdRequest{Id: id})
	return err
}

func (r *remoteNode) BeginInstall(ctx context.Context, spec store.Server) (bool, error) {
	tctx, cancel := rpcCtx(ctx)
	defer cancel()
	resp, err := r.cli.BeginInstall(tctx, &clusterv1.StartRequest{Spec: SpecFromStore(spec)})
	if err != nil {
		return false, err
	}
	return resp.Started, nil
}

// DirSizeMB asks the owning agent to walk the server's data dir.
//
// Deliberately on the ordinary rpcCtx budget (30s), unlike CreateBackup: this
// is a metadata walk, not a targz. Measured 2026-07-26 on na-2, the fleet's
// largest server (elmsmp, 25 GB across 37461 files) took 0.05s of `du` — a
// ~600x margin.
func (r *remoteNode) DirSizeMB(ctx context.Context, id string) (int64, bool, error) {
	tctx, cancel := rpcCtx(ctx)
	defer cancel()
	resp, err := r.cli.DirSize(tctx, &clusterv1.IdRequest{Id: id})
	if err != nil {
		// Includes Unimplemented from an agent older than this RPC. An error
		// means "unknown", which the sweep records as nothing — never as 0 MB.
		return 0, false, err
	}
	return resp.UsedMb, resp.Exists, nil
}

// diagnoseTimeout bounds a remote Diagnose RPC. Unlike most remoteNode calls,
// the agent runs diagnose.PlatformProbe.Measure (Task 6) SYNCHRONOUSLY inside
// the RPC handler: two container-stats/GC reads separated by the probe's own
// configured window, a live heap read, and — when include_content is true —
// two RCON census commands (Task 7).
//
// This slice deliberately measures at "counters" depth only: the spec (§5,
// docs/superpowers/specs/2026-08-30-lag-diagnostics-design.md) keeps the
// main-thread spark profile (its own 60-120s window) on a separate depth,
// out of this slice's scope. A counters-depth window is expected to be
// single-to-low-double-digit seconds, not spark's regime. Add the bounded
// per-leg reads production wiring already uses elsewhere — GC/heap exporter
// reads at 1s each (matching HTTPHeapSource(1*time.Second),
// cmd/controlplane/main.go:2372) and RCON at 3s each (matching rcon.Dial's
// production timeout, cmd/controlplane/main.go:2362) — and the standard
// rpcCtx's 30s leaves little headroom once a real window is added on top.
//
// No production window value is wired yet (that is a later task's job, not
// this routing layer's); this is a ceiling sized with margin above the
// window range this slice's own design commits to, not a measured bound —
// same reasoning as backupCreateTimeout above, scaled down since this is a
// bounded RCON+HTTP read, not a multi-GB targz.
const diagnoseTimeout = 2 * time.Minute

// diagnoseCtx returns a context derived from ctx with diagnoseTimeout. Used
// only for Diagnose — see diagnoseTimeout's doc comment.
func diagnoseCtx(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, diagnoseTimeout)
}

// Diagnose asks the owning agent for one lag diagnosis. See NodeClient.
// Diagnose's doc comment for why this MUST be routed rather than measured
// locally: the instruments only exist on the box that runs the container.
func (r *remoteNode) Diagnose(ctx context.Context, id string, includeContent bool) (diagnose.Snapshot, error) {
	tctx, cancel := diagnoseCtx(ctx)
	defer cancel()
	resp, err := r.cli.Diagnose(tctx, &clusterv1.DiagnoseReq{Id: id, IncludeContent: includeContent})
	if err != nil {
		// Includes Unimplemented from an agent older than this RPC. An error
		// means "unknown" — the caller must record NOTHING, never an empty
		// (and therefore falsely "clean") Snapshot.
		return diagnose.Snapshot{}, err
	}
	return mapDiagnostic(resp, id, time.Now().UTC()), nil
}

// mapDiagnostic converts an agent's wire DiagnosticSnapshot into the domain
// diagnose.Snapshot the Node interface promises. id is the server this
// Diagnose call was made for and becomes Snapshot.ServerID — the wire
// DiagnosticSnapshot carries no server-id field of its own (only the
// requesting id, which the caller already knows), so this is the one honest
// source for it (lag-diagnostics Task 10b, ruling R29). Before R29 this
// field came back "" unconditionally, and both prod callers
// (internal/api/diagnostics.go's RunServerDiagnostic and
// internal/diagnose/auto.go's AutoSnapshotter.OnDip) had independently
// discovered the gap and patched around it by stamping ServerID themselves
// after the call returned — two copies of the same workaround for one root
// cause. Those callers' own stamps are left in place as harmless
// defense-in-depth (snap.ServerID is already set by the time they run, so
// their `if snap.ServerID == ""` guards are now dead code, not a
// contradiction), but the root is closed here.
//
// now stamps each block's MeasuredAt: unlike server_diagnostics' own
// created_at (stamped separately, at INSERT time), the wire carries no
// per-block timestamp of its own, and a synchronous RPC's return is close
// enough to "when the agent measured this" for this purpose.
//
// The platform block is rebuilt through diagnose.NewMeasuredPlatform (Task
// 8b, ruling R21) rather than a bare Platform{} struct literal: that
// constructor is the one place outside internal/diagnose allowed to set the
// unexported gcOk/heapOk gates GCWallPct()/Heap() read, so a wire response
// carrying real GC/heap values reconstructs as genuinely measured instead of
// permanently reading "unmeasured" through those two accessors (the gap
// task-8-report.md flagged as a KNOWN LIMITATION before R21).
//
// ThrottledPct's gate is the exported Periods field (Periods==0 means
// "nothing to divide by" — see platform.go), so it round-trips exactly
// through a fresh sentinel denominator below, same as before. Content has no
// such problem either — none of its fields are gated by unexported state.
func mapDiagnostic(resp *clusterv1.DiagnosticSnapshot, id string, now time.Time) diagnose.Snapshot {
	snap := diagnose.Snapshot{
		ServerID:  id,
		NodeID:    resp.NodeId,
		CoreType:  resp.CoreType,
		MCVersion: resp.McVersion,
	}

	if resp.PlatformAbsent != "" {
		snap.Platform = diagnose.Platform{Block: diagnose.Block{Absent: resp.PlatformAbsent}}
	} else {
		var throttledPeriods, periods uint64
		if resp.ThrottledPct != nil {
			// throttledDenom is an arbitrary nonzero sentinel: ThrottledPct's
			// gate only checks Periods != 0 (never a specific value), so any
			// nonzero denominator reconstructs *resp.ThrottledPct exactly
			// (up to float64 rounding), the same way real Measure() deltas
			// use whatever real Periods the cgroup reported.
			const throttledDenom = 1_000_000_000
			periods = throttledDenom
			throttledPeriods = uint64(math.Round(*resp.ThrottledPct / 100 * throttledDenom))
		}

		var gcSeconds float64
		gcOk := resp.GcWallPct != nil
		if gcOk {
			gcSeconds = *resp.GcWallPct / 100 * resp.WindowSeconds
		}

		var heapUsed, heapMax uint64
		if resp.HeapUsedBytes != nil {
			heapUsed = *resp.HeapUsedBytes
		}
		if resp.HeapMaxBytes != nil {
			heapMax = *resp.HeapMaxBytes
		}
		// heapOk requires BOTH gauges present, not just one: the agent side
		// (nodeserver.go's domain->wire mapping) always sets them together
		// from the same Platform.Heap() ok bit, so a response with only one
		// set is not a shape this project's own encoder ever produces — the
		// safe read is "not really measured" rather than fabricating ok=true
		// off half a pair.
		heapOk := resp.HeapUsedBytes != nil && resp.HeapMaxBytes != nil

		// cpuQuotaCores has no ok-gate (NewMeasuredPlatform's doc comment) —
		// nil only ever means "an agent built before R23 (Task 8c) never
		// set this field," and 0 is the only honest default for that,
		// matching how every other optional field in this message already
		// degrades against an older peer.
		var cpuQuotaCores float64
		if resp.CpuQuotaCores != nil {
			cpuQuotaCores = *resp.CpuQuotaCores
		}

		snap.Platform = diagnose.NewMeasuredPlatform(
			diagnose.Block{MeasuredAt: now},
			resp.WindowSeconds,
			throttledPeriods, periods,
			gcSeconds, gcOk,
			cpuQuotaCores,
			heapUsed, heapMax, heapOk,
		)
	}

	content := diagnose.Content{Block: diagnose.Block{Absent: resp.ContentAbsent}}
	if resp.ContentAbsent == "" {
		content.Block.MeasuredAt = now
		if resp.TickingEntities != nil {
			content.TickingEntities = int(*resp.TickingEntities)
		}
		for _, m := range resp.MobCaps {
			content.MobCaps = append(content.MobCaps, diagnose.MobCap{
				Category: m.Category, Current: int(m.Current), Cap: int(m.Cap),
			})
		}
		for _, e := range resp.TopEntities {
			content.TopEntities = append(content.TopEntities, diagnose.EntityCount{
				Type: e.Type, Count: int(e.Count),
			})
		}
	}
	snap.Content = content

	return snap
}

// timeFromUnix converts a proto mod_time to a time.Time. 0 (an agent older than
// the field) becomes the zero Time, which the panel renders as "—". Never feed
// a 0 straight to time.Unix: that is 1970, a date we never measured.
func timeFromUnix(sec int64) time.Time {
	if sec <= 0 {
		return time.Time{}
	}
	return time.Unix(sec, 0).UTC()
}

func (r *remoteNode) StatPath(ctx context.Context, id, path string) (StatResult, error) {
	tctx, cancel := rpcCtx(ctx)
	defer cancel()
	resp, err := r.cli.StatPath(tctx, &clusterv1.FileRefRequest{ServerId: id, Path: path})
	if err != nil {
		// Includes Unimplemented from an agent older than this RPC. The api
		// layer turns that into "node is updating" — never into a zero count,
		// which would tell an owner that a folder they are deleting is empty.
		return StatResult{}, err
	}
	return StatResult{Files: resp.Files, Dirs: resp.Dirs, Bytes: resp.Bytes, Truncated: resp.Truncated}, nil
}

func (r *remoteNode) CreateBackup(ctx context.Context, id, kind string) (BackupMeta, error) {
	tctx, cancel := backupCreateCtx(ctx)
	defer cancel()
	resp, err := r.cli.CreateBackup(tctx, &clusterv1.CreateBackupRequest{Id: id, Kind: kind})
	if err != nil {
		return BackupMeta{}, err
	}
	return BackupMeta{
		ID:            resp.Id,
		ServerID:      resp.ServerId,
		CreatedAtUnix: resp.CreatedAtUnix,
		SizeBytes:     resp.SizeBytes,
	}, nil
}

// CreateTransferSnapshot calls the CreateTransferSnapshot RPC — a distinct
// method from CreateBackup, whose agent-side handler calls BackupOps.Create
// (persists; until bak-02 it also pruned); see
// NodeClient.CreateTransferSnapshot's doc comment for why servermove.Move must
// never use CreateBackup for this. Uses the same generous backupCreateCtx
// timeout as CreateBackup: this also tars the whole /data dir on the agent.
func (r *remoteNode) CreateTransferSnapshot(ctx context.Context, id string) (BackupMeta, error) {
	tctx, cancel := backupCreateCtx(ctx)
	defer cancel()
	resp, err := r.cli.CreateTransferSnapshot(tctx, &clusterv1.IdRequest{Id: id})
	if err != nil {
		return BackupMeta{}, err
	}
	return BackupMeta{
		ID:            resp.Id,
		ServerID:      resp.ServerId,
		CreatedAtUnix: resp.CreatedAtUnix,
		SizeBytes:     resp.SizeBytes,
	}, nil
}

// DeleteTransferSnapshot aliases the existing DeleteBackup RPC — unlike the
// local leg (where DeleteBackup is unsafe for a store-less transfer
// snapshot, see NodeClient.DeleteTransferSnapshot's doc comment), the
// remote/agent leg's DeleteBackup already works correctly for one:
// agentBackupStore.GetBackup has a filesystem-scan fallback that resolves an
// untracked id successfully (task-7 review IMPORTANT finding 1), so no
// separate RPC is needed here.
func (r *remoteNode) DeleteTransferSnapshot(ctx context.Context, id, backupID string) error {
	return r.DeleteBackup(ctx, id, backupID)
}

// DownloadTransferSnapshot aliases the existing DownloadBackup RPC, for the
// same reason (and with the same proof) as DeleteTransferSnapshot above — no
// new proto RPC is needed here.
//
// The two legs differ, and this is the difference: a remoteNode is ALWAYS an
// agent node (a control node never dials another control node), and the
// agent's DownloadBackup handler resolves the archive through
// backup.Manager.Open over clustersvc.agentBackupStore, whose GetBackup falls
// back to scanning <backupRoot>/*/<id>.tar.gz on a cache miss and returns a
// synthesized row whose ServerID is the directory the file was found in — so
// Open's ownership check passes and an id that was never inserted resolves
// correctly. The LOCAL leg cannot do that: its store is central Postgres,
// which has no such fallback and answers ErrNotFound. Hence localNode uses
// the store-free OpenFile while this leg reuses the plain RPC.
//
// The cost of getting this wrong is asymmetric in the other direction too:
// adding an RPC that agents do not yet serve would break moves off every
// agent node running an older build, to fix nothing.
func (r *remoteNode) DownloadTransferSnapshot(ctx context.Context, id, backupID string, w io.Writer) error {
	return r.DownloadBackup(ctx, id, backupID, w)
}

func (r *remoteNode) ListBackups(ctx context.Context, id string) ([]BackupMeta, error) {
	tctx, cancel := rpcCtx(ctx)
	defer cancel()
	resp, err := r.cli.ListBackups(tctx, &clusterv1.IdRequest{Id: id})
	if err != nil {
		return nil, err
	}
	out := make([]BackupMeta, 0, len(resp.Backups))
	for _, b := range resp.Backups {
		out = append(out, BackupMeta{
			ID:            b.Id,
			ServerID:      b.ServerId,
			CreatedAtUnix: b.CreatedAtUnix,
			SizeBytes:     b.SizeBytes,
			Kind:          b.Kind,
		})
	}
	return out, nil
}

func (r *remoteNode) RestoreBackup(ctx context.Context, id, backupID string) error {
	tctx, cancel := backupRestoreCtx(ctx)
	defer cancel()
	_, err := r.cli.RestoreBackup(tctx, &clusterv1.BackupRefRequest{ServerId: id, BackupId: backupID})
	return err
}

func (r *remoteNode) DeleteBackup(ctx context.Context, id, backupID string) error {
	tctx, cancel := rpcCtx(ctx)
	defer cancel()
	_, err := r.cli.DeleteBackup(tctx, &clusterv1.BackupRefRequest{ServerId: id, BackupId: backupID})
	return err
}

// DownloadBackup opens a server-streaming RPC and copies all received chunks to w.
func (r *remoteNode) DownloadBackup(ctx context.Context, id, backupID string, w io.Writer) error {
	stream, err := r.cli.DownloadBackup(ctx, &clusterv1.BackupRefRequest{ServerId: id, BackupId: backupID})
	if err != nil {
		return err
	}
	for {
		chunk, err := stream.Recv()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		if _, werr := w.Write(chunk.Data); werr != nil {
			return werr
		}
	}
}

// DownloadFile streams the file at path from the remote node to w.
func (r *remoteNode) DownloadFile(ctx context.Context, id, path string, w io.Writer) error {
	stream, err := r.cli.DownloadFile(ctx, &clusterv1.FileRefRequest{ServerId: id, Path: path})
	if err != nil {
		return err
	}
	for {
		chunk, err := stream.Recv()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		if _, werr := w.Write(chunk.Data); werr != nil {
			return werr
		}
	}
}

func (r *remoteNode) RenamePath(ctx context.Context, id, from, to string) error {
	tctx, cancel := rpcCtx(ctx)
	defer cancel()
	_, err := r.cli.RenameFile(tctx, &clusterv1.RenameRequest{ServerId: id, From: from, To: to})
	return err
}

func (r *remoteNode) Mkdir(ctx context.Context, id, path string) error {
	tctx, cancel := rpcCtx(ctx)
	defer cancel()
	_, err := r.cli.Mkdir(tctx, &clusterv1.FileRefRequest{ServerId: id, Path: path})
	return err
}

func (r *remoteNode) CopyPath(ctx context.Context, id, from, to string, maxBytes int64) (int64, error) {
	tctx, cancel := rpcCtx(ctx)
	defer cancel()
	resp, err := r.cli.CopyFile(tctx, &clusterv1.CopyRequest{ServerId: id, From: from, To: to, MaxBytes: maxBytes})
	if err != nil {
		return 0, err
	}
	return resp.Copied, nil
}

// ExtractArchive unpacks an archive already on the agent's disk into destRel,
// on extractTimeout's long budget rather than rpcCtx — see that constant's
// doc comment. cap and maxEntries travel through unchanged; the agent enforces
// them exactly like the local Manager.ExtractArchive does.
//
// On failure, the partial write count the agent actually accumulated
// (Manager.ExtractArchive writes in place with no rollback) rides back as a
// TYPED gRPC status detail — internal/clustersvc's extractArchiveStatusErr
// attaches it — never as text: an earlier version embedded the counts in the
// status MESSAGE, and the review that closed this out (2026-09-07,
// Critical 3 reversal) demonstrated that backup.go's ErrBadArchive echoes an
// archive's own entry names verbatim, so an attacker who names an entry
// after the marker's shape got it parsed back out as a genuine count. A
// protobuf field on a status detail cannot be forged this way. Returning the
// recovered Extracted ALONGSIDE err (rather than the caller having to reach
// into the error itself) matches backup.Manager.ExtractArchive's own
// res-plus-err shape on the local leg — internal/api never needs to know
// which leg it's on.
func (r *remoteNode) ExtractArchive(ctx context.Context, serverID, archiveRel, destRel string, capBytes int64, maxEntries int) (backup.Extracted, error) {
	tctx, cancel := context.WithTimeout(ctx, extractTimeout)
	defer cancel()
	resp, err := r.cli.ExtractArchive(tctx, &clusterv1.ExtractArchiveReq{
		ServerId: serverID, ArchivePath: archiveRel, DestDir: destRel,
		CapBytes: capBytes, MaxEntries: int32(maxEntries),
	})
	if err != nil {
		return extractPartialFromStatus(err), err
	}
	return backup.Extracted{Files: resp.Files, Dirs: resp.Dirs, Bytes: resp.Bytes}, nil
}

// extractPartialFromStatus recovers the partial-write count a failed
// ExtractArchive status carries as a typed clusterv1.ExtractArchiveResp
// detail. Returns the zero value when err carries no such detail — an older
// agent that predates this commit (deploy-order note: it still answers with
// no detail at all until every agent node has rolled forward), or a status
// this RPC didn't produce.
func extractPartialFromStatus(err error) backup.Extracted {
	st, ok := status.FromError(err)
	if !ok {
		return backup.Extracted{}
	}
	for _, d := range st.Details() {
		if resp, ok := d.(*clusterv1.ExtractArchiveResp); ok {
			return backup.Extracted{Files: resp.Files, Dirs: resp.Dirs, Bytes: resp.Bytes}
		}
	}
	return backup.Extracted{}
}

// ImportWorld opens a client-streaming RPC, sends a header, then chunks r.
func (r *remoteNode) ImportWorld(ctx context.Context, id string, rd io.Reader) error {
	stream, err := r.cli.ImportWorld(ctx)
	if err != nil {
		return err
	}
	// Send header first.
	if err := stream.Send(&clusterv1.WorldChunk{
		Msg: &clusterv1.WorldChunk_Header{Header: &clusterv1.WorldImportHeader{ServerId: id}},
	}); err != nil {
		return sendFailure(stream, err)
	}
	// Stream data chunks.
	buf := make([]byte, chunkSize)
	for {
		n, readErr := rd.Read(buf)
		if n > 0 {
			if err := stream.Send(&clusterv1.WorldChunk{
				Msg: &clusterv1.WorldChunk_Data{Data: buf[:n]},
			}); err != nil {
				return sendFailure(stream, err)
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return readErr
		}
	}
	_, err = stream.CloseAndRecv()
	return err
}

// StageWorldImport streams rd to the agent like ImportWorld — header first,
// then chunks, no rpcCtx: an upload takes as long as the owner's line does.
func (r *remoteNode) StageWorldImport(ctx context.Context, id string, rd io.Reader) error {
	stream, err := r.cli.StageWorldImport(ctx)
	if err != nil {
		return err
	}
	if err := stream.Send(&clusterv1.WorldChunk{
		Msg: &clusterv1.WorldChunk_Header{Header: &clusterv1.WorldImportHeader{ServerId: id}},
	}); err != nil {
		return sendFailure(stream, err)
	}
	buf := make([]byte, chunkSize)
	for {
		n, readErr := rd.Read(buf)
		if n > 0 {
			if err := stream.Send(&clusterv1.WorldChunk{
				Msg: &clusterv1.WorldChunk_Data{Data: buf[:n]},
			}); err != nil {
				return sendFailure(stream, err)
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return readErr
		}
	}
	_, err = stream.CloseAndRecv()
	return err
}

// CommitWorldImport swaps the staged import in on the agent. Removing the old
// data dir is a restore's own work, so it gets a restore's budget, not rpcCtx.
func (r *remoteNode) CommitWorldImport(ctx context.Context, id string) error {
	tctx, cancel := backupRestoreCtx(ctx)
	defer cancel()
	_, err := r.cli.CommitWorldImport(tctx, &clusterv1.IdRequest{Id: id})
	return err
}

// DiscardWorldImport drops the staged import on the agent. It waits there for
// the server's lock — behind a commit still running, say — so it gets the
// same budget as the commit.
func (r *remoteNode) DiscardWorldImport(ctx context.Context, id string) error {
	tctx, cancel := backupRestoreCtx(ctx)
	defer cancel()
	_, err := r.cli.DiscardWorldImport(tctx, &clusterv1.IdRequest{Id: id})
	return err
}

// ImportServerData opens a client-streaming RPC, sends a header, then chunks rd.
func (r *remoteNode) ImportServerData(ctx context.Context, id string, rd io.Reader) error {
	stream, err := r.cli.ImportServerData(ctx)
	if err != nil {
		return err
	}
	if err := stream.Send(&clusterv1.DataDirChunk{
		Msg: &clusterv1.DataDirChunk_Header{Header: &clusterv1.DataDirImportHeader{ServerId: id}},
	}); err != nil {
		return sendFailure(stream, err)
	}
	buf := make([]byte, chunkSize)
	for {
		n, readErr := rd.Read(buf)
		if n > 0 {
			if err := stream.Send(&clusterv1.DataDirChunk{
				Msg: &clusterv1.DataDirChunk_Data{Data: buf[:n]},
			}); err != nil {
				return sendFailure(stream, err)
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return readErr
		}
	}
	_, err = stream.CloseAndRecv()
	return err
}

// ImportBackup opens a client-streaming RPC, sends a header (server_id +
// backup_id), then chunks rd. Mirrors ImportServerData; deliberately skips
// rpcCtx like ImportWorld/ImportServerData/DownloadBackup — this streams a
// potentially multi-GB archive (up to 20 GiB — the receiving agent's own
// nodeTransferCap, internal/clustersvc), not a quick control call.
func (r *remoteNode) ImportBackup(ctx context.Context, id, backupID string, rd io.Reader) error {
	stream, err := r.cli.ImportBackup(ctx)
	if err != nil {
		return err
	}
	if err := stream.Send(&clusterv1.BackupChunk{
		Msg: &clusterv1.BackupChunk_Header{Header: &clusterv1.BackupImportHeader{ServerId: id, BackupId: backupID}},
	}); err != nil {
		return sendFailure(stream, err)
	}
	buf := make([]byte, chunkSize)
	for {
		n, readErr := rd.Read(buf)
		if n > 0 {
			if err := stream.Send(&clusterv1.BackupChunk{
				Msg: &clusterv1.BackupChunk_Data{Data: buf[:n]},
			}); err != nil {
				return sendFailure(stream, err)
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return readErr
		}
	}
	_, err = stream.CloseAndRecv()
	return err
}

// UploadMod opens a client-streaming RPC, sends a header then data chunks.
// capBytes is enforced node-side; remoteNode just streams the bytes.
// expectedSize is forwarded in the header so the agent's integrity check
// (files.WriteStream) can reject a silently-truncated upload.
func (r *remoteNode) UploadMod(ctx context.Context, id, relPath string, rd io.Reader, capBytes, expectedSize int64) error {
	stream, err := r.cli.UploadMod(ctx)
	if err != nil {
		return err
	}
	// Send header first: it carries the declared size for the agent's integrity
	// check AND the caller's cap, so the agent enforces the same limit the local
	// path passes into files.WriteStream instead of its own hardcoded one.
	if err := stream.Send(&clusterv1.UploadChunk{
		Msg: &clusterv1.UploadChunk_Header{Header: &clusterv1.UploadHeader{
			ServerId: id, Path: relPath, ExpectedSize: expectedSize, CapBytes: capBytes,
		}},
	}); err != nil {
		return sendFailure(stream, err)
	}
	// Stream data chunks.
	buf := make([]byte, chunkSize)
	for {
		n, readErr := rd.Read(buf)
		if n > 0 {
			if err := stream.Send(&clusterv1.UploadChunk{
				Msg: &clusterv1.UploadChunk_Data{Data: buf[:n]},
			}); err != nil {
				return sendFailure(stream, err)
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return readErr
		}
	}
	_, err = stream.CloseAndRecv()
	return err
}

func (r *remoteNode) CreateDatabase(ctx context.Context, serverID, dbName, dbUser, password string) (string, int32, error) {
	tctx, cancel := rpcCtx(ctx)
	defer cancel()
	resp, err := r.cli.CreateDatabase(tctx, &clusterv1.CreateDatabaseReq{
		ServerId: serverID,
		DbName:   dbName,
		DbUser:   dbUser,
		Password: password,
	})
	if err != nil {
		return "", 0, err
	}
	return resp.Host, resp.Port, nil
}

func (r *remoteNode) DropDatabase(ctx context.Context, serverID, dbName, dbUser string) error {
	tctx, cancel := rpcCtx(ctx)
	defer cancel()
	_, err := r.cli.DropDatabase(tctx, &clusterv1.DropDatabaseReq{
		ServerId: serverID,
		DbName:   dbName,
		DbUser:   dbUser,
	})
	return err
}

func (r *remoteNode) RotateDatabasePassword(ctx context.Context, serverID, dbUser, password string) error {
	tctx, cancel := rpcCtx(ctx)
	defer cancel()
	_, err := r.cli.RotateDatabasePassword(tctx, &clusterv1.RotateDatabasePasswordReq{
		ServerId: serverID,
		DbUser:   dbUser,
		Password: password,
	})
	return err
}

// remapStatusErr translates gRPC status errors received from the remote agent
// back to the canonical lifecycle domain sentinels, so errors.Is checks in the
// API layer work correctly for remote nodes.
//
// The remote agent's nodeserver.go mapStartErr emits status errors using the
// sentinel's .Error() string as the message text. We match by code+message
// substring to identify each sentinel exactly:
//
//	codes.ResourceExhausted  + "low on disk"            → lifecycle.ErrNodeLowOnDisk
//	codes.ResourceExhausted  + "free pool busy"         → lifecycle.ErrFreePoolBusy
//	codes.ResourceExhausted  + anything else            → lifecycle.ErrNodeAtCapacity
//	codes.FailedPrecondition + "over disk quota"        → lifecycle.ErrOverQuota
//	codes.FailedPrecondition + "insufficient balance"   → lifecycle.ErrInsufficientBalance
//	codes.FailedPrecondition + "email not verified"     → lifecycle.ErrEmailNotVerified
//	codes.FailedPrecondition + "free grant exhausted"   → lifecycle.ErrFreeGrantExhausted
//	codes.FailedPrecondition + "spend cap reached"      → lifecycle.ErrSpendCapReached
//	codes.FailedPrecondition + "moving to another node" → lifecycle.ErrServerMoving
//	codes.Unavailable        + any message              → lifecycle.ErrAuthorizeWakeUnavailable
//	nil                                                 → nil
//	non-status error or unmapped code                   → unchanged
//
// NOTE: the message-substring matching is load-bearing because
// nodeserver.go mapStartErr uses err.Error() verbatim as the gRPC message.
// If the agent ever emits explicit stable status details, update this helper.
func remapStatusErr(err error) error {
	if err == nil {
		return nil
	}
	st, ok := status.FromError(err)
	if !ok {
		return err
	}
	msg := st.Message()
	switch st.Code() {
	case codes.ResourceExhausted:
		switch {
		case strings.Contains(msg, "low on disk"):
			return lifecycle.ErrNodeLowOnDisk
		case strings.Contains(msg, lifecycle.ErrFreePoolBusy.Error()):
			return lifecycle.ErrFreePoolBusy
		}
		return lifecycle.ErrNodeAtCapacity
	case codes.FailedPrecondition:
		switch {
		case strings.Contains(msg, lifecycle.ErrOverQuota.Error()):
			return lifecycle.ErrOverQuota
		case strings.Contains(msg, lifecycle.ErrInsufficientBalance.Error()):
			return lifecycle.ErrInsufficientBalance
		case strings.Contains(msg, lifecycle.ErrEmailNotVerified.Error()):
			return lifecycle.ErrEmailNotVerified
		case strings.Contains(msg, lifecycle.ErrFreeGrantExhausted.Error()):
			return lifecycle.ErrFreeGrantExhausted
		case strings.Contains(msg, lifecycle.ErrSpendCapReached.Error()):
			return lifecycle.ErrSpendCapReached
		case strings.Contains(msg, lifecycle.ErrServerMoving.Error()):
			return lifecycle.ErrServerMoving
		}
	case codes.Unavailable:
		return lifecycle.ErrAuthorizeWakeUnavailable
	}
	return err
}
