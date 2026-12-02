package api

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"log"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	"mchost/internal/diagnose"
	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

// Customer-visible texts for diagnostics errors that would otherwise wrap a
// raw internal error into the RPC status (ruling R30, Task 10b). Two of the
// four paths this guards are plain store failures; the third
// (diagnosticsUnavailableText) is the important one — Router.Diagnose is NOT
// only a live gRPC call to the agent node that holds the server
// (internal/cluster/remote.go's remoteNode.Diagnose, whose error is grpc-go's
// own dial failure and carries the cluster's internal address — "transport:
// Error while dialing: dial tcp 10.0.0.7:9443: ..."). It also covers
// clientFor's ErrUnknownNode (internal/cluster/router.go) — a registry
// mapping gap, not a silent node — and, for a server on the hub's own node,
// localNode.Diagnose (internal/cluster/node.go) failing with "no diagnose
// prober wired" or a local probe error, which never dials anywhere at all
// (cmd/controlplane/diagnoseprobe_test.go exercises this path). Round-30
// review caught an earlier version of this text naming "the node did not
// respond" for all three of those — true of only one, the exact "asserted a
// cause we never measured" class this whole curation exists to close. Stays
// cause-neutral instead: true for whichever of the three actually happened,
// at the cost of not naming which. Mirrors files.go's curated-text idiom
// (remoteFileErrText/fileErr): classify locally, answer with a fixed
// sentence that tells the truth about what happened without any internal
// detail, log the raw error on our side of the wall.
const (
	diagnosticsListErrorText     = "could not load diagnostic history"
	diagnosticsCooldownErrorText = "could not check the diagnostic cooldown"
	diagnosticsSaveErrorText     = "the diagnosis ran, but the result could not be saved. Try again"
	diagnosticsUnavailableText   = "could not run diagnosis. Try again shortly"
)

// DiagnosticsStore is the central-DB side of lag-diagnosis snapshots
// (lag-diagnostics Task 5's server_diagnostics). Satisfied by *store.Store.
type DiagnosticsStore interface {
	InsertDiagnostic(ctx context.Context, d store.Diagnostic) error
	ListDiagnostics(ctx context.Context, serverID string, limit int32) ([]store.Diagnostic, error)
	LatestDiagnosticAt(ctx context.Context, serverID string) (time.Time, bool, error)
}

// SetDiagnosticsStore wires the diagnostics store (optional dependency, same
// convention as SetTickHistoryStore). Nil means ListServerDiagnostics/
// RunServerDiagnostic always fail Internal instead of panicking.
func (s *Service) SetDiagnosticsStore(d DiagnosticsStore) { s.diagnostics = d }

// diagnosticsListLimit bounds ListServerDiagnostics — the panel's card
// (design doc §6) shows a short recent history, not a full archive.
// PruneDiagnostics (store, Task 5) is retention; this is display.
const diagnosticsListLimit = 20

// manualDiagnosticCooldown is the per-server cooldown design doc §5's
// "three cooldowns" #1/#3 call for: it stops an hour-long dip (or an
// impatient owner mashing the button) from producing twenty diagnoses of the
// same server, and — because LatestDiagnosticAt reads the latest row of ANY
// kind, not just "manual" — a diagnosis Task 10's AutoSnapshotter just took
// suppresses a manual run and vice versa, satisfying cooldown #3 (shared
// with the automatic path) without either side special-casing the other's
// kind.
//
// This slice only ever runs "counters" depth (see RunServerDiagnostic), the
// cheap always-on measurement design doc §5 says needs a cooldown but not a
// hard daily quota — that quota is reserved for "profile" depth (the
// main-thread spark capture), out of this slice's scope. No production
// value is pinned anywhere in the design doc or the task briefs; 5 minutes
// is this task's own placeholder choice — generous enough that a customer
// re-checking after adjusting something on their end is not blocked for
// long, tight enough that refreshing the panel tab does not requeue a
// diagnosis every few seconds. Revisit if/when Task 10 wires
// AutoSnapshotter.AutoConfig.PerServer in main.go — that value and this one
// are conceptually the same cooldown and should not silently diverge.
//
// Also sizes Service.diagnoseGuard's window (see RunServerDiagnostic): the
// in-process race guard and the DB-backed cooldown are two different
// mechanisms closing two different gaps (concurrent-request race vs.
// cross-process/cross-kind durability — see diagnoseGuard's own comment),
// but there is no reason for them to disagree about how long "too soon"
// means, so both read this one constant.
const manualDiagnosticCooldown = 5 * time.Minute

// newDiagnosticID returns a 32-hex-char cryptographically-random ID — same
// shape as newAuditID (audit.go), this package's existing idiom for a
// non-sequential row id.
func newDiagnosticID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// ListServerDiagnostics returns the server's most recent lag diagnoses,
// newest first. Ownership goes through the same s.ownServer helper every
// other server-scoped RPC in this package uses (GetServerTickHistory,
// metrics.go) — hard rule 7: a second copy of this check is how two RPCs'
// account-scoping eventually drifts apart.
func (s *Service) ListServerDiagnostics(ctx context.Context, r *pb.ListServerDiagnosticsRequest) (*pb.ListServerDiagnosticsResponse, error) {
	srv, err := s.ownServer(ctx, r.Id)
	if err != nil {
		return nil, err
	}
	if s.diagnostics == nil {
		return nil, status.Error(codes.Internal, "diagnostics store is not configured")
	}
	rows, err := s.diagnostics.ListDiagnostics(ctx, r.Id, diagnosticsListLimit)
	if err != nil {
		log.Printf("diagnostics: list diagnostics for %q: %v", r.Id, err)
		return nil, status.Error(codes.Internal, diagnosticsListErrorText)
	}
	out := &pb.ListServerDiagnosticsResponse{}
	for _, row := range rows {
		// Diagnoses are keyed by the server's id — its name — and outlive a
		// deleted server: one from before this server existed is another's.
		// Newest first, so this server's own are never cut by the limit.
		if row.CreatedAt.Before(srv.CreatedAt) {
			continue
		}
		out.Diagnostics = append(out.Diagnostics, storeDiagnosticToPB(row))
	}
	return out, nil
}

// RunServerDiagnostic takes one manual, counters-depth lag diagnosis of a
// server right now. Ownership goes through s.ownServer (same reasoning as
// ListServerDiagnostics above), checked BEFORE the cooldown and the router
// call — an unauthenticated or cross-tenant caller must never learn whether
// the server was recently diagnosed, let alone trigger a real one.
//
// The cooldown is enforced HERE, not left to the panel's disabled-button
// state: a disabled button is decoration, anyone can POST directly (design
// doc §5, "the button is rate limited in the API, not the UI").
func (s *Service) RunServerDiagnostic(ctx context.Context, r *pb.RunServerDiagnosticRequest) (*pb.Diagnostic, error) {
	srv, err := s.ownServer(ctx, r.Id)
	if err != nil {
		return nil, err
	}
	if s.diagnostics == nil {
		return nil, status.Error(codes.Internal, "diagnostics store is not configured")
	}
	if last, ok, err := s.diagnostics.LatestDiagnosticAt(ctx, r.Id); err != nil {
		log.Printf("diagnostics: check cooldown for %q: %v", r.Id, err)
		return nil, status.Error(codes.Internal, diagnosticsCooldownErrorText)
	} else if ok && !last.Before(srv.CreatedAt) { // an earlier server's diagnosis under the name does not count
		if wait := manualDiagnosticCooldown - s.now().Sub(last); wait > 0 {
			retryAt := last.Add(manualDiagnosticCooldown)
			return nil, status.Errorf(codes.ResourceExhausted,
				"server %q was diagnosed too recently. Try again at %s", r.Id, retryAt.UTC().Format(time.RFC3339))
		}
	}
	// The DB check above is necessary but NOT sufficient (review Important
	// 1): two calls for the SAME server, arriving close enough together,
	// both read "no recent diagnosis" from LatestDiagnosticAt before EITHER
	// one's InsertDiagnostic lands — the RCON round trip and measurement
	// window in between is exactly the TOCTOU gap. Closing it needs a check
	// that is itself atomic, which a read-then-later-write across two
	// separate store calls cannot be without a lock this handler doesn't
	// hold across a remote RPC.
	//
	// diagnoseGuard.allow is that atomic check: windowLimiter.allow (also
	// used by the signup/login/device-code limiters, onboardlimit.go) takes
	// its mutex, tests-and-sets the one-per-window entry, and returns —
	// there is no read/act split for two racing goroutines to land inside
	// of. Of two concurrent calls for the same server id, exactly one gets
	// true. Kept IN ADDITION TO the DB check above, not instead of it: this
	// guard is in-process only (restarts and multi-process deployments don't
	// share it) and blind to WHY it was consumed (an auto snapshot recorded
	// through a different path would not touch it at all), so it cannot
	// stand in for LatestDiagnosticAt's durable, kind-agnostic cooldown
	// (design doc §5's third cooldown: a diagnosis of either kind suppresses
	// the other) — see TestRunServerDiagnosticSerializesConcurrentCalls.
	if !s.diagnoseGuard.allow(r.Id) {
		return nil, status.Errorf(codes.ResourceExhausted,
			"server %q is already being diagnosed. Try again in a few minutes", r.Id)
	}
	// Router.Diagnose's error means "unknown" (Task 8's own contract, echoed
	// on RouterPort.Diagnose's doc comment) — there is nothing to record. An
	// error here must never fall through to InsertDiagnostic with an empty
	// Snapshot, which would read back as "we measured everything and it was
	// all clean" — exactly the fabricated-zero shape hard rule 5 forbids.
	snap, err := s.router.Diagnose(ctx, r.Id)
	if err != nil {
		log.Printf("diagnostics: diagnose %q: %v", r.Id, err)
		return nil, status.Error(codes.Unavailable, diagnosticsUnavailableText)
	}
	d := SnapshotToStore(snap, "manual", "counters")
	d.ID = newDiagnosticID()
	d.ServerID = r.Id
	// The store's own INSERT relies on the DB's created_at DEFAULT now()
	// (query.sql's InsertDiagnostic does not take a created_at column) and
	// InsertDiagnostic is :exec, not :one — it hands nothing back. s.now()
	// here is this RPC's own best answer for "when", not a value the store
	// round-trips: close enough to the real DB timestamp for the response
	// this call returns (mapDiagnostic, internal/cluster/remote.go, makes the
	// same call for its own MeasuredAt stamps).
	d.CreatedAt = s.now()
	if err := s.diagnostics.InsertDiagnostic(ctx, d); err != nil {
		log.Printf("diagnostics: insert diagnostic for %q: %v", r.Id, err)
		return nil, status.Error(codes.Internal, diagnosticsSaveErrorText)
	}
	return storeDiagnosticToPB(d), nil
}

// SnapshotToStore converts a diagnose.Snapshot into the row RunServerDiagnostic
// and AutoSnapshotter (cmd/controlplane's newAutoDiagnosticSaver) persist.
// Exported since lag-diagnostics Task 10b (ruling R28): cmd/controlplane
// used to carry its own field-for-field copy of this function
// (autoSnapshotToStoreDiagnostic, deleted in that round) because this
// function was unexported and cmd/controlplane cannot reach into another
// package's private symbols — two copies of the one converter that decides
// what "no data" looks like in server_diagnostics.content_detail, required
// to agree gate-for-gate and comment-for-comment because both write the
// SAME jsonb column one parser reads back. Exporting it is the fix: one
// converter, both callers.
//
// kind/depth are passed explicitly rather than read off snap.Kind/snap.Depth:
// Router.Diagnose's Snapshot never sets them — they describe WHY the
// collection ran, not WHAT was measured, and the wire DiagnosticSnapshot
// Task 8 defined carries no such fields either — so the caller, the only
// place that knows whether this run is "manual"/"auto" and
// "counters"/"profile", supplies them here instead of this function
// guessing. ID/ServerID/CreatedAt are the caller's job too, for the same
// reason: this function only knows how to translate a MEASUREMENT, not mint
// an identity for the row.
//
// This is the one place in the package that holds both diagnose.Snapshot and
// store.Diagnostic, and the one place that has to get "ok=false → nil
// pointer" right for every field (R4): every value below is read through the
// block's own accessor (ThrottledPct/GCWallPct/Heap), never a raw struct
// field, so an unmeasured reading can only ever produce a nil pointer, never
// a fabricated 0 — see TestSnapshotToStoreKeepsUnmeasuredNil.
func SnapshotToStore(snap diagnose.Snapshot, kind, depth string) store.Diagnostic {
	d := store.Diagnostic{
		NodeID:    snap.NodeID,
		CoreType:  snap.CoreType,
		MCVersion: snap.MCVersion,
		Kind:      kind,
		Depth:     depth,

		PlatformAbsent: snap.Platform.Absent,
		ContentAbsent:  snap.Content.Absent,
	}

	if pct, ok := snap.Platform.ThrottledPct(); ok {
		d.ThrottledPct = &pct
	}
	if pct, ok := snap.Platform.GCWallPct(); ok {
		d.GCWallPct = &pct
	}
	if used, max, ok := snap.Platform.Heap(); ok {
		u, m := int64(used), int64(max)
		d.HeapUsedBytes, d.HeapMaxBytes = &u, &m
	}
	// WindowSeconds travels alongside the WHOLE platform block, not any one
	// of its individual ok-gates above: Measure sets it unconditionally the
	// moment the block itself succeeds (internal/diagnose/platform.go), even
	// on the runs where GC or heap individually failed to read. Gating on
	// Platform.Measured() — not, say, ThrottledPct's own ok — is what keeps
	// this true: a block that measured throttling but not GC still carries a
	// real window, and a block that never ran at all (Absent != "") must
	// never report one.
	if snap.Platform.Measured() {
		w := snap.Platform.WindowSeconds
		d.WindowSeconds = &w
	}

	// ticking_entities is meaningful ONLY together with a non-empty
	// top_entities — diagnose.Content's own doc comment (content.go): both
	// are 0/nil together whenever the entity census did not answer, and
	// TopEntities being empty IS the "not measured" signal for both. That is
	// the gate used here, NOT snap.Content.Measured() — a content block can
	// be Measured()==true with only mob_caps populated (the mobcaps command
	// answered, the entity-list command did not), and in that case
	// TickingEntities must stay nil even though the block overall succeeded.
	if len(snap.Content.TopEntities) > 0 {
		te := int32(snap.Content.TickingEntities)
		d.TickingEntities = &te
	}
	// LoadedChunks is never set: diagnose.Content carries no such field (no
	// measured source in this slice — content.go's own doc comment). Always
	// nil, same as the column it will mirror once one is added.

	d.ContentDetail = marshalContentDetail(snap.Content)
	return d
}

// contentDetailJSON is the jsonb shape server_diagnostics.content_detail
// carries (migration 0071's own doc comment: "read whole, never queried by
// field"). Private to this file — nothing else needs this shape; the wire
// (pb.MobCap/pb.EntityCount) and the domain (diagnose.MobCap/EntityCount)
// each have their own equivalent types for their own layer.
type contentDetailJSON struct {
	MobCaps     []mobCapJSON      `json:"mobCaps,omitempty"`
	TopEntities []entityCountJSON `json:"topEntities,omitempty"`
}
type mobCapJSON struct {
	Category string `json:"category"`
	Current  int    `json:"current"`
	Cap      int    `json:"cap"`
}
type entityCountJSON struct {
	Type  string `json:"type"`
	Count int    `json:"count"`
}

// marshalContentDetail returns nil (no detail) when the content block
// carries neither mob caps nor a top-entities census — matching
// store.Diagnostic's own "nil = no detail" contract (diagnostics.go's doc
// comment), never an empty-but-non-nil blob that would read as "we looked
// and found nothing" instead of "we did not capture this."
func marshalContentDetail(c diagnose.Content) []byte {
	if len(c.MobCaps) == 0 && len(c.TopEntities) == 0 {
		return nil
	}
	detail := contentDetailJSON{}
	for _, m := range c.MobCaps {
		detail.MobCaps = append(detail.MobCaps, mobCapJSON{Category: m.Category, Current: m.Current, Cap: m.Cap})
	}
	for _, e := range c.TopEntities {
		detail.TopEntities = append(detail.TopEntities, entityCountJSON{Type: e.Type, Count: e.Count})
	}
	b, err := json.Marshal(detail)
	if err != nil {
		// A struct of strings and ints cannot fail to marshal in practice;
		// if it somehow does, drop the detail rather than lose the whole
		// snapshot — the typed columns above already carry the measured
		// platform/ticking numbers, which matter more than the display list.
		log.Printf("diagnostics: marshal content detail: %v", err)
		return nil
	}
	return b
}

// unmarshalContentDetail is marshalContentDetail's inverse, used by
// storeDiagnosticToPB. A corrupt or unparseable blob must not fail the whole
// list response — it drops just that row's detail lists (mob_caps/
// top_entities), leaving the typed columns (which storeDiagnosticToPB reads
// directly, not through here) intact.
func unmarshalContentDetail(raw []byte) (mobCaps []*pb.MobCap, topEntities []*pb.EntityCount) {
	if len(raw) == 0 {
		return nil, nil
	}
	var detail contentDetailJSON
	if err := json.Unmarshal(raw, &detail); err != nil {
		log.Printf("diagnostics: decode content detail: %v", err)
		return nil, nil
	}
	for _, m := range detail.MobCaps {
		mobCaps = append(mobCaps, &pb.MobCap{Category: m.Category, Current: int32(m.Current), Cap: int32(m.Cap)})
	}
	for _, e := range detail.TopEntities {
		topEntities = append(topEntities, &pb.EntityCount{Type: e.Type, Count: int32(e.Count)})
	}
	return mobCaps, topEntities
}

// storeDiagnosticToPB maps a persisted row onto the wire Diagnostic —
// direct pointer proxying for every measured/absent pair, the same idiom as
// MsptP95 in metrics.go's GetServerTickHistory: a NULL column already
// round-tripped through the store as a nil pointer (store.Diagnostic's own
// doc comment), so assigning it straight through preserves "absent" as
// absent, never coercing it into a fabricated 0.
func storeDiagnosticToPB(d store.Diagnostic) *pb.Diagnostic {
	out := &pb.Diagnostic{
		Id:        d.ID,
		CreatedAt: timestamppb.New(d.CreatedAt),
		Kind:      d.Kind,
		Depth:     d.Depth,
		NodeId:    d.NodeID,
		CoreType:  d.CoreType,
		McVersion: d.MCVersion,

		PlatformAbsent: d.PlatformAbsent,
		ThrottledPct:   d.ThrottledPct,
		GcWallPct:      d.GCWallPct,
		// Direct pointer proxy, same idiom as ThrottledPct/GcWallPct above:
		// d.WindowSeconds already came back from the store as nil when the
		// column read NULL (store.Diagnostic's own doc comment), so
		// assigning it straight through preserves "absent" as absent.
		WindowSeconds: d.WindowSeconds,

		ContentAbsent:   d.ContentAbsent,
		TickingEntities: d.TickingEntities,
		// d.LoadedChunks is deliberately NOT mapped: review Important 2
		// removed loaded_chunks from the wire Diagnostic (proto's own
		// `reserved 22` comment) — no measured source exists, and a public
		// field with no source is a stronger, more dangerous promise than
		// an internal one. The store column/field stay (honest nullable
		// column, no current writer), just never reach the wire.
	}
	if d.HeapUsedBytes != nil {
		v := uint64(*d.HeapUsedBytes)
		out.HeapUsedBytes = &v
	}
	if d.HeapMaxBytes != nil {
		v := uint64(*d.HeapMaxBytes)
		out.HeapMaxBytes = &v
	}
	out.MobCaps, out.TopEntities = unmarshalContentDetail(d.ContentDetail)
	return out
}
