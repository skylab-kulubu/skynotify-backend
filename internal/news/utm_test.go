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
		"https://skyl.app/kayit/":                   "https://skyl.app/kayit/?" + testTags,
		"https://forms.yildizskylab.com/kayit/ig":   "https://forms.yildizskylab.com/kayit/ig?" + testTags,
		"https://apiler.yildizskylab.com/a":         "https://apiler.yildizskylab.com/a?" + testTags,
		// A campaign of its own stays, and so do the other tags.
		"https://skyl.app/a?utm_campaign=x":                 "https://skyl.app/a?utm_campaign=x&utm_source=email&utm_medium=email",
		"https://skyl.app/a?UTM_Campaign=x&utm_term=y#z":    "https://skyl.app/a?UTM_Campaign=x&utm_term=y&utm_source=email&utm_medium=email#z",
		"https://skyl.app/a?utm_content=afis":               "https://skyl.app/a?utm_content=afis&" + testTags,
		"https://sandbox.yildizskylab.com/sertifika/1":      "https://sandbox.yildizskylab.com/sertifika/1?" + testTags,
		"https://sandbox-forms.yildizskylab.com/f/a":        "https://sandbox-forms.yildizskylab.com/f/a?" + testTags,
		"https://events.yildizskylab.com/apiler/tokenlar":   "https://events.yildizskylab.com/apiler/tokenlar?" + testTags,
		"https://forms.yildizskylab.com/f/a?signature_no=1": "https://forms.yildizskylab.com/f/a?signature_no=1&" + testTags,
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
		// They name their own source or medium.
		"https://skyl.app/a?utm_source=afis",
		"https://skyl.app/a?UTM_Source=afis&b=1#c",
		"https://skyl.app/a?utm_medium=social&utm_campaign=x",
		"https://skyl.app/a?utm_source=",
		"https://skyl.app/kayit/ig",
		"https://SKYL.app/kayit/ma/?b=1#c",
		"https://skyl.app/kayit/bilinmeyen?utm_campaign=x",
		"https://skyl.app/c/75E614C7A33C08CB5C04804D6C24F9E7",
		// APIs, files and the sign-in.
		"https://guessr-api.yildizskylab.com/a",
		"https://sandbox-place-api.yildizskylab.com/a",
		"https://api.yildizskylab.com/v1/media/7c1e/content?token=a.b",
		"https://API.yildizskylab.com/u/kayit",
		"https://sandbox-api.yildizskylab.com/v1/openapi.json",
		"https://place-api.yildizskylab.com/a",
		"https://cdn.yildizskylab.com/images/7c1e",
		"https://sandbox-cdn.yildizskylab.com/images/7c1e",
		"https://media.yildizskylab.com/a",
		"https://e.yildizskylab.com/realms/e-skylab/account",
		"https://sandbox-e.yildizskylab.com/realms/e-skylab",
		"https://kc-admin.yildizskylab.com/",
		"https://artlab.yildizskylab.com/api/signin",
		"https://yildizskylab.com/kvkk-metni.pdf",
		// A signature may cover the query.
		"https://dosya.yildizskylab.com/a?partNumber=1&X-Amz-Signature=ab",
		"https://yildizskylab.com/a?sig=ab",
		"https://yildizskylab.com/a?token=ab",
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
