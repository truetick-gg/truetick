package cluster

import (
	"testing"
	"time"
)

// TestHeartbeatConsts asserts the concrete values of HeartbeatInterval and
// NodeDownTimeout so that an accidental edit to either constant is caught at
// test time rather than silently changing cluster behaviour.
func TestHeartbeatConsts(t *testing.T) {
	if HeartbeatInterval != 10*time.Second {
		t.Errorf("HeartbeatInterval = %v; want 10s", HeartbeatInterval)
	}
	if NodeDownTimeout != 3*HeartbeatInterval {
		t.Errorf("NodeDownTimeout = %v; want 3×HeartbeatInterval (%v)", NodeDownTimeout, 3*HeartbeatInterval)
	}
	if NodeDownTimeout != 30*time.Second {
		t.Errorf("NodeDownTimeout = %v; want 30s", NodeDownTimeout)
	}
}
