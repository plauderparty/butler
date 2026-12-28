// SPDX-License-Identifier: GPL-3.0-or-later

package avatar

import (
	"context"
	"image/color"
	"strings"
	"testing"
)

func TestStaticSourceValidImage(t *testing.T) {
	ctx := context.Background()
	data := pngBytes(t, color.RGBA{R: 200, A: 255})
	src := NewStaticSource("/tmp/logo.png", data)
	wantDigest := imageDigest(data)

	for range 2 {
		got, warning, err := src.Scan(ctx)
		if err != nil || warning != "" {
			t.Fatalf("warning = %q, err = %v", warning, err)
		}
		if got.Name != "logo.png" || got.ContentType != "image/png" {
			t.Fatalf("image metadata = %+v", got)
		}
		if got.Digest != wantDigest || len(got.Data) != len(data) {
			t.Fatalf("digest or data = %q, %d bytes", got.Digest, len(got.Data))
		}
	}
}

func TestStaticSourceDoesNotRetainCallerBuffer(t *testing.T) {
	data := pngBytes(t, color.RGBA{B: 255, A: 255})
	wantDigest := imageDigest(data)
	src := NewStaticSource("logo.png", data)
	data[0] ^= 0xff

	got, warning, err := src.Scan(context.Background())
	if err != nil || warning != "" {
		t.Fatalf("warning = %q, err = %v", warning, err)
	}
	if got.Digest != wantDigest {
		t.Fatalf("digest = %s, want untouched digest %s", got.Digest, wantDigest)
	}
}

func TestStaticSourceUnusableAssets(t *testing.T) {
	ctx := context.Background()
	valid := pngBytes(t, color.RGBA{G: 255, A: 255})
	oversized := NewStaticSource("logo.png", valid)
	oversized.maxBytes = len(valid) - 1

	tests := []struct {
		name   string
		source *StaticSource
		want   string
	}{
		{name: "empty", source: NewStaticSource("logo.png", nil), want: "empty"},
		{name: "not an image", source: NewStaticSource("logo.png", []byte("not an image")), want: "supported"},
		{name: "truncated", source: NewStaticSource("logo.png", valid[:len(valid)-8]), want: "corrupt"},
		{name: "oversized", source: oversized, want: "limit"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, warning, err := tt.source.Scan(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if got.Digest != "" || !strings.Contains(warning, tt.want) {
				t.Fatalf("result = %+v, warning = %q, want %q", got, warning, tt.want)
			}
		})
	}
}

func TestStaticSourceHonoursCancelledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, err := NewStaticSource("logo.png", nil).Scan(ctx); err == nil {
		t.Fatal("cancelled scan succeeded")
	}
}
