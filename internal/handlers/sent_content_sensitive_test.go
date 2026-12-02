package handlers

import (
	"context"
	"encoding/json"
	"io"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/skynotify-backend/internal/database"
	"github.com/skylab-kulubu/skynotify-backend/internal/mailer"
)

// renderedSend is a single mail whose queue row holds what the template
// rendered for its recipient, as a send stores it. The template was written
// a minute before the send.
type renderedSend struct {
	key                      string
	sensitive                *bool
	subject, plainText, html string
	variables                map[string]any
	sentBy                   string
	createdAt                time.Time
	cleared                  bool
}

func seedRenderedSend(t *testing.T, db *database.Store, send renderedSend) (uuid.UUID, uuid.UUID) {
	t.Helper()
	ctx := context.Background()
	variables, err := json.Marshal(send.variables)
	if err != nil {
		t.Fatal(err)
	}
	recipient := mailer.RecipientInfo{FullName: "Ayşe Kaya", Email: "ayse@example.com"}
	rendered, err := mailer.Render(send.subject, send.plainText, send.html, variables, recipient)
	if err != nil {
		t.Fatal(err)
	}
	var key *string
	if send.key != "" {
		key = &send.key
	}
	written := send.createdAt.Add(-time.Minute)
	var templateID uuid.UUID
	if err := db.Conn.QueryRow(ctx, `
		INSERT INTO templates (name, key, subject, html_content, plain_text_content, react_email_content, content_sensitive,
		                       created_at, updated_at)
		VALUES ('Şablon', $1, $2, $3, $4, '', $5, $6, $6) RETURNING id`,
		key, send.subject, send.html, send.plainText, send.sensitive, written).Scan(&templateID); err != nil {
		t.Fatal(err)
	}
	var cleared *time.Time
	if send.cleared {
		cleared = &send.createdAt
		rendered = mailer.Rendered{}
		variables = []byte(`{}`)
	}
	var taskID, rowID uuid.UUID
	if err := db.Conn.QueryRow(ctx, `
		INSERT INTO mail_tasks (sent_by, template_id, body_variables, created_at, content_cleared_at, content_sensitive_at_send)
		VALUES ($1, $2, $3, $4, $5, COALESCE($6::boolean::text, 'unset')) RETURNING id`,
		send.sentBy, templateID, variables, send.createdAt, cleared, send.sensitive).Scan(&taskID); err != nil {
		t.Fatal(err)
	}
	var html *string
	if rendered.HTML != "" {
		html = &rendered.HTML
	}
	if err := db.Conn.QueryRow(ctx, `
		INSERT INTO mail_queue (task_id, recipient_full_name, recipient_email, subject, body, body_html, status, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, 'sent', $7) RETURNING id`,
		taskID, recipient.FullName, recipient.Email, rendered.Subject, rendered.PlainText, html, send.createdAt).Scan(&rowID); err != nil {
		t.Fatal(err)
	}
	return taskID, rowID
}

// keptContent is everything the database keeps of a send's content: its
// rows' mails and its variables.
func keptContent(t *testing.T, db *database.Store, task uuid.UUID) string {
	t.Helper()
	var kept string
	if err := db.Conn.QueryRow(context.Background(), `
		SELECT mt.body_variables::text || ' ' || COALESCE(string_agg(q.subject || ' ' || q.body || ' ' || COALESCE(q.body_html, ''), ' '), '')
		FROM mail_tasks mt LEFT JOIN mail_queue q ON q.task_id = mt.id
		WHERE mt.id = $1 GROUP BY mt.id`, task).Scan(&kept); err != nil {
		t.Fatal(err)
	}
	return kept
}

const (
	resetLink = "https://e.yildizskylab.com/realms/e-skylab/login-actions/action-token?key=eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiJheXNlIn0.c2ln&client_id=account"
	loginCode = "604918"
)

// keycloakLike is a Keycloak mail as the seed writes it: the link in an href
// and in the text, a code, the person's name.
func keycloakLike(key string, sentBy string, createdAt time.Time) renderedSend {
	return renderedSend{
		key:       key,
		subject:   "Parola sıfırlama — kodun {{.code}}",
		plainText: "Merhaba {{.firstName}},\nBağlantı: {{.link}}\nKod: {{.code}}\n{{.linkExpirationMinutes}} dakika geçerli.",
		html: `<p>Merhaba {{.firstName}},</p><p><a href="{{.link}}">Parolamı sıfırla</a></p>` +
			`<p>Açılmazsa: {{.link}}</p><p>Kod: <b>{{.code}}</b></p><p>{{.linkExpirationMinutes}} dakika geçerli.</p>`,
		variables: map[string]any{
			"link": resetLink, "linkExpirationMinutes": "1440", "code": loginCode, "codeExpirationMinutes": "10",
			"firstName": "Ayşe", "username": "ayse", "realmDisplayName": "SKY LAB", "subjectKey": "passwordResetSubject",
		},
		sentBy:    sentBy,
		createdAt: createdAt,
	}
}

func getAsNamed(t *testing.T, app *fiber.App, path, sub, name string, roles ...string) (int, []byte, string) {
	t.Helper()
	request := httptest.NewRequest(fiber.MethodGet, path, nil)
	request.Header.Set("X-Test-Sub", sub)
	request.Header.Set("X-Test-Name", name)
	request.Header.Set("X-Test-Roles", strings.Join(roles, ","))
	response, err := app.Test(request)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	return response.StatusCode, body, response.Header.Get(fiber.HeaderCacheControl)
}

func countViews(t *testing.T, db *database.Store, task uuid.UUID) int {
	t.Helper()
	var n int
	if err := db.Conn.QueryRow(context.Background(), `SELECT count(*) FROM sent_content_views WHERE task_id = $1`, task).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// A sensitive mail — a Keycloak password reset, its link and its code — is
// kept as sent and shown so to whoever holds skynotify:mails:read, with no
// other role, whoever sent it (Yusuf, 2026-11-24: nothing is masked). Every
// opening is recorded, as sent: masked_by none.
func TestSensitiveContentIsShownAsSentAndEachOpeningRecorded(t *testing.T) {
	db := lifecycleHandlerStore(t)
	now := time.Now().UTC().Truncate(time.Second)
	app := contentApp(t, db, now)
	reader := []string{"skynotify:access", MailsReadRole}
	task, row := seedRenderedSend(t, db, keycloakLike("keycloak.reset-password", "service-account-keycloak-mailer", now.Add(-time.Hour)))
	path := "/mail_tasks/" + task.String() + "/queue/" + row.String() + "/content"

	kept := keptContent(t, db, task)
	for _, raw := range []string{resetLink, loginCode} {
		if !strings.Contains(kept, raw) {
			t.Errorf("the database does not keep %q as sent: %s", raw, kept)
		}
	}

	status, body, cache := getAsNamed(t, app, path, contentOther, "Yusuf Açmacı", reader...)
	if status != 200 || cache != "no-store" {
		t.Fatalf("content = %d (Cache-Control %q) %s", status, cache, body)
	}
	var answer contentAnswer
	if err := json.Unmarshal(body, &answer); err != nil {
		t.Fatal(err)
	}
	if answer.Access != "available" || answer.Subject == nil || answer.PlainText == nil || answer.HTML == nil {
		t.Fatalf("content = %s, want the mail as sent", body)
	}
	if !strings.Contains(*answer.Subject, loginCode) || !strings.Contains(*answer.PlainText, resetLink) ||
		!strings.Contains(*answer.PlainText, loginCode) || !strings.Contains(*answer.HTML, "action-token?key=") {
		t.Errorf("content = %+v, want its code and its link as sent", answer)
	}
	if strings.Contains(*answer.HTML, "data-skynotify-masked") || strings.Contains(*answer.HTML, "••••••") {
		t.Errorf("html is masked: %s", *answer.HTML)
	}
	if answer.MaskedBy != nil || answer.MaskedVariables != nil {
		t.Errorf("masked_by %v, masked_variables %v; want null", answer.MaskedBy, answer.MaskedVariables)
	}

	var actorSub, actorName, maskedBy string
	var maskedVariables []string
	var queueItem uuid.UUID
	if err := db.Conn.QueryRow(context.Background(), `
		SELECT actor_sub, actor_name, masked_by, masked_variables, queue_item_id
		FROM sent_content_views WHERE task_id = $1`, task).Scan(&actorSub, &actorName, &maskedBy, &maskedVariables, &queueItem); err != nil {
		t.Fatalf("the opening was not recorded: %v", err)
	}
	if actorSub != contentOther || actorName != "Yusuf Açmacı" || maskedBy != "none" || len(maskedVariables) != 0 || queueItem != row {
		t.Errorf("recorded: %s %q %s %v %s", actorSub, actorName, maskedBy, maskedVariables, queueItem)
	}
	if answer := contentAs(t, app, task, row, contentOther, reader...); answer.Access != "available" {
		t.Fatalf("second opening: %+v", answer)
	}
	if n := countViews(t, db, task); n != 2 {
		t.Errorf("openings recorded = %d, want 2", n)
	}
}

// No sensitive mail leaves without the record of who opened it.
func TestSensitiveContentIsNotShownWhenTheOpeningCannotBeRecorded(t *testing.T) {
	db := lifecycleHandlerStore(t)
	now := time.Now().UTC().Truncate(time.Second)
	app := contentApp(t, db, now)
	task, row := seedRenderedSend(t, db, keycloakLike("keycloak.reset-password", contentSender, now.Add(-time.Hour)))
	if _, err := db.Conn.Exec(context.Background(), `
		CREATE FUNCTION refuse_view() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'no record'; END $$;
		CREATE TRIGGER refuse_view BEFORE INSERT ON sent_content_views FOR EACH ROW EXECUTE FUNCTION refuse_view();`); err != nil {
		t.Fatal(err)
	}
	status, body := getAs(t, app, "/mail_tasks/"+task.String()+"/queue/"+row.String()+"/content", contentSender, "skynotify:access", MailsReadRole)
	if status == 200 || strings.Contains(string(body), "Merhaba") || strings.Contains(string(body), loginCode) {
		t.Errorf("content with no record = %d %s, want an error and no content", status, body)
	}
}

// A mail that is not sensitive is shown as sent, link and all, and its opening
// is not recorded.
func TestShownContentIsAsSentAndNotRecorded(t *testing.T) {
	db := lifecycleHandlerStore(t)
	now := time.Now().UTC().Truncate(time.Second)
	app := contentApp(t, db, now)
	no := false
	send := keycloakLike("core.welcome", contentSender, now.Add(-time.Hour))
	send.sensitive = &no
	task, row := seedRenderedSend(t, db, send)

	answer := contentAs(t, app, task, row, contentSender, "skynotify:access", MailsReadRole)
	if answer.Access != "available" || answer.HTML == nil || !strings.Contains(*answer.HTML, "action-token?key=") ||
		!strings.Contains(*answer.PlainText, resetLink) || !strings.Contains(*answer.Subject, loginCode) {
		t.Errorf("content = %+v, want the mail as sent", answer)
	}
	if n := countViews(t, db, task); n != 0 {
		t.Errorf("openings recorded = %d, want 0", n)
	}
}

// A send the content sweep masked by an older release stays masked: the raw mail
// was not kept. It reads masked, with how and what, and each opening is
// recorded so.
func TestContentMaskedBeforeStaysMaskedAndItsOpeningRecorded(t *testing.T) {
	db := lifecycleHandlerStore(t)
	now := time.Now().UTC().Truncate(time.Second)
	app := contentApp(t, db, now)
	task, row := seedRenderedSend(t, db, keycloakLike("keycloak.reset-password", contentSender, now.Add(-time.Hour)))
	masked := `<p>Merhaba Ayşe,</p><p>Kod: <b><mark data-skynotify-masked="">••••••</mark></b></p>`
	if _, err := db.Conn.Exec(context.Background(), `
		WITH q AS (UPDATE mail_queue SET subject = 'Parola sıfırlama — kodun ••••••', body = 'Kod: ••••••', body_html = $2
		           WHERE task_id = $1)
		UPDATE mail_tasks SET body_variables = '{"code":"••••••","link":"••••••"}', content_mask_due = false,
		       content_masked_at = now() - interval '30 minutes', content_masked_by = 'variables',
		       content_masked_variables = '{code,link}'
		WHERE id = $1`, task, masked); err != nil {
		t.Fatal(err)
	}

	answer := contentAs(t, app, task, row, contentOther, "skynotify:access", MailsReadRole)
	if answer.Access != "masked" || answer.HTML == nil || *answer.HTML != masked || answer.Subject == nil || strings.Contains(*answer.Subject, loginCode) {
		t.Fatalf("content = %+v, want the masked mail as kept", answer)
	}
	if answer.MaskedBy == nil || *answer.MaskedBy != "variables" || strings.Join(answer.MaskedVariables, ",") != "code,link" {
		t.Errorf("masked_by %v, masked_variables %v; want variables, [code link]", answer.MaskedBy, answer.MaskedVariables)
	}
	var maskedBy string
	var maskedVariables []string
	if err := db.Conn.QueryRow(context.Background(), `
		SELECT masked_by, masked_variables FROM sent_content_views WHERE task_id = $1`, task).Scan(&maskedBy, &maskedVariables); err != nil {
		t.Fatalf("the opening was not recorded: %v", err)
	}
	if maskedBy != "variables" || strings.Join(maskedVariables, ",") != "code,link" {
		t.Errorf("recorded %s %v, want variables [code link]", maskedBy, maskedVariables)
	}
}

// A sensitive send emptied within the retention period — before sensitive
// content was kept, or because it could not be masked — says so, not that it
// is secret or expired, to every reader alike.
func TestSensitiveSendEmptiedBeforeItWasKeptIsNotKept(t *testing.T) {
	db := lifecycleHandlerStore(t)
	now := time.Now().UTC().Truncate(time.Second)
	app := contentApp(t, db, now)
	reader := []string{"skynotify:access", MailsReadRole}

	sensitive := keycloakLike("keycloak.reset-password", contentSender, now.Add(-48*time.Hour))
	sensitive.cleared = true
	task, row := seedRenderedSend(t, db, sensitive)
	if answer := contentAs(t, app, task, row, contentOther, reader...); answer.Access != "not_kept" || answer.Subject != nil || answer.HTML != nil {
		t.Errorf("emptied sensitive send: %+v, want not_kept", answer)
	}
	status, body := getAs(t, app, "/mail_tasks/"+task.String(), contentOther, reader...)
	var send struct {
		ContentAccess string `json:"content_access"`
	}
	if err := json.Unmarshal(body, &send); status != 200 || err != nil || send.ContentAccess != "not_kept" {
		t.Errorf("send = %d %s, want content_access not_kept", status, body)
	}
	if n := countViews(t, db, task); n != 0 {
		t.Errorf("openings recorded = %d, want 0", n)
	}

	no := false
	shown := keycloakLike("core.welcome", contentSender, now.Add(-48*time.Hour))
	shown.sensitive, shown.cleared = &no, true
	shownTask, shownRow := seedRenderedSend(t, db, shown)
	if answer := contentAs(t, app, shownTask, shownRow, contentOther, reader...); answer.Access != "expired" {
		t.Errorf("emptied shown send: %+v, want expired", answer)
	}
}

// The database's lock and Go's are one list.
func TestTheDatabaseLocksTheSameKeysAsGo(t *testing.T) {
	db := lifecycleHandlerStore(t)
	keys := []string{
		"keycloak.verify-email", "keycloak.generic", "account.security-alert", "auth.x", "login.y", "otp.z",
		"core.contact-consent-confirm", "event.ticket-created", "event.reminder", "event.ticket-issued",
		"event.waitlist-promoted", "event.waitlist-joined", "event.registration-full",
		"core.email-change-link", "place.sign-in-link", "core.log-in", "forms.sign-in", "place.one-time-link",
		"place.giris-baglantisi", "core.dogrulama-kodu", "club.davet", "forms.onay", "core.sifre", "x.pass-code",
		"core.welcome", "core.certificate", "club.team-membership", "forms.form-copy", "forms.status-changed",
		"mail.approval-requested", "ops.send-failed", "event.updated", "free.basic", "club.privilege-change",
		"core.codex", "a..login", "sign.in-x",
	}
	for _, key := range keys {
		var locked bool
		if err := db.Conn.QueryRow(context.Background(), `SELECT template_key_content_locked($1)`, key).Scan(&locked); err != nil {
			t.Fatal(err)
		}
		if want := ContentSensitiveLocked(&key); locked != want {
			t.Errorf("%s: database %v, Go %v", key, locked, want)
		}
	}
}
