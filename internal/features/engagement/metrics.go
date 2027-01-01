// SPDX-License-Identifier: GPL-3.0-or-later

// Package engagement implements disposable, history-derived community
// leaderboards. Scores are never persisted: Matrix history is scanned on
// demand, and live milestones are derived from the same history.
package engagement

import (
	"encoding/json"
	"html"
	"strings"
	"time"
	"unicode/utf8"

	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/framework"
)

const (
	MetricMessages          = "messages"
	MetricWords             = "words"
	MetricMedia             = "media"
	MetricReplies           = "replies"
	MetricReactionsGiven    = "reactions-given"
	MetricReactionsReceived = "reactions-received"
)

// MetricDef is one hardcoded leaderboard. Adding a scalar counter means adding
// a fact in score.go and an entry here; commands and history scanning need no
// changes.
type MetricDef struct {
	ID          string
	Label       string
	Description string
	Milestones  []int64
}

// Metrics is intentionally ordered: it controls help, personal-stat output
// and deterministic achievement ordering.
var Metrics = []MetricDef{
	{ID: MetricMessages, Label: "Messages", Description: "ordinary messages sent", Milestones: []int64{10, 50, 100, 250, 500, 1000, 2500, 5000, 10000}},
	{ID: MetricWords, Label: "Words", Description: "words written in messages", Milestones: []int64{100, 1000, 5000, 25000}},
	{ID: MetricMedia, Label: "Media shared", Description: "images, files, audio and video messages", Milestones: []int64{5, 25, 100, 500}},
	{ID: MetricReplies, Label: "Replies", Description: "messages sent as replies", Milestones: []int64{5, 25, 100, 500}},
	{ID: MetricReactionsGiven, Label: "Reactions given", Description: "current reactions added to others' messages", Milestones: []int64{10, 50, 100, 500}},
	{ID: MetricReactionsReceived, Label: "Reactions received", Description: "current reactions from others on your messages", Milestones: []int64{10, 50, 100, 500}},
}

var milestoneLines = []string{
	"Certified community legend. The confetti budget has been approved.",
	"That is a suspiciously impressive amount of enthusiasm. We approve.",
	"Somewhere, a very small trophy just asked for your autograph.",
	"Your keyboard called. It is proud, and only slightly tired.",
	"The leaderboard has noticed you. It is trying to look casual about it.",
	"Achievement unlocked: making the rest of us look like we are on a coffee break.",
}

func metricDef(id string) (MetricDef, bool) {
	for _, def := range Metrics {
		if def.ID == id {
			return def, true
		}
	}
	return MetricDef{}, false
}

func metricIDs() []string {
	out := make([]string, 0, len(Metrics))
	for _, def := range Metrics {
		out = append(out, def.ID)
	}
	return out
}

type scoreTable map[id.UserID]map[string]int64

func (s scoreTable) add(user id.UserID, metric string, delta int64) {
	if user == "" || delta == 0 {
		return
	}
	row := s[user]
	if row == nil {
		row = make(map[string]int64)
		s[user] = row
	}
	row[metric] += delta
}

func (s scoreTable) addTable(other scoreTable) {
	for user, row := range other {
		for metric, value := range row {
			s.add(user, metric, value)
		}
	}
}

func (s scoreTable) value(user id.UserID, metric string) int64 {
	return s[user][metric]
}

type messageFact struct {
	user   id.UserID
	metric map[string]int64
}

type timelineFacts struct {
	scores   scoreTable
	authors  map[id.EventID]id.UserID
	redacted map[id.EventID]bool
	seen     map[id.EventID]bool
}

// extractScores derives current counters from a room's timeline. The result
// exists only in memory for the duration of one request or milestone check.
func (f *Feature) extractScores(events []framework.TimelineEvent, since time.Time) scoreTable {
	return f.analyzeTimeline(events, since).scores
}

func (f *Feature) analyzeTimeline(events []framework.TimelineEvent, since time.Time) timelineFacts {
	facts := timelineFacts{
		scores: make(scoreTable), authors: make(map[id.EventID]id.UserID),
		redacted: make(map[id.EventID]bool), seen: make(map[id.EventID]bool),
	}
	reactions := make(map[id.EventID]reactionFact)
	for _, evt := range events {
		if evt.ID != "" {
			facts.seen[evt.ID] = true
		}
		if evt.Type != event.EventRedaction.Type {
			continue
		}
		var content struct {
			Redacts string `json:"redacts"`
		}
		if json.Unmarshal(evt.Content, &content) == nil && content.Redacts != "" {
			facts.redacted[id.EventID(content.Redacts)] = true
		}
	}
	for _, evt := range events {
		if !since.IsZero() && evt.Timestamp.Before(since) {
			continue
		}
		switch evt.Type {
		case event.EventMessage.Type:
			if evt.Redacted || facts.redacted[evt.ID] {
				continue
			}
			fact, ok := f.messageScores(evt)
			if !ok {
				continue
			}
			facts.authors[evt.ID] = fact.user
			for metric, delta := range fact.metric {
				facts.scores.add(fact.user, metric, delta)
			}
		case event.EventReaction.Type:
			if facts.redacted[evt.ID] {
				continue
			}
			reaction, ok := reactionFromEvent(evt)
			if ok {
				reactions[evt.ID] = reaction
			}
		}
	}
	for reactionID, reaction := range reactions {
		if facts.redacted[reactionID] || facts.redacted[reaction.target] {
			continue
		}
		author, ok := facts.authors[reaction.target]
		if !ok || author == reaction.user || author == "" {
			continue
		}
		facts.scores.add(reaction.user, MetricReactionsGiven, 1)
		facts.scores.add(author, MetricReactionsReceived, 1)
	}
	return facts
}

type reactionFact struct {
	user   id.UserID
	target id.EventID
}

func reactionFromEvent(evt framework.TimelineEvent) (reactionFact, bool) {
	if evt.Sender == "" {
		return reactionFact{}, false
	}
	var content struct {
		RelatesTo struct {
			RelType string `json:"rel_type"`
			EventID string `json:"event_id"`
			Key     string `json:"key"`
		} `json:"m.relates_to"`
	}
	if err := json.Unmarshal(evt.Content, &content); err != nil {
		return reactionFact{}, false
	}
	if content.RelatesTo.RelType != "m.annotation" || content.RelatesTo.EventID == "" || content.RelatesTo.Key == "" {
		return reactionFact{}, false
	}
	return reactionFact{user: evt.Sender, target: id.EventID(content.RelatesTo.EventID)}, true
}

// messageScores returns the counters contributed by one human-authored
// message. Commands, edits, bot/protected accounts and notices do not count.
func (f *Feature) messageScores(evt framework.TimelineEvent) (messageFact, bool) {
	if evt.Sender == "" || evt.Sender == f.host.UserID() || f.host.IsProtectedUser(evt.Sender) {
		return messageFact{}, false
	}
	var content struct {
		MsgType   string `json:"msgtype"`
		Body      string `json:"body"`
		Formatted string `json:"formatted_body"`
		RelatesTo struct {
			RelType   string `json:"rel_type"`
			InReplyTo *struct {
				EventID string `json:"event_id"`
			} `json:"m.in_reply_to"`
		} `json:"m.relates_to"`
	}
	if err := json.Unmarshal(evt.Content, &content); err != nil {
		return messageFact{}, false
	}
	switch content.MsgType {
	case "m.text", "m.image", "m.file", "m.audio", "m.video":
	default:
		return messageFact{}, false
	}
	if content.RelatesTo.RelType == "m.replace" {
		return messageFact{}, false
	}
	body := strings.TrimSpace(content.Body)
	if content.MsgType == "m.text" && (body == "" || strings.HasPrefix(strings.ToLower(body), "!butler") || f.host.IsCommandText(body)) {
		return messageFact{}, false
	}
	metrics := map[string]int64{MetricMessages: 1}
	if content.MsgType == "m.text" {
		if words := wordCount(body); words > 0 {
			metrics[MetricWords] = words
		}
	}
	if content.MsgType != "m.text" {
		metrics[MetricMedia] = 1
	}
	if content.RelatesTo.InReplyTo != nil && content.RelatesTo.InReplyTo.EventID != "" {
		metrics[MetricReplies] = 1
	}
	return messageFact{user: evt.Sender, metric: metrics}, true
}

func wordCount(body string) int64 {
	body = strings.TrimSpace(html.UnescapeString(body))
	if body == "" {
		return 0
	}
	fields := strings.Fields(body)
	if len(fields) > 500 {
		fields = fields[:500]
	}
	var words int64
	for _, word := range fields {
		if utf8.RuneCountInString(strings.Trim(word, " \t\r\n.,;:!?()[]{}<>\"'")) > 0 {
			words++
		}
	}
	return words
}

func displayName(host *framework.Host, roomID id.RoomID, userID id.UserID) string {
	if member, ok := host.Rooms().Member(roomID, userID); ok && strings.TrimSpace(member.DisplayName) != "" {
		return strings.TrimSpace(member.DisplayName)
	}
	value := strings.TrimPrefix(string(userID), "@")
	if local, _, ok := strings.Cut(value, ":"); ok && local != "" {
		return local
	}
	return "Community member"
}
