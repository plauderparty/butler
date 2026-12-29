// SPDX-License-Identifier: GPL-3.0-or-later

package ui

import (
	"html/template"
	"sort"
	"strings"
	"time"

	"github.com/plauderparty/butler/internal/publicsite"
)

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

type templateData struct {
	Language    string
	Title       string
	Description string
	Content     template.HTML
	Version     string

	Status     publicStatus
	Languages  []languageOption
	LegalLinks []legalLink
	Footer     footerView

	// Page-specific fields.
	Spaces        []*publicsite.Entry
	Rooms         []*publicsite.Entry
	EmptyStateKey string
	Space         *publicsite.Entry
	NoticeKey     string
}

// activeSpaces returns communities from an available snapshot, ordered from
// most to least active. The public snapshot has no message activity, so member
// count is the primary signal, followed by current calls and listed channels.
func activeSpaces(snap *publicsite.Snapshot) []*publicsite.Entry {
	if snap == nil || !snap.Available {
		return nil
	}
	entries := make([]*publicsite.Entry, 0, len(snap.Communities))
	for _, space := range snap.Communities {
		if space != nil {
			entries = append(entries, space)
		}
	}
	sort.SliceStable(entries, func(i, j int) bool {
		a, b := entries[i], entries[j]
		if a.MemberCount != b.MemberCount {
			return a.MemberCount > b.MemberCount
		}
		if a.ActivePeople != b.ActivePeople {
			return a.ActivePeople > b.ActivePeople
		}
		if a.ChannelCount != b.ChannelCount {
			return a.ChannelCount > b.ChannelCount
		}
		if an, bn := strings.ToLower(a.Name), strings.ToLower(b.Name); an != bn {
			return an < bn
		}
		return a.RoomID < b.RoomID
	})
	return entries
}

func activeRooms(snap *publicsite.Snapshot) []*publicsite.Entry {
	if snap == nil || !snap.Available {
		return nil
	}
	entries := make([]*publicsite.Entry, 0, len(snap.Rooms))
	for _, room := range snap.Rooms {
		if room != nil {
			entries = append(entries, room)
		}
	}
	sort.SliceStable(entries, func(i, j int) bool {
		a, b := entries[i], entries[j]
		if a.MemberCount != b.MemberCount {
			return a.MemberCount > b.MemberCount
		}
		if a.ActivePeople != b.ActivePeople {
			return a.ActivePeople > b.ActivePeople
		}
		if an, bn := strings.ToLower(a.Name), strings.ToLower(b.Name); an != bn {
			return an < bn
		}
		return a.RoomID < b.RoomID
	})
	return entries
}

func topCommunities(spaces []*publicsite.Entry, limit int) []*publicsite.Entry {
	if limit <= 0 || len(spaces) == 0 {
		return nil
	}
	if len(spaces) < limit {
		limit = len(spaces)
	}
	return spaces[:limit]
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

func homeEmptyKey(state directoryState) string {
	switch state {
	case directoryDisabled:
		return "home.empty.disabled"
	case directoryUnavailable:
		return "home.empty.unavailable"
	default:
		return "home.empty.ready"
	}
}

func footerEmptyKey(state directoryState) string {
	if state == directoryReady {
		return "footer.noCommunities"
	}
	return "footer.communitiesUnavailable"
}
