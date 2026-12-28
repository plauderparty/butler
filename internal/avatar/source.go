// SPDX-License-Identifier: GPL-3.0-or-later

// Package avatar keeps a Matrix profile avatar in sync with one validated
// source image. It contains no Matrix or database code: the source, remote
// profile and ownership record are small interfaces so the rules can be tested
// independently and reused by other integrations.
package avatar

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"

	_ "golang.org/x/image/webp"
)

const (
	// MaxImageBytes is the practical media repository limit for avatars.
	MaxImageBytes = 4 << 20
	maxDimension  = 8192
	maxPixels     = 16 << 20
)

// Image is a validated avatar file ready to upload.
type Image struct {
	Name        string
	ContentType string
	Digest      string
	Data        []byte
}

// Source observes the desired avatar image. A non-empty warning means the
// source is unusable and the current Matrix avatar must be left untouched.
type Source interface {
	Scan(context.Context) (image Image, warning string, err error)
}

func imageDigest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// validateImage decodes the complete image under fixed resource limits. For
// avatars the pixel limits are generous while still bounding work for a small
// compressed file that expands to an enormous bitmap.
func validateImage(data []byte) (string, error) {
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return "", errors.New("not a supported PNG, JPEG, WebP or GIF image")
	}
	var contentType string
	switch format {
	case "png":
		contentType = "image/png"
	case "jpeg":
		contentType = "image/jpeg"
	case "webp":
		contentType = "image/webp"
	case "gif":
		contentType = "image/gif"
	default:
		return "", fmt.Errorf("unsupported image format %q", format)
	}
	if cfg.Width <= 0 || cfg.Height <= 0 {
		return "", errors.New("image has no pixels")
	}
	if cfg.Width > maxDimension || cfg.Height > maxDimension || int64(cfg.Width)*int64(cfg.Height) > maxPixels {
		return "", fmt.Errorf("image dimensions %dx%d exceed the %d px limit", cfg.Width, cfg.Height, maxPixels)
	}
	if _, _, err := image.Decode(bytes.NewReader(data)); err != nil {
		return "", fmt.Errorf("incomplete or corrupt image: %w", err)
	}
	return contentType, nil
}
