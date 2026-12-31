// SPDX-License-Identifier: GPL-3.0-or-later

package automod

import (
	"unicode"
)

// emojiStats counts rendered emoji units and other visible characters. Joined
// sequences, skin-tone variants, flags and keycaps each count as one emoji;
// variation selectors, modifiers and joiners are not counted separately.
func emojiStats(value string) (emoji, other int) {
	runes := []rune(value)
	for i := 0; i < len(runes); {
		r := runes[i]
		if unicode.IsSpace(r) || unicode.IsControl(r) || unicode.Is(unicode.Cf, r) ||
			unicode.Is(unicode.Mn, r) || unicode.Is(unicode.Me, r) {
			i++
			continue
		}
		if isRegionalIndicator(r) {
			emoji++
			i++
			if i < len(runes) && isRegionalIndicator(runes[i]) {
				i++
			}
			continue
		}
		if isKeycapBase(r) {
			j := i + 1
			if j < len(runes) && runes[j] == 0xFE0F {
				j++
			}
			if j < len(runes) && runes[j] == 0x20E3 {
				emoji++
				i = j + 1
				continue
			}
		}
		if isEmojiBase(r) {
			emoji++
			i++
			i = consumeEmojiModifiers(runes, i)
			for i < len(runes) && runes[i] == 0x200D {
				next := i + 1
				if next >= len(runes) || !isEmojiBase(runes[next]) {
					i = next
					break
				}
				i = consumeEmojiModifiers(runes, next+1)
			}
			continue
		}
		if unicode.IsPunct(r) {
			i++
			continue
		}
		other++
		i++
	}
	return emoji, other
}

func consumeEmojiModifiers(runes []rune, i int) int {
	for i < len(runes) {
		r := runes[i]
		if r == 0xFE0F || r == 0xFE0E || (r >= 0x1F3FB && r <= 0x1F3FF) ||
			(r >= 0xE0020 && r <= 0xE007F) {
			i++
			continue
		}
		break
	}
	return i
}

func isKeycapBase(r rune) bool {
	return (r >= '0' && r <= '9') || r == '#' || r == '*'
}

func isRegionalIndicator(r rune) bool { return r >= 0x1F1E6 && r <= 0x1F1FF }

// isEmojiBase is intentionally conservative for text-default symbols. It
// covers pictographs, dingbats, transport/map symbols and the common
// text-presentation emoji so messages do not need a full Unicode emoji table
// downloaded at build time.
func isEmojiBase(r rune) bool {
	switch {
	case r == 0x00A9 || r == 0x00AE || r == 0x203C || r == 0x2049 ||
		r == 0x2122 || r == 0x2139 || r == 0x24C2 || r == 0x3030 ||
		r == 0x303D || r == 0x3297 || r == 0x3299:
		return true
	case r >= 0x2190 && r <= 0x21FF: // arrows; most are emoji only with VS16
		return false
	case r >= 0x2300 && r <= 0x23FF:
		return true
	case r >= 0x25AA && r <= 0x25FE:
		return true
	case r >= 0x2600 && r <= 0x27BF:
		return true
	case r >= 0x2934 && r <= 0x2935:
		return true
	case r >= 0x2B00 && r <= 0x2BFF:
		return true
	case r >= 0x1F000 && r <= 0x1FAFF:
		return true
	default:
		return false
	}
}
