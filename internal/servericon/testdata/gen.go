//go:build ignore

// gen writes the server-icon fixtures shared by the Go validator tests
// (internal/servericon) and the panel's format detector
// (web/test/server-icon.test.ts). Run from the repo root:
//
//	go run ./internal/servericon/testdata/gen.go
package main

import (
	"bytes"
	"encoding/base64"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"log"
	"os"
	"path/filepath"
)

func solid(w, h int) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{R: 0x2e, G: 0x8b, B: 0x57, A: 0xff})
		}
	}
	return img
}

func main() {
	dir := filepath.Join("internal", "servericon", "testdata")
	write := func(name string, b []byte) {
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o644); err != nil {
			log.Fatal(err)
		}
	}
	enc := func(w, h int) []byte {
		var b bytes.Buffer
		if err := png.Encode(&b, solid(w, h)); err != nil {
			log.Fatal(err)
		}
		return b.Bytes()
	}
	write("ok-64.png", enc(64, 64))
	write("png-128.png", enc(128, 128))
	var j bytes.Buffer
	if err := jpeg.Encode(&j, solid(64, 64), nil); err != nil {
		log.Fatal(err)
	}
	write("jpeg-as-png.png", j.Bytes())
	// A real 1x1 lossless WebP (RIFF....WEBPVP8L). beechsmp (2026-09-19)
	// renamed a WebP like this to server-icon.png and Paper rejected it with
	// "Bad PNG Signature: 52494646..." on every boot.
	webp, err := base64.StdEncoding.DecodeString("UklGRhoAAABXRUJQVlA4TA0AAAAvAAAAEAcQERGIiP4HAA==")
	if err != nil {
		log.Fatal(err)
	}
	write("webp-as-png.png", webp)
}
