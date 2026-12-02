package idle

import "time"

// advanceSnapshotClock is a test hook to age the last-snapshot timer.
func (m *Monitor) advanceSnapshotClock(d time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sinceSnap -= d
}
