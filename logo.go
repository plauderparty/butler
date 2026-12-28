// SPDX-License-Identifier: GPL-3.0-or-later

package main

import _ "embed"

// logoJPEG is the bot profile image shipped with this release. Changing the
// file changes the binary's content digest, which triggers an avatar upload
// after the new release starts.
//
//go:embed logo.jpg
var logoJPEG []byte
