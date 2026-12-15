// SPDX-License-Identifier: GPL-3.0-or-later

package avatar

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func pngBytes(t *testing.T, c color.Color) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	for y := 0; y < 2; y++ {
		for x := 0; x < 2; x++ {
			img.Set(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode PNG: %v", err)
	}
	return buf.Bytes()
}

func writeTestFile(t *testing.T, dir, name string, data []byte) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
		t.Fatalf("write %s: %v", name, err)
	}
}

func TestDirectorySource(t *testing.T) {
	ctx := context.Background()
	data := pngBytes(t, color.RGBA{R: 255, A: 255})

	t.Run("missing directory is empty", func(t *testing.T) {
		src := NewDirectorySource(filepath.Join(t.TempDir(), "absent"))
		got, err := src.Scan(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if got.State != ScanEmpty {
			t.Fatalf("state = %v, want empty", got.State)
		}
	})

	t.Run("valid image and hidden entries", func(t *testing.T) {
		dir := t.TempDir()
		writeTestFile(t, dir, "avatar.png", data)
		writeTestFile(t, dir, ".avatar.png.tmp", []byte("partial"))
		if err := os.Mkdir(filepath.Join(dir, "notes"), 0o700); err != nil {
			t.Fatal(err)
		}
		got, err := NewDirectorySource(dir).Scan(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if got.State != ScanImage {
			t.Fatalf("state = %v, warning = %q", got.State, got.Warning)
		}
		if got.Image.ContentType != "image/png" || got.Image.Name != "avatar.png" {
			t.Fatalf("image = %+v", got.Image)
		}
		if len(got.Image.Digest) != 64 || len(got.Image.Data) != len(data) {
			t.Fatalf("digest or data not populated: %+v", got.Image)
		}
	})

	t.Run("content decides format regardless of extension", func(t *testing.T) {
		dir := t.TempDir()
		writeTestFile(t, dir, "portrait.txt", data)
		got, err := NewDirectorySource(dir).Scan(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if got.State != ScanImage || got.Image.ContentType != "image/png" {
			t.Fatalf("state = %v, image = %+v", got.State, got.Image)
		}
	})

	t.Run("multiple files are unusable", func(t *testing.T) {
		dir := t.TempDir()
		writeTestFile(t, dir, "one.png", data)
		writeTestFile(t, dir, "two.png", data)
		got, err := NewDirectorySource(dir).Scan(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if got.State != ScanUnusable || !strings.Contains(got.Warning, "2 files") {
			t.Fatalf("result = %+v", got)
		}
	})

	t.Run("non-image is unusable", func(t *testing.T) {
		dir := t.TempDir()
		writeTestFile(t, dir, "avatar.png", []byte("not an image"))
		got, err := NewDirectorySource(dir).Scan(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if got.State != ScanUnusable {
			t.Fatalf("state = %v", got.State)
		}
	})

	t.Run("truncated image is unusable", func(t *testing.T) {
		dir := t.TempDir()
		writeTestFile(t, dir, "avatar.png", data[:len(data)-8])
		got, err := NewDirectorySource(dir).Scan(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if got.State != ScanUnusable {
			t.Fatalf("state = %v, warning = %q", got.State, got.Warning)
		}
	})

	t.Run("oversized file is unusable", func(t *testing.T) {
		dir := t.TempDir()
		writeTestFile(t, dir, "avatar.png", data)
		src := &DirectorySource{Dir: dir, MaxBytes: len(data) - 1}
		got, err := src.Scan(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if got.State != ScanUnusable || !strings.Contains(got.Warning, "limit") {
			t.Fatalf("result = %+v", got)
		}
	})
}
