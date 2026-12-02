// Package servericon owns the one rule for a Minecraft server-list icon —
// server-icon.png must be a 64×64 PNG — and reads it off a node's disk for
// the edge's synthetic sleep ping, so a sleeping server shows the same icon
// Paper will load on its next start (ADR-0080).
package servericon

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	_ "image/png" // registers the PNG decoder for image.DecodeConfig
	"log"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// FileName is where Paper/vanilla load the list icon from, relative to /data.
const FileName = "server-icon.png"

// MaxBytes caps the icon the sleep ping carries. The client reads the whole
// status JSON with ByteBufCodecs.lenientJson(32767) (checked 2026-09-19 in
// paper-26.2.jar's ClientboundStatusResponsePacket); base64 inflates ×4/3, so
// 20 KiB ≈ 27.3K chars leaves room for the MOTD and the sleep sample.
const MaxBytes = 20 << 10

var pngMagic = []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}

// ErrNot64 is returned by Validate when the PNG is not exactly 64×64.
var ErrNot64 = errors.New("icon must be exactly 64×64 pixels")

// Validate returns nil if b is a 64×64 PNG, or a descriptive error otherwise.
func Validate(b []byte) error {
	if len(b) < 8 || !bytes.Equal(b[:8], pngMagic) {
		return errors.New("not a PNG file")
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(b))
	if err != nil {
		return fmt.Errorf("invalid PNG: %w", err)
	}
	if cfg.Width != 64 || cfg.Height != 64 {
		return ErrNot64
	}
	return nil
}

type entry struct {
	mod  time.Time
	size int64
	png  []byte // nil = file present but unusable
}

// Loader reads <dataRoot>/<id>/server-icon.png and re-reads it only when the
// file's mtime or size changes: Resolve runs on every status ping, while the
// icon changes a few times in a server's life.
type Loader struct {
	mu       sync.Mutex
	cache    map[string]entry
	readFile func(string) ([]byte, error)
	logf     func(format string, args ...any)
}

// NewLoader returns a Loader reading from the real filesystem.
func NewLoader() *Loader {
	return &Loader{cache: map[string]entry{}, readFile: os.ReadFile, logf: log.Printf}
}

// Load returns the icon bytes, or (nil, false) when there is no usable icon:
// missing, not a regular file (a symlink planted over SFTP is never
// followed), larger than MaxBytes, or not a 64×64 PNG — the same outcome
// Paper gives the list (the default icon). An unusable file is logged once
// per (mtime, size).
func (l *Loader) Load(dataRoot, id string) ([]byte, bool) {
	p := filepath.Join(dataRoot, id, FileName)
	fi, err := os.Lstat(p)
	if err != nil || !fi.Mode().IsRegular() {
		l.mu.Lock()
		delete(l.cache, id)
		l.mu.Unlock()
		return nil, false
	}
	l.mu.Lock()
	e, ok := l.cache[id]
	l.mu.Unlock()
	if ok && e.mod.Equal(fi.ModTime()) && e.size == fi.Size() {
		return e.png, e.png != nil
	}

	var png []byte
	var reason string
	if fi.Size() > MaxBytes {
		reason = fmt.Sprintf("%d bytes > %d", fi.Size(), MaxBytes)
	} else {
		b, err := l.readFile(p)
		if err != nil {
			return nil, false // transient read error: don't cache, retry next ping
		}
		if err := Validate(b); err != nil {
			reason = err.Error()
		} else {
			png = b
		}
	}
	if reason != "" {
		l.logf("servericon: %s: %s unusable for the sleep ping: %s", id, FileName, reason)
	}
	l.mu.Lock()
	l.cache[id] = entry{mod: fi.ModTime(), size: fi.Size(), png: png}
	l.mu.Unlock()
	return png, png != nil
}
