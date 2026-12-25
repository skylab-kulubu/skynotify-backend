package news

import (
	"net/url"
	"strings"

	"github.com/skylab-kulubu/skynotify-backend/internal/tracking"
	"golang.org/x/net/html"
)

// The channel a News mail's links name. core's short links and Forms count
// "email" as a channel of its own; a name they do not know falls under
// "Diğer".
const (
	utmSource = "email"
	utmMedium = "email"
)

// tagLink is link with the utm_source, utm_medium and utm_campaign it does
// not already carry, campaign being the record's slug, when it opens a page of
// ours; any other link as it is, and so is one no click is counted on
// (tracking.Trackable): mailto, the preferences page, an unsubscribe link. The
// tags go at the end of the query and before the fragment, and every other
// byte stays as it was written, so an address that depends on its own escaping
// or order keeps working.
func tagLink(link, slug string) string {
	if !tracking.Trackable(link, "") {
		return link
	}
	parsed, err := url.Parse(link)
	if err != nil || !ownHost(parsed.Host) {
		return link
	}
	query, err := url.ParseQuery(parsed.RawQuery)
	if err != nil {
		return link
	}
	present := make(map[string]bool, len(query))
	for key := range query {
		present[strings.ToLower(key)] = true
	}
	var tags []string
	for _, tag := range [][2]string{{"utm_source", utmSource}, {"utm_medium", utmMedium}, {"utm_campaign", slug}} {
		if !present[tag[0]] && tag[1] != "" {
			tags = append(tags, tag[0]+"="+url.QueryEscape(tag[1]))
		}
	}
	if len(tags) == 0 {
		return link
	}
	address, fragment, hasFragment := strings.Cut(link, "#")
	switch {
	case !strings.Contains(address, "?"):
		address += "?"
	case !strings.HasSuffix(address, "?") && !strings.HasSuffix(address, "&"):
		address += "&"
	}
	tagged := address + strings.Join(tags, "&")
	if hasFragment {
		tagged += "#" + fragment
	}
	if !tracking.Trackable(tagged, "") {
		// Too long now for a click to be counted on it.
		return link
	}
	return tagged
}

// ownHost reports whether host, as a link writes it, is the club's:
// yildizskylab.com, a subdomain of it, or skyl.app. One with a port, or with a
// letter outside ASCII, is not taken for ours: strings.ToLower turns İ into i,
// which a browser does not.
func ownHost(host string) bool {
	for i := 0; i < len(host); i++ {
		if host[i] >= 0x80 || host[i] == ':' {
			return false
		}
	}
	host = strings.ToLower(host)
	return host == "yildizskylab.com" || strings.HasSuffix(host, ".yildizskylab.com") || host == "skyl.app"
}

// tagBody is body with the address of each <a> as tagLink writes it; every
// other byte is copied as it is.
func tagBody(body, slug string) string {
	var out strings.Builder
	out.Grow(len(body))
	z := html.NewTokenizer(strings.NewReader(body))
	consumed := 0
	for {
		tt := z.Next()
		if tt == html.ErrorToken {
			// What the tokenizer did not hand back (a tag cut off at the end).
			out.WriteString(body[consumed:])
			return out.String()
		}
		// The raw bytes first: reading the tag changes the tokenizer's buffer.
		raw := string(z.Raw())
		consumed += len(raw)
		if tt == html.StartTagToken || tt == html.SelfClosingTagToken {
			if token := z.Token(); token.Data == "a" && tagAnchor(&token, slug) {
				raw = token.String()
			}
		}
		out.WriteString(raw)
	}
}

// tagAnchor tags the address of an <a>, its first href as a browser reads it,
// and reports whether it changed.
func tagAnchor(token *html.Token, slug string) bool {
	for i, attribute := range token.Attr {
		if attribute.Key != "href" {
			continue
		}
		link := strings.TrimSpace(attribute.Val)
		tagged := tagLink(link, slug)
		if tagged == link {
			return false
		}
		token.Attr[i].Val = tagged
		return true
	}
	return false
}
