package backup

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestCreateSurvivesAFileGrowingUnderTheSnapshot is the ashsmp incident
// (2026-08-07) in miniature. The quiescer is best-effort by design — an RCON
// timeout means the snapshot proceeds against a LIVE world — so the walk stats
// a file, writes a tar header carrying that size, and only then reads it. A
// server writing to that same file in between hands the tar writer more bytes
// than the header declared, and archive/tar rejects the write with "write too
// long", failing the WHOLE snapshot.
//
// On prod this was world/ledger.sqlite: 2.8 GB, rewritten every tick by the
// Ledger plugin, on a 20 GB world whose tar runs for minutes. Every attempt
// died ~50s in — 17 in a row, the nightly sweep included, so the customer's
// last archive was three days stale. The file here is small and the writer
// slow, but the race is the same one and the old code loses it every time.
func TestCreateSurvivesAFileGrowingUnderTheSnapshot(t *testing.T) {
	ctx := context.Background()
	dataRoot, backupRoot := t.TempDir(), t.TempDir()
	if err := os.MkdirAll(filepath.Join(dataRoot, "s1", "world"), 0o755); err != nil {
		t.Fatal(err)
	}
	live := filepath.Join(dataRoot, "s1", "world", "ledger.sqlite")
	if err := os.WriteFile(live, bytes.Repeat([]byte("x"), 32<<20), 0o644); err != nil {
		t.Fatal(err)
	}

	// Append to the file for as long as the snapshot runs, the way a running
	// server does. Small writes, paced: the point is to land INSIDE the copy
	// of this one entry, not to fill the disk.
	stop, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		f, err := os.OpenFile(live, os.O_APPEND|os.O_WRONLY, 0o644)
		if err != nil {
			return
		}
		defer f.Close()
		chunk := bytes.Repeat([]byte("y"), 4<<10)
		for {
			select {
			case <-stop:
				return
			default:
			}
			if _, err := f.Write(chunk); err != nil {
				return
			}
			time.Sleep(500 * time.Microsecond)
		}
	}()

	ms := &memStore{rows: map[string]Backup{}}
	m := New(dataRoot, backupRoot, ms, 5)
	b, err := m.Create(ctx, "s1")
	close(stop)
	<-stopped
	if err != nil {
		t.Fatalf("Create against a world being written: %v", err)
	}

	// The archive must also be internally consistent: every entry has to carry
	// exactly the byte count its header declares, or a restore months later
	// fails on an archive nothing complained about at creation time.
	f, err := os.Open(b.Path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		t.Fatalf("archive is not readable gzip: %v", err)
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	seen := false
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("archive is not a readable tar: %v", err)
		}
		n, err := io.Copy(io.Discard, tr)
		if err != nil {
			t.Fatalf("entry %q: %v", hdr.Name, err)
		}
		if n != hdr.Size {
			t.Fatalf("entry %q: %d bytes present, header declares %d", hdr.Name, n, hdr.Size)
		}
		if strings.HasSuffix(hdr.Name, "ledger.sqlite") {
			seen = true
			if hdr.Size < 32<<20 {
				t.Fatalf("ledger.sqlite archived as %d bytes, want at least the 32 MiB it had before the writer started", hdr.Size)
			}
		}
	}
	if !seen {
		t.Fatal("the live file never made it into the archive")
	}
}
