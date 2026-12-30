// SPDX-License-Identifier: GPL-3.0-or-later

package reminder

import (
	"crypto/rand"
	"math/big"
)

// funnyLines are fixed application copy selected when a reminder is created.
// Delivery never calls a model, so these cannot fail because inference is
// unavailable or produce inconsistent text.
var funnyLines = []string{
	"Time's up!",
	"Ding ding ding — your reminder is done!",
	"That's the reminder!",
	"Your reminder has finished. You may now panic gracefully.",
	"Beep boop, time is up!",
	"The clock has spoken.",
	"Reminder complete — no snooze button included.",
	"All done counting!",
}

func randomIndex(n int) int {
	if n <= 1 {
		return 0
	}
	value, err := rand.Int(rand.Reader, big.NewInt(int64(n)))
	if err != nil {
		return 0
	}
	return int(value.Int64())
}

func (f *Feature) funnyLine() string {
	if len(funnyLines) == 0 {
		return "Time's up!"
	}
	index := f.pick(len(funnyLines))
	if index < 0 || index >= len(funnyLines) {
		index = 0
	}
	return funnyLines[index]
}
