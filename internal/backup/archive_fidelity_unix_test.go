//go:build !windows

package backup

// Round-trip tests that need real symlinks, unix sockets and permission bits.
// Built only on unix rather than skipped at runtime: a skip is indistinguishable
// from a pass in a summary, and the merge-gate treats an added skip as tampering
// — correctly. The platform-independent half of these rules (writer and
// extractor agreeing on legal entry types) is pinned in archive_fidelity_test.go
// and runs everywhere.

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// A backup that cannot be restored is worse than no backup: it takes a slot,
// reports a size, shows up in the customer's list, and fails at the one moment
// it is needed.
//
// targz wrote symlink entries (tar.FileInfoHeader turns a symlink into
// TypeSymlink with an EMPTY Linkname — no error, header written), while the
// extractor rejects every non-regular entry and aborts the WHOLE archive with
// ErrBadArchive. So one symlink anywhere under /data — a plugin's convenience
// link, anything the tenant made over SFTP — silently produced an archive that
// could never be restored, moved to another node, or used by a drain (audit
// 2026-08-27). Existing tests covered the reject-on-read half only; the
// round-trip was never exercised.
func TestBackupWithSymlinkStillRestores(t *testing.T) {
	src := t.TempDir()
	writeFile(t, filepath.Join(src, "server.properties"), "level-name=world\n", 0o644)
	writeFile(t, filepath.Join(src, "world", "level.dat"), "NBT", 0o644)
	if err := os.Symlink("server.properties", filepath.Join(src, "props.link")); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	archive := filepath.Join(t.TempDir(), "b.tar.gz")
	if _, err := targz(context.Background(), src, archive); err != nil {
		t.Fatalf("targz: %v", err)
	}

	dst := t.TempDir()
	if err := untargzLimited(context.Background(), archive, dst, 1<<30, 10_000, nil, nil); err != nil {
		t.Fatalf("restore failed — the archive was written but can never be restored: %v", err)
	}
	// The real files must survive; the link itself is expendable.
	for _, rel := range []string{"server.properties", filepath.Join("world", "level.dat")} {
		if _, err := os.Stat(filepath.Join(dst, rel)); err != nil {
			t.Errorf("%s missing after restore: %v", rel, err)
		}
	}
	if _, err := os.Lstat(filepath.Join(dst, "props.link")); err == nil {
		t.Error("the symlink was restored — extraction rejects those, so it must not be in the archive")
	}
}

// A socket (or FIFO) is worse still: tar.FileInfoHeader returns an ERROR for
// it, which propagated out of filepath.Walk and failed the entire snapshot —
// the backup was not written at all. Plugins do create sockets under /data.
func TestBackupSkipsSocketsInsteadOfFailing(t *testing.T) {
	src := t.TempDir()
	writeFile(t, filepath.Join(src, "world", "level.dat"), "NBT", 0o644)
	if err := mkSocket(filepath.Join(src, "plugin.sock")); err != nil {
		t.Fatalf("create unix socket: %v", err)
	}

	archive := filepath.Join(t.TempDir(), "b.tar.gz")
	if _, err := targz(context.Background(), src, archive); err != nil {
		t.Fatalf("a socket under /data failed the whole snapshot: %v", err)
	}
	dst := t.TempDir()
	if err := untargzLimited(context.Background(), archive, dst, 1<<30, 10_000, nil, nil); err != nil {
		t.Fatalf("restore: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dst, "world", "level.dat")); err != nil {
		t.Errorf("real data missing after restore: %v", err)
	}
}

// Execute bits are load-bearing: modpack start scripts and Forge/NeoForge
// installer helpers live under /data. The writer recorded the mode, the
// extractor threw it away (hardcoded 0644/0755), so a restore or a node move
// silently disarmed them — and the failure only shows up at the NEXT start,
// far from the operation that caused it.
func TestRestorePreservesExecutableBit(t *testing.T) {
	src := t.TempDir()
	writeFile(t, filepath.Join(src, "start.sh"), "#!/bin/sh\necho hi\n", 0o755)
	writeFile(t, filepath.Join(src, "config.yml"), "a: 1\n", 0o644)

	archive := filepath.Join(t.TempDir(), "b.tar.gz")
	if _, err := targz(context.Background(), src, archive); err != nil {
		t.Fatalf("targz: %v", err)
	}
	dst := t.TempDir()
	if err := untargzLimited(context.Background(), archive, dst, 1<<30, 10_000, nil, nil); err != nil {
		t.Fatalf("restore: %v", err)
	}

	st, err := os.Stat(filepath.Join(dst, "start.sh"))
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm()&0o100 == 0 {
		t.Errorf("start.sh restored as %v — the execute bit is gone, the server fails at next start", st.Mode().Perm())
	}
	plain, err := os.Stat(filepath.Join(dst, "config.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if plain.Mode().Perm()&0o111 != 0 {
		t.Errorf("config.yml restored as %v — extraction must not ADD execute bits", plain.Mode().Perm())
	}
}
