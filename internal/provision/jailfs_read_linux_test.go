//go:build linux

// Read-hardening tests for the jail (finding: unbounded/blocking jail read,
// batch B01). readFile is the single choke point B01 makes for tenant-controlled
// reads, and B02 routes more readers (forwarding.secret, voicechat, …) through
// it, so it must never let a tenant crash or wedge the root-owned control-plane/
// agent process that serves every other tenant on the node.
//
// Linux-only: they plant a FIFO (needs mkfifo) and the prod/agent boxes are
// Linux. Run them with:
//
//	docker run --rm -v "$PWD:/src" -w /src golang:1.25 \
//	  env GOFLAGS=-p=2 go test -count=1 ./internal/provision/ -run TestJailReadFile -v
package provision

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// A FIFO at a fixed read path must not block the root-owned reader. Before the
// fix, os.Root.ReadFile opened the FIFO O_RDONLY and blocked forever waiting for
// a writer, wedging PreStart while it held the per-server lock and counted the
// server as StateStarting in capacity. The read must return an error promptly.
func TestJailReadFileRejectsFIFOWithoutBlocking(t *testing.T) {
	dataDir, _ := jailDirs(t)
	if err := syscall.Mkfifo(filepath.Join(dataDir, "server.properties"), 0o644); err != nil {
		t.Fatalf("mkfifo: %v", err)
	}
	j, err := openJail(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer j.close()

	done := make(chan error, 1)
	go func() {
		_, rerr := j.readFile("server.properties")
		done <- rerr
	}()
	select {
	case rerr := <-done:
		if rerr == nil {
			t.Fatal("readFile on a FIFO returned nil; want an error")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("readFile blocked on a FIFO — O_NONBLOCK missing / no regular-file check")
	}
}

// An oversized file must be refused by the size cap before it is pulled into
// memory. Before the fix, os.Root.ReadFile read the whole file regardless, so an
// 8 GiB sparse server.properties (near-zero disk cost) OOM-killed the process.
// The cap rejects it off Stat, so the actual size never has to be read — we use
// a small sparse file over the cap here to prove the gate without risking OOM in
// the RED run itself.
func TestJailReadFileRejectsOversizeFile(t *testing.T) {
	dataDir, _ := jailDirs(t)
	big := filepath.Join(dataDir, "server.properties")
	f, err := os.Create(big)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(maxJailReadBytes + (1 << 20)); err != nil { // sparse, cap + 1 MiB
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	j, err := openJail(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer j.close()
	if _, err := j.readFile("server.properties"); err == nil {
		t.Fatal("readFile on an over-cap file returned nil; want a size-cap error")
	}
}

// A regular file at or under the cap still reads normally — the hardening must
// not break the ordinary path.
func TestJailReadFileReadsRegularFile(t *testing.T) {
	dataDir, _ := jailDirs(t)
	want := "level-name=smp\naccepts-transfers=false\n"
	if err := os.WriteFile(filepath.Join(dataDir, "server.properties"), []byte(want), 0o644); err != nil {
		t.Fatal(err)
	}
	j, err := openJail(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer j.close()
	got, err := j.readFile("server.properties")
	if err != nil {
		t.Fatalf("readFile: %v", err)
	}
	if string(got) != want {
		t.Fatalf("readFile = %q, want %q", got, want)
	}
}
