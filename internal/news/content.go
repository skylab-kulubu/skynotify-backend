package news

import (
	"fmt"
	"html"
	"net/url"
	"regexp"
	"slices"
	"strings"
)

// The two ways a record is mailed.
const (
	// FormatFull: the whole body in the mail.
	FormatFull = "full"
	// FormatSummary: the summary and a link to read on.
	FormatSummary = "summary"
)

// The places "Devamını oku" opens (SKYNOTIFY_NEWS_READ_MORE).
const (
	// ReadMoreHome: the site's home page, until the site has its News pages;
	// never sky-app.
	ReadMoreHome = "home"
	// ReadMorePages: the record's own page on the site,
	// /haberler/<slug> or /duyurular/<slug>.
	ReadMorePages = "pages"
)

// SiteURL is the club's site.
const SiteURL = "https://yildizskylab.com"

// TemplateKey is the System template a News send is made with (skynotify-
// frontend emails/club-news.tsx, written by the Template seed).
const TemplateKey = "club.news"

var (
	markup         = regexp.MustCompile(`<[a-zA-Z/!]`)
	blankLineSplit = regexp.MustCompile(`\n\s*\n`)
)

// BodyHTML is a record's body as HTML: as it is when it holds markup (the
// schema's second version), else the plain text of a record from
// before it turned into paragraphs, as the conversion to paragraphs writes them: a
// blank line parts paragraphs, a line break is <br>, &, < and > escaped. The
// mailer narrows it to its allowlist when it renders (safeHTML).
func BodyHTML(body string) string {
	body = strings.TrimSpace(strings.ReplaceAll(body, "\r\n", "\n"))
	if markup.MatchString(body) {
		return body
	}
	var out strings.Builder
	for _, paragraph := range blankLineSplit.Split(body, -1) {
		paragraph = strings.TrimSpace(paragraph)
		if paragraph == "" {
			continue
		}
		lines := strings.Split(paragraph, "\n")
		for i, line := range lines {
			lines[i] = html.EscapeString(strings.TrimSpace(line))
		}
		out.WriteString("<p>" + strings.Join(lines, "<br>") + "</p>")
	}
	return out.String()
}

// KindLabel is how the mail names the record's kind.
func KindLabel(kind string) string {
	if kind == KindAnnouncement {
		return "Duyuru"
	}
	return "Haber"
}

// Subject is the mail's subject: the one asked for, else the record's
// title, a duyuru's after "Duyuru: ".
func Subject(record Record, asked string) string {
	if asked = strings.TrimSpace(asked); asked != "" {
		return asked
	}
	if record.Kind == KindAnnouncement {
		return "Duyuru: " + record.Title
	}
	return record.Title
}

// ReadMoreURL is where SKYNOTIFY_NEWS_READ_MORE sends "Devamını oku".
func ReadMoreURL(mode string, record Record) string {
	if mode != ReadMorePages {
		return SiteURL + "/"
	}
	section := "haberler"
	if record.Kind == KindAnnouncement {
		section = "duyurular"
	}
	return SiteURL + "/" + section + "/" + url.PathEscape(record.Slug)
}

// webLink is link when it is an absolute http or https address, or a mailto
// one, else empty: a record's button never carries javascript: or a relative
// path into a mailbox.
func webLink(link string) string {
	parsed, err := url.Parse(strings.TrimSpace(link))
	if err != nil {
		return ""
	}
	switch {
	case (parsed.Scheme == "https" || parsed.Scheme == "http") && parsed.Host != "" && parsed.User == nil:
		return parsed.String()
	case parsed.Scheme == "mailto" && parsed.Opaque != "":
		return parsed.String()
	}
	return ""
}

// DefaultImageHosts are the hosts a record's cover is shown from when
// SKYNOTIFY_NEWS_IMAGE_HOSTS is unset: the club's own domain and its
// subdomains.
var DefaultImageHosts = []string{"yildizskylab.com"}

// imageLink is link when it is an https address on one of hosts (a host, or
// a subdomain of one), else empty. A cover from anywhere else is left out of
// the mail: an image a third party serves would tell it when the mail is
// opened, a pixel in all but name, tracking or not.
func imageLink(link string, hosts []string) string {
	parsed, err := url.Parse(strings.TrimSpace(link))
	if err != nil || parsed.Scheme != "https" || parsed.User != nil || parsed.Hostname() == "" {
		return ""
	}
	host := strings.ToLower(parsed.Hostname())
	for _, allowed := range hosts {
		allowed = strings.ToLower(strings.TrimSpace(allowed))
		if allowed != "" && (host == allowed || strings.HasSuffix(host, "."+allowed)) {
			return parsed.String()
		}
	}
	return ""
}

// MailOptions are SkyNotify's settings a News mail is made with.
type MailOptions struct {
	// ReadMore is SKYNOTIFY_NEWS_READ_MORE: ReadMoreHome or ReadMorePages.
	ReadMore string
	// ImageHosts are the hosts a cover may come from (SKYNOTIFY_NEWS_IMAGE_HOSTS).
	ImageHosts []string
	// OwnPage opens "Devamını oku" on the record's canonicalUrl when it has
	// an https one (a send approved in core); only with ReadMorePages, since
	// until then the site has no such page.
	OwnPage bool
}

// readMore is where the mail's "Devamını oku" goes.
func (o MailOptions) readMore(record Record) string {
	if o.OwnPage && o.ReadMore == ReadMorePages {
		if page := webLink(record.CanonicalURL); strings.HasPrefix(page, "https://") {
			return page
		}
	}
	return ReadMoreURL(o.ReadMore, record)
}

// Variables are the club.news template's variables for a send of record.
// They are the same for every recipient. Each recipient's own
// AudienceReason, CategoryLabel and UnsubscribeUrl come from core. The links
// to our own pages say they were opened from this record's mail (tagLink);
// record itself is not changed.
func Variables(record Record, format, subject, preheader string, options MailOptions) map[string]any {
	full := format == FormatFull
	if strings.TrimSpace(preheader) == "" {
		preheader = record.Summary
	}
	vars := map[string]any{
		"Subject":     Subject(record, subject),
		"Preheader":   strings.TrimSpace(preheader),
		"Title":       record.Title,
		"Summary":     record.Summary,
		"BodyHtml":    "",
		"FullBody":    full,
		"HeroUrl":     imageLink(record.HeroImage, options.ImageHosts),
		"HeroAlt":     record.HeroAlt,
		"CtaHref":     "",
		"CtaLabel":    "",
		"ReadMoreUrl": tagLink(options.readMore(record), record.Slug),
		"KindLabel":   KindLabel(record.Kind),
	}
	if full {
		vars["BodyHtml"] = tagBody(BodyHTML(record.Body), record.Slug)
	}
	if record.Cta != nil {
		if href := webLink(record.Cta.Href); href != "" {
			vars["CtaHref"] = tagLink(href, record.Slug)
			vars["CtaLabel"] = record.Cta.Label
			if record.Cta.Label == "" {
				vars["CtaLabel"] = "Bağlantıyı aç"
			}
		}
	}
	return vars
}

// AudienceKey is a send's audience as mail_tasks.source_audience keeps it:
// members, year_members: and the year's Season, or teams: and the named teams
// sorted, each once, so the same audience asked in another order is the same
// send, and another year's members are another audience.
func AudienceKey(asked AudienceRequest) string {
	switch asked.Type {
	case AudienceTypeMembers:
		return AudienceTypeMembers
	case AudienceTypeYearMembers:
		return AudienceTypeYearMembers + ":" + asked.SeasonID
	}
	sorted := append([]string(nil), asked.Teams...)
	for i := range sorted {
		sorted[i] = strings.TrimSpace(sorted[i])
	}
	slices.Sort(sorted)
	return AudienceTypeTeams + ":" + strings.Join(slices.Compact(sorted), ",")
}

// resendSuffix ends an extra send's audience key: #ek-<n>, the n-th send of
// the record to who was missing from an earlier send to that audience.
var resendSuffix = regexp.MustCompile(`#ek-[0-9]+$`)

// ResendAudienceKey is the audience key of the n-th extra send to the
// audience of key.
func ResendAudienceKey(key string, n int) string {
	return fmt.Sprintf("%s#ek-%d", BaseAudienceKey(key), n)
}

// BaseAudienceKey is key without an extra send's #ek-<n>.
func BaseAudienceKey(key string) string {
	return resendSuffix.ReplaceAllString(key, "")
}

// ParseAudienceKey reads AudienceKey's text back, an extra send's too: the
// type, the teams and the year; false when it is not one.
func ParseAudienceKey(key string) (AudienceRequest, bool) {
	key = BaseAudienceKey(key)
	if key == AudienceTypeMembers {
		return AudienceRequest{Type: AudienceTypeMembers}, true
	}
	if season, ok := strings.CutPrefix(key, AudienceTypeYearMembers+":"); ok {
		return AudienceRequest{Type: AudienceTypeYearMembers, SeasonID: season}, season != ""
	}
	named, isTeams := strings.CutPrefix(key, AudienceTypeTeams+":")
	if !isTeams || named == "" {
		return AudienceRequest{}, false
	}
	return AudienceRequest{Type: AudienceTypeTeams, Teams: strings.Split(named, ",")}, true
}

// SampleUnsubscribeURL is the unsubscribe link of a preview and a test mail:
// the Account center's preferences page, which changes
// nothing when visited. A real send's link is core's, each recipient's own.
const SampleUnsubscribeURL = "https://my.yildizskylab.com/communication-preferences"

// SampleAudience is what a preview and a test mail say about why the reader
// got it, in the shape core's audience writes it (core docs/news-audience.md,
// "Answer"): for everyone and for a year's members core's own words (year is
// the year's name), for teams the first team's code (the last part of its
// Group path) as core names a team without its Turkish name. A real send's
// words are core's, each recipient's own.
func SampleAudience(audienceType string, teams []string, year, kind string) (reason, categoryLabel string) {
	kindLabel := "Haberler"
	if kind == KindAnnouncement {
		kindLabel = "Duyurular"
	}
	if audienceType == AudienceTypeYearMembers {
		return year + " yılı üyesi olduğun için", "Kulüp geneli · " + kindLabel
	}
	if audienceType != AudienceTypeTeams || len(teams) == 0 {
		return "SKY LAB hesabın olduğu için", "Kulüp geneli · " + kindLabel
	}
	team := strings.TrimSpace(teams[0])
	if i := strings.LastIndex(team, "/"); i >= 0 {
		team = team[i+1:]
	}
	return team + " ekibinde olduğun için", team + " · " + kindLabel
}
