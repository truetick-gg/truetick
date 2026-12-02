package lifecycle

import "errors"

// The RenameServer (ADR-0083) sentinels live here, not in
// internal/provision, so both legs of the rename RPC share ONE set of
// identities: the agent handler (internal/clustersvc) maps them to gRPC
// codes, remoteNode (internal/cluster) maps the codes back to these SAME
// vars on the control side, and internal/provision keeps exported aliases
// (below in rename.go) so existing callers and errors.Is checks against the
// provision names keep working (fix round 1, I2).
var (
	// ErrRenameRunning means a container under either id is currently
	// running — RenameServer only re-keys a stopped server.
	ErrRenameRunning = errors.New("server is running")
	// ErrRenameConflict means both old_id and new_id already name something
	// on this node (container, data dir, or backup dir) — the target is
	// occupied, so the rename can't proceed without clobbering it. It is raised
	// ONLY by provision.Rename's pre-checks, before anything is touched: the
	// agent does not freeze on it and the control releases on it (Task 16b).
	ErrRenameConflict = errors.New("rename target already exists")
	// ErrRenameConflictMidway is the same conflict found AFTER the rename
	// started mutating (provision.Rename's moveDir, once the container may
	// already be renamed): the server's files may be split between both
	// names. A distinct identity — it does NOT wrap ErrRenameConflict — so
	// "untouched" checks can never mistake it for the pre-check conflict. Its
	// own gRPC code on the agent leg (DataLoss), remapped on the control side.
	ErrRenameConflictMidway = errors.New("rename target appeared after the rename started; the files may be split between both names")
	// ErrRenameStaging means a restore or import left staging data under
	// either id — a rename mid-restore would strand it under a name nothing
	// will look for again.
	ErrRenameStaging = errors.New("a restore or import left staging data")
	// ErrRenameNotFound means neither id has anything on this node: no
	// container under either name, no data dir under either id. Idempotent
	// retries never hit this — the target state always leaves either
	// mc_<new> or <dataRoot>/<new> behind — so this is always a misaddressed
	// call, and must refuse rather than let the DB commit a rename the real
	// node never applied.
	ErrRenameNotFound = errors.New("server not found on this node")
)
