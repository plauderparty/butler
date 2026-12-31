// SPDX-License-Identifier: GPL-3.0-or-later

package automod

import (
	"hash/fnv"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode"

	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"

	"maunium.net/go/mautrix/id"
)

type violationKind string

const (
	violationDuplicate violationKind = "duplicate"
	violationEmoji     violationKind = "emoji"
	violationUpload    violationKind = "upload"
)

// recentMessage is one disposable observation held in a bounded in-memory
// window. It is never written to PocketBase.
type recentMessage struct {
	Key        string
	EventIDs   []id.EventID
	Room       id.RoomID
	At         time.Time
	Norm       string
	Shingles   []uint64
	Emoji      int
	Other      int
	MediaSize  int64
	MediaCount int
}

func (m recentMessage) runeCount() int { return len([]rune(m.Norm)) }

type violationGroup struct {
	Kind     violationKind
	Messages []recentMessage
}

// violation is a snapshot of all groups triggered by one new observation.
// Every group is independently rechecked after live admin/owner exemptions
// are applied, so a cached role can never cause an exempt message to trigger
// an action on its own.
type violation struct {
	Groups []violationGroup
}

func (v violation) empty() bool { return len(v.Groups) == 0 }

func (v violation) rooms() []id.RoomID {
	seen := make(map[id.RoomID]struct{})
	out := make([]id.RoomID, 0, 4)
	for _, group := range v.Groups {
		for _, message := range group.Messages {
			if _, ok := seen[message.Room]; ok {
				continue
			}
			seen[message.Room] = struct{}{}
			out = append(out, message.Room)
		}
	}
	return out
}

// filterRooms keeps only messages from rooms where enforcement is allowed and
// drops groups that no longer cross their policy threshold.
func filterViolation(v violation, allowed func(id.RoomID) bool, policy Policy) violation {
	var out violation
	for _, group := range v.Groups {
		filtered := violationGroup{Kind: group.Kind}
		for _, message := range group.Messages {
			if allowed(message.Room) {
				filtered.Messages = append(filtered.Messages, message)
			}
		}
		if len(filtered.Messages) > 0 && groupTriggered(filtered, policy) {
			out.Groups = append(out.Groups, filtered)
		}
	}
	return out
}

func groupTriggered(group violationGroup, policy Policy) bool {
	switch group.Kind {
	case violationDuplicate:
		if len(group.Messages) == 0 {
			return false
		}
		perRoom := make(map[id.RoomID]int)
		for _, message := range group.Messages {
			perRoom[message.Room]++
		}
		maxInRoom := 0
		for _, count := range perRoom {
			if count > maxInRoom {
				maxInRoom = count
			}
		}
		return maxInRoom >= policy.DuplicateMessages || len(perRoom) >= policy.DuplicateRooms
	case violationEmoji:
		if len(group.Messages) >= policy.EmojiBurstMessages {
			return true
		}
		for _, message := range group.Messages {
			if isExtremeEmoji(message, policy) {
				return true
			}
		}
		return false
	case violationUpload:
		if len(group.Messages) >= policy.UploadCount {
			return true
		}
		rooms := make(map[id.RoomID]struct{})
		var total int64
		for _, message := range group.Messages {
			rooms[message.Room] = struct{}{}
			if message.MediaSize > 0 {
				total += message.MediaSize
			}
		}
		return len(rooms) >= policy.UploadRooms ||
			(total >= policy.UploadBytes && len(group.Messages) >= policy.UploadBytesCount)
	default:
		return false
	}
}

func isEmojiHeavy(message recentMessage, policy Policy) bool {
	if message.Emoji < policy.EmojiHeavyCount || message.Emoji == 0 {
		return false
	}
	total := message.Emoji + message.Other
	return total > 0 && float64(message.Emoji)/float64(total) >= 0.5
}

func isExtremeEmoji(message recentMessage, policy Policy) bool {
	if message.Emoji < policy.EmojiExtremeCount || message.Emoji == 0 {
		return false
	}
	total := message.Emoji + message.Other
	return total > 0 && float64(message.Emoji)/float64(total) >= 0.6
}

// detectViolation inspects a user's bounded window after current was added.
// Only groups containing the current message can trigger.
func detectViolation(messages []recentMessage, current recentMessage, policy Policy, now time.Time) violation {
	var out violation

	if current.Norm != "" && current.runeCount() >= policy.MinDuplicateRunes {
		var group violationGroup
		group.Kind = violationDuplicate
		for _, candidate := range messages {
			if candidate.Norm == "" || candidate.runeCount() < policy.MinDuplicateRunes {
				continue
			}
			if now.Sub(candidate.At) > policy.DuplicateWindow {
				continue
			}
			if similarMessages(current, candidate, policy.NearDuplicateSimilarity) {
				group.Messages = append(group.Messages, candidate)
			}
		}
		if cursorInGroup(group, current.Key) && groupTriggered(group, policy) {
			out.Groups = append(out.Groups, group)
		}
	}

	if isEmojiHeavy(current, policy) {
		var group violationGroup
		group.Kind = violationEmoji
		for _, candidate := range messages {
			if now.Sub(candidate.At) > policy.EmojiWindow {
				continue
			}
			if isEmojiHeavy(candidate, policy) {
				group.Messages = append(group.Messages, candidate)
			}
		}
		if cursorInGroup(group, current.Key) && groupTriggered(group, policy) {
			out.Groups = append(out.Groups, group)
		}
	}

	if current.MediaCount > 0 {
		var group violationGroup
		group.Kind = violationUpload
		for _, candidate := range messages {
			if candidate.MediaCount == 0 || now.Sub(candidate.At) > policy.UploadWindow {
				continue
			}
			group.Messages = append(group.Messages, candidate)
		}
		if cursorInGroup(group, current.Key) && groupTriggered(group, policy) {
			out.Groups = append(out.Groups, group)
		}
	}
	return out
}

func cursorInGroup(group violationGroup, key string) bool {
	for _, message := range group.Messages {
		if message.Key == key {
			return true
		}
	}
	return false
}

func similarMessages(a, b recentMessage, threshold float64) bool {
	if a.Norm == b.Norm {
		return true
	}
	if len(a.Shingles) == 0 || len(b.Shingles) == 0 {
		return false
	}
	i, j, shared := 0, 0, 0
	for i < len(a.Shingles) && j < len(b.Shingles) {
		switch {
		case a.Shingles[i] < b.Shingles[j]:
			i++
		case a.Shingles[i] > b.Shingles[j]:
			j++
		default:
			shared++
			i++
			j++
		}
	}
	union := len(a.Shingles) + len(b.Shingles) - shared
	return union > 0 && float64(shared)/float64(union) >= threshold
}

var matrixUserIDPattern = regexp.MustCompile(`@[A-Za-z0-9._=/\-]+:[A-Za-z0-9.\-]+`)

// normalizeBody prepares a message for duplicate comparison without retaining
// it beyond the in-memory window. User IDs become a stable placeholder so
// addressing different people does not defeat duplicate detection.
func normalizeBody(value string) (string, []uint64) {
	value = norm.NFKC.String(value)
	value = cases.Fold().String(value)
	value = matrixUserIDPattern.ReplaceAllString(value, "@user")
	var b strings.Builder
	b.Grow(len(value))
	lastSpace := false
	for _, r := range value {
		if unicode.IsSpace(r) {
			if !lastSpace && b.Len() > 0 {
				b.WriteByte(' ')
				lastSpace = true
			}
			continue
		}
		if r == '\u200b' || r == '\u200c' || r == '\u200d' || r == '\u2060' || r == '\ufeff' {
			if !lastSpace && b.Len() > 0 {
				b.WriteByte(' ')
				lastSpace = true
			}
			continue
		}
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || unicode.Is(unicode.Mn, r) {
			continue
		}
		b.WriteRune(r)
		lastSpace = false
	}
	normalized := strings.TrimSpace(b.String())
	runes := []rune(normalized)
	if len(runes) > 512 {
		normalized = string(runes[:512])
		runes = []rune(normalized)
	}
	return normalized, shingles(runes)
}

func shingles(runes []rune) []uint64 {
	compact := make([]rune, 0, len(runes))
	for _, r := range runes {
		if r != ' ' {
			compact = append(compact, r)
		}
	}
	if len(compact) < 3 {
		return nil
	}
	out := make([]uint64, 0, len(compact)-2)
	for i := 0; i+3 <= len(compact); i++ {
		hash := fnv.New64a()
		_, _ = hash.Write([]byte(string(compact[i : i+3])))
		out = append(out, hash.Sum64())
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	unique := out[:1]
	for _, value := range out[1:] {
		if value != unique[len(unique)-1] {
			unique = append(unique, value)
		}
	}
	return unique
}
