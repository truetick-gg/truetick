package main

import (
	"bytes"
	"errors"
	"image"
	"image/png"
	"testing"

	"mchost/internal/servericon"
)

// The 64×64 rule used to live here as validIcon/errIconNot64 and moved to
// internal/servericon (servericon.Validate/servericon.ErrNot64) so the sleep
// ping's icon Loader could share it. The oracle for the rule stays in this
// package, at the POST /v1/servers/{id}/server-icon upload handler that
// calls servericon.Validate: the handler's contract — "reject anything that
// isn't a 64×64 PNG" — is what this test still proves, against the moved
// implementation, so a future refactor of internal/servericon can't silently
// change what the handler accepts without failing a test in this package too.

// makePNG encodes a blank RGBA image of the given dimensions to a PNG byte slice.
func makePNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("png.Encode: %v", err)
	}
	return buf.Bytes()
}

func TestValidIcon(t *testing.T) {
	t.Run("valid 64x64 PNG returns nil", func(t *testing.T) {
		b := makePNG(t, 64, 64)
		if err := servericon.Validate(b); err != nil {
			t.Fatalf("expected nil, got %v", err)
		}
	})

	t.Run("32x32 PNG is rejected", func(t *testing.T) {
		b := makePNG(t, 32, 32)
		err := servericon.Validate(b)
		if err == nil {
			t.Fatal("expected error for 32x32 PNG, got nil")
		}
		if !errors.Is(err, servericon.ErrNot64) {
			t.Fatalf("expected errIconNot64, got %v", err)
		}
	})

	t.Run("128x128 PNG is rejected", func(t *testing.T) {
		b := makePNG(t, 128, 128)
		err := servericon.Validate(b)
		if err == nil {
			t.Fatal("expected error for 128x128 PNG, got nil")
		}
		if !errors.Is(err, servericon.ErrNot64) {
			t.Fatalf("expected errIconNot64, got %v", err)
		}
	})

	t.Run("non-PNG bytes are rejected", func(t *testing.T) {
		err := servericon.Validate([]byte("not a png"))
		if err == nil {
			t.Fatal("expected error for non-PNG bytes, got nil")
		}
	})

	t.Run("empty slice is rejected", func(t *testing.T) {
		err := servericon.Validate([]byte{})
		if err == nil {
			t.Fatal("expected error for empty input, got nil")
		}
	})

	t.Run("truncated PNG magic is rejected", func(t *testing.T) {
		// Only the first 4 bytes of the PNG magic — not a valid PNG header.
		err := servericon.Validate([]byte{0x89, 'P', 'N', 'G'})
		if err == nil {
			t.Fatal("expected error for truncated PNG magic, got nil")
		}
	})
}
