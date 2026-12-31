package handlers

import (
	"encoding/json"
	"errors"
	"reflect"
	"testing"

	"github.com/skylab-kulubu/skynotify-backend/internal/apperrors"
	"github.com/skylab-kulubu/skynotify-backend/internal/database"
	"github.com/skylab-kulubu/skynotify-backend/internal/push"
	"github.com/skylab-kulubu/skynotify-backend/internal/requests"
)

const eventLink = "/events/{{.EventId}}"

// pushedTexts are the inbox texts the Template seed states for the types that
// go by push, and the one written for event.message.
var pushedTexts = map[string]requests.InboxVariant{
	"event.ticket-created":            {Title: "{{.EventName}} biletin hazır", Summary: "{{if .EventDate}}{{.EventDate}} · {{end}}{{.Venue}}"},
	"event.ticket-cancelled":          {Title: "{{.EventName}} biletin iptal edildi", Summary: `{{if eq .CancelledBy "operator"}}Düzenleyen iptal etti.{{else}}İptal ettin.{{end}}`},
	"event.waitlist-promoted":         {Title: "Yer açıldı: {{.EventName}} biletin hazır", Summary: "{{if .EventDate}}{{.EventDate}} · {{end}}{{.Venue}}"},
	"event.updated":                   {Title: "{{.EventName}} etkinliğinde değişiklik var", Summary: "{{.ChangeSummary}} {{if .NewStartsAt}}{{.NewStartsAt}} · {{end}}{{.NewVenue}}"},
	"event.changed":                   {Title: "{{.EventName}} etkinliğinde değişiklik var", Summary: "{{.ChangeSummary}}"},
	"core.event-reinstated":           {Title: "{{.EventName}} yeniden yayında", Summary: "İptal geri alındı. Biletin geçerli."},
	"event.door-staff-added":          {Title: "{{.EventName}} etkinliğinde kapı görevlisisin", Summary: "{{if .StartsAt}}{{.StartsAt}}{{if .Venue}} · {{end}}{{end}}{{.Venue}}"},
	"core.event-co-organizer-added":   {Title: "{{.EventName}}: {{if .TeamName}}ekibin etkinliğe eklendi{{else}}ortak düzenleyen oldun{{end}}", Summary: "{{if .TeamName}}Ekip: {{.TeamName}}{{else}}Düzenleyen: {{.OwnerTeam}}{{end}}"},
	"core.event-co-organizer-removed": {Title: "{{.EventName}}: {{if .TeamName}}ekibin etkinlikten çıkarıldı{{else}}artık ortak düzenleyen değilsin{{end}}", Summary: "{{if .TeamName}}Ekip: {{.TeamName}}{{else}}Düzenleyen: {{.OwnerTeam}}{{end}}"},
	"event.reminder":                  {Title: "Yarın: {{.EventName}}", Summary: "{{.StartsAt}}{{if .Venue}} · {{.Venue}}{{end}}"},
	"core.feedback-request":           {Title: "{{.EventName}} geri bildirim formu", Summary: "{{range $i, $item := .Items}}{{if $i}}, {{end}}{{$item.Title}}{{end}}"},
	"core.feedback-reminder":          {Title: "Hatırlatma: {{.EventName}} geri bildirim formu", Summary: "{{range $i, $item := .Items}}{{if $i}}, {{end}}{{$item.Title}}{{end}}"},
	"event.message":                   {Title: "{{.EventName}}: {{.Title}}", Summary: "{{.Message}}"},
}

// wideSample is a sample as wide as the ones stored before the seed narrowed
// them: what a phone may show does not follow from it.
var wideSample = json.RawMessage(`{"EventId":"e1","EventName":"GECEKODU 2026","StartsAt":"12.04.2026 10:00","Venue":"D-Blok",
	"TicketCode":"K7M2","TicketUrl":"https://my.yildizskylab.com/t/1","Reason":"Salon bakımda","FirstName":"Ayşe",
	"Items":[{"Title":"Atölye","URL":"https://forms.yildizskylab.com/f?token=x"}]}`)

func inboxType(channels []string, text requests.InboxVariant, sample json.RawMessage) database.NotificationTypeSnapshot {
	return database.NotificationTypeSnapshot{Lane: "system", DefaultChannels: channels, Inbox: inboxTextOf(&text), SampleVariables: sample}
}

func inboxProblems(t *testing.T, err error) []InboxTextProblem {
	t.Helper()
	var refused *apperrors.AppError
	if !errors.As(err, &refused) || refused.Code != errInboxTextInvalid.Code || refused.Status != errInboxTextInvalid.Status {
		t.Fatalf("got %v, want %s", err, errInboxTextInvalid.Code)
	}
	problems, _ := refused.Params["errors"].([]InboxTextProblem)
	return problems
}

func TestTheSeededTextsMayGoByPush(t *testing.T) {
	for key, text := range pushedTexts {
		text.Link = eventLink
		if err := checkInboxVariant(key, []string{"email", "inbox", "push"}, &text); err != nil {
			t.Errorf("%s, seeded: %v", key, err)
		}
		if _, _, err := operatorChange(key, inboxType([]string{"email", "inbox"}, text, wideSample), []string{"email", "inbox", "push"}, nil); err != nil {
			t.Errorf("%s, push opened: %v", key, err)
		}
	}
}

func TestPushIsNotOpenedOverATextAPhoneMayNotShow(t *testing.T) {
	const key = "core.feedback-request"
	for _, c := range []struct{ summary, name string }{
		{"Kodun {{.TicketCode}}", "TicketCode"},
		{"{{$.TicketUrl}}", "TicketUrl"},
		{"{{if .Reason}}{{.Reason}}{{end}}", "Reason"},
		{"{{with .FirstName}}Merhaba {{.}}{{end}}", "FirstName"},
		{"{{.Message}}", "Message"},
		{"{{range $i, $item := .Items}}{{$item.URL}}{{end}}", "URL"},
		{"{{range .Items}}{{.URL}}{{end}}", "URL"},
		{"{{range .Items}}{{end}}{{with .Items}}{{else}}{{.TicketCode}}{{end}}", "TicketCode"},
		{"{{(index .Items 0).URL}}", "URL"},
		// Everything at once, with no name written.
		{"{{.}}", "."},
		{"{{$}}", "$"},
		{"{{.Items}}", "Items"},
		{"{{(.Items)}}", "Items"},
		{"{{range .Items}}{{.}}{{end}}", "."},
		{"{{range $i, $item := .Items}}{{$item}}{{end}}", "$item"},
		{"{{with .Items}}{{.}}{{end}}", "."},
		{`{{index . "TicketCode"}}`, "."},
		{`{{"TicketCode" | index .}}`, "."},
		{`{{with index $ "TicketCode"}}{{.}}{{end}}`, "$"},
		{`{{if eq (index . "TicketCode") "K7M2"}}{{.Venue}}{{end}}`, "."},
		{`{{slice (index . "TicketCode") 0 2}}`, "."},
		{"{{index .Items 0}}", "Items"},
		{`{{or .Items ""}}`, "Items"},
		{"{{$all := .}}{{$all}}", "$all"},
		{"{{if $all := .}}{{$all}}{{end}}", "$all"},
		{`{{$x := ""}}{{$y := ""}}{{range .Items}}{{$y}}{{$y = $x}}{{$x = .}}{{end}}`, "$y"},
	} {
		text := requests.InboxVariant{Title: "{{.EventName}}", Summary: c.summary, Link: eventLink}
		off, on := inboxType([]string{"email", "inbox"}, text, wideSample), inboxType([]string{"email", "inbox", "push"}, text, wideSample)
		if _, _, err := operatorChange(key, off, []string{"email", "inbox", "push"}, nil); err == nil {
			t.Errorf("%s: push opened over it", c.summary)
		} else if got, want := inboxProblems(t, err), []InboxTextProblem{{"summary", "not_allowed", c.name}}; !reflect.DeepEqual(got, want) {
			t.Errorf("%s: %v, want %v", c.summary, got, want)
		}

		var refused *apperrors.AppError
		if err := checkInboxVariant(key, []string{"email", "inbox", "push"}, &text); !errors.As(err, &refused) ||
			refused.Code != errInboxVariantInvalid.Code || refused.Params["part"] != "summary" || refused.Params["name"] != c.name {
			t.Errorf("%s, seeded: %v", c.summary, err)
		}
		// Without push it is the text it was, and push can always be closed.
		if err := checkInboxVariant(key, []string{"email", "inbox"}, &text); err != nil {
			t.Errorf("%s, seeded without push: %v", c.summary, err)
		}
		for _, channels := range [][]string{{"email", "inbox"}, {"email"}} {
			if _, _, err := operatorChange(key, on, channels, nil); err != nil {
				t.Errorf("%s, push closed: %v", c.summary, err)
			}
		}
	}
}

func TestPlainTextsMayGoByPush(t *testing.T) {
	for _, summary := range []string{
		"",
		"Biletin geçerli.",
		"{{with .Venue}}Yer: {{.}}{{end}}",
		"{{if .Items}}{{len .Items}} form{{end}}",
		"{{if gt (len .Items) 1}}{{len .Items}} form{{end}}",
		"{{if and .Items (not .Venue)}}{{.StartsAt}}{{end}}",
		"{{(index .Items 0).Title}}",
		"{{with index .Items 0}}{{.Title}}{{end}}",
		"{{range .Items}}{{.Title}} {{$.EventName}}{{else}}{{.Venue}}{{end}}",
		"{{range .ChangedFields}}{{.}} {{end}}",
		"{{$venue := .Venue}}{{$venue}}",
		`{{or .NewVenue .Venue "Yer yakında"}}`,
	} {
		if err := checkInboxVariant("event.reminder", []string{"inbox", "push"}, &requests.InboxVariant{Title: "{{.EventName}}", Summary: summary, Link: eventLink}); err != nil {
			t.Errorf("%s: %v", summary, err)
		}
	}
}

// Every field is said at once, and a text written while push is on, or with
// it, is held to the same, with or without sample variables.
func TestAnOperatorsTextIsHeldToWhatAPhoneMayShow(t *testing.T) {
	leaky := &database.NotificationTypeInbox{Title: "{{.FirstName}}", Summary: "{{.TicketCode}}", Link: "/t?c={{.TicketCode}}"}
	want := []InboxTextProblem{{"title", "not_allowed", "FirstName"}, {"summary", "not_allowed", "TicketCode"}, {"link", "not_allowed", "TicketCode"}}
	for name, sample := range map[string]json.RawMessage{"a sample": wideSample, "no sample": nil} {
		kind := inboxType([]string{"email", "inbox"}, requests.InboxVariant{Title: "{{.EventName}}", Link: eventLink}, sample)
		if _, _, err := operatorChange("event.reminder", kind, nil, leaky); err != nil {
			t.Errorf("%s, without push: %v", name, err)
		}
		if _, _, err := operatorChange("event.reminder", kind, []string{"inbox", "push"}, leaky); err == nil {
			t.Errorf("%s: push opened with the text", name)
		} else if got := inboxProblems(t, err); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: %v, want %v", name, got, want)
		}
		kind.DefaultChannels = []string{"email", "inbox", "push"}
		if _, _, err := operatorChange("event.reminder", kind, nil, leaky); err == nil {
			t.Errorf("%s: the text was taken while push is on", name)
		}
	}
}

// accountTexts are the seeded texts of the types that go by push only while
// core's phone preferences are on.
var accountTexts = map[string]requests.InboxVariant{
	"club.team-membership":      {Title: "{{.TeamName}} {{if eq .Action \"added\"}}{{if eq .Role \"leader\"}}ekibinin lideri oldun{{else if eq .Role \"coordinator\"}}ekibinin koordinatörü oldun{{else}}ekibine eklendin{{end}}{{else}}{{if eq .Role \"leader\"}}ekibindeki liderliğin bitti{{else if eq .Role \"coordinator\"}}ekibindeki koordinatörlüğün bitti{{else}}ekibinden çıkarıldın{{end}}{{end}}", Summary: "{{if eq .Role \"leader\" \"coordinator\"}}{{if eq .Action \"added\"}}Yönetim yetkilerin tanımlandı{{else}}Bu ekipten gelen yönetim yetkilerin kaldırıldı{{end}}{{end}}", Link: "https://my.yildizskylab.com/permissions"},
	"club.role-membership":      {Title: "{{.GroupName}} {{if eq .Action \"added\"}}grubuna eklendin{{else}}grubundan çıkarıldın{{end}}", Summary: "{{if eq .Action \"added\"}}Yönetim yetkilerin tanımlandı{{else}}Bu gruptan gelen yönetim yetkilerin kaldırıldı{{end}}", Link: "https://my.yildizskylab.com/permissions"},
	"club.group-membership":     {Title: "{{.GroupName}} {{if eq .Action \"added\"}}grubuna eklendin{{else}}grubundan çıkarıldın{{end}}", Summary: "", Link: "https://my.yildizskylab.com/permissions"},
	"club.app-role":             {Title: "Uygulama yetkin değişti", Summary: "{{.AppName}} · {{.RoleName}} rolü {{if eq .Action \"added\"}}verildi{{else}}kaldırıldı{{end}}", Link: "https://my.yildizskylab.com/permissions"},
	"club.management-term":      {Title: "{{if eq .Notice \"expired-list\"}}{{.Count}} yönetim üyeliğinin süresi doldu{{else if eq .Notice \"weekly-summary\"}}Süresi dolmuş yönetim üyelikleri: {{.Count}}{{else if eq .Self \"yes\"}}{{.GroupName}} görevinin süresi {{.EndsAt}} günü doluyor{{else}}{{.GroupName}} grubunda bir görevin süresi {{.EndsAt}} günü doluyor{{end}}", Summary: "", Link: "https://admin.yildizskylab.com/groups{{if .GroupId}}/{{.GroupId}}{{else}}{{end}}"},
	"account.security-alert":    {Title: "{{.EventTitle}}", Summary: "{{if eq .EventTitle \"Bir yönetici hesabını değiştirdi\"}}Beklemiyorsan info@yildizskylab.com adresine yaz{{else}}Haberin yoksa hesabını güvene al{{end}}", Link: "https://my.yildizskylab.com/security"},
	"core.certificate":          {Title: "{{.EventName}} sertifikan hazır", Summary: "", Link: "https://yildizskylab.com/sertifika/{{.Serial}}"},
	"core.award-certificate":    {Title: "{{if le (len .AwardName) 60}}{{.AwardName}} sertifikan hazır{{else}}Derece sertifikan hazır{{end}}", Summary: "{{if gt (len .AwardName) 60}}{{.AwardName}} · {{end}}{{.CompetitionName}}", Link: "https://yildizskylab.com/sertifika/{{.Serial}}"},
	"core.certificate-revoked":  {Title: "{{.EventName}}{{if index . \"AwardName\"}}{{if le (len .AwardName) 60}}: {{.AwardName}}{{end}}{{end}} sertifikan iptal edildi", Summary: "{{if index . \"AwardName\"}}{{if gt (len .AwardName) 60}}{{.AwardName}}{{end}}{{end}}", Link: "https://yildizskylab.com/sertifika/{{.Serial}}"},
	"competition.entry-added":   {Title: "{{.EventName}}: yarışma kaydın yapıldı", Summary: "", Link: "/events/{{.EventId}}"},
	"competition.entry-removed": {Title: "{{.EventName}}: yarışma kaydın kaldırıldı", Summary: "", Link: "/events/{{.EventId}}"},
	"team.task.assigned":        {Title: "{{.TeamName}}: sana görev verildi", Summary: "{{.TaskTitle}}{{if .DueAt}} · Son tarih {{.DueAt}}{{else}}{{end}}", Link: "https://admin.yildizskylab.com/my-teams/{{.TeamId}}/tasks/{{.TeamTaskId}}"},
	"team.task.returned":        {Title: "{{.TeamName}}: teslimin geri döndü", Summary: "{{.TaskTitle}}", Link: "https://admin.yildizskylab.com/my-teams/{{.TeamId}}/tasks/{{.TeamTaskId}}"},
	"team.task.reviewed":        {Title: "{{.TeamName}}: teslimin değerlendirildi", Summary: "{{.TaskTitle}}", Link: "https://admin.yildizskylab.com/my-teams/{{.TeamId}}/tasks/{{.TeamTaskId}}"},
	"team.task.due-soon":        {Title: "{{.TeamName}}: görevin son tarihi yaklaşıyor", Summary: "{{.TaskTitle}} · Son tarih {{.DueAt}}", Link: "https://admin.yildizskylab.com/my-teams/{{.TeamId}}/tasks/{{.TeamTaskId}}"},
	"team.task.changed":         {Title: "{{.TeamName}}: görevinin son tarihi değişti", Summary: "{{.TaskTitle}} · Yeni son tarih {{.DueAt}}", Link: "https://admin.yildizskylab.com/my-teams/{{.TeamId}}/tasks/{{.TeamTaskId}}"},
}

func TestTheAccountsAndTasksTextsMayGoByPush(t *testing.T) {
	for key, text := range accountTexts {
		if !push.Sends(key) {
			t.Errorf("%s is not sent", key)
		}
		if err := checkInboxVariant(key, []string{"email", "inbox", "push"}, &text); err != nil {
			t.Errorf("%s: %v", key, err)
		}
	}
	for _, c := range []struct{ key, title, summary, link, field, name string }{
		// Who made the change, a certificate's number and a task's title.
		{"club.app-role", "{{.AppName}} · {{.ActorName}}", "", "", "title", "ActorName"},
		{"club.team-membership", "{{.TeamName}}", "{{.LeaderName}}", "", "summary", "LeaderName"},
		{"core.certificate", "{{.EventName}} {{.Serial}}", "", "", "title", "Serial"},
		{"team.task.assigned", "{{.TeamName}}: {{.TaskTitle}}", "{{.TaskTitle}}", "", "title", "TaskTitle"},
		{"team.task.assigned", "{{.TeamName}}", "{{.TaskTitle}}", "/t?c={{.TaskTitle}}", "link", "TaskTitle"},
		{"account.security-alert", "{{.EventTitle}}", "{{.IpAddress}}", "", "summary", "IpAddress"},
		{"core.certificate-revoked", `{{index . "FirstName"}}`, "", "", "title", "."},
		// One type's field is not another's.
		{"event.updated", "{{.GroupName}}", "", "", "title", "GroupName"},
	} {
		var refused *apperrors.AppError
		err := checkInboxVariant(c.key, []string{"inbox", "push"}, &requests.InboxVariant{Title: c.title, Summary: c.summary, Link: c.link})
		if !errors.As(err, &refused) || refused.Params["part"] != c.field || refused.Params["name"] != c.name {
			t.Errorf("%s, %q %q %q: %v", c.key, c.title, c.summary, c.link, err)
		}
	}
}
