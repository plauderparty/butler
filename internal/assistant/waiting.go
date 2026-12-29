// SPDX-License-Identifier: GPL-3.0-or-later

package assistant

import (
	"crypto/rand"
	"math/big"
)

// Waiting messages are cosmetic, fixed, and independent of the user's prompt
// and the model. They are sent as silent notices and replaced by the first real
// response.
var waitingMessages = [...]string{
	"The butler is thinking…",
	"Consulting the archives…",
	"One moment, please…",
	"<waiting for a reply>",
}

func waitingText() string {
	n, err := rand.Int(rand.Reader, big.NewInt(int64(len(waitingMessages))))
	if err != nil {
		return waitingMessages[0]
	}
	return waitingMessages[n.Int64()]
}
