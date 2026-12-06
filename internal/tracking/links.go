package tracking

import (
	"net/url"
	"regexp"
	"strings"

	"golang.org/x/net/html"
)

const (
	// MaxLinkLength is the longest address a click is counted on.
	MaxLinkLength = 2048
	// MaxLinksPerSend is how many of a send's links, the first ones, a click
	// is counted on: a bound on mail_task_links per send.
	MaxLinksPerSend = 100
	// NoTrackAttribute marks an <a> a template does not want counted.
	NoTrackAttribute = "data-skynotify-notrack"
)

// Links are the addresses of body's <a> tags a click may be counted on, in
// the order they first appear, each once, as a browser reads them: entities
// decoded, blanks around trimmed. An <a> marked data-skynotify-notrack is left
// out, and so is every address Trackable refuses. Nothing outside an <a>
// (stylesheets, images, text, conditional comments) is a link.
func Links(body, baseURL string) []string {
	var links []string
	seen := map[string]bool{}
	z := html.NewTokenizer(strings.NewReader(body))
	for {
		tt := z.Next()
		if tt == html.ErrorToken {
			return links
		}
		if tt != html.StartTagToken && tt != html.SelfClosingTagToken {
			continue
		}
		name, hasAttr := z.TagName()
		if string(name) != "a" || !hasAttr {
			continue
		}
		href, notrack := anchorAttributes(z)
		if notrack || href == "" || seen[href] || !Trackable(href, baseURL) {
			continue
		}
		seen[href] = true
		links = append(links, href)
	}
}

// anchorAttributes reads the current <a>'s first href, trimmed, and whether
// it is marked data-skynotify-notrack.
func anchorAttributes(z *html.Tokenizer) (href string, notrack bool) {
	found := false
	for more := true; more; {
		var key, value []byte
		key, value, more = z.TagAttr()
		switch string(key) {
		case NoTrackAttribute:
			notrack = true
		case "href":
			if !found {
				href, found = strings.TrimSpace(string(value)), true
			}
		}
	}
	return href, notrack
}

// CommonLinks are the links every one of a send's mails has, in the order
// the first mail has them, at most MaxLinksPerSend, each named (SendLink): a
// link a variable made personal differs between recipients and is never
// counted. A link is one <a>: two anchors to the same address are two links,
// told apart by which of the address's anchors each is (LinkKey). When an
// address has fewer anchors in some mail than in the first (a conditional
// block), only the anchors every mail has are counted; the others go to
// their address as they are. templateHTML names the links of a send with one
// mail (nameLinks).
func CommonLinks(bodies []string, templateHTML, baseURL string) []SendLink {
	return commonLinks(bodies, templateHTML, baseURL, nil)
}

// LiteralLinks are the addresses of the <a> tags a template's HTML writes
// out as they are: an href no template action ({{…}}) is part of, which
// every mail of the template carries the same, whatever its variables. An
// <a> marked data-skynotify-notrack is left out, and so is every address
// Trackable refuses. A link a variable fills or changes — a password reset,
// an e-mail verification or a login link, any address with a variable in
// it — is never among them, so it can never carry a secret to /t/. The
// HTML is read as the tokenizer reads a mail: an href it cannot tell apart
// from an action is no literal link.
func LiteralLinks(templateHTML, baseURL string) []string {
	var links []string
	for _, link := range Links(templateHTML, baseURL) {
		if !strings.Contains(link, "{{") {
			links = append(links, link)
		}
	}
	return links
}

// CommonLiteralLinks are CommonLinks kept to the addresses of the template's
// LiteralLinks: the links of a service's mail a click is counted on (Yusuf,
// 2026-10-21). A single mail has no other mail to tell a personal link by,
// so only what the template writes itself is counted; a link a variable
// made, secret or not, goes to its address as it is.
func CommonLiteralLinks(bodies []string, templateHTML, baseURL string) []SendLink {
	literal := map[string]bool{}
	for _, link := range LiteralLinks(templateHTML, baseURL) {
		literal[link] = true
	}
	return commonLinks(bodies, templateHTML, baseURL, literal)
}

// commonLinks is CommonLinks, kept to the addresses in only, when it is not
// nil, before the MaxLinksPerSend cut.
func commonLinks(bodies []string, templateHTML, baseURL string, only map[string]bool) []SendLink {
	if len(bodies) == 0 {
		return nil
	}
	first := Anchors(bodies[0], baseURL)
	if only != nil {
		kept := first[:0]
		for _, a := range first {
			if only[a.Key.Href] {
				kept = append(kept, a)
			}
		}
		first = kept
	}
	// Every mail's anchors by key; the first mail's are first.
	byMail := make([]map[LinkKey]Anchor, 0, len(bodies))
	byMail = append(byMail, anchorsByKey(first))
	for _, body := range bodies[1:] {
		if len(first) == 0 {
			break
		}
		has := anchorsByKey(Anchors(body, baseURL))
		kept := first[:0]
		for _, a := range first {
			if _, ok := has[a.Key]; ok {
				kept = append(kept, a)
			}
		}
		first = kept
		byMail = append(byMail, has)
	}
	// An address whose anchors some mail has more or fewer of (a conditional
	// block) has its N-th anchor be another button in another mail: its
	// anchors are counted, in order, while they read the same in every mail;
	// from the first that does not (it could be two buttons) none of the
	// address's is. An address's links stay its anchors 0..k-1, which is how
	// the mailer tells them apart when the mail goes out (outgoingHTML).
	uneven := map[string]bool{}
	if len(byMail) > 1 {
		counts := anchorCounts(byMail[0])
		for _, mail := range byMail[1:] {
			for href, n := range anchorCounts(mail) {
				if counts[href] != n {
					uneven[href] = true
				}
			}
		}
	}
	if len(uneven) > 0 {
		stopped := map[string]bool{}
		kept := first[:0]
		for _, a := range first {
			if uneven[a.Key.Href] && (stopped[a.Key.Href] || !sameInEveryMail(a.Key, byMail)) {
				stopped[a.Key.Href] = true
				continue
			}
			kept = append(kept, a)
		}
		first = kept
	}
	if len(first) > MaxLinksPerSend {
		first = first[:MaxLinksPerSend]
	}
	if len(first) == 0 {
		return nil
	}
	role := sendRole(bodies[0])
	links := make([]SendLink, len(first))
	for i, a := range first {
		links[i] = SendLink{Key: a.Key, Role: role}
		if role == RoleContent && a.System {
			links[i].Role = RoleSystem
		}
		links[i].Label, links[i].LabelSource = nameLink(a.Key, byMail, templateHTML)
	}
	return links
}

// anchorCounts is how many anchors each address has in a mail.
func anchorCounts(mail map[LinkKey]Anchor) map[string]int {
	counts := map[string]int{}
	for key := range mail {
		counts[key.Href]++
	}
	return counts
}

// sameInEveryMail reports whether the anchor key names reads the same in
// every mail: its label and where it comes from.
func sameInEveryMail(key LinkKey, byMail []map[LinkKey]Anchor) bool {
	first := byMail[0][key]
	for _, mail := range byMail[1:] {
		other, ok := mail[key]
		if !ok || other.Label != first.Label || other.LabelSource != first.LabelSource {
			return false
		}
	}
	return true
}

func anchorsByKey(anchors []Anchor) map[LinkKey]Anchor {
	m := make(map[LinkKey]Anchor, len(anchors))
	for _, a := range anchors {
		m[a.Key] = a
	}
	return m
}

// nameLink is what a link is called (hub ticket skynotify-frontend-rewrite
// 22): the anchor's text, or the alt text of its image, the same in every
// mail of the send. A text that differs between mails (a variable put the
// recipient in it) is personal and not kept. A send of one mail has no other
// to tell by, so the link is named as the template writes it, its variables'
// placeholders left as they are: the one anchor of the template to the
// address whose text the mail's text fits (templateAnchor). A link the
// template does not write out (one a variable made), or one no single anchor
// of the template fits, is personal.
func nameLink(key LinkKey, byMail []map[LinkKey]Anchor, templateHTML string) (*string, string) {
	if len(byMail) == 1 {
		named, ok := templateAnchor(templateHTML, byMail[0][key])
		if !ok {
			return nil, LabelPersonal
		}
		return labelOf(named)
	}
	if !sameInEveryMail(key, byMail) {
		return nil, LabelPersonal
	}
	return labelOf(byMail[0][key])
}

func labelOf(a Anchor) (*string, string) {
	if a.Label == "" {
		return nil, LabelNone
	}
	label := a.Label
	return &label, a.LabelSource
}

// templateAnchor is the template's anchor that rendered as sent: of the
// template's anchors whose href is sent's as written (no action in it), not
// marked data-skynotify-notrack, the one whose label sent's label fits — the
// same text, or, where the template's has actions ({{…}}), its written parts
// in order, the first at the start and the last at the end — from the same
// source. Not by its place among the address's anchors: a conditional block
// in the template ({{if}}) drops anchors from the mail and moves the others
// up. None, or more than one that fits: no anchor.
func templateAnchor(templateHTML string, sent Anchor) (Anchor, bool) {
	if templateHTML == "" || strings.Contains(sent.Key.Href, "{{") {
		return Anchor{}, false
	}
	var found Anchor
	matches := 0
	for _, a := range readAnchors(templateHTML) {
		if a.Key.Href != sent.Key.Href || a.LabelSource != sent.LabelSource || !labelFits(a.Label, sent.Label) {
			continue
		}
		if matches == 0 || a.Label != found.Label {
			matches++
		}
		found = a
	}
	return found, matches == 1
}

// actionPattern is a template action as it stands in a label.
var actionPattern = regexp.MustCompile(`\{\{.*?\}\}`)

// labelFits reports whether rendered is what the template label written can
// render to: equal when it has no action; otherwise its written parts in
// order, the first a prefix and the last a suffix.
func labelFits(written, rendered string) bool {
	if !strings.Contains(written, "{{") {
		return written == rendered
	}
	parts := actionPattern.Split(written, -1)
	for i := range parts {
		parts[i] = strings.TrimSpace(parts[i])
	}
	rest := rendered
	for i, part := range parts {
		if part == "" {
			continue
		}
		switch {
		case i == 0:
			if !strings.HasPrefix(rest, part) {
				return false
			}
			rest = rest[len(part):]
		case i == len(parts)-1:
			if !strings.HasSuffix(rest, part) {
				return false
			}
			rest = rest[:len(rest)-len(part)]
		default:
			at := strings.Index(rest, part)
			if at < 0 {
				return false
			}
			rest = rest[at+len(part):]
		}
	}
	return true
}

// Trackable reports whether a click on raw may be counted: an absolute http
// or https address with a host, no user or password, no blank or control
// character, at most MaxLinkLength long; not an unsubscribe or communication
// preference link (core's /v1/communication-preferences/unsubscribe, the
// account center's /communication-preferences), and not one of SkyNotify's own
// /t/ addresses. The address a click redirects to is always one that passed
// here.
func Trackable(raw, baseURL string) bool {
	if raw == "" || len(raw) > MaxLinkLength {
		return false
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] <= ' ' || raw[i] == 0x7f {
			return false
		}
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || u.Opaque != "" {
		return false
	}
	if scheme := strings.ToLower(u.Scheme); scheme != "http" && scheme != "https" {
		return false
	}
	path := strings.ToLower(u.EscapedPath())
	if strings.Contains(path, "communication-preferences") || strings.Contains(path, "unsubscribe") {
		return false
	}
	if baseURL != "" && strings.HasPrefix(strings.ToLower(raw), strings.ToLower(baseURL)+"/t/") {
		return false
	}
	return true
}
