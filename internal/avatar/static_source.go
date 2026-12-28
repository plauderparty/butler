// SPDX-License-Identifier: GPL-3.0-or-later

package avatar

import (
	"bytes"
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
)

// StaticSource exposes one immutable image supplied by the process, such as an
// asset embedded in the release binary. An empty or invalid asset is unusable,
// never an instruction to clear the current avatar.
type StaticSource struct {
	name     string
	data     []byte
	maxBytes int

	once    sync.Once
	image   Image
	warning string
}

// NewStaticSource returns a source for an immutable copy of data.
func NewStaticSource(name string, data []byte) *StaticSource {
	name = filepath.Base(strings.TrimSpace(name))
	if name == "" || name == "." {
		name = "avatar"
	}
	return &StaticSource{
		name:     name,
		data:     bytes.Clone(data),
		maxBytes: MaxImageBytes,
	}
}

// Scan validates the static image once and returns the same immutable result
// thereafter.
func (s *StaticSource) Scan(ctx context.Context) (Image, string, error) {
	if err := ctx.Err(); err != nil {
		return Image{}, "", err
	}
	s.once.Do(func() {
		s.image, s.warning = s.scan()
	})
	return s.image, s.warning, nil
}

func (s *StaticSource) scan() (Image, string) {
	if len(s.data) == 0 {
		return Image{}, fmt.Sprintf("avatar %q is empty", s.name)
	}
	limit := s.maxBytes
	if limit <= 0 {
		limit = MaxImageBytes
	}
	if len(s.data) > limit {
		return Image{}, fmt.Sprintf("avatar %q exceeds the %d byte limit", s.name, limit)
	}
	contentType, err := validateImage(s.data)
	if err != nil {
		return Image{}, fmt.Sprintf("avatar %q: %v", s.name, err)
	}
	return Image{
		Name:        s.name,
		ContentType: contentType,
		Digest:      imageDigest(s.data),
		Data:        s.data,
	}, ""
}
