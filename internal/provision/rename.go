package provision

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"mchost/internal/lifecycle"
)

// The four sentinels now live in internal/lifecycle (fix round 1, I2): both
// this package and internal/cluster already import lifecycle, and the
// control-side remote leg needs to map a gRPC code back onto the SAME
// identity errors.Is checks against — which only works if there is one
// definition, not two independently-created errors.New values that happen to
// share a message string. These exported aliases keep every existing
// provision-package caller and test compiling and errors.Is-matching against
// EITHER name unchanged.
var (
	ErrRenameRunning        = lifecycle.ErrRenameRunning
	ErrRenameConflict       = lifecycle.ErrRenameConflict
	ErrRenameConflictMidway = lifecycle.ErrRenameConflictMidway
	ErrRenameStaging        = lifecycle.ErrRenameStaging
	ErrRenameNotFound       = lifecycle.ErrRenameNotFound
)

// Rename moves a stopped server's container, data dir and backup dir from
// oldID to newID on this node (ADR-0083). Each component is idempotent on its
// own — already-at-new is success — so a retry after a partial failure
// resumes where it stopped, and the reverse call undoes it.
//
// The container is RENAMED, never removed: a missing mc_<id> sends the
// reconciler down ContainerMissing → Reprovision, which takes a fresh port
// (incident endlesshorror, 2026-09-21) and drags Bedrock/voice with it.
//
// Every conflict/staging check runs BEFORE any mutation (controller ruling,
// 2026-09-21): the brief's original order renamed the container first and
// only then discovered a data- or backup-dir conflict, which would leave the
// container renamed while the dirs stayed under the old id — a partial state
// for something callers treat as a plain refusal. Checking everything up
// front means a refusal is always a true no-op; moveDir's own checks remain
// as a second line of defense against a race after this pre-check, and raise
// ErrRenameConflictMidway, not ErrRenameConflict: by then the container may
// already be renamed, and the caller must know the pair may be split (Task
// 16b — the agent freezes on it, never on the pre-check conflict).
//
// A running container under EITHER name refuses (fix round 1): resuming a
// partial rename could otherwise find the container already renamed AND
// started under the new name, with the data still under the old one — moving
// the data out from under a live container.
//
// The caller holds the per-server controller locks of BOTH ids; this method
// takes none (they are non-reentrant, internal/lifecycle/reconcile.go:15).
func (p *Provisioner) Rename(ctx context.Context, oldID, newID string) error {
	for _, id := range []string{oldID, newID} {
		if !singlePathComponent(id) {
			return fmt.Errorf("rename: %q is not a valid server id", id)
		}
	}
	oldC, newC := "mc_"+oldID, "mc_"+newID
	oldSt, err := p.eng.Status(ctx, oldC)
	if err != nil {
		return fmt.Errorf("rename: status %s: %w", oldC, err)
	}
	if oldSt == lifecycle.ContainerRunning {
		return ErrRenameRunning
	}
	// Staging leftovers of EITHER id mean a restore/import is running or
	// crashed — refuse rather than strand them under a name nothing will
	// look for again.
	for _, id := range []string{oldID, newID} {
		for _, d := range serverDirs(p.cfg.DataRoot, id)[1:] {
			absent, err := statAbsent(d)
			if err != nil {
				return err
			}
			if !absent {
				return fmt.Errorf("%w: %s", ErrRenameStaging, d)
			}
		}
	}
	newSt, err := p.eng.Status(ctx, newC)
	if err != nil {
		return fmt.Errorf("rename: status %s: %w", newC, err)
	}
	if newSt == lifecycle.ContainerRunning {
		return ErrRenameRunning
	}
	if oldSt != lifecycle.ContainerMissing && newSt != lifecycle.ContainerMissing {
		return fmt.Errorf("%w: both %s and %s exist", ErrRenameConflict, oldC, newC)
	}
	oldDataDir, newDataDir := filepath.Join(p.cfg.DataRoot, oldID), filepath.Join(p.cfg.DataRoot, newID)
	oldDataAbsent, err := statAbsent(oldDataDir)
	if err != nil {
		return err
	}
	newDataAbsent, err := statAbsent(newDataDir)
	if err != nil {
		return err
	}
	if oldSt == lifecycle.ContainerMissing && newSt == lifecycle.ContainerMissing && oldDataAbsent && newDataAbsent {
		return ErrRenameNotFound
	}
	if !oldDataAbsent && !newDataAbsent {
		return fmt.Errorf("%w: both %s and %s exist", ErrRenameConflict, oldDataDir, newDataDir)
	}
	var oldBackupDir, newBackupDir string
	if p.cfg.BackupRoot != "" {
		oldBackupDir, newBackupDir = filepath.Join(p.cfg.BackupRoot, oldID), filepath.Join(p.cfg.BackupRoot, newID)
		conflict, err := dirConflict(oldBackupDir, newBackupDir)
		if err != nil {
			return err
		}
		if conflict {
			return fmt.Errorf("%w: both %s and %s exist", ErrRenameConflict, oldBackupDir, newBackupDir)
		}
	}
	// All gates passed — mutate. Container first, then data, then backup (the
	// brief's order): each step is independently idempotent, so a failure here
	// still leaves a resumable/reversible state even though the checks above
	// no longer protect a race that lands between these three writes.
	if oldSt != lifecycle.ContainerMissing {
		if err := p.eng.Rename(ctx, oldC, newC); err != nil {
			return fmt.Errorf("rename container: %w", err)
		}
	}
	if err := moveDir(oldDataDir, newDataDir); err != nil {
		return fmt.Errorf("rename data dir: %w", err)
	}
	if p.cfg.BackupRoot != "" {
		if err := moveDir(oldBackupDir, newBackupDir); err != nil {
			return fmt.Errorf("rename backup dir: %w", err)
		}
	}
	return nil
}

// dirConflict reports whether both src and dst exist on disk. Any Stat
// failure other than "not found" is returned rather than silently folded
// into either outcome.
func dirConflict(src, dst string) (bool, error) {
	srcAbsent, err := statAbsent(src)
	if err != nil {
		return false, err
	}
	dstAbsent, err := statAbsent(dst)
	if err != nil {
		return false, err
	}
	return !srcAbsent && !dstAbsent, nil
}

// moveDir renames src to dst: done if only dst exists, a conflict if both do,
// a no-op if neither (a server that was never backed up has no backup dir).
// It runs only after Rename's pre-checks passed, so a conflict here appeared
// mid-rename — after the container step, possibly after the data step — and is
// ErrRenameConflictMidway.
// Only os.IsNotExist counts as "absent" on either side — any other Stat
// failure is returned rather than treated as a green light to proceed.
func moveDir(src, dst string) error {
	srcAbsent, err := statAbsent(src)
	if err != nil {
		return err
	}
	if srcAbsent {
		return nil
	}
	dstAbsent, err := statAbsent(dst)
	if err != nil {
		return err
	}
	if !dstAbsent {
		return fmt.Errorf("%w: both %s and %s exist", ErrRenameConflictMidway, src, dst)
	}
	return os.Rename(src, dst)
}

// singlePathComponent guards the filepath.Join calls above: an id is joined
// onto dataRoot/backupRoot, so it must be exactly one component.
func singlePathComponent(id string) bool {
	return id != "" && id != "." && id != ".." && !strings.ContainsAny(id, `/\`) && filepath.Base(id) == id
}

// ValidServerID exports singlePathComponent's rule so callers outside this
// package can pre-validate a server id before crossing into Rename — the
// exact check Rename itself applies to old_id/new_id (fix round 1, M1): the
// agent's RenameServer handler (internal/clustersvc) uses it to answer
// InvalidArgument for a malformed id (e.g. "../x") instead of letting it
// reach the filesystem joins here at all.
func ValidServerID(id string) bool {
	return singlePathComponent(id)
}
