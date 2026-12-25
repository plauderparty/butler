// SPDX-License-Identifier: GPL-3.0-or-later

// Package httpapi exposes a small operational API next to the PocketBase
// dashboard. Everything except the health probe requires superuser auth.
package httpapi

import (
	"net/http"
	"slices"
	"strings"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/apis"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/appservice"
	"github.com/plauderparty/butler/internal/directory"
	"github.com/plauderparty/butler/internal/matrix"
	"github.com/plauderparty/butler/internal/pb"
	"github.com/plauderparty/butler/internal/perms"
	"github.com/plauderparty/butler/internal/plugin"
	"github.com/plauderparty/butler/internal/tools"
)

// Deps are the runtime dependencies of the API.
type Deps struct {
	Bot       *matrix.Bot
	Registry  *tools.Registry
	Resolver  *perms.Resolver
	Directory *directory.Service
	Plugins   *plugin.Registry
	Version   string
}

type healthResponse struct {
	OK            bool              `json:"ok"`
	Version       string            `json:"version"`
	UserID        string            `json:"user_id"`
	DeviceID      string            `json:"device_id"`
	UptimeSeconds int64             `json:"uptime_seconds"`
	LastSyncAge   int64             `json:"last_sync_age_seconds"`
	SyncStalled   bool              `json:"sync_stalled"`
	CryptoReady   bool              `json:"crypto_ready"`
	Rooms         int               `json:"rooms"`
	OutboxPending int64             `json:"outbox_pending"`
	AuthError     string            `json:"auth_error,omitempty"`
	Appservice    appservice.Status `json:"appservice"`
}

// Register adds the routes to the PocketBase router.
func Register(e *core.ServeEvent, deps Deps) {
	router := e.Router

	// Liveness only. The detailed health payload contains identifiers that must
	// not be exposed on a public reverse proxy.
	router.GET("/healthz", func(re *core.RequestEvent) error {
		return re.JSON(http.StatusOK, map[string]any{"ok": true})
	})

	router.GET("/api/butler/health", func(re *core.RequestEvent) error {
		return re.JSON(http.StatusOK, buildHealth(deps))
	}).Bind(apis.RequireSuperuserAuth())

	router.GET("/api/butler/status", func(re *core.RequestEvent) error {
		health := buildHealth(deps)
		payload := map[string]any{
			"health": health,
			"crypto": cryptoStatus(re.App),
			"permissions": map[string]any{
				"groups": len(mustRecords(re.App, pb.CollectionGroups)),
				"grants": len(mustRecords(re.App, pb.CollectionGrants)),
			},
			"tools": deps.Registry.Keys(),
		}
		if deps.Directory != nil {
			payload["directory"] = deps.Directory.Status()
		}
		if deps.Plugins != nil {
			payload["plugins"] = deps.Plugins.List()
		}
		return re.JSON(http.StatusOK, payload)
	}).Bind(apis.RequireSuperuserAuth())

	router.POST("/api/butler/permissions/simulate", func(re *core.RequestEvent) error {
		var body struct {
			Actor    string `json:"actor"`
			RoomID   string `json:"room_id"`
			Tool     string `json:"tool"`
			RoomType string `json:"room_type"`
			IsDM     bool   `json:"is_dm"`
			IsCall   bool   `json:"is_call"`
			ActorPL  int    `json:"actor_power_level"`
		}
		if err := re.BindBody(&body); err != nil {
			return apis.NewBadRequestError("invalid body", err)
		}
		if body.Actor == "" || body.Tool == "" {
			return apis.NewBadRequestError("actor and tool are required", nil)
		}
		env := deps.Bot.ContextForRoom(id.UserID(body.Actor), id.RoomID(body.RoomID))
		if body.RoomType != "" {
			env.Kind = body.RoomType
		}
		if body.ActorPL != 0 {
			env.ActorPL = body.ActorPL
		}
		if body.IsDM {
			env.IsDM = true
		}
		if body.IsCall {
			env.IsCall = true
		}
		spaces := make([]string, 0, len(env.Spaces))
		for _, s := range env.Spaces {
			spaces = append(spaces, string(s))
		}
		req := perms.Request{
			Actor:       body.Actor,
			RoomID:      body.RoomID,
			Spaces:      spaces,
			RoomType:    env.Kind,
			IsDM:        env.IsDM,
			IsCall:      env.IsCall,
			Encrypted:   env.Encrypted,
			ActorPL:     env.ActorPL,
			ActorJoined: true,
			BotPL:       env.BotPL,
		}
		spec, err := deps.Registry.ToolSpecFor(body.Tool, req)
		if err != nil {
			return apis.NewBadRequestError("unknown tool", err)
		}
		decision := deps.Resolver.Resolve(re.Request.Context(), req, spec)
		return re.JSON(http.StatusOK, decision)
	}).Bind(apis.RequireSuperuserAuth())

	router.GET("/api/butler/spaces/enrollment", func(re *core.RequestEvent) error {
		spaceID := id.RoomID(re.Request.URL.Query().Get("space_id"))
		if spaceID != "" {
			return re.JSON(http.StatusOK, deps.Bot.SpaceEnrollmentStatus(spaceID))
		}
		records, err := re.App.FindAllRecords(pb.CollectionEnrollments)
		if err != nil {
			return apis.NewBadRequestError("failed to load space enrollments", err)
		}
		slices.SortFunc(records, func(a, b *core.Record) int {
			return strings.Compare(a.GetString(pb.FieldSpaceID), b.GetString(pb.FieldSpaceID))
		})
		out := make([]matrix.EnrollmentStatus, 0, len(records))
		for _, rec := range records {
			out = append(out, deps.Bot.SpaceEnrollmentStatus(id.RoomID(rec.GetString(pb.FieldSpaceID))))
		}
		return re.JSON(http.StatusOK, map[string]any{"enrollments": out})
	}).Bind(apis.RequireSuperuserAuth())

	router.GET("/api/butler/invites", func(re *core.RequestEvent) error {
		records, err := re.App.FindRecordsByFilter(pb.CollectionInvites,
			"", "-created", 100, 0)
		if err != nil {
			return apis.NewBadRequestError("failed to load invites", err)
		}
		out := make([]map[string]any, 0, len(records))
		for _, rec := range records {
			out = append(out, map[string]any{
				"id":      rec.Id,
				"room_id": rec.GetString(pb.FieldRoomID),
				"name":    rec.GetString(pb.FieldName),
				"inviter": rec.GetString(pb.FieldInviter),
				"kind":    rec.GetString(pb.FieldRoomType),
				"status":  rec.GetString(pb.FieldStatus),
				"decided": rec.GetString(pb.FieldDecidedBy),
				"error":   rec.GetString(pb.FieldError),
			})
		}
		return re.JSON(http.StatusOK, map[string]any{"invites": out})
	}).Bind(apis.RequireSuperuserAuth())

	router.POST("/api/butler/invites/decide", func(re *core.RequestEvent) error {
		var body struct {
			RoomID  string `json:"room_id"`
			Approve bool   `json:"approve"`
		}
		if err := re.BindBody(&body); err != nil {
			return apis.NewBadRequestError("invalid body", err)
		}
		if body.RoomID == "" {
			return apis.NewBadRequestError("room_id is required", nil)
		}
		if err := deps.Bot.ApproveInvite(re.Request.Context(), id.RoomID(body.RoomID), body.Approve, "api"); err != nil {
			return apis.NewBadRequestError("failed to decide invite", err)
		}
		return re.JSON(http.StatusOK, map[string]any{"ok": true})
	}).Bind(apis.RequireSuperuserAuth())
}

func buildHealth(deps Deps) healthResponse {
	last := deps.Bot.LastSync()
	var age int64
	if !last.IsZero() {
		age = int64(time.Since(last).Seconds())
	}
	stalled := false
	if !deps.Bot.UsesTransactions() {
		if last.IsZero() {
			stalled = time.Since(deps.Bot.StartedAt()) > 2*time.Minute
		} else {
			stalled = time.Since(last) > 5*time.Minute
		}
	}
	asStatus := deps.Bot.AppserviceStatus()
	authErr := deps.Bot.AuthError()
	ok := asStatus.RegistrationLoaded && asStatus.ListenerReady && asStatus.Connected && authErr == "" && !stalled
	return healthResponse{
		OK:            ok,
		Version:       deps.Version,
		UserID:        string(deps.Bot.UserID()),
		DeviceID:      string(deps.Bot.DeviceID()),
		UptimeSeconds: int64(time.Since(deps.Bot.StartedAt()).Seconds()),
		LastSyncAge:   age,
		SyncStalled:   stalled,
		CryptoReady:   deps.Bot.CryptoReady(),
		Rooms:         deps.Bot.RoomCount(),
		OutboxPending: deps.Bot.OutboxPending(),
		AuthError:     authErr,
		Appservice:    asStatus,
	}
}

func cryptoStatus(app core.App) map[string]any {
	rec, err := app.FindRecordById(pb.CollectionCryptoStatus, pb.CryptoStatusRecordID)
	if err != nil {
		return map[string]any{"available": false}
	}
	return map[string]any{
		"available":     true,
		"device_id":     rec.GetString(pb.FieldDeviceID),
		"fingerprint":   rec.GetString(pb.FieldFingerprint),
		"e2ee_enabled":  rec.GetBool(pb.FieldE2EEEnabled),
		"last_key_sync": pb.TimeOf(rec, pb.FieldLastKeySync),
		"last_error":    rec.GetString(pb.FieldLastError),
	}
}

func mustRecords(app core.App, collection string) []*core.Record {
	records, err := app.FindAllRecords(collection)
	if err != nil {
		return nil
	}
	return records
}
