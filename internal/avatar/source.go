// SPDX-License-Identifier: GPL-3.0-or-later

// Package avatar keeps a Matrix profile avatar in sync with one image in a
// managed directory. It contains no Matrix or database code: the source,
// remote profile and ownership record are small interfaces so the rules can be
// tested independently and reused by other integrations.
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
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"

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

// ScanState describes what the source found during one observation.
type ScanState int

const (
	// ScanEmpty means the source has no candidate file.
	ScanEmpty ScanState = iota
	// ScanImage means exactly one valid avatar image was found.
	ScanImage
	// ScanUnusable means a candidate exists but cannot be used. The current
	// avatar must be left alone and the source retried later.
	ScanUnusable
)

// ScanResult is one observation of the avatar source.
type ScanResult struct {
	State   ScanState
	Image   Image
	Warning string
}

// Source observes the desired avatar image. A missing source is empty, not an
// error. Errors are reserved for observations that could not be completed.
type Source interface {
	Scan(context.Context) (ScanResult, error)
}

// DirectorySource treats a directory as an avatar source. Hidden files and
// subdirectories are ignored; otherwise it must contain either no files or
// exactly one readable, supported image. Temporary or unrelated files
// therefore block changes instead of being mistaken for an avatar or removal.
type DirectorySource struct {
	Dir      string
	MaxBytes int

	mu              sync.Mutex
	lastDigest      string
	lastContentType string
}

// NewDirectorySource returns a source for dir using the default size limit.
func NewDirectorySource(dir string) *DirectorySource {
	return &DirectorySource{Dir: dir, MaxBytes: MaxImageBytes}
}

// Scan reads the directory and validates its single image, if present.
func (s *DirectorySource) Scan(ctx context.Context) (ScanResult, error) {
	entries, err := os.ReadDir(s.Dir)
	if errors.Is(err, os.ErrNotExist) {
		return ScanResult{State: ScanEmpty}, nil
	}
	if err != nil {
		return ScanResult{}, fmt.Errorf("read avatar directory: %w", err)
	}

	var names []string
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		info, err := os.Stat(filepath.Join(s.Dir, entry.Name()))
		if errors.Is(err, os.ErrNotExist) {
			// The directory changed while it was being scanned. Treat this as
			// an incomplete observation; the next pass will see a stable state.
			return ScanResult{}, errors.New("avatar directory changed during scan")
		}
		if err != nil {
			return ScanResult{}, fmt.Errorf("inspect avatar entry %q: %w", entry.Name(), err)
		}
		if info.Mode().IsRegular() {
			names = append(names, entry.Name())
		}
	}
	switch len(names) {
	case 0:
		return ScanResult{State: ScanEmpty}, nil
	case 1:
	default:
		return ScanResult{
			State:   ScanUnusable,
			Warning: fmt.Sprintf("avatar directory contains %d files; keep exactly one image", len(names)),
		}, nil
	}

	if err := ctx.Err(); err != nil {
		return ScanResult{}, err
	}
	name := names[0]
	path := filepath.Join(s.Dir, name)
	file, err := os.Open(path)
	if err != nil {
		return ScanResult{}, fmt.Errorf("open avatar %q: %w", name, err)
	}
	defer func() { _ = file.Close() }()

	limit := s.MaxBytes
	if limit <= 0 {
		limit = MaxImageBytes
	}
	data, err := io.ReadAll(io.LimitReader(file, int64(limit)+1))
	if err != nil {
		return ScanResult{}, fmt.Errorf("read avatar %q: %w", name, err)
	}
	if len(data) > limit {
		return ScanResult{
			State:   ScanUnusable,
			Warning: fmt.Sprintf("avatar %q exceeds the %d byte limit", name, limit),
		}, nil
	}

	sum := sha256.Sum256(data)
	digest := hex.EncodeToString(sum[:])
	img := Image{Name: filepath.Base(name), Digest: digest, Data: data}

	// Decoding a large image on every poll is wasteful. Reuse the validated
	// metadata when the exact bytes were already accepted by this source.
	s.mu.Lock()
	if s.lastDigest == digest {
		img.ContentType = s.lastContentType
		s.mu.Unlock()
		return ScanResult{State: ScanImage, Image: img}, nil
	}
	s.mu.Unlock()

	contentType, err := validateImage(data)
	if err != nil {
		return ScanResult{State: ScanUnusable, Warning: fmt.Sprintf("avatar %q: %v", name, err)}, nil
	}
	img.ContentType = contentType
	s.mu.Lock()
	s.lastDigest = digest
	s.lastContentType = contentType
	s.mu.Unlock()
	return ScanResult{State: ScanImage, Image: img}, nil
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
