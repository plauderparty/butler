// SPDX-License-Identifier: GPL-3.0-or-later

package publicsite

import (
	"bytes"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"testing"
)

func avatarTestImage(width, height int) image.Image {
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			img.Set(x, y, color.RGBA{R: uint8(x), G: uint8(y), B: 90, A: 255})
		}
	}
	return img
}

func TestPrepareAvatarNormalizesSizesAndStripsFormatMetadata(t *testing.T) {
	var source bytes.Buffer
	if err := jpeg.Encode(&source, avatarTestImage(300, 200), &jpeg.Options{Quality: 90}); err != nil {
		t.Fatal(err)
	}
	encoded, digest, err := prepareAvatar(source.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	if len(digest) != 64 {
		t.Fatalf("digest length = %d", len(digest))
	}
	config, format, err := image.DecodeConfig(bytes.NewReader(encoded))
	if err != nil {
		t.Fatal(err)
	}
	if format != "png" || config.Width != avatarSize || config.Height != avatarSize {
		t.Fatalf("output = %s %dx%d, want png %dx%d", format, config.Width, config.Height, avatarSize, avatarSize)
	}
	var pngSource bytes.Buffer
	if err := png.Encode(&pngSource, avatarTestImage(32, 32)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := prepareAvatar(pngSource.Bytes()); err != nil {
		t.Fatalf("PNG avatar rejected: %v", err)
	}
}

func TestPrepareAvatarRejectsUnsupportedAndOversizedInput(t *testing.T) {
	var animated bytes.Buffer
	palette := color.Palette{color.Black, color.White}
	if err := gif.EncodeAll(&animated, &gif.GIF{
		Image: []*image.Paletted{image.NewPaletted(image.Rect(0, 0, 8, 8), palette)},
		Delay: []int{0},
	}); err != nil {
		t.Fatal(err)
	}
	var huge bytes.Buffer
	if err := png.Encode(&huge, image.NewGray(image.Rect(0, 0, 10, 10))); err != nil {
		t.Fatal(err)
	}
	// DecodeConfig limits are enforced before pixel allocation. A forged PNG
	// header with excessive dimensions is sufficient to exercise that path.
	forged := append([]byte(nil), huge.Bytes()...)
	forged[16], forged[17], forged[18], forged[19] = 0, 0, 0x20, 0x00
	if _, _, err := prepareAvatar(forged); err == nil {
		t.Fatal("oversized image was accepted")
	}
	if _, _, err := prepareAvatar(animated.Bytes()); err == nil {
		t.Fatal("GIF image was accepted")
	}
	if _, _, err := prepareAvatar([]byte(`<svg xmlns="http://www.w3.org/2000/svg"/>`)); err == nil {
		t.Fatal("SVG image was accepted")
	}
	if _, _, err := prepareAvatar(bytes.Repeat([]byte{'x'}, maxAvatarSourceBytes+1)); err == nil {
		t.Fatal("oversized payload was accepted")
	}
}
