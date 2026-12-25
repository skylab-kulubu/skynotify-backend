package news

import (
	"net/url"
	"path"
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

// tagLink is link with utm_source, utm_medium and, unless it carries one,
// utm_campaign, the record's slug, when it opens a page of ours; any other
// link as it is. So is one that names its own source or medium, which half of
// ours would contradict, and one no click is counted on (tracking.Trackable):
// mailto, the preferences page, an unsubscribe link. The tags go at the end of
// the query and before the fragment, and every other byte stays as it was
// written, so an address that depends on its own escaping or order keeps
// working.
func tagLink(link, slug string) string {
	if !tracking.Trackable(link, "") {
		return link
	}
	parsed, err := url.Parse(link)
	if err != nil || !pageHost(parsed.Host) || !pagePath(parsed.Path) || namesChannel(parsed) {
		return link
	}
	query, err := url.ParseQuery(parsed.RawQuery)
	if err != nil {
		return link
	}
	tags := "utm_source=" + utmSource + "&utm_medium=" + utmMedium
	campaign := "&utm_campaign=" + url.QueryEscape(slug)
	for key := range query {
		switch key = strings.ToLower(key); {
		case key == "utm_source", key == "utm_medium", signsAddress(key):
			return link
		case key == "utm_campaign":
			campaign = ""
		}
	}
	address, fragment, hasFragment := strings.Cut(link, "#")
	switch {
	case !strings.Contains(address, "?"):
		address += "?"
	case !strings.HasSuffix(address, "?") && !strings.HasSuffix(address, "&"):
		address += "&"
	}
	tagged := address + tags + campaign
	if hasFragment {
		tagged += "#" + fragment
	}
	if !tracking.Trackable(tagged, "") {
		// Too long now for a click to be counted on it.
		return link
	}
	return tagged
}

// notPages are the names under yildizskylab.com that serve no page a visit is
// counted on, beside the APIs (api, and each name that ends in -api): the
// files (cdn is core's CDN_BASE) and Keycloak's sign-in and console.
var notPages = map[string]bool{"cdn": true, "media": true, "e": true, "kc-admin": true}

// pageHost reports whether host, as a link writes it, serves the club's
// pages: yildizskylab.com, a subdomain of it but the APIs, notPages and
// their sandbox- ones, or skyl.app. One with a port, or with a letter outside ASCII, is not
// taken for ours: strings.ToLower turns İ into i, which a browser does not.
func pageHost(host string) bool {
	for i := 0; i < len(host); i++ {
		if host[i] >= 0x80 || host[i] == ':' {
			return false
		}
	}
	host = strings.ToLower(host)
	if host == "yildizskylab.com" || host == "skyl.app" {
		return true
	}
	names, ours := strings.CutSuffix(host, ".yildizskylab.com")
	if !ours {
		return false
	}
	for name := range strings.SplitSeq(names, ".") {
		if name == "api" || strings.HasSuffix(name, "-api") || notPages[strings.TrimPrefix(name, "sandbox-")] {
			return false
		}
	}
	return true
}

// pagePath reports whether p is a page's path on such a host: not its /api,
// and not a file (kvkk-metni.pdf).
func pagePath(p string) bool {
	p = strings.ToLower(p)
	return p != "/api" && !strings.HasPrefix(p, "/api/") && path.Ext(p) == ""
}

// namesChannel reports whether link is a short link with something after its
// alias (skyl.app/kayit/ig): the channel it was shared on, which core counts
// over a utm_source in the query, so our medium would sit beside another
// source. A certificate's address (skyl.app/c/<serial>) has the same shape and
// is left alone too.
func namesChannel(link *url.URL) bool {
	return strings.EqualFold(link.Host, "skyl.app") && strings.Contains(strings.Trim(link.Path, "/"), "/")
}

// signsAddress reports whether key, lower-cased, is a query's signature or
// the token that carries one: a storage address (X-Amz-Signature) is refused
// once anything is added to its query.
func signsAddress(key string) bool {
	return strings.HasSuffix(key, "signature") || key == "sig" || key == "token"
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
