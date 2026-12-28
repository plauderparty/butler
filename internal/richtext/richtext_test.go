// SPDX-License-Identifier: GPL-3.0-or-later

package richtext

import "testing"

func TestTextExpandsMatrixLinks(t *testing.T) {
	cases := []struct {
		name          string
		body          string
		format        string
		formattedBody string
		want          string
	}{
		{
			name:          "sable room alias mention",
			body:          "!butler bot-follow enable --space #Kandru.Network",
			format:        HTMLFormat,
			formattedBody: `!butler bot-follow enable --space <a href="matrix:r/kandru:plauder.party">#Kandru.Network</a>`,
			want:          "!butler bot-follow enable --space #kandru:plauder.party",
		},
		{
			name:          "matrix.to encoded room alias",
			body:          "!butler bot-follow enable --space #Kandru.Network",
			format:        HTMLFormat,
			formattedBody: `<a href="https://matrix.to/#/%23kandru%3Aplauder.party">#Kandru.Network</a>`,
			want:          "#kandru:plauder.party",
		},
		{
			name:          "room ID link with spaces in label",
			body:          "!butler bot-follow enable --space #My Space",
			format:        HTMLFormat,
			formattedBody: `<p>!butler bot-follow enable --space <a href="matrix:roomid/room:example.org?via=example.org">#My Space</a></p>`,
			want:          "!butler bot-follow enable --space !room:example.org",
		},
		{
			name:          "user mention",
			body:          "!butler member-follow Kalle",
			format:        HTMLFormat,
			formattedBody: `!butler member-follow <a href="matrix:u/kalle:plauder.party">Kalle</a>`,
			want:          "!butler member-follow @kalle:plauder.party",
		},
		{
			name:          "multiple links",
			body:          "!butler run #One Kalle",
			format:        HTMLFormat,
			formattedBody: `<a href="matrix:r/one:example.org">#One</a> <a href="matrix:u/kalle:example.org">Kalle</a>`,
			want:          "#one:example.org @kalle:example.org",
		},
		{
			name:          "mx-reply fallback is ignored",
			body:          "reply",
			format:        HTMLFormat,
			formattedBody: `<mx-reply><blockquote><a href="matrix:r/old:example.org">#Old</a></blockquote></mx-reply><p>!butler bot-follow enable --space <a href="matrix:r/new:example.org">#New</a></p>`,
			want:          "!butler bot-follow enable --space #new:example.org",
		},
		{
			name:          "html entities in label",
			body:          "!butler run #A&B",
			format:        HTMLFormat,
			formattedBody: `<a href="matrix:r/a-b:example.org">#A&amp;B</a>`,
			want:          "#a-b:example.org",
		},
		{
			name:          "no matrix links keeps body",
			body:          "!butler help",
			format:        HTMLFormat,
			formattedBody: `<b>!butler help</b>`,
			want:          "!butler help",
		},
		{
			name:          "wrong format keeps body",
			body:          "!butler run #Label",
			format:        "org.example.markdown",
			formattedBody: `<a href="matrix:r/target:example.org">#Label</a>`,
			want:          "!butler run #Label",
		},
		{
			name:          "invalid matrix link keeps body",
			body:          "!butler run #Label",
			format:        HTMLFormat,
			formattedBody: `<a href="matrix:r/target">#Label</a>`,
			want:          "!butler run #Label",
		},
		{
			name:          "plain body without formatted body",
			body:          "!butler help",
			format:        HTMLFormat,
			formattedBody: "",
			want:          "!butler help",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := Text(tc.body, tc.format, tc.formattedBody); got != tc.want {
				t.Fatalf("Text() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestTextSkipsScriptAndStyleContent(t *testing.T) {
	body := "!butler run #Label"
	formatted := `<style>.x{}</style><script>alert(1)</script><p>!butler run <a href="matrix:r/target:example.org">#Label</a></p>`
	want := "!butler run #target:example.org"
	if got := Text(body, HTMLFormat, formatted); got != want {
		t.Fatalf("Text() = %q, want %q", got, want)
	}
}
