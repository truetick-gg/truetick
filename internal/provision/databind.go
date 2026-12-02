package provision

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"

	"mchost/internal/lifecycle"
)

// dataBindAction decides what EnsureCurrent must do about the container's
// live data bind before it recreates or writes any seed file (ADR-0083):
//
//   - bound source equals the desired dir → no action;
//   - bound source is a SIBLING of the desired dir (same parent — i.e. the
//     same dataRoot) and differs → always a stale rename leftover, whether or
//     not something now occupies that path: a server's 30-day name hold
//     expires and a brand new server can be provisioned under the freed old
//     name on the SAME node, so "still exists" must never be read as "still
//     ours" (reviewer's probe, fix round 1 — a naive "exists → leave alone"
//     would hand mc_<new> the other customer's world). Desired dir exists →
//     recreate onto it; desired dir missing → refuse to start (an empty
//     world is worse than an honest failure);
//   - bound source outside that parent (e.g. dataRoot itself moved in
//     config): exists → log and leave it alone (never swap a server onto
//     another directory just because config changed); missing and the
//     desired dir exists → recreate; missing and desired missing → no action;
//   - no bind carrying the data-mount suffix → no action.
func dataBindAction(id string, binds []string, desired lifecycle.ContainerSpec) (recreate bool, err error) {
	want := desired.DataBind()
	if want == "" {
		return false, nil
	}
	suffix := ":" + desired.DataMountPath()
	wantSrc := strings.TrimSuffix(want, suffix)
	for _, b := range binds {
		if !strings.HasSuffix(b, suffix) {
			continue
		}
		src := strings.TrimSuffix(b, suffix)
		// Clean forms: a legacy "…/s1/" (or "…/s1/.") IS the desired dir, and
		// must not fall through to the sibling rule below — it has the same
		// parent after Clean and would be "followed" onto itself.
		if filepath.Clean(src) == filepath.Clean(wantSrc) {
			return false, nil
		}
		if filepath.Dir(filepath.Clean(src)) == filepath.Dir(filepath.Clean(wantSrc)) {
			desiredAbsent, err := statAbsent(wantSrc)
			if err != nil {
				return false, err
			}
			if desiredAbsent {
				return false, fmt.Errorf("ensure-current %s: data bind %s is a stale rename leftover and %s is gone — refusing to start into an empty world", id, src, wantSrc)
			}
			return true, nil
		}
		// Outside dataRoot entirely (e.g. dataRoot itself moved in config) —
		// never follow a bind away from a directory that still exists; that
		// would swap the server onto another (possibly empty) world.
		srcAbsent, err := statAbsent(src)
		if err != nil {
			return false, err
		}
		if !srcAbsent {
			log.Printf("ensure-current %s: data bind %s differs from %s but still exists — left alone", id, src, wantSrc)
			return false, nil
		}
		desiredAbsent, err := statAbsent(wantSrc)
		if err != nil {
			return false, err
		}
		return !desiredAbsent, nil
	}
	return false, nil
}

// statAbsent reports whether path is absent (os.IsNotExist), returning any
// other Stat failure as a hard error the caller must surface — a permission
// error or similar must never be silently treated as "nothing there".
func statAbsent(path string) (bool, error) {
	_, err := os.Stat(path)
	switch {
	case err == nil:
		return false, nil
	case os.IsNotExist(err):
		return true, nil
	default:
		return false, err
	}
}
