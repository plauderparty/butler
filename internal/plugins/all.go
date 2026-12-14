// SPDX-License-Identifier: GPL-3.0-or-later

// Package plugins is the compile-time plugin list. Add a plugin by importing
// its package and appending its constructor here; internal/app calls All().
package plugins

import (
	"github.com/plauderparty/butler/internal/plugin"
	"github.com/plauderparty/butler/plugins/voicedirectory"
)

// All returns every compiled-in plugin.
func All() []plugin.Plugin {
	return []plugin.Plugin{
		voicedirectory.New(),
	}
}
