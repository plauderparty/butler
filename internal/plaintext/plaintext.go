// SPDX-License-Identifier: GPL-3.0-or-later

// Package plaintext normalizes untrusted plain text before it is stored,
// bounded or sent to a model.
package plaintext

import (
	"strings"
	"unicode"
)

// Collapse replaces every whitespace run with one space and removes control
// characters.
func Collapse(text string) string {
	text = strings.Map(func(r rune) rune {
		switch {
		case unicode.IsSpace(r):
			return ' '
		case unicode.IsControl(r) || unicode.Is(unicode.Cf, r):
			return -1
		default:
			return r
		}
	}, text)
	return strings.Join(strings.Fields(text), " ")
}

// Truncate bounds text to at most limit runes.
func Truncate(text string, limit int) string {
	runes := []rune(text)
	if limit <= 0 {
		return ""
	}
	if len(runes) <= limit {
		return text
	}
	return string(runes[:limit])
}

// Normalize collapses whitespace/control characters and truncates to limit.
func Normalize(text string, limit int) string {
	return strings.TrimSpace(Truncate(Collapse(text), limit))
}
