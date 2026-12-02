package clustersvc

import (
	"testing"

	"mchost/internal/store"
)

// TestAgentUnindexDropsCaseInsensitiveKeysFromByHostMap verifies that
// removal must clear every byHost key that insertion created, checked by
// direct inspection of the internal map. This test does not falsify the
// pre-fix code (pre-fix, insert and delete both key off the same raw
// strings, so delete always finds what insert created). It guards against
// a future *partial* fix that normalizes indexing but forgets removal:
// if unindexHostsLocked ever stops normalizing while indexHostsLocked
// still normalizes, the delete would miss the orphaned raw-case keys.
func TestAgentUnindexDropsCaseInsensitiveKeysFromByHostMap(t *testing.T) {
	a := NewAgentStore()
	a.Put(store.Server{ID: "gone", Hostname: "Gone.TrueTick.gg", HostnameAliases: []string{"Old.TrueTick.gg"}})
	a.Remove("gone")

	a.mu.RLock()
	remaining := len(a.byHost)
	a.mu.RUnlock()

	if remaining != 0 {
		t.Fatalf("byHost still holds %d key(s) after Remove, want 0", remaining)
	}
}
