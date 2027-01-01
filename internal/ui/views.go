// SPDX-License-Identifier: GPL-3.0-or-later

package ui

import (
	"fmt"
	"html/template"
	"sort"
	"strings"
	"time"

	"github.com/plauderparty/butler/internal/publicsite"
)

const participantPreviewLimit = 8

type directoryState string

const (
	directoryReady       directoryState = "ready"
	directoryDisabled    directoryState = "disabled"
	directoryUnavailable directoryState = "unavailable"
)

type statusIssue string

const (
	issueMatrixConnection statusIssue = "matrixConnection"
	issueSync             statusIssue = "sync"
	issueEncryption       statusIssue = "encryption"
	issueDirectory        statusIssue = "directory"
)

type publicStatus struct {
	Operational bool
	Issues      []statusIssue
}

type healthInput struct {
	Now                time.Time
	StartedAt          time.Time
	LastSync           time.Time
	Connected          bool
	AuthError          bool
	E2EEEnabled        bool
	EncryptionReady    bool
	DirectoryEnabled   bool
	DirectoryAvailable bool
}

// evaluatePublicStatus reduces internal health state to coarse, safe
// categories. Raw errors and operational details deliberately never enter the
// public view model.
func evaluatePublicStatus(in healthInput) publicStatus {
	var issues []statusIssue
	connectionIssue := in.AuthError || !in.Connected
	if connectionIssue {
		issues = append(issues, issueMatrixConnection)
	} else {
		switch {
		case in.LastSync.IsZero():
			if in.Now.Sub(in.StartedAt) >= 2*time.Minute {
				issues = append(issues, issueSync)
			}
		case in.Now.Sub(in.LastSync) >= 5*time.Minute:
			issues = append(issues, issueSync)
		}
	}
	if in.E2EEEnabled && !in.EncryptionReady {
		issues = append(issues, issueEncryption)
	}
	if in.DirectoryEnabled && !in.DirectoryAvailable {
		issues = append(issues, issueDirectory)
	}
	return publicStatus{Operational: len(issues) == 0, Issues: issues}
}

type languageOption struct {
	Label  string
	Code   string
	URL    string
	Active bool
}

type legalLink struct {
	LabelKey string
	URL      string
}

type footerView struct {
	Communities []*publicsite.Entry
	EmptyKey    string
}

// cardView is the presentation model shared by home and list cards. The
// underlying snapshot entry stays immutable; only rendering hints are added.
type cardView struct {
	*publicsite.Entry
	Href     string
	External bool
}

type participantView struct {
	Name      string
	SinceUnix int64
	SinceISO  string
	Duration  string
}

type communityNodeView struct {
	*publicsite.Entry
	Children            []*communityNodeView
	VisibleParticipants []participantView
	MoreParticipants    []participantView
}

type activityChannelView struct {
	Name         string
	Anchor       string
	Count        int
	Participants []participantView
}

type communityView struct {
	Space          *publicsite.Entry
	Nodes          []*communityNodeView
	ActiveChannels []activityChannelView
}

type templateData struct {
	Language    string
	Title       string
	Description string
	Content     template.HTML
	Version     string
	Section     string

	Status     publicStatus
	Languages  []languageOption
	LegalLinks []legalLink
	Footer     footerView

	// Home page.
	HomeCommunities     []cardView
	HomeRooms           []cardView
	TotalCommunities    int
	TotalRooms          int
	CommunitiesEmptyKey string
	RoomsEmptyKey       string

	// Paginated list pages.
	CommunityCards []cardView
	RoomCards      []cardView
	Pagination     paginationView
	EmptyKey       string

	// Community detail page.
	Community *communityView

	// Error page.
	NoticeKey    string
	BackPath     string
	BackLabelKey string
}

func rankEntries(entries []*publicsite.Entry) []*publicsite.Entry {
	if len(entries) == 0 {
		return nil
	}
	ranked := make([]*publicsite.Entry, 0, len(entries))
	for _, entry := range entries {
		if entry != nil {
			ranked = append(ranked, entry)
		}
	}
	sort.SliceStable(ranked, func(i, j int) bool {
		a, b := ranked[i], ranked[j]
		if a.MemberCount != b.MemberCount {
			return a.MemberCount > b.MemberCount
		}
		an, bn := strings.ToLower(strings.TrimSpace(a.Name)), strings.ToLower(strings.TrimSpace(b.Name))
		if an != bn {
			return an < bn
		}
		if a.Name != b.Name {
			return a.Name < b.Name
		}
		return a.RoomID < b.RoomID
	})
	return ranked
}

// rankedCommunities returns listed communities ordered by member count, with
// deterministic name and room-ID tie breakers. Call presence is deliberately
// not a ranking signal.
func rankedCommunities(snap *publicsite.Snapshot) []*publicsite.Entry {
	if snap == nil || !snap.Available {
		return nil
	}
	return rankEntries(snap.Communities)
}

// rankedRooms returns listed standalone rooms ordered by member count with the
// same deterministic tie breakers as communities.
func rankedRooms(snap *publicsite.Snapshot) []*publicsite.Entry {
	if snap == nil || !snap.Available {
		return nil
	}
	return rankEntries(snap.Rooms)
}

func topEntries(entries []*publicsite.Entry, limit int) []*publicsite.Entry {
	if limit <= 0 || len(entries) == 0 {
		return nil
	}
	if len(entries) < limit {
		limit = len(entries)
	}
	return entries[:limit]
}

func communityCards(loc locale, entries []*publicsite.Entry) []cardView {
	out := make([]cardView, 0, len(entries))
	for _, entry := range entries {
		if entry == nil {
			continue
		}
		out = append(out, cardView{
			Entry: entry,
			Href:  URL(loc, pathCommunities+"/"+entry.Slug),
		})
	}
	return out
}

func roomCards(loc locale, entries []*publicsite.Entry) []cardView {
	out := make([]cardView, 0, len(entries))
	for _, entry := range entries {
		if entry == nil {
			continue
		}
		out = append(out, cardView{
			Entry:    entry,
			Href:     entry.MatrixURL,
			External: true,
		})
	}
	return out
}

func directoryStateFor(enabled bool, snap *publicsite.Snapshot) directoryState {
	if !enabled {
		return directoryDisabled
	}
	if snap == nil || !snap.Available {
		return directoryUnavailable
	}
	return directoryReady
}

func directoryNoticeKey(state directoryState) string {
	switch state {
	case directoryDisabled:
		return "directory.disabled"
	case directoryUnavailable:
		return "directory.unavailable"
	default:
		return ""
	}
}

func listEmptyKey(state directoryState, readyKey string) string {
	if notice := directoryNoticeKey(state); notice != "" {
		return notice
	}
	return readyKey
}

func footerEmptyKey(state directoryState) string {
	if state == directoryReady || state == directoryDisabled {
		return "footer.noCommunities"
	}
	return "footer.communitiesUnavailable"
}

func buildCommunityView(locz localizer, entry *publicsite.Entry, now time.Time) *communityView {
	if entry == nil {
		return nil
	}
	return &communityView{
		Space:          entry,
		Nodes:          buildCommunityNodes(entry.Children, now),
		ActiveChannels: collectActiveChannels(entry.Children, locz, now),
	}
}

func participantViewFor(participant publicsite.Participant, now time.Time) participantView {
	view := participantView{Name: strings.TrimSpace(participant.Name)}
	if !participant.JoinedAt.IsZero() {
		view.SinceUnix = participant.JoinedAt.Unix()
		view.SinceISO = participant.JoinedAt.UTC().Format(time.RFC3339)
		view.Duration = formatCallDuration(now.Sub(participant.JoinedAt))
	}
	return view
}

func participantViewsFor(participants []publicsite.Participant, now time.Time) []participantView {
	out := make([]participantView, len(participants))
	for i, participant := range participants {
		out[i] = participantViewFor(participant, now)
	}
	return out
}

// formatCallDuration renders a compact duration. Keep its output format in
// sync with assets/js/call-duration.js, which refreshes rendered values.
func formatCallDuration(duration time.Duration) string {
	seconds := max(int64(duration/time.Second), 0)
	days := seconds / 86400
	hours := (seconds % 86400) / 3600
	minutes := (seconds % 3600) / 60
	switch {
	case days > 0:
		if hours > 0 {
			return fmt.Sprintf("%dd %dh", days, hours)
		}
		return fmt.Sprintf("%dd", days)
	case hours > 0:
		if minutes > 0 {
			return fmt.Sprintf("%dh %dm", hours, minutes)
		}
		return fmt.Sprintf("%dh", hours)
	case minutes > 0:
		return fmt.Sprintf("%dm", minutes)
	default:
		return fmt.Sprintf("%ds", seconds)
	}
}

func buildCommunityNodes(entries []*publicsite.Entry, now time.Time) []*communityNodeView {
	out := make([]*communityNodeView, 0, len(entries))
	for _, entry := range entries {
		if entry == nil {
			continue
		}
		node := &communityNodeView{Entry: entry}
		if entry.IsSpace() {
			node.Children = buildCommunityNodes(entry.Children, now)
		}
		if !entry.IsSpace() && len(entry.Participants) > 0 {
			limit := min(len(entry.Participants), participantPreviewLimit)
			node.VisibleParticipants = participantViewsFor(entry.Participants[:limit], now)
			node.MoreParticipants = participantViewsFor(entry.Participants[limit:], now)
		}
		out = append(out, node)
	}
	return out
}

func collectActiveChannels(entries []*publicsite.Entry, locz localizer, now time.Time) []activityChannelView {
	var out []activityChannelView
	var walk func([]*publicsite.Entry)
	walk = func(items []*publicsite.Entry) {
		for _, entry := range items {
			if entry == nil {
				continue
			}
			if !entry.IsSpace() && len(entry.Participants) > 0 {
				name := strings.TrimSpace(entry.Name)
				if name == "" {
					name = locz.T("community.unnamedChannel")
				}
				out = append(out, activityChannelView{
					Name: name, Anchor: entry.Anchor, Count: len(entry.Participants),
					Participants: participantViewsFor(entry.Participants, now),
				})
			}
			if len(entry.Children) > 0 {
				walk(entry.Children)
			}
		}
	}
	walk(entries)
	return out
}
