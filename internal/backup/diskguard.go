package backup

import (
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"sync"
)

// ErrLowDisk is CreateFileOfKind's and Restore's refusal when the node's disk
// has no room for what they are about to write. Before it, a backup on a
// nearly full disk wrote its .part until ENOSPC and only then removed it: on
// prod eu-2 every scheduled backup of two large servers failed that way from
// 2026-10-14, and each attempt took the disk to 0 under running servers. On
// 2026-10-16 a move's transfer snapshot and an owner's restore, together, kept
// it at 0 for 22 minutes, and a running server's autosaves failed throughout
// (docs/ops/fleet.md, «eu-2: диск 100 %»).
var ErrLowDisk = errors.New("not enough free disk on the node")

// DiskGuard is the room CreateFileOfKind and Restore leave on the node's disk.
// Zero value (or MinFreeMB <= 0, or FreeMB nil): off.
type DiskGuard struct {
	// MinFreeMB is what must stay free after the write — the node's
	// minFreeDiskMb, the same floor below which a server can no longer start
	// there, so a backup is never what stops one from starting.
	MinFreeMB int64
	// FreeMB returns the free space on the filesystem holding a path
	// (provision.FreeDiskMB). An error lets the write go ahead, as the
	// start-time low-disk gate does (lifecycle.Controller).
	FreeMB func(path string) (int64, error)
}

// SetDiskGuard turns the free-disk check on (see DiskGuard).
func (m *Manager) SetDiskGuard(g DiskGuard) { m.disk = g }

// transferFloorMB is the floor a move's transfer snapshot (kind "") leaves,
// when the node's own floor is higher. Moving servers off is how a full node
// is emptied, so the snapshot must still be possible below minFreeDiskMb — eu-2
// had 1.2 GB free against 2048 on 2026-10-16 — and it is temporary: the move
// deletes it, and a finished move frees the server's data and backups. Below
// this, a snapshot would take the disk to 0 under running servers.
const transferFloorMB = 512

// diskReservations is what the archives and extractions in flight through one
// Manager have promised to write. Statfs sees only what each has written so
// far; two writers that each fit alone must not both be let through — the
// 2026-10-16 case. A writer part-way done is counted for its written part
// twice (in statfs and here), which only refuses earlier. A node runs one
// Manager, so this covers every backup, move snapshot and restore on it. One
// count for all filesystems: where data and backups sit on different disks it
// over-counts, which also only refuses earlier.
type diskReservations struct {
	mu    sync.Mutex
	bytes int64
}

// reserveDisk checks that need bytes fit on the filesystem holding path with
// floorMB left over, counting what other writers have reserved, and reserves
// them. The returned func releases the reservation; it is never nil. what
// names the write in the refusal. The node's numbers go to this node's log,
// not into the error: its text reaches owners (the Schedules tab, the activity
// log), and the free space and other servers' backups are not theirs to read.
func (m *Manager) reserveDisk(path string, need, floorMB int64, what string) (func(), error) {
	noop := func() {}
	g := m.disk
	if g.MinFreeMB <= 0 || g.FreeMB == nil {
		return noop, nil
	}
	const mb = 1 << 20
	r := &m.reserved
	r.mu.Lock()
	defer r.mu.Unlock()
	free, err := g.FreeMB(path)
	if err != nil {
		log.Printf("backup: free disk at %s: %v (not checked)", path, err)
		return noop, nil
	}
	if free*mb-r.bytes-need < floorMB*mb {
		log.Printf("backup: refused %s: needs about %d MB, %d MB is free (%d MB of it promised to other writes in progress) and %d MB must stay free",
			what, need/mb, free, r.bytes/mb, floorMB)
		return noop, fmt.Errorf("%w: %s", ErrLowDisk, what)
	}
	r.bytes += need
	var once sync.Once
	return func() {
		once.Do(func() {
			r.mu.Lock()
			r.bytes -= need
			r.mu.Unlock()
		})
	}, nil
}

// floorFor is the free space a write of this kind must leave: the node's
// floor, or transferFloorMB for a move's transfer snapshot when that is lower.
func (m *Manager) floorFor(kind string) int64 {
	if kind == "" && m.disk.MinFreeMB > transferFloorMB {
		return transferFloorMB
	}
	return m.disk.MinFreeMB
}

// restoreRatio is how much larger the extracted world is than its archive,
// rounded up from the one measured: maple's 43 GB of data made 34 GB
// archives (1.26).
const restoreRatio = 1.3

// treeBytes is the total size of the regular files under root — what an
// archive of it can at most take (gzip does not grow the region files, which
// are compressed already), and roughly what extracting its archive back
// writes. Only stats, no reads: measured on eu-2 2026-10-16, maple (43 GB,
// 22 029 files) walks in 9 ms, rowansmp (40 634 files) in 27 ms. Unreadable
// entries are skipped: the estimate is a floor for the check, not an inventory.
func treeBytes(root string) int64 {
	var n int64
	_ = filepath.WalkDir(root, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.Type().IsRegular() {
			if info, err := d.Info(); err == nil {
				n += info.Size()
			}
		}
		return nil
	})
	return n
}

// fileBytes is the size of the file at path, 0 when it cannot be read.
func fileBytes(path string) int64 {
	info, err := os.Stat(path)
	if err != nil {
		return 0
	}
	return info.Size()
}
