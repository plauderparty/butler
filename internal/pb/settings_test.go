// SPDX-License-Identifier: GPL-3.0-or-later

package pb

import (
	"testing"

	"github.com/plauderparty/butler/internal/config"
)

func TestDefaultSettingsDirectoryOff(t *testing.T) {
	s := DefaultSettings(config.Defaults())
	if s.DirectoryEnabled {
		t.Fatal("directory must default to off")
	}
}
