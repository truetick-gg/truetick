//go:build linux

package provision

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// The backup root's .orphans is read by the nightly offsite mirror, which runs
// as the box's user, not root (deploy/backup-offsite*.sh, from that user's
// crontab on every box). Created 0700 like the data root's, it could not be
// listed: every night "orphans: 0 mirrored … .orphans(unreadable)", and not one
// reaped backup — the copy the reap email promises is kept off-box — reached
// R2. It is 0755, like the per-id backup dirs beside it (0755; archives taken
// on the node 0644),
// and one an earlier build made 0700 is brought to 0755 at the next move into
// it. The data root's stays 0700 (TestProvisionFreshMovesAnOrphanedDataDirAside):
// nothing off the node reads it. Linux-only: NTFS has no Unix permission bits
// to read back.
func TestBackupOrphansDirIsReadableByTheOffsiteMirror(t *testing.T) {
	for _, c := range []struct {
		name       string
		preexisted bool
		move       func(p *Provisioner) error
	}{
		{"reap", false, func(p *Provisioner) error { return p.DeprovisionKeepBackup(context.Background(), freshSrv("s1")) }},
		{"reap into a 0700 one", true, func(p *Provisioner) error { return p.DeprovisionKeepBackup(context.Background(), freshSrv("s1")) }},
		{"fresh create", false, func(p *Provisioner) error {
			_, err := p.ProvisionFresh(context.Background(), freshSrv("s1"), nil)
			return err
		}},
	} {
		p, _, _, backupRoot, _ := orphanFixture(t)
		if c.preexisted {
			if err := os.Mkdir(filepath.Join(backupRoot, OrphansDir), 0o700); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.MkdirAll(filepath.Join(backupRoot, "s1"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(backupRoot, "s1", "b1.tar.gz"), []byte("archive"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := c.move(p); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		fi, err := os.Stat(filepath.Join(backupRoot, OrphansDir))
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if perm := fi.Mode().Perm(); perm != 0o755 {
			t.Fatalf("%s: backup .orphans perm = %v, want 0755 — the offsite mirror cannot list it", c.name, perm)
		}
	}
}
