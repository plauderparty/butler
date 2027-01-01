// SPDX-License-Identifier: GPL-3.0-or-later

// Package httpapi exposes the minimal unauthenticated health endpoint.
// Product configuration is performed through Matrix commands and the
// PocketBase superuser dashboard.
package httpapi

import (
	"encoding/json"
	"net/http"

	"github.com/plauderparty/butler/internal/matrix"
	"github.com/plauderparty/butler/internal/publicsite"
)

type Deps struct {
	Bot     *matrix.Bot
	Site    *publicsite.Service
	Version string
}

type healthResponse struct {
	Status                   string `json:"status"`
	Version                  string `json:"version"`
	AppserviceConnected      bool   `json:"appservice_connected"`
	PublicDirectoryAvailable bool   `json:"public_directory_available"`
}

func Register(deps Deps) func(http.ResponseWriter, *http.Request) {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/healthz" {
			http.NotFound(w, r)
			return
		}
		resp := healthResponse{Status: "ok", Version: deps.Version}
		if deps.Bot == nil || deps.Bot.AuthError() != "" {
			resp.Status = "degraded"
		}
		if deps.Bot != nil {
			resp.AppserviceConnected = deps.Bot.Connected()
			if !deps.Bot.AppserviceStatus().ListenerReady || !resp.AppserviceConnected {
				resp.Status = "degraded"
			}
		}
		if deps.Site != nil {
			resp.PublicDirectoryAvailable = deps.Site.Current().Available
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		if resp.Status != "ok" {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
		_ = json.NewEncoder(w).Encode(resp)
	}
}
