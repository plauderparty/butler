// SPDX-License-Identifier: GPL-3.0-or-later

package matrix

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/id"
)

func TestDownloadMediaEnforcesByteLimit(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/_matrix/client/v1/media/download/test/avatar" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte("123456"))
	}))
	defer server.Close()
	client, err := mautrix.NewClient(server.URL, "@bot:test", "token")
	if err != nil {
		t.Fatal(err)
	}
	bot := &Bot{}
	bot.AttachClientForTest(client)
	uri := id.ContentURI{Homeserver: "test", FileID: "avatar"}
	data, err := bot.DownloadMedia(context.Background(), uri, 6)
	if err != nil || string(data) != "123456" {
		t.Fatalf("download at limit = %q, %v", data, err)
	}
	if _, err := bot.DownloadMedia(context.Background(), uri, 5); !errors.Is(err, ErrMediaTooLarge) {
		t.Fatalf("download over limit error = %v", err)
	}
}
