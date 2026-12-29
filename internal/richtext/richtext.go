// SPDX-License-Identifier: GPL-3.0-or-later

// Package richtext expands Matrix mentions and links in formatted message
// bodies into canonical Matrix identifiers for command parsing.
package richtext

import (
	"strings"

	"golang.org/x/net/html"
	"maunium.net/go/mautrix/event"

	"github.com/plauderparty/butler/internal/matrixid"
)

// HTMLFormat is the Matrix m.room.message format value for HTML bodies.
const HTMLFormat = string(event.FormatHTML)

// Text returns the effective text of a Matrix message body. When a formatted
// HTML body contains links to Matrix rooms, aliases or users, their visible
// labels are replaced by the exact identifiers from the link targets. Without
// such links the original plain-text body is returned unchanged.
func Text(body, format, formattedBody string) string {
	return text(body, format, formattedBody, "")
}

// TextWithoutUser returns effective text with the HTML mention link for one
// user removed. It is used for assistant input so addressing Butler does not
// count toward the chat length limit. A plain-text message is returned
// unchanged here; callers can remove an explicitly typed MXID token.
func TextWithoutUser(body, format, formattedBody string, userID string) string {
	if userID == "" {
		return Text(body, format, formattedBody)
	}
	return text(body, format, formattedBody, userID)
}

func text(body, format, formattedBody, skipUser string) string {
	if body == "" || format != HTMLFormat || strings.TrimSpace(formattedBody) == "" {
		return body
	}
	nodes, err := html.ParseFragment(strings.NewReader(formattedBody), nil)
	if err != nil {
		return body
	}
	r := renderer{skipUser: skipUser}
	r.renderNodes(nodes)
	if !r.expanded && !r.removedUser {
		return body
	}
	text := strings.TrimSpace(r.buf.String())
	if text == "" {
		if r.removedUser {
			return ""
		}
		return body
	}
	return text
}

type renderer struct {
	buf         strings.Builder
	expanded    bool
	removedUser bool
	skipUser    string
	last        byte
}

func (r *renderer) write(s string) {
	if s == "" {
		return
	}
	r.buf.WriteString(s)
	r.last = s[len(s)-1]
}

func (r *renderer) newline() {
	if r.buf.Len() > 0 && r.last != '\n' {
		r.write("\n")
	}
}

func (r *renderer) renderNodes(nodes []*html.Node) {
	for _, n := range nodes {
		r.renderNode(n)
	}
}

func (r *renderer) renderChildren(n *html.Node) {
	for child := n.FirstChild; child != nil; child = child.NextSibling {
		r.renderNode(child)
	}
}

func (r *renderer) renderNode(n *html.Node) {
	switch n.Type {
	case html.TextNode:
		r.write(n.Data)
	case html.ElementNode:
		tag := strings.ToLower(n.Data)
		switch tag {
		case "mx-reply", "script", "style", "template":
			return
		case "br":
			r.write("\n")
			return
		case "a":
			if target, ok := linkTarget(n); ok {
				if r.skipUser != "" && target == r.skipUser {
					r.removedUser = true
					return
				}
				r.expanded = true
				r.write(target)
				return
			}
		}
		block := isBlockElement(tag)
		if block {
			r.newline()
		}
		r.renderChildren(n)
		if block {
			r.newline()
		}
	default:
		r.renderChildren(n)
	}
}

func linkTarget(n *html.Node) (string, bool) {
	for _, attr := range n.Attr {
		if strings.EqualFold(attr.Key, "href") {
			return matrixid.FromLink(attr.Val)
		}
	}
	return "", false
}

func isBlockElement(tag string) bool {
	switch tag {
	case "address", "article", "aside", "blockquote", "dd", "div", "dl", "dt",
		"fieldset", "figcaption", "figure", "footer", "form", "h1", "h2", "h3",
		"h4", "h5", "h6", "header", "hr", "li", "main", "nav", "ol", "p", "pre",
		"section", "table", "tbody", "td", "tfoot", "th", "thead", "tr", "ul":
		return true
	default:
		return false
	}
}
