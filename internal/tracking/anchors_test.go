package tracking_test

import (
	"os"
	"strings"
	"testing"

	"github.com/skylab-kulubu/skynotify-backend/internal/tracking"
)

// labelOf is a link's label, or "" for nil.
func labelOf(l tracking.SendLink) string {
	if l.Label == nil {
		return ""
	}
	return *l.Label
}

// Each <a> is a link, named by its text (blanks collapsed, what an element
// marked aria-hidden holds left out), else by its image's alt text, else
// none; two buttons to one address are two links; a marked anchor is no link
// and does not count among its address's anchors; a long text is cut at 200
// characters.
func TestAnchorsAreNamedByTheirText(t *testing.T) {
	long := strings.Repeat("ç", 250)
	body := `<body>
<a href="https://skylab.example/haber">  Haberi
   <b>oku</b> </a>
<a href="https://skylab.example/etkinlik"><span aria-hidden="true">→<span>→</span></span>Etkinlik sayfası</a>
<a href="https://skylab.example/haber" data-skynotify-notrack>Gizli</a>
<a href="https://skylab.example/haber"><img src="https://cdn.example/k.png" alt=" Kapak  görseli "></a>
<a href="https://skylab.example/bos"><img src="https://cdn.example/b.png" alt=""></a>
<a href="https://skylab.example/uzun">` + long + `</a>
<a href="https://skylab.example/sistem" data-skynotify-link="system">Tarayıcıda gör</a>
<a href="https://skylab.example/kayit">Kayıt<br>ol</a>
<a href="https://skylab.example/blok"><div>Bir</div><div>İki</div></a>
<a href="mailto:yk@example.com">Yaz</a>
</body>`
	got := tracking.Anchors(body, base)
	want := []struct {
		href   string
		n      int
		label  string
		source string
		system bool
	}{
		{"https://skylab.example/haber", 0, "Haberi oku", tracking.LabelText, false},
		{"https://skylab.example/etkinlik", 0, "Etkinlik sayfası", tracking.LabelText, false},
		{"https://skylab.example/haber", 1, "Kapak görseli", tracking.LabelAlt, false},
		{"https://skylab.example/bos", 0, "", tracking.LabelNone, false},
		{"https://skylab.example/uzun", 0, strings.Repeat("ç", tracking.MaxLabelLength), tracking.LabelText, false},
		{"https://skylab.example/sistem", 0, "Tarayıcıda gör", tracking.LabelText, true},
		{"https://skylab.example/kayit", 0, "Kayıt ol", tracking.LabelText, false},
		{"https://skylab.example/blok", 0, "Bir İki", tracking.LabelText, false},
	}
	if len(got) != len(want) {
		t.Fatalf("Anchors = %+v", got)
	}
	for i, w := range want {
		g := got[i]
		if g.Key.Href != w.href || g.Key.N != w.n || g.Label != w.label || g.LabelSource != w.source || g.System != w.system {
			t.Errorf("anchor %d = %+v, want %+v", i, g, w)
		}
	}
}

// A send's links are named as every mail has them: a text a variable made
// personal (it differs between recipients) is not kept; one the same in
// every mail is. Two buttons to one address are two links, each named. When
// an address has fewer anchors in some mail (a conditional block), only the
// anchors every mail has are counted.
func TestCommonLinksAreNamedAsEveryMailHasThem(t *testing.T) {
	mail := func(name string, extra bool) string {
		b := `<body><a href="https://skylab.example/haber">Haberi oku</a>` +
			`<a href="https://skylab.example/kayit">` + name + `, kaydol</a>` +
			`<a href="https://skylab.example/haber"><img alt="Kapak"></a>`
		if extra {
			b += `<a href="https://skylab.example/haber">Bir daha</a>`
		}
		return b + `</body>`
	}
	links := tracking.CommonLinks([]string{mail("Ayşe", true), mail("Mehmet", false)}, "", base)
	if len(links) != 3 {
		t.Fatalf("links = %+v, want 3 (the extra anchor only one mail has is not counted)", links)
	}
	if links[0].Key != (tracking.LinkKey{Href: "https://skylab.example/haber", N: 0}) || labelOf(links[0]) != "Haberi oku" || links[0].LabelSource != tracking.LabelText {
		t.Errorf("first = %+v", links[0])
	}
	if links[1].Label != nil || links[1].LabelSource != tracking.LabelPersonal {
		t.Errorf("a personal text was kept: %+v", links[1])
	}
	if links[2].Key != (tracking.LinkKey{Href: "https://skylab.example/haber", N: 1}) || labelOf(links[2]) != "Kapak" || links[2].LabelSource != tracking.LabelAlt {
		t.Errorf("the second button to the same address = %+v", links[2])
	}
	for _, l := range links {
		if l.Role != tracking.RoleContent {
			t.Errorf("a mail without the theme: role %q, want content", l.Role)
		}
	}
}

// A send of one mail is named as its template writes the link, placeholders
// left as they are; a link the template does not write out (a variable made
// it) is personal.
func TestASingleMailIsNamedByItsTemplate(t *testing.T) {
	template := `<body><a href="https://skylab.example/profil">{{.FullName}} profili</a><a href="{{.link}}">Sıfırla</a>{{safeHTML .BodyHtml}}</body>`
	mail := `<body><a href="https://skylab.example/profil">Ayşe Kaya profili</a><a href="https://skylab.example/r?k=gizli">Sıfırla</a><a href="https://skylab.example/govde">Ayşe için</a></body>`
	links := tracking.CommonLinks([]string{mail}, template, base)
	if len(links) != 3 {
		t.Fatalf("links = %+v", links)
	}
	if labelOf(links[0]) != "{{.FullName}} profili" || links[0].LabelSource != tracking.LabelText {
		t.Errorf("the template's link = %+v, want named as the template writes it", links[0])
	}
	for _, l := range links[1:] {
		if l.Label != nil || l.LabelSource != tracking.LabelPersonal {
			t.Errorf("a link the template does not write out was named: %+v", l)
		}
	}
	literal := tracking.CommonLiteralLinks([]string{mail}, template, base)
	if len(literal) != 1 || labelOf(literal[0]) != "{{.FullName}} profili" {
		t.Errorf("CommonLiteralLinks = %+v", literal)
	}
}

// The role of a send's links is read from its mail (hub ticket
// skynotify-frontend-rewrite 20 and 22): the theme's frame mark makes every
// counted link content, one marked data-skynotify-link="system" system; no
// theme at all is content; the theme without its frame mark (a mail rendered
// before the theme marked its links: skynotify-frontend emails:render at
// 1db157f, testdata/eski-tema-*.html) is none, never guessed system.
func TestTheRoleOfASendsLinks(t *testing.T) {
	for _, name := range []string{"eski-tema-club-news.html", "eski-tema-event-reminder.html", "eski-tema-free-basic.html"} {
		raw, err := os.ReadFile("testdata/" + name)
		if err != nil {
			t.Fatal(err)
		}
		old := string(raw)
		framed, themed := tracking.Frame(old)
		if framed || !themed {
			t.Errorf("%s: framed %v themed %v, want the theme without its frame", name, framed, themed)
		}
		links := tracking.CommonLinks([]string{old, old}, "", base)
		if len(links) == 0 {
			t.Fatalf("%s: no link", name)
		}
		for _, l := range links {
			if l.Role != "" {
				t.Errorf("%s: %s has role %q, want none", name, l.Key.Href, l.Role)
			}
		}

		// The same mail with the theme's frame mark and its links marked
		// not to be counted, as ticket 20 renders it: only the mail's own
		// links are left, each content.
		marked := strings.Replace(old, "<body", `<body data-skynotify-frame="2"`, 1)
		for _, theme := range []string{"https://yildizskylab.com\"", "https://yildizskylab.com/kvkk-metni.pdf\"", "https://notify.yildizskylab.com\"", "https://enesgenc.dev\""} {
			marked = strings.ReplaceAll(marked, `href="`+theme, `data-skynotify-notrack href="`+theme)
		}
		framedLinks := tracking.CommonLinks([]string{marked, marked}, "", base)
		if len(framedLinks) == 0 || len(framedLinks) >= len(links) {
			t.Fatalf("%s: framed links %d, unmarked %d", name, len(framedLinks), len(links))
		}
		for _, l := range framedLinks {
			if l.Role != tracking.RoleContent || l.Label == nil {
				t.Errorf("%s: framed link %+v, want named content", name, l)
			}
		}
	}

	framed := `<body><table data-skynotify-frame="2"><tr><td><a href="https://skylab.example/a">A</a>` +
		`<a href="https://skylab.example/web" data-skynotify-link="system">Tarayıcıda gör</a></td></tr></table></body>`
	links := tracking.CommonLinks([]string{framed, framed}, "", base)
	if len(links) != 2 || links[0].Role != tracking.RoleContent || links[1].Role != tracking.RoleSystem {
		t.Errorf("framed links = %+v, want content and system", links)
	}
}

// A template's conditional block drops an anchor from the mail and moves the
// address's others up (skynotify-frontend emails/core-welcome.tsx: a text
// link to the account center shown only without a school address, then the
// button to the same address). A send of one mail names its link by the
// template's anchor whose text the mail's fits, never by its place: the
// button is "Hesap Merkezi", not the link the mail does not have. A text no
// single anchor of the template fits is personal.
func TestASingleMailIsNamedByTheAnchorItRenderedFrom(t *testing.T) {
	template := `<body><p>Merhaba {{.FullName}}</p>{{if not .SchoolEmail}}<a href="https://my.yildizskylab.com">my.yildizskylab.com</a>{{end}}` +
		`<a href="https://my.yildizskylab.com"><span aria-hidden="true">→</span>Hesap Merkezi</a>` +
		`<a href="https://skylab.example/p">{{.FullName}} için profil sayfası</a>` +
		`<a href="https://skylab.example/x">A</a><a href="https://skylab.example/x">{{.Ad}}</a></body>`
	mail := `<body><p>Merhaba Ayşe</p><a href="https://my.yildizskylab.com"><span aria-hidden="true">→</span>Hesap Merkezi</a>` +
		`<a href="https://skylab.example/p">Ayşe Kaya için profil sayfası</a>` +
		`<a href="https://skylab.example/x">A</a><a href="https://skylab.example/x">A</a></body>`
	links := tracking.CommonLiteralLinks([]string{mail}, template, base)
	if len(links) != 4 {
		t.Fatalf("links = %+v", links)
	}
	if labelOf(links[0]) != "Hesap Merkezi" {
		t.Errorf("the button = %+v, want Hesap Merkezi", links[0])
	}
	if labelOf(links[1]) != "{{.FullName}} için profil sayfası" {
		t.Errorf("the profile link = %+v, want its placeholder", links[1])
	}
	// "A" fits both of /x's anchors (the literal one and {{.Ad}}): which one
	// rendered it is not known.
	for _, l := range links[2:] {
		if l.Label != nil || l.LabelSource != tracking.LabelPersonal {
			t.Errorf("an ambiguous anchor was named: %+v", l)
		}
	}
}

// An address whose anchors differ in number between mails (a conditional
// block): its N-th anchor may be another button in another mail. An anchor
// that reads the same in every mail is counted; one that does not is left
// out, not counted under one name for two buttons.
func TestAnUnevenAddressCountsOnlyTheAnchorsThatReadTheSame(t *testing.T) {
	member := `<body><a href="https://skylab.example/x">Üye paneli</a><a href="https://skylab.example/x">Kayıt ol</a><a href="https://skylab.example/y">Y</a></body>`
	guest := `<body><a href="https://skylab.example/x">Kayıt ol</a><a href="https://skylab.example/y">Y</a></body>`
	links := tracking.CommonLinks([]string{member, guest}, "", base)
	if got := hrefs(links); len(got) != 1 || got[0] != "https://skylab.example/y" {
		t.Errorf("links = %+v, want only /y", links)
	}
	// The anchors after the first that does not read the same are not
	// counted either: an address's links stay its anchors 0..k-1, as the
	// mailer numbers them when the mail goes out.
	member = `<body><a href="https://skylab.example/x">Üye</a><a href="https://skylab.example/x">Detay</a><a href="https://skylab.example/x">Detay</a></body>`
	guest = `<body><a href="https://skylab.example/x">Detay</a><a href="https://skylab.example/x">Detay</a><a href="https://skylab.example/y">Y</a></body>`
	if links := tracking.CommonLinks([]string{member, guest}, "", base); len(links) != 0 {
		t.Errorf("links = %+v, want none of /x past its first uneven anchor", links)
	}
	guest = `<body><a href="https://skylab.example/x">Kayıt ol</a><a href="https://skylab.example/y">Y</a></body>`
	again := `<body><a href="https://skylab.example/x">Kayıt ol</a><a href="https://skylab.example/x">Bir daha</a><a href="https://skylab.example/y">Y</a></body>`
	links = tracking.CommonLinks([]string{again, guest}, "", base)
	if len(links) != 2 || labelOf(links[0]) != "Kayıt ol" || links[0].Key.N != 0 {
		t.Errorf("links = %+v, want the first /x (the same in both) and /y", links)
	}
	assertPrefixes(t, links)
}

// assertPrefixes checks that each address's links are its anchors 0..k-1.
func assertPrefixes(t *testing.T, links []tracking.SendLink) {
	t.Helper()
	next := map[string]int{}
	for _, l := range links {
		if l.Key.N != next[l.Key.Href] {
			t.Errorf("%s: anchor %d after %d: the links are not the address's first anchors", l.Key.Href, l.Key.N, next[l.Key.Href]-1)
		}
		next[l.Key.Href] = l.Key.N + 1
	}
}
