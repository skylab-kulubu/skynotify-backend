package news

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/skylab-kulubu/skynotify-backend/internal/mailer"
	"github.com/skylab-kulubu/skynotify-backend/internal/tracking"
)

const testTags = "utm_source=email&utm_medium=email&utm_campaign=kayitlar"

func TestTagLinkTagsOurOwnPages(t *testing.T) {
	for link, want := range map[string]string{
		"https://yildizskylab.com":                  "https://yildizskylab.com?" + testTags,
		"https://yildizskylab.com/":                 "https://yildizskylab.com/?" + testTags,
		"http://yildizskylab.com/a":                 "http://yildizskylab.com/a?" + testTags,
		"https://forms.yildizskylab.com/f/bahar":    "https://forms.yildizskylab.com/f/bahar?" + testTags,
		"https://skyl.app/bahar":                    "https://skyl.app/bahar?" + testTags,
		"HTTPS://Forms.YILDIZSKYLAB.com/F":          "HTTPS://Forms.YILDIZSKYLAB.com/F?" + testTags,
		"https://yildizskylab.com/a#bolum":          "https://yildizskylab.com/a?" + testTags + "#bolum",
		"https://yildizskylab.com/a#x?y":            "https://yildizskylab.com/a?" + testTags + "#x?y",
		"https://yildizskylab.com/a?b=1&a=%C5%9F+x": "https://yildizskylab.com/a?b=1&a=%C5%9F+x&" + testTags,
		"https://yildizskylab.com/a?b=1#c":          "https://yildizskylab.com/a?b=1&" + testTags + "#c",
		"https://yildizskylab.com/a?":               "https://yildizskylab.com/a?" + testTags,
		"https://yildizskylab.com/a?b=1&":           "https://yildizskylab.com/a?b=1&" + testTags,
		"https://yildizskylab.com/ş/%2F?b":          "https://yildizskylab.com/ş/%2F?b&" + testTags,
		// The tags it already carries stay, whatever their case.
		"https://skyl.app/a?utm_source=afis":            "https://skyl.app/a?utm_source=afis&utm_medium=email&utm_campaign=kayitlar",
		"https://skyl.app/a?UTM_Campaign=x&utm_medium=": "https://skyl.app/a?UTM_Campaign=x&utm_medium=&utm_source=email",
	} {
		if got := tagLink(link, "kayitlar"); got != want {
			t.Errorf("tagLink(%q) = %q, want %q", link, got, want)
		}
		if got := tagLink(want, "kayitlar"); got != want {
			t.Errorf("tagged twice: %q", got)
		}
	}
	if got := tagLink("https://skyl.app/a", "a b&c"); got != "https://skyl.app/a?utm_source=email&utm_medium=email&utm_campaign=a+b%26c" {
		t.Errorf("the slug is not escaped: %q", got)
	}
}

func TestTagLinkLeavesOtherAddresses(t *testing.T) {
	for _, link := range []string{
		"",
		"https://example.org/yildizskylab.com",
		"https://yildizskylab.com.evil.com/",
		"https://evil-yildizskylab.com/",
		"https://yildizskylab.com.tr/",
		"https://yildizskylab.org/",
		"https://sub.skyl.app/",
		"https://skyl.app.evil.com/",
		"https://yildizskylab.com:8443/",
		"https://yildizskylab.com@evil.com/",
		"https://kisi:parola@yildizskylab.com/",
		`https://evil.com\.yildizskylab.com/`,
		`https://evil.com\@yildizskylab.com/`,
		"https://evil.com/?u=https://yildizskylab.com/",
		"https://evil.com#.yildizskylab.com",
		// Letters outside ASCII are another name, or not surely ours.
		"https://yıldızskylab.com/",
		"https://YILDİZSKYLAB.COM/",
		"https://yildiz\u017Fkylab.com/",
		"https://xn--yldzskylab-3zbb.com/",
		// No address of its own.
		"/haberler/a", "haberler/a", "//yildizskylab.com/a", "#bolum", "?a=1",
		"mailto:info@yildizskylab.com", "tel:+902120000000", "javascript:alert(1)", "ftp://yildizskylab.com/a",
		// Not read the same way by everyone.
		"https://yildizskylab.com/a b", "https://yildizskylab.com/?a=1;b=2", "https://yildizskylab.com/?a=%zz", "https://yildizskylab.com/%zz",
		// The reader's own ways out.
		SampleUnsubscribeURL,
		SampleUnsubscribeURL + "?a=1",
		"https://api.yildizskylab.com/api/core/v1/communication-preferences/unsubscribe?t=x",
		"https://yildizskylab.com/" + strings.Repeat("a", tracking.MaxLinkLength-40),
	} {
		if got := tagLink(link, "kayitlar"); got != link {
			t.Errorf("tagLink(%q) = %q, want it as it is", link, got)
		}
	}
}

// Only the addresses change: the markup around them, what looks like a link
// and what the tokenizer cannot read come out as they went in.
func TestTagBodyChangesOnlyOurAddresses(t *testing.T) {
	body := `<P Class=x>Metin &amp; <a target="_blank" HREF=" https://yildizskylab.com/a?x=1&amp;y=2#z " title="&quot;Kayıt&quot;">Kayıt <b>ol</b></a>` +
		`<a href='https://example.org/?a=1&b=2'>Dış</a><a name=x>çapa</a><a href="mailto:info@yildizskylab.com">Yaz</a>` +
		`<img src="https://yildizskylab.com/a.png"><!-- <a href="https://yildizskylab.com/"> --> https://yildizskylab.com/ <br/></P><a href="https://yild`
	want := strings.Replace(body, `<a target="_blank" HREF=" https://yildizskylab.com/a?x=1&amp;y=2#z " title="&quot;Kayıt&quot;">`,
		`<a target="_blank" href="https://yildizskylab.com/a?x=1&amp;y=2&amp;utm_source=email&amp;utm_medium=email&amp;utm_campaign=kayitlar#z" title="&#34;Kayıt&#34;">`, 1)
	if got := tagBody(body, "kayitlar"); got != want {
		t.Errorf("tagBody =\n%s\nwant\n%s", got, want)
	}
}

// The mail's links as a click is counted on them: ours with the tags, the
// same names and roles as without; the record stays as it was read.
func TestANewsMailsLinksCarryTheTags(t *testing.T) {
	record := Record{Slug: "kayitlar", Title: "Kayıtlar açıldı", Summary: "Özet", Kind: KindAnnouncement,
		Body: `<p><a href="https://forms.yildizskylab.com/f/a?b=1&amp;c=2">Form</a> <a href="https://example.org/x">Dış</a></p>`,
		Cta:  &Link{Href: "https://skyl.app/kayit#k", Label: "Başvur"}}
	before, _ := json.Marshal(record)
	variables := Variables(record, FormatFull, "", "", MailOptions{ReadMore: ReadMorePages})
	if after, _ := json.Marshal(record); string(after) != string(before) {
		t.Fatalf("the record changed: %s", after)
	}
	template := `<body>{{safeHTML .BodyHtml}}<a href="{{.CtaHref}}">{{.CtaLabel}}</a><a href="{{.ReadMoreUrl}}">Sitede oku</a><a href="{{.UnsubscribeUrl}}">Çık</a></body>`
	links := func(variables map[string]any) (addresses, names []string) {
		t.Helper()
		data, err := json.Marshal(variables)
		if err != nil {
			t.Fatal(err)
		}
		mail, err := mailer.Render("{{.Subject}}", "", template, data, mailer.RecipientInfo{UnsubscribeURL: SampleUnsubscribeURL})
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(mail.HTML, `href="`+SampleUnsubscribeURL+`"`) {
			t.Fatalf("the way out changed: %s", mail.HTML)
		}
		for _, link := range tracking.CommonLinks([]string{mail.HTML, mail.HTML}, template, "") {
			name := link.LabelSource + " " + link.Role
			if link.Label != nil {
				name += " " + *link.Label
			}
			addresses, names = append(addresses, link.Key.Href), append(names, name)
		}
		return addresses, names
	}
	got, names := links(variables)
	want := []string{"https://forms.yildizskylab.com/f/a?b=1&c=2&" + testTags, "https://example.org/x",
		"https://skyl.app/kayit?" + testTags + "#k", "https://yildizskylab.com/duyurular/kayitlar?" + testTags}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("links = %q, want %q", got, want)
	}
	variables["BodyHtml"], variables["CtaHref"], variables["ReadMoreUrl"] = record.Body, record.Cta.Href, ReadMoreURL(ReadMorePages, record)
	if _, untagged := links(variables); !reflect.DeepEqual(names, untagged) {
		t.Errorf("names = %q, without the tags %q", names, untagged)
	}
}
