// SPDX-License-Identifier: GPL-3.0-or-later

package matrix

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"

	"maunium.net/go/mautrix/id"
)

// ErrMediaTooLarge reports a homeserver media response that exceeds the
// caller's byte budget. Callers should treat it like any other invalid media.
var ErrMediaTooLarge = errors.New("matrix media exceeds size limit")

// DownloadMedia fetches a media object through the homeserver with a strict
// byte limit. Butler never contacts remote media origins directly; redirects
// and federation remain the homeserver client's responsibility.
func (b *Bot) DownloadMedia(ctx context.Context, uri id.ContentURI, limit int64) ([]byte, error) {
	if uri.IsEmpty() {
		return nil, errors.New("empty matrix media URI")
	}
	cli := b.Client()
	if cli == nil {
		return nil, errors.New("matrix client is not ready")
	}
	resp, err := cli.Download(ctx, uri)
	if err != nil {
		return nil, fmt.Errorf("download matrix media: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return nil, fmt.Errorf("download matrix media: homeserver returned HTTP %d", resp.StatusCode)
	}
	if limit > 0 && resp.ContentLength > limit {
		return nil, ErrMediaTooLarge
	}
	reader := io.Reader(resp.Body)
	if limit > 0 {
		reader = io.LimitReader(reader, limit+1)
	}
	data, err := io.ReadAll(reader)
	if err != nil {
		return nil, fmt.Errorf("read matrix media: %w", err)
	}
	if limit > 0 && int64(len(data)) > limit {
		return nil, ErrMediaTooLarge
	}
	return data, nil
}
