// SPDX-License-Identifier: GPL-3.0-or-later

package config

// Operation limits shared by environment validation and persisted settings.
const (
	MaxJoinRatePerSecond = 100

	MinSpaceMaxDepth = 1
	MaxSpaceMaxDepth = 64

	MinDirectoryRefreshSeconds = 5
	MaxDirectoryRefreshSeconds = 60
	MinDirectoryMaxEntries     = 1
	MaxDirectoryMaxEntries     = 10000

	MinAssistantMaxTokens        = 16
	MaxAssistantMaxTokens        = 512
	MinAssistantContextTokens    = 512
	MaxAssistantContextTokens    = 32768
	MinAssistantPromptTokens     = 128
	AssistantPromptReserveTokens = 64

	MinVoiceRoomsMaxInvites = 0
	MaxVoiceRoomsMaxInvites = 1000
)

func ValidJoinRate(v float64) bool {
	return v > 0 && v <= MaxJoinRatePerSecond
}

func ValidSpaceMaxDepth(v int) bool {
	return v >= MinSpaceMaxDepth && v <= MaxSpaceMaxDepth
}

const (
	MinRetentionHours = 1
	MaxRetentionHours = 24 * 365
)

func ValidRetentionHours(v int) bool {
	return v >= MinRetentionHours && v <= MaxRetentionHours
}

func ValidDirectoryRefreshSeconds(v int) bool {
	return v >= MinDirectoryRefreshSeconds && v <= MaxDirectoryRefreshSeconds
}

func ValidDirectoryStaleSeconds(stale, refresh int) bool {
	return stale >= refresh && stale <= MaxDirectoryRefreshSeconds
}

func ValidDirectoryMaxEntries(v int) bool {
	return v >= MinDirectoryMaxEntries && v <= MaxDirectoryMaxEntries
}

func ValidAssistantMaxTokens(v int) bool {
	return v >= MinAssistantMaxTokens && v <= MaxAssistantMaxTokens
}

func ValidAssistantContextTokens(v int) bool {
	return v >= MinAssistantContextTokens && v <= MaxAssistantContextTokens
}

func ValidVoiceRoomsMaxInvites(v int) bool {
	return v >= MinVoiceRoomsMaxInvites && v <= MaxVoiceRoomsMaxInvites
}
