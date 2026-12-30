// SPDX-License-Identifier: GPL-3.0-or-later

package voicerooms

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/framework"
)

// RequestChannelConfig maps one request room to either all configured
// destination Spaces (SubspaceID empty) or one specific destination Space.
type RequestChannelConfig struct {
	RoomID     string `json:"room_id"`
	SubspaceID string `json:"subspace_id,omitempty"`
}

// SpaceConfig is persisted per root Space in feature settings.
type SpaceConfig struct {
	Prefix          string                 `json:"prefix"`
	Destinations    []string               `json:"destinations,omitempty"`
	RequestChannels []RequestChannelConfig `json:"request_channels,omitempty"`
}

func (c *SpaceConfig) normalize() {
	c.Prefix = strings.TrimSpace(c.Prefix)
	if c.Prefix == "" {
		c.Prefix = defaultPrefix
	}
	seenDest := make(map[string]bool, len(c.Destinations))
	destinations := c.Destinations[:0]
	for _, dest := range c.Destinations {
		dest = strings.TrimSpace(dest)
		if dest == "" || seenDest[dest] {
			continue
		}
		seenDest[dest] = true
		destinations = append(destinations, dest)
	}
	c.Destinations = destinations
	seenChannels := make(map[string]bool, len(c.RequestChannels))
	channels := c.RequestChannels[:0]
	for _, ch := range c.RequestChannels {
		ch.RoomID = strings.TrimSpace(ch.RoomID)
		ch.SubspaceID = strings.TrimSpace(ch.SubspaceID)
		if ch.RoomID == "" || seenChannels[ch.RoomID] {
			continue
		}
		if ch.SubspaceID != "" && !c.hasDestination(ch.SubspaceID) {
			continue
		}
		seenChannels[ch.RoomID] = true
		channels = append(channels, ch)
	}
	c.RequestChannels = channels
}

func (c *SpaceConfig) hasDestination(roomID string) bool {
	for _, dest := range c.Destinations {
		if dest == roomID {
			return true
		}
	}
	return false
}

func (c *SpaceConfig) channelForRoom(roomID string) (RequestChannelConfig, bool) {
	for _, ch := range c.RequestChannels {
		if ch.RoomID == roomID {
			return ch, true
		}
	}
	return RequestChannelConfig{}, false
}

func (c *SpaceConfig) removeDestination(destinationID string) {
	kept := c.Destinations[:0]
	for _, dest := range c.Destinations {
		if dest != destinationID {
			kept = append(kept, dest)
		}
	}
	c.Destinations = kept
	channels := c.RequestChannels[:0]
	for _, ch := range c.RequestChannels {
		if ch.SubspaceID != destinationID {
			channels = append(channels, ch)
		}
	}
	c.RequestChannels = channels
}

// setRequestChannel installs roomID as the channel for subspaceID (empty
// means the global channel), replacing any previous channel for that scope or
// for the same room.
func (c *SpaceConfig) setRequestChannel(roomID, subspaceID string) {
	kept := c.RequestChannels[:0]
	for _, ch := range c.RequestChannels {
		if ch.RoomID == roomID || ch.SubspaceID == subspaceID {
			continue
		}
		kept = append(kept, ch)
	}
	c.RequestChannels = append(kept, RequestChannelConfig{RoomID: roomID, SubspaceID: subspaceID})
}

func (c *SpaceConfig) removeRequestChannel(roomID string) {
	kept := c.RequestChannels[:0]
	for _, ch := range c.RequestChannels {
		if ch.RoomID != roomID {
			kept = append(kept, ch)
		}
	}
	c.RequestChannels = kept
}

// RoomRecord is the in-memory projection of one active temporary voice room.
// Records are keyed by owner MXID, enforcing one active room per user. Static
// ownership is rediscovered from the current Matrix room-state marker.
type RoomRecord struct {
	RoomID         string     `json:"room_id"`
	Owner          string     `json:"owner"`
	SpaceID        string     `json:"space_id"`
	DestinationID  string     `json:"destination_id"`
	Public         bool       `json:"public"`
	EmptySince     *time.Time `json:"empty_since,omitempty"`
	Closing        bool       `json:"closing,omitempty"`
	CloseReason    string     `json:"close_reason,omitempty"`
	ManagedInvites []string   `json:"managed_invites,omitempty"`
}

func (r *RoomRecord) hasManagedInvite(userID id.UserID) bool {
	for _, existing := range r.ManagedInvites {
		if existing == string(userID) {
			return true
		}
	}
	return false
}

func (r *RoomRecord) visibility() string {
	if r.Public {
		return "public"
	}
	return "private"
}

// roomMarker is embedded as a custom state event when a temporary room is
// created so crash recovery can recognize rooms owned by this feature.
type roomMarker struct {
	Version       int    `json:"version"`
	Owner         string `json:"owner"`
	SpaceID       string `json:"space_id"`
	DestinationID string `json:"destination_id"`
	Visibility    string `json:"visibility"`
}

func (m roomMarker) content() map[string]any {
	raw, _ := json.Marshal(m)
	var out map[string]any
	_ = json.Unmarshal(raw, &out)
	return out
}

func parseMarker(roomID id.RoomID, content map[string]any) (RoomRecord, bool) {
	if content == nil {
		return RoomRecord{}, false
	}
	raw, err := json.Marshal(content)
	if err != nil {
		return RoomRecord{}, false
	}
	var marker roomMarker
	if err := json.Unmarshal(raw, &marker); err != nil {
		return RoomRecord{}, false
	}
	if marker.Version != markerVersion || marker.Owner == "" || marker.SpaceID == "" || marker.DestinationID == "" {
		return RoomRecord{}, false
	}
	if marker.Visibility != "public" && marker.Visibility != "private" {
		return RoomRecord{}, false
	}
	return RoomRecord{
		RoomID:        string(roomID),
		Owner:         marker.Owner,
		SpaceID:       marker.SpaceID,
		DestinationID: marker.DestinationID,
		Public:        marker.Visibility == "public",
	}, true
}

type spaceSetting struct {
	SpaceID id.RoomID
	Enabled bool
	Config  SpaceConfig
}

func decodeSpaceSetting(st framework.Setting) (spaceSetting, error) {
	cfg := SpaceConfig{}
	if err := st.DecodeConfig(&cfg); err != nil {
		return spaceSetting{}, fmt.Errorf("decode voice-room configuration: %w", err)
	}
	cfg.normalize()
	return spaceSetting{SpaceID: st.TargetID, Enabled: st.Enabled, Config: cfg}, nil
}

func (f *Feature) loadSpaceConfig(ctx context.Context, spaceID id.RoomID) (spaceSetting, bool, error) {
	st, exists, err := f.host.Setting(framework.KindSpace, spaceID)
	if err != nil {
		return spaceSetting{}, false, err
	}
	if !exists {
		cfg := SpaceConfig{}
		cfg.normalize()
		return spaceSetting{SpaceID: spaceID, Config: cfg}, false, nil
	}
	setting, err := decodeSpaceSetting(st)
	if err != nil {
		return spaceSetting{}, true, err
	}
	return setting, true, nil
}

func (f *Feature) saveSpaceConfig(ctx context.Context, spaceID id.RoomID, actor id.UserID, cfg SpaceConfig, enabled bool) error {
	cfg.normalize()
	return f.host.SetEnabled(framework.KindSpace, spaceID, enabled, cfg, actor)
}

func (f *Feature) allSpaceSettings() ([]spaceSetting, error) {
	settings, err := f.host.Settings()
	if err != nil {
		return nil, err
	}
	out := make([]spaceSetting, 0, len(settings))
	for _, st := range settings {
		if st.TargetType != framework.KindSpace {
			continue
		}
		setting, err := decodeSpaceSetting(st)
		if err != nil {
			f.log.Warn().Err(err).Str("space_id", string(st.TargetID)).Msg("skipping invalid voice-room configuration")
			continue
		}
		out = append(out, setting)
	}
	return out, nil
}

func (f *Feature) channelClaimedElsewhere(channelID, exceptSpace string) (string, error) {
	settings, err := f.allSpaceSettings()
	if err != nil {
		return "", err
	}
	for _, setting := range settings {
		if string(setting.SpaceID) == exceptSpace {
			continue
		}
		if _, ok := setting.Config.channelForRoom(channelID); ok {
			return string(setting.SpaceID), nil
		}
	}
	return "", nil
}

func (f *Feature) findRequestConfig(roomID id.RoomID) (spaceSetting, RequestChannelConfig, bool, error) {
	return f.findMappedRequestConfig(roomID, true)
}

// findMappedRequestConfig locates the Space that maps roomID as a request
// channel. Creation only uses enabled configurations; closing also accepts a
// disabled Space so existing rooms remain removable.
func (f *Feature) findMappedRequestConfig(roomID id.RoomID, enabledOnly bool) (spaceSetting, RequestChannelConfig, bool, error) {
	settings, err := f.allSpaceSettings()
	if err != nil {
		return spaceSetting{}, RequestChannelConfig{}, false, err
	}
	var found spaceSetting
	var foundChannel RequestChannelConfig
	matches := 0
	for _, setting := range settings {
		if enabledOnly && !setting.Enabled {
			continue
		}
		ch, ok := setting.Config.channelForRoom(string(roomID))
		if !ok {
			continue
		}
		found = setting
		foundChannel = ch
		matches++
	}
	if matches > 1 {
		return spaceSetting{}, RequestChannelConfig{}, false, errors.New("request channel is configured by multiple Spaces; failing closed")
	}
	if matches == 0 {
		return spaceSetting{}, RequestChannelConfig{}, false, nil
	}
	return found, foundChannel, true, nil
}

var errRecordMissing = errors.New("voice-room record no longer exists")

// cloneRecord detaches slice fields from the in-memory record map.
func cloneRecord(rec RoomRecord) RoomRecord {
	rec.ManagedInvites = append([]string(nil), rec.ManagedInvites...)
	if rec.EmptySince != nil {
		value := *rec.EmptySince
		rec.EmptySince = &value
	}
	return rec
}

// getRecord reads the disposable in-memory projection. Active rooms and their
// immutable ownership metadata are rediscovered from Matrix room-state markers
// after a restart.
func (f *Feature) getRecord(_ context.Context, owner id.UserID) (RoomRecord, bool, error) {
	f.recordMu.Lock()
	defer f.recordMu.Unlock()
	rec, ok := f.records[string(owner)]
	if !ok {
		return RoomRecord{}, false, nil
	}
	return cloneRecord(rec), true, nil
}

// updateRecord mutates one projected record under the feature lock. Callback
// side effects must be performed by the caller after this returns.
func (f *Feature) updateRecord(_ context.Context, owner id.UserID, mutate func(*RoomRecord) (bool, error)) (RoomRecord, error) {
	f.recordMu.Lock()
	defer f.recordMu.Unlock()
	rec, ok := f.records[string(owner)]
	if !ok {
		return RoomRecord{}, errRecordMissing
	}
	write, err := mutate(&rec)
	if err != nil {
		return RoomRecord{}, err
	}
	if write {
		f.records[string(owner)] = cloneRecord(rec)
	}
	return cloneRecord(rec), nil
}

func (f *Feature) putRecord(_ context.Context, rec RoomRecord) error {
	if rec.Owner == "" || rec.RoomID == "" {
		return errors.New("voice-room record requires owner and room ID")
	}
	f.recordMu.Lock()
	f.records[rec.Owner] = cloneRecord(rec)
	f.recordMu.Unlock()
	return nil
}

// mutateRecordIfRoom mutates the projection only when it still describes
// rec.RoomID. Missing or replaced records are safe no-ops for reconciliation.
func (f *Feature) mutateRecordIfRoom(
	ctx context.Context,
	rec RoomRecord,
	mutate func(*RoomRecord) (bool, error),
) (RoomRecord, bool, error) {
	updated, err := f.updateRecord(ctx, id.UserID(rec.Owner), func(current *RoomRecord) (bool, error) {
		if current.RoomID != rec.RoomID {
			return false, errRecordMissing
		}
		return mutate(current)
	})
	if errors.Is(err, errRecordMissing) {
		return RoomRecord{}, false, nil
	}
	if err != nil {
		return RoomRecord{}, false, err
	}
	return updated, true, nil
}

// deleteRecordIfRoom removes the owner's projection only if it still describes
// roomID, so an older cleanup pass cannot delete a newer room.
func (f *Feature) deleteRecordIfRoom(_ context.Context, owner id.UserID, roomID id.RoomID) error {
	f.recordMu.Lock()
	defer f.recordMu.Unlock()
	if rec, ok := f.records[string(owner)]; ok && rec.RoomID == string(roomID) {
		delete(f.records, string(owner))
	}
	return nil
}

func (f *Feature) listRecords(_ context.Context) ([]RoomRecord, error) {
	f.recordMu.Lock()
	defer f.recordMu.Unlock()
	out := make([]RoomRecord, 0, len(f.records))
	for _, rec := range f.records {
		out = append(out, cloneRecord(rec))
	}
	return out, nil
}

func recordByRoom(records []RoomRecord, roomID id.RoomID) (RoomRecord, bool) {
	for _, rec := range records {
		if rec.RoomID == string(roomID) {
			return rec, true
		}
	}
	return RoomRecord{}, false
}
