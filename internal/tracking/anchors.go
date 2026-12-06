package tracking

import (
	"strings"
	"unicode/utf8"

	"golang.org/x/net/html"
)

const (
	// FrameAttribute marks the theme's frame (skynotify-frontend
	// emails/theme.tsx, hub ticket skynotify-frontend-rewrite 20): a mail
	// that carries it has every link of the theme marked
	// data-skynotify-notrack, so every link it has left to count is the
	// mail's own.
	FrameAttribute = "data-skynotify-frame"
	// LinkRoleAttribute set to "system" marks a link the theme adds on
	// purpose and wants counted on its own (a "view in the browser"): its
	// role is system, never one of the mail's buttons. Nothing sets it yet.
	LinkRoleAttribute = "data-skynotify-link"
	// MaxLabelLength is the longest label kept, in characters.
	MaxLabelLength = 200
)

// A link's role (mail_task_links.role).
const (
	// RoleContent is a link of the mail itself: a button, a link in its text.
	RoleContent = "content"
	// RoleSystem is a link the theme adds and marks data-skynotify-link="system".
	RoleSystem = "system"
)

// Where a link's label comes from (mail_task_links.label_source).
const (
	LabelText = "text"
	LabelAlt  = "alt"
	// LabelNone is an image link without alt text.
	LabelNone = "none"
	// LabelPersonal is a text that differs between recipients, or one no
	// mail but the recipient's own tells: not kept.
	LabelPersonal = "personal"
)

// LinkKey is one link of a mail: its address and which of the address's
// anchors it is (N, from 0), in the mail's order. Two buttons to one address
// are two links. N is -1 for a link of a send from before links were told
// apart: every anchor to the address is that link.
type LinkKey struct {
	Href string
	N    int
}

// Anchor is one <a> a click may be counted on.
type Anchor struct {
	Key LinkKey
	// Label is the anchor's text, its blanks collapsed, at most
	// MaxLabelLength characters; else the alt text of its first image that
	// has one; else "". LabelSource says which: text, alt or none.
	Label       string
	LabelSource string
	// System: marked data-skynotify-link="system".
	System bool
}

// SendLink is a link of a send a click is counted on, named.
type SendLink struct {
	Key LinkKey
	// Label is nil when LabelSource is none or personal.
	Label       *string
	LabelSource string
	// Role is content or system, or "" when the send's links cannot be told
	// apart from the theme's (sendRole).
	Role string
}

// Anchors are body's <a> tags a click may be counted on, in order, each with
// its key and label: an <a> marked data-skynotify-notrack is left out, and
// so is every address Trackable refuses (as Links reads them). An address's
// anchors are counted in the same way Decorate counts them.
func Anchors(body, baseURL string) []Anchor {
	var out []Anchor
	for _, a := range readAnchors(body) {
		if Trackable(a.Key.Href, baseURL) {
			out = append(out, a)
		}
	}
	return out
}

// readAnchors is every <a> with a non-empty href not marked
// data-skynotify-notrack, keyed, named, whatever its address. What an
// element marked aria-hidden="true" holds (the theme's arrow before a
// button's text) is no part of a label.
func readAnchors(body string) []Anchor {
	var out []Anchor
	seen := map[string]int{}
	open := -1
	var text strings.Builder
	alt := ""
	// The element marked aria-hidden inside the open anchor, and how many of
	// its name are open.
	hidden, hiddenOpen := "", 0
	finish := func() {
		if open < 0 {
			return
		}
		label := strings.Join(strings.Fields(text.String()), " ")
		source := LabelText
		if label == "" {
			label, source = strings.Join(strings.Fields(alt), " "), LabelAlt
		}
		if label == "" {
			source = LabelNone
		}
		if utf8.RuneCountInString(label) > MaxLabelLength {
			label = strings.TrimSpace(string([]rune(label)[:MaxLabelLength]))
		}
		out[open].Label, out[open].LabelSource = label, source
		open, alt, hidden, hiddenOpen = -1, "", "", 0
		text.Reset()
	}
	z := html.NewTokenizer(strings.NewReader(body))
	for {
		tt := z.Next()
		switch tt {
		case html.ErrorToken:
			finish()
			return out
		case html.TextToken:
			if open >= 0 && hidden == "" {
				text.Write(z.Text())
			}
		case html.EndTagToken:
			name, _ := z.TagName()
			switch {
			case string(name) == "a":
				finish()
			case hidden != "" && string(name) == hidden:
				if hiddenOpen--; hiddenOpen == 0 {
					hidden = ""
				}
			case open >= 0 && breaksWords[string(name)]:
				text.WriteByte(' ')
			}
		case html.StartTagToken, html.SelfClosingTagToken:
			rawName, hasAttr := z.TagName()
			name := string(rawName)
			attrs := map[string]string{}
			for more := hasAttr; more; {
				var key, value []byte
				key, value, more = z.TagAttr()
				if _, dup := attrs[string(key)]; !dup {
					attrs[string(key)] = string(value)
				}
			}
			if name == "a" {
				finish()
				href := strings.TrimSpace(attrs["href"])
				if _, notrack := attrs[NoTrackAttribute]; notrack || href == "" {
					continue
				}
				n := seen[href]
				seen[href] = n + 1
				system := strings.EqualFold(strings.TrimSpace(attrs[LinkRoleAttribute]), RoleSystem)
				out = append(out, Anchor{Key: LinkKey{Href: href, N: n}, LabelSource: LabelNone, System: system})
				if tt == html.StartTagToken {
					open = len(out) - 1
				}
				continue
			}
			if open < 0 {
				continue
			}
			if breaksWords[name] {
				text.WriteByte(' ')
			}
			if hidden != "" {
				if name == hidden && tt == html.StartTagToken {
					hiddenOpen++
				}
				continue
			}
			if strings.EqualFold(strings.TrimSpace(attrs["aria-hidden"]), "true") {
				if tt == html.StartTagToken && !voidElement[name] {
					hidden, hiddenOpen = name, 1
				}
				continue
			}
			if name == "img" && alt == "" {
				alt = attrs["alt"]
			}
		}
	}
}

// breaksWords are the elements a browser shows apart from the text around
// them: a label reads "Kayıt ol", not "Kayıtol", for Kayıt<br>ol.
var breaksWords = map[string]bool{"br": true, "p": true, "div": true, "li": true, "ul": true, "ol": true, "tr": true,
	"td": true, "th": true, "table": true, "h1": true, "h2": true, "h3": true, "h4": true, "h5": true, "h6": true,
	"blockquote": true, "pre": true, "hr": true, "section": true, "center": true}

// voidElement are the elements that have no end tag.
var voidElement = map[string]bool{"area": true, "base": true, "br": true, "col": true, "embed": true, "hr": true,
	"img": true, "input": true, "link": true, "meta": true, "source": true, "track": true, "wbr": true}

// sendRole is the role of every link a send counts, read from its mail:
//
//   - the theme's frame mark (FrameAttribute): the theme's links are marked
//     not to be counted, so every link counted is the mail's own, content
//     (or system, one the theme marks so);
//   - no theme at all (an operator's HTML template without it): every link
//     is the author's, content;
//   - the theme without its frame mark (a template saved before the theme
//     marked its links: an operator's JSX or Visual template, a seed not
//     run again): its links cannot be told from the theme's, and the role is
//     "" (none). The screen shows none of them; nothing guesses system.
func sendRole(body string) string {
	framed, themed := Frame(body)
	if themed && !framed {
		return ""
	}
	return RoleContent
}

// Frame reports whether body carries the theme's frame mark
// (FrameAttribute), and whether it carries the theme at all: the
// signature every mail of skynotify-frontend's theme has had, an element
// marked data-skip-in-text (the brand's header table, the inbox preview)
// and a footer link of class t-muted (KVKK, report, the credit line).
func Frame(body string) (framed, themed bool) {
	skip, muted := false, false
	z := html.NewTokenizer(strings.NewReader(body))
	for {
		tt := z.Next()
		if tt == html.ErrorToken {
			return framed, skip && muted
		}
		if tt != html.StartTagToken && tt != html.SelfClosingTagToken {
			continue
		}
		name, hasAttr := z.TagName()
		if !hasAttr {
			continue
		}
		anchor := string(name) == "a"
		for more := true; more; {
			var key, value []byte
			key, value, more = z.TagAttr()
			switch string(key) {
			case FrameAttribute:
				framed = true
			case "data-skip-in-text":
				skip = true
			case "class":
				if anchor && hasClass(string(value), "t-muted") {
					muted = true
				}
			}
		}
	}
}

func hasClass(classes, class string) bool {
	for _, c := range strings.Fields(classes) {
		if c == class {
			return true
		}
	}
	return false
}
