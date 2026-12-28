// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"context"
	"testing"

	"github.com/plauderparty/butler/internal/avatar"
)

func TestEmbeddedLogoIsUsable(t *testing.T) {
	image, warning, err := avatar.NewStaticSource("logo.jpg", logoJPEG).Scan(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if warning != "" {
		t.Fatalf("embedded logo is not usable: %s", warning)
	}
	if image.ContentType != "image/jpeg" || len(image.Digest) != 64 {
		t.Fatalf("embedded logo metadata = %+v", image)
	}
}
