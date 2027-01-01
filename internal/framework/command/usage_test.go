// SPDX-License-Identifier: GPL-3.0-or-later

package command

import (
	"testing"

	"github.com/plauderparty/butler/internal/framework"
)

func TestConfirmationPreviewIsAConciseParameterizedQuestion(t *testing.T) {
	spec := framework.CommandSpec{
		Name:    "invite",
		Summary: "Invite members",
		Confirm: "invite {users} to {target}",
		Parameters: []framework.Parameter{
			{Name: "users", Summary: "users", Type: framework.ParameterList, Required: true},
			{Name: "reason", Summary: "reason", Type: framework.ParameterWord},
		},
	}
	args := framework.Arguments{
		"users":  "tier, bob",
		"reason": "hello\nworld",
	}
	if got, want := confirmationPreview(spec, args, "voice-Kalle"),
		"Invite tier, bob to voice-Kalle (reason: hello world)? Reply yes or no."; got != want {
		t.Fatalf("confirmation preview = %q, want %q", got, want)
	}
}

func TestConfirmationPreviewFallsBackToAShortQuestionWithArguments(t *testing.T) {
	spec := framework.CommandSpec{
		Name:    "run",
		Summary: "change one Space",
		Parameters: []framework.Parameter{
			{Name: "who", Summary: "user", Type: framework.ParameterUser},
		},
	}
	args := framework.Arguments{"who": "kalle"}
	if got, want := confirmationPreview(spec, args, "Space"),
		"Confirm change one Space for Space (who: kalle)? Reply yes or no."; got != want {
		t.Fatalf("confirmation preview = %q, want %q", got, want)
	}
}
