package mailer

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/skylab-kulubu/skynotify-backend/internal/apperrors"
)

// A variable a send does not carry, or carries as null, prints nothing in any
// part, whatever the template does with it; a condition on it stays false.
func TestAMissingVariablePrintsNothing(t *testing.T) {
	to := RecipientInfo{FullName: "Elif Kaya", Email: "elif@example.com"}
	const every = `[{{.Yok}}|{{.Null}}|{{ .Yok -}} |{{$x := .Yok}}{{$x}}|{{$.Yok}}|{{index .Liste 0}}|{{(.Yok)}}]` +
		`{{if .Yok}}var{{else}}yok{{end}}{{if .Null}}var{{else}}yok{{end}}` +
		`{{range .Liste}}<{{.}}>{{end}}{{range .Kisiler}}{{.ad}}/{{.soyad}};{{else}}kimse{{end}}` +
		`{{with .Var}}{{.}}{{$.Yok}}{{end}}{{with .Yok}}var{{else}}{{.Yok}}{{end}}{{block "alt" .}}{{.Yok}}{{.Var}}{{end}}`
	const want = `[||||||]yokyok<><a>Elif/;değerdeğer`
	variables := []byte(`{"Null": null, "Var": "değer", "Liste": [null, "a"], "Kisiler": [{"ad": "Elif"}]}`)
	got, err := Render(every, every, `<p>{{.Yok}}{{.Null}}</p>`, variables, to)
	if err != nil {
		t.Fatal(err)
	}
	if got.Subject != want || got.PlainText != want {
		t.Errorf("subject %q, text %q, want %q", got.Subject, got.PlainText, want)
	}
	if got.HTML != "<p></p>" || got.SubjectEmpty {
		t.Errorf("html %q, subject empty %v", got.HTML, got.SubjectEmpty)
	}
	for subject, empty := range map[string]bool{"{{.Yok}}": true, " {{.Null}}\t": true, "{{.Yok}}.": false, "": true} {
		if got, err := Render(subject, "x", "<p>x</p>", variables, to); err != nil || got.SubjectEmpty != empty {
			t.Errorf("%q came out as %q, empty %v (%v)", subject, got.Subject, got.SubjectEmpty, err)
		}
	}
	// What a template prints that is there is as it was.
	got, err = Render(`{{.Sayi}} {{.Dogru}} {{printf "%s-%v" .Metin .Sayi}} {{len .Metin}} {{.Metin | printf "%q"}} {{.FullName}}`, `{{.Bos}}`, `<p></p>`,
		[]byte(`{"Sayi": 3, "Dogru": false, "Metin": "a&b", "Bos": ""}`), to)
	if err != nil || got.Subject != `3 false a&b-3 3 "a&b" Elif Kaya` || got.PlainText != "" {
		t.Errorf("rendered %+v, %v", got, err)
	}
}

// What a scheduled send is held to before it waits: every variable its subject
// and HTML use, one left empty as "" but for a Required one, and a render, a
// list's too.
func TestCheckContent(t *testing.T) {
	const subject, html = `{{.Konu}}`, `<h1>{{.Baslik}}</h1>{{if .Not}}<p>{{.Not}}</p>{{end}}<p>{{.FullName}} {{.Email}}</p><a href="{{.UnsubscribeUrl}}">Çık</a>`
	person := &RecipientInfo{FullName: "Elif Kaya", Email: "elif@example.com"}
	for name, tc := range map[string]struct {
		subject, text, html, variables string
		required                       []string
		code                           string
		missing                        []string
	}{
		"everything":                     {subject, `{{.Konu}}`, html, `{"Konu": "a", "Baslik": "b", "Not": "c"}`, []string{"Konu", "FullName"}, "", nil},
		"one left empty":                 {subject, "", html, `{"Konu": "a", "Baslik": "b", "Not": ""}`, []string{"Konu"}, "", nil},
		"a number and a false":           {subject, "", html, `{"Konu": 0, "Baslik": false, "Not": []}`, []string{"Konu", "Baslik"}, "", nil},
		"one not there, one null":        {subject, "", html, `{"Konu": null, "Baslik": "b"}`, nil, "schedule.variables_missing", []string{"Konu", "Not"}},
		"nothing at all":                 {subject, "", html, `{}`, nil, "schedule.variables_missing", []string{"Baslik", "Konu", "Not"}},
		"null for the variables":         {subject, "", html, `null`, nil, "schedule.variables_missing", []string{"Baslik", "Konu", "Not"}},
		"a Required one left empty":      {subject, "", html, `{"Konu": " ", "Baslik": "b", "Not": ""}`, []string{"Konu"}, "schedule.variables_missing", []string{"Konu"}},
		"a Required one it does not use": {subject, "", html, `{"Konu": "a", "Baslik": "b", "Not": ""}`, []string{"Sonradan"}, "", nil},
		"variables it does not use":      {`x`, "", `<p>x</p>`, `{"Eski": null}`, nil, "", nil},
		"a field of a text":              {`{{.Konu.Yok}}`, "", `<p>x</p>`, `{"Konu": "a"}`, nil, "schedule.content_invalid", nil},
		"a template that does not parse": {`{{.Konu`, "", `<p>x</p>`, `{"Konu": "a"}`, nil, "schedule.content_invalid", nil},
		"the text part does not render":  {`x`, `{{.Konu.Yok}}`, `<p>x</p>`, `{"Konu": "a"}`, nil, "schedule.content_invalid", nil},
	} {
		for audience, recipient := range map[string]*RecipientInfo{"a person": person, "a list": nil} {
			err := CheckContent(tc.subject, tc.text, tc.html, []byte(tc.variables), tc.required, recipient)
			var refusal *apperrors.AppError
			if tc.code == "" {
				if err != nil {
					t.Errorf("%s, to %s: %v", name, audience, err)
				}
				continue
			}
			if !errors.As(err, &refusal) || refusal.Code != tc.code {
				t.Errorf("%s, to %s: %v, want %s", name, audience, err, tc.code)
				continue
			}
			if missing, _ := refusal.Params["missing"].([]string); !reflect.DeepEqual(missing, tc.missing) {
				t.Errorf("%s, to %s: missing %v, want %v", name, audience, missing, tc.missing)
			}
			if tc.code == "schedule.content_invalid" && strings.TrimSpace(refusal.Params["error"].(string)) == "" {
				t.Errorf("%s, to %s: no reason", name, audience)
			}
		}
	}
}

// A part that comes out with half a letter does not render, whichever part it
// is; one that cuts by letters does.
func TestHalfALetterDoesNotRender(t *testing.T) {
	const cut, whole = `{{slice .FullName 0 1}}`, `{{printf "%.1s" .FullName}}`
	to := RecipientInfo{FullName: "Şule Kaya", Email: "sule@example.com"}
	for part, tc := range map[MailPart][3]string{
		PartSubject:   {cut, "x", "x"},
		PartPlainText: {"x", cut, "x"},
		PartHTML:      {"x", "x", cut},
	} {
		if got, err := Render(tc[0], tc[1], tc[2], []byte(`{}`), to); err == nil || !strings.HasPrefix(err.Error(), "render "+string(part)+": ") {
			t.Errorf("%s: %+v, %v; want it refused", part, got, err)
		}
	}
	if got, err := Render(whole, whole, whole, []byte(`{}`), to); err != nil || got.Subject != "Ş" || got.PlainText != "Ş" || got.HTML != "Ş" {
		t.Errorf("cut by letters: %+v, %v", got, err)
	}
	// A list's mail is tried for such a name before it is scheduled.
	if err := CheckContent("x", "x", cut, []byte(`{}`), nil, nil); !errors.Is(err, ErrScheduleContent) {
		t.Errorf("scheduled for a list: %v, want %v", err, ErrScheduleContent)
	}
}
