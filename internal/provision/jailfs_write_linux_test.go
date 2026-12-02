//go:build linux

// Write-side twin of the FIFO read test in jailfs_read_linux_test.go (B01 fix
// round 2). writeProxyProtocolPatch re-emits .mchost-patches/proxy-protocol.json
// on every wake of a Paper/Purpur >=1.19 server with proxy-protocol-to-backend
// on (on in prod), through jail.writeOwnedTrunc. A tenant's own jar runs as the
// game uid with /data writable — and this very writer hands .mchost-patches to
// that uid — so the tenant can replace the file with a FIFO. An O_WRONLY open of
// a FIFO blocks until a reader appears, and during PreStart the game container is
// stopped, so nobody ever reads it: EnsureCurrent hangs holding the per-server
// lock with the server already counted as StateStarting, and idle.Monitor's
// synchronous Hibernate then blocks on that same lock, freezing scale-to-zero for
// the whole node until a process restart. The write must fail promptly instead.
//
// Linux-only: they plant a FIFO (needs mkfifo) and the prod/agent boxes are
// Linux. Run them with:
//
//	docker run --rm -v "$PWD:/src" -w /src golang:1.25 \
//	  env GOFLAGS=-p=2 go test -count=1 ./internal/provision/ -run TestJailWrite -v
package provision

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"mchost/internal/store"
)

// plantPatchFIFO makes <dataDir>/.mchost-patches/proxy-protocol.json a FIFO and
// returns its path.
func plantPatchFIFO(t *testing.T, dataDir string) string {
	t.Helper()
	dir := filepath.Join(dataDir, ".mchost-patches")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	fifo := filepath.Join(dir, "proxy-protocol.json")
	if err := syscall.Mkfifo(fifo, 0o644); err != nil {
		t.Fatalf("mkfifo: %v", err)
	}
	return fifo
}

func TestJailWriteProxyProtocolPatchRejectsFIFOWithoutBlocking(t *testing.T) {
	dataDir, _ := jailDirs(t)
	fifo := plantPatchFIFO(t, dataDir)

	done := make(chan error, 1)
	go func() {
		done <- writeProxyProtocolPatch(Config{ProxyProtocolToBackend: true}, store.Server{Type: "PAPER"}, dataDir)
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("writeProxyProtocolPatch into a planted FIFO returned nil; want an error")
		}
	case <-time.After(5 * time.Second):
		// Attach a reader so the blocked writer can finish and does not
		// outlive the test, then report the wedge.
		if r, err := os.OpenFile(fifo, os.O_RDONLY|syscall.O_NONBLOCK, 0); err == nil {
			select {
			case <-done:
			case <-time.After(5 * time.Second):
			}
			_ = r.Close()
		}
		t.Fatal("writeProxyProtocolPatch blocked on a planted FIFO — the write open needs O_NONBLOCK and a regular-file check")
	}
}

// With a reader already attached the non-blocking open succeeds, so only the
// regular-file check stands between the root-owned writer and a pipe it must
// never feed: the write must still be refused and nothing may reach the reader.
func TestJailWriteProxyProtocolPatchRefusesFIFOWithReaderAttached(t *testing.T) {
	dataDir, _ := jailDirs(t)
	fifo := plantPatchFIFO(t, dataDir)
	r, err := os.OpenFile(fifo, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		t.Fatalf("open reader: %v", err)
	}
	defer r.Close()

	done := make(chan error, 1)
	go func() {
		done <- writeProxyProtocolPatch(Config{ProxyProtocolToBackend: true}, store.Server{Type: "PAPER"}, dataDir)
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("writeProxyProtocolPatch wrote into a FIFO with a reader attached; want the regular-file check to refuse it")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("writeProxyProtocolPatch blocked on a FIFO with a reader attached")
	}
	// The writer has returned (and closed its end), so this read cannot park:
	// it yields whatever was fed into the pipe, or EOF when nothing was.
	buf := make([]byte, 4096)
	n, rerr := r.Read(buf)
	if n != 0 {
		t.Fatalf("the writer fed %d bytes into the FIFO: %q", n, buf[:n])
	}
	if rerr != nil && !errors.Is(rerr, io.EOF) && !errors.Is(rerr, syscall.EAGAIN) {
		t.Fatalf("unexpected read error from the FIFO: %v", rerr)
	}
}
