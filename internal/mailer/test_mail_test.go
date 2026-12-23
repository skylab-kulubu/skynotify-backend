package mailer_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/skynotify-backend/internal/consent"
	"github.com/skylab-kulubu/skynotify-backend/internal/database"
	"github.com/skylab-kulubu/skynotify-backend/internal/mailer"
)

// A test mail (POST /mail_tasks/test), queued on a real database and taken by
// the dispatcher's own turn.

const testLink = "https://my.example.org/communication-preferences"

// testMailQueue is unsubscribeQueue (Mehmet's address bounced, Zeynep's left
// the duyuru stream) and a published template that writes who it is for and
// their link.
func testMailQueue(t *testing.T) (*database.Store, uuid.UUID) {
	t.Helper()
	db := unsubscribeQueue(t)
	template, err := db.PublishTemplateWrite(context.Background(), database.VersionAuthor{Kind: database.TemplateAuthorKindTemplateSeed},
		func(q *database.Queries) (database.Template, error) {
			return q.UpsertTemplateByKey(context.Background(), database.UpsertTemplateByKeyParams{
				Key: "test.mail", Name: "Etkinlik", Subject: "{{.Baslik}}", ReactEmailContent: "{}", ContractRequiredVariables: []byte(`[]`),
				HtmlContent:      `<html><body><p>Merhaba {{.FullName}} ({{.Email}})</p><a href="{{.UnsubscribeUrl}}">Çık</a></body></html>`,
				PlainTextContent: "Merhaba {{.FullName}}",
			})
		})
	if err != nil {
		t.Fatal(err)
	}
	return db, template.ID
}

func testMail(template uuid.UUID, purpose mailer.SendPurpose, recipients ...string) mailer.TestMail {
	name := "Gönderen Kişi"
	return mailer.TestMail{
		SentBy: laneSender, SentByName: &name, TemplateID: template, BodyVariables: []byte(`{"Baslik":"Bahar şenliği"}`),
		Sample:     mailer.RecipientInfo{FullName: "Örnek Alıcı", Email: "ornek@example.com", UnsubscribeURL: testLink},
		Recipients: recipients, Purpose: purpose,
	}
}

type testRow struct {
	id                                 uuid.UUID
	task                               uuid.UUID
	subject, body, html                string
	link, token, skip                  *string
	testSend, erased, tracked, checked bool
}

func testRowTo(t *testing.T, db *database.Store, email string) testRow {
	t.Helper()
	var row testRow
	if err := db.Conn.QueryRow(context.Background(), `
		SELECT q.id, q.task_id, q.subject, q.body, coalesce(q.body_html, ''), q.list_unsubscribe_url, q.tracking_token::text,
		       q.tracking_skip_reason, t.test_send, t.erase_after_send, t.tracking_requested, q.preference_checked_at IS NOT NULL
		FROM mail_queue q JOIN mail_tasks t ON t.id = q.task_id
		WHERE q.recipient_email = $1`, email).
		Scan(&row.id, &row.task, &row.subject, &row.body, &row.html, &row.link, &row.token, &row.skip, &row.testSend, &row.erased,
			&row.tracked, &row.checked); err != nil {
		t.Fatalf("row to %s: %v", email, err)
	}
	return row
}

func countOf(t *testing.T, db *database.Store, query string, args ...any) int {
	t.Helper()
	var n int
	if err := db.Conn.QueryRow(context.Background(), query, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// The mail is the one the sample recipient would get, with [TEST] before its
// subject. It goes to the addresses nothing holds; each other's reason is said
// in its place. No row has a link of List-Unsubscribe or a tracking token, no
// one's own link is anywhere in it, and the log names no address.
func TestATestMailGoesToTheAddressesNothingHolds(t *testing.T) {
	logs := captureMailerLogs(t)
	db, template := testMailQueue(t)
	core := preferenceCore()
	core.accounts["baris@example.com"] = barisSub.String()
	m := preferenceMailer(t, db, core, true)

	result, err := m.SendTest(context.Background(), testMail(template, duyuruSend(true),
		"uye@example.com", "MEHMET@example.com", "zeynep@example.com", "baris@example.com", "UYE@example.com"))
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"", "suppressed", "unsubscribed", "opted_out", "duplicate"}; !slices.Equal(result.Skipped, want) || result.Queued != 1 {
		t.Fatalf("result %+v, want %q", result, want)
	}
	if result.Remaining != mailer.TestMailsPerHour-1 {
		t.Errorf("%d more this hour, want %d", result.Remaining, mailer.TestMailsPerHour-1)
	}
	row := testRowTo(t, db, "uye@example.com")
	if row.subject != "[TEST] Bahar şenliği" || !strings.Contains(row.body, "Merhaba Örnek Alıcı") ||
		!strings.Contains(row.html, "Merhaba Örnek Alıcı (ornek@example.com)") || !strings.Contains(row.html, `<a href="`+testLink+`">Çık</a>`) {
		t.Errorf("the mail %q %q %q, want the sample recipient's with the sample link", row.subject, row.body, row.html)
	}
	if !strings.Contains(row.body, testLink) || strings.Count(row.html, testLink) != 1 {
		t.Errorf("the plain text %q and the HTML %q: want the link once in each", row.body, row.html)
	}
	if strings.Contains(row.html+row.body, personLink("")) || strings.Contains(row.html+row.body, "/api/skynotify") {
		t.Errorf("someone's own link is in the mail: %s %s", row.body, row.html)
	}
	if row.link != nil || row.token != nil || row.skip != nil || row.tracked || !row.testSend || !row.erased || !row.checked {
		t.Errorf("the row %+v: want a test send, untracked, without List-Unsubscribe, asked about", row)
	}
	if n := countOf(t, db, `SELECT count(*) FROM mail_queue`); n != 1 {
		t.Errorf("%d rows, want none for an address that is held", n)
	}
	if n := countOf(t, db, `SELECT count(*) FROM mail_test_sends WHERE kind = 'send' AND task_id = $1 AND template_id = $2
		AND template_version_id IS NOT NULL AND recipients = 5 AND queued = 1 AND actor_sub = $3 AND actor_name = 'Gönderen Kişi'`,
		row.task, template, laneSender); n != 1 {
		t.Error("no record of who sent the test")
	}
	for _, line := range logs.lines(t) {
		for field, value := range line {
			if text, ok := value.(string); ok && strings.Contains(text, "@example.com") {
				t.Errorf("the log names an address in %s: %s", field, text)
			}
		}
	}

	taken := preferenceTurn(t, m)
	if len(taken) != 1 || taken[0].ID != row.id || taken[0].ListUnsubscribeUrl != nil {
		t.Fatalf("taken %+v, want the test mail, without a link", taken)
	}
}

// What holds a test mail is looked at again in its turn: the person turned the
// category off, the address left the stream.
func TestATestMailIsHeldInItsTurnToo(t *testing.T) {
	db, template := testMailQueue(t)
	core := preferenceCore()
	m := preferenceMailer(t, db, core, true)
	if result, err := m.SendTest(context.Background(), testMail(template, duyuruSend(true), "uye@example.com", "misafir@example.com")); err != nil || result.Queued != 2 {
		t.Fatalf("%+v %v, want both queued", result, err)
	}
	member, guest := testRowTo(t, db, "uye@example.com"), testRowTo(t, db, "misafir@example.com")
	core.set(func(f *fakeVerdicts) { f.opted[ayseSub.String()] = consent.ReasonOptedOut })
	if _, err := db.Conn.Exec(context.Background(), `INSERT INTO mail_unsubscribes (address, stream, source) VALUES ('misafir@example.com', 'duyuru', 'link')`); err != nil {
		t.Fatal(err)
	}
	// Another process, which was not there when the test was sent.
	if taken := preferenceTurn(t, preferenceMailer(t, db, core, true)); len(taken) != 0 {
		t.Fatalf("taken %+v, want none", taken)
	}
	for id, want := range map[uuid.UUID]string{member.id: "preference: opted_out", guest.id: "suppressed: unsubscribed"} {
		var failure, address string
		if err := db.Conn.QueryRow(context.Background(), `SELECT coalesce(error, ''), recipient_email FROM mail_queue WHERE id = $1`, id).Scan(&failure, &address); err != nil {
			t.Fatal(err)
		}
		if failure != want || address != "" {
			t.Errorf("row %q to %q, want %q and the address erased", failure, address, want)
		}
	}
}

// A promotional test goes only to those who consented to promotional mail,
// asked when it is sent and again in its turn. The way out in its body is
// worded as the send's, on the sample link; no one's withdraw link is in it.
func TestAPromotionalTestNeedsTheConsent(t *testing.T) {
	db, template := testMailQueue(t)
	core := promotionalAudience()
	m := gatedMailer(t, db, mailer.ConsentGate{Promotional: true, Core: core}, purposesOn())
	result, err := m.SendTest(context.Background(), testMail(template, duyuruSend(false), "ayse@example.com", "baska@example.com", "deniz@example.com"))
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"", "no_consent", ""}; !slices.Equal(result.Skipped, want) {
		t.Fatalf("skipped %q, want %q", result.Skipped, want)
	}
	row := testRowTo(t, db, "ayse@example.com")
	if !strings.Contains(row.body, "Tanıtım içerikli e-postaları almak istemiyorsan: İzni geri al <"+testLink+">") ||
		!strings.Contains(row.html, "İzni geri al") || strings.Contains(row.body+row.html, "consents/withdraw") {
		t.Errorf("the way out in %q and %q, want the promotional line on the sample link", row.body, row.html)
	}
	core.mu.Lock()
	core.audiences[consent.PurposePromotional] = core.audiences[consent.PurposePromotional][:2] // Deniz withdrew.
	core.mu.Unlock()
	taken := gatedTurn(t, m)
	if len(taken) != 1 || taken[0].ID != row.id || taken[0].ListUnsubscribeUrl != nil {
		t.Fatalf("taken %+v, want Ayşe's alone, without her withdraw link", taken)
	}
	if link := testRowTo(t, db, "ayse@example.com").link; link != nil {
		t.Errorf("her row was given the link %s", *link)
	}

	core.mu.Lock()
	core.down = true
	core.mu.Unlock()
	silent := gatedMailer(t, db, mailer.ConsentGate{Promotional: true, Core: core}, purposesOn())
	before := countOf(t, db, `SELECT count(*) FROM mail_test_sends`)
	if _, err := silent.SendTest(context.Background(), testMail(template, duyuruSend(false), "ayse@example.com")); !errors.Is(err, mailer.ErrPreferenceUnavailable) {
		t.Errorf("core silent: %v, want refused", err)
	}
	if after := countOf(t, db, `SELECT count(*) FROM mail_test_sends`); after != before {
		t.Errorf("%d records after a refused test, want %d", after, before)
	}
}

// The announcement consent an address without an account needs of a send is
// not asked of a test: its sender picked the address by hand.
func TestATestMailNeedsNoAnnouncementConsent(t *testing.T) {
	db, template := testMailQueue(t)
	m := gatedMailer(t, db, mailer.ConsentGate{ListConsent: true, Core: announcementCore()}, purposesOn())
	if result, err := m.SendTest(context.Background(), testMail(template, duyuruSend(true), "misafir@example.com")); err != nil || result.Queued != 1 {
		t.Fatalf("%+v %v, want it queued", result, err)
	}
	if taken := gatedTurn(t, m); len(taken) != 1 {
		t.Errorf("taken %+v, want the test mail", taken)
	}
}

// A send that skips the unsubscribe record and the suppression list (an islem
// mail, account mail) skips neither as a test: a test is nobody's own
// transaction. It has no way out in it, as the send has none. When it goes to
// no one, no send is written, and it is recorded all the same.
func TestATestMailOfAnExemptSendIsHeldAllTheSame(t *testing.T) {
	db, template := testMailQueue(t)
	m := mailer.NewMailer(db, startFakeSMTP(t).config(), mailer.SenderOn, purposesOn())
	islem := testMail(template, islemSend(), "mehmet@example.com", "zeynep@example.com")
	account := testMail(template, islemSend(), "zeynep@example.com", "mehmet@example.com")
	account.TemplateID, account.BodyVariables = accountTemplate, []byte(`{"code":"123456"}`)
	for name, c := range map[string]struct {
		test mailer.TestMail
		want []string
	}{"islem": {islem, []string{"suppressed", "unsubscribed"}}, "account mail": {account, []string{"unsubscribed", "suppressed"}}} {
		result, err := m.SendTest(context.Background(), c.test)
		if err != nil || !slices.Equal(result.Skipped, c.want) || result.Queued != 0 {
			t.Errorf("%s: %+v %v, want %q", name, result, err, c.want)
		}
	}
	if tasks, records := countOf(t, db, `SELECT count(*) FROM mail_tasks`), countOf(t, db, `SELECT count(*) FROM mail_test_sends WHERE queued = 0 AND task_id IS NULL`); tasks != 0 || records != 2 {
		t.Errorf("%d sends, %d records; want no send and both recorded", tasks, records)
	}

	if _, err := m.SendTest(context.Background(), testMail(template, islemSend(), "ayse@example.com")); err != nil {
		t.Fatal(err)
	}
	if row := testRowTo(t, db, "ayse@example.com"); strings.Contains(row.body+row.html, testLink) || row.subject != "[TEST] Bahar şenliği" {
		t.Errorf("the mail %+v, want none of the way out an islem mail does not have", row)
	}
}

// A test sends the version it names, a draft too. A discarded version, one of
// another template and a mail that does not render are refused, with nothing
// written.
func TestATestMailSendsTheVersionItNames(t *testing.T) {
	db, template := testMailQueue(t)
	ctx := context.Background()
	m := mailer.NewMailer(db, startFakeSMTP(t).config(), mailer.SenderOn)
	published, err := db.GetTemplateById(ctx, template)
	if err != nil {
		t.Fatal(err)
	}
	author, source := laneSender, "<p>{{.Baslik}} taslağı</p>"
	draft := func(name string) uuid.UUID {
		t.Helper()
		saved, _, err := db.SaveTemplateDraft(ctx, template, database.VersionAuthor{Kind: database.TemplateAuthorKindOperator, Sub: &author},
			published.PublishedVersionID, database.VersionContent{Subject: name + " {{.Baslik}}", HTMLSource: &source, MainMode: database.AuthoringModeHtml,
				HTMLContent: source, PlainTextContent: "taslak"},
			func(context.Context, *database.Queries, database.Template, database.VersionContent) error { return nil })
		if err != nil {
			t.Fatal(err)
		}
		return saved.TemplateVersionSummary.ID
	}
	version, discarded := draft("Taslak"), draft("Atılan")
	if _, err := db.DiscardTemplateDraft(ctx, template, discarded); err != nil {
		t.Fatal(err)
	}

	test := testMail(template, mailer.SendPurpose{}, "ayse@example.com")
	test.TemplateVersionID = &version
	if _, err := m.SendTest(ctx, test); err != nil {
		t.Fatal(err)
	}
	if row := testRowTo(t, db, "ayse@example.com"); row.subject != "[TEST] Taslak Bahar şenliği" || row.html != "<p>Bahar şenliği taslağı</p>" {
		t.Errorf("sent %q %q, want the draft", row.subject, row.html)
	}
	if n := countOf(t, db, `SELECT count(*) FROM mail_test_sends WHERE template_version_id = $1`, version); n != 1 {
		t.Error("the record does not name the version")
	}

	broken, foreign := testMail(template, mailer.SendPurpose{}, "deniz@example.com"), initialTemplate
	broken.TemplateID, broken.Sample.FullName = foreign, ""
	for name, c := range map[string]struct {
		test    mailer.TestMail
		version *uuid.UUID
		want    error
	}{
		"discarded":          {testMail(template, mailer.SendPurpose{}, "deniz@example.com"), &discarded, mailer.ErrTestMailVersion},
		"another template's": {broken, &version, mailer.ErrTestMailVersion},
		"does not render":    {broken, nil, mailer.ErrTestMailContent},
	} {
		c.test.TemplateVersionID = c.version
		if _, err := m.SendTest(ctx, c.test); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", name, err, c.want)
		}
	}
	if sends, records := countOf(t, db, `SELECT count(*) FROM mail_tasks`), countOf(t, db, `SELECT count(*) FROM mail_test_sends`); sends != 1 || records != 1 {
		t.Errorf("%d sends, %d records; want the draft's alone", sends, records)
	}
}

// The hour's limit is one count for every process: tests sent at the same
// moment do not pass it together. Another person's do not count, and neither
// do those an hour old.
func TestTheHoursLimitHoldsAcrossProcesses(t *testing.T) {
	db, template := testMailQueue(t)
	ctx := context.Background()
	if _, err := db.Conn.Exec(ctx, `
		INSERT INTO mail_test_sends (kind, template_id, recipients, queued, actor_sub, created_at)
		SELECT 'news', $1::uuid, 1, 0, $2::text, now() - interval '50 minutes' FROM generate_series(1, 17)
		UNION ALL SELECT 'send', $1::uuid, 1, 0, $2::text, now() - interval '61 minutes' FROM generate_series(1, 30)
		UNION ALL SELECT 'send', $1::uuid, 1, 0, 'baska', now() FROM generate_series(1, 30)`, template, laneSender); err != nil {
		t.Fatal(err)
	}
	processes := []mailer.Transactional{
		mailer.NewMailer(db, startFakeSMTP(t).config(), mailer.SenderOn), mailer.NewMailer(db, startFakeSMTP(t).config(), mailer.SenderOn)}
	var sent atomic.Int32
	var running sync.WaitGroup
	for i := range 8 {
		running.Add(1)
		go func() {
			defer running.Done()
			_, err := processes[i%2].SendTest(ctx, testMail(template, mailer.SendPurpose{}, "ayse@example.com"))
			if err == nil {
				sent.Add(1)
			} else if !errors.Is(err, mailer.ErrTestMailRate) {
				t.Error(err)
			}
		}()
	}
	running.Wait()
	if sent.Load() != 3 {
		t.Errorf("%d sent, want the 3 left of the hour's %d", sent.Load(), mailer.TestMailsPerHour)
	}
}

// A test's row names no one once the mail is out.
func TestATestMailIsErasedOnceSent(t *testing.T) {
	db, template := testMailQueue(t)
	sent := &deliveries{}
	m := mailer.NewMailer(db, startFakeSMTP(t).config(), mailer.SenderOn)
	mailer.SetDeliver(m, sent.deliver)
	if _, err := m.SendTest(context.Background(), testMail(template, mailer.SendPurpose{}, "ayse@example.com")); err != nil {
		t.Fatal(err)
	}
	task := testRowTo(t, db, "ayse@example.com").task
	startMailer(t, m, 1)
	m.Wake()
	waitFor(t, "the test to be sent", 10*time.Second, func() bool { return keptRowOf(t, db, task).status == "sent" })
	if jobs := sent.all(); len(jobs) != 1 || jobs[0].RecipientEmail != "ayse@example.com" || jobs[0].Subject != "[TEST] Bahar şenliği" {
		t.Errorf("the relay got %+v, want the test mail", jobs)
	}
	if row := keptRowOf(t, db, task); !row.erased() {
		t.Errorf("sent row %+v: want erased", row)
	}
}
