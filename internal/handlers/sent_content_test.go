package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/skylab-kulubu/skynotify-backend/internal/apperrors"
	"github.com/skylab-kulubu/skynotify-backend/internal/database"
)

const (
	contentSender = "31ef736f-72da-4a40-8791-d523199cf9f0"
	contentOther  = "6b0f1d1e-3c55-4c1e-9d0c-2f6f3b7c9a11"
)

// contentApp serves the send routes with the caller's subject and roles taken
// from the request, as the auth middleware leaves them.
func contentApp(t *testing.T, db *database.Store, now time.Time) *fiber.App {
	t.Helper()
	handler := &mailHandlerImpl{db: db, mailer: &lifecycleMailerStub{}, kc: lifecycleKeycloakStub{}, now: func() time.Time { return now },
		contentRetentionDays: 90}
	app := fiber.New(fiber.Config{ErrorHandler: func(c fiber.Ctx, err error) error {
		var appErr *apperrors.AppError
		if errors.As(err, &appErr) {
			return c.Status(appErr.Status).JSON(appErr)
		}
		if errors.Is(err, pgx.ErrNoRows) {
			return c.SendStatus(fiber.StatusNotFound)
		}
		return c.Status(fiber.StatusInternalServerError).SendString(err.Error())
	}})
	app.Use(func(c fiber.Ctx) error {
		c.Locals("user_id", c.Get("X-Test-Sub"))
		if name := c.Get("X-Test-Name"); name != "" {
			c.Locals("user_name", name)
		}
		c.Locals("roles", strings.Split(c.Get("X-Test-Roles"), ","))
		return c.Next()
	})
	app.Get("/mail_tasks", handler.GetTasks)
	app.Get("/mail_tasks/:id", handler.GetTask)
	app.Get("/mail_tasks/:id/queue/:itemId/content", handler.GetQueueItemContent)
	app.Get("/mail_tasks/:id/content-views", handler.ListContentViews)
	return app
}

type contentSend struct {
	sensitive *bool
	list      bool
	sentBy    string
	createdAt time.Time
	cleared   bool
}

// seedContentSend writes a send of one recipient whose rendered mail names a
// code, and returns the send and its queue row.
func seedContentSend(t *testing.T, db *database.Store, send contentSend) (uuid.UUID, uuid.UUID) {
	t.Helper()
	ctx := context.Background()
	var templateID uuid.UUID
	if err := db.Conn.QueryRow(ctx, `
		INSERT INTO templates (name, subject, html_content, plain_text_content, react_email_content, content_sensitive)
		VALUES ('Şablon', 'Konu', '<p>x</p>', 'x', '', $1) RETURNING id`, send.sensitive).Scan(&templateID); err != nil {
		t.Fatal(err)
	}
	var list *uuid.UUID
	if send.list {
		id := uuid.New()
		list = &id
	}
	var cleared *time.Time
	if send.cleared {
		cleared = &send.createdAt
	}
	var taskID, rowID uuid.UUID
	if err := db.Conn.QueryRow(ctx, `
		INSERT INTO mail_tasks (sent_by, template_id, mail_list_id, body_variables, created_at, content_cleared_at,
		                        content_sensitive_at_send)
		VALUES ($1, $2, $3, '{"Heading":"Merhaba"}', $4, $5, COALESCE($6::boolean::text, 'unset')) RETURNING id`,
		send.sentBy, templateID, list, send.createdAt, cleared, send.sensitive).Scan(&taskID); err != nil {
		t.Fatal(err)
	}
	subject, body, html := "Duyuru", "Merhaba Ayşe", "<p>Merhaba <b>Ayşe</b></p>"
	if send.cleared {
		subject, body, html = "", "", ""
	}
	var htmlValue *string
	if html != "" {
		htmlValue = &html
	}
	if err := db.Conn.QueryRow(ctx, `
		INSERT INTO mail_queue (task_id, recipient_full_name, recipient_email, subject, body, body_html, status, created_at)
		VALUES ($1, 'Ayşe Kaya', 'ayse@example.com', $2, $3, $4, 'sent', $5) RETURNING id`,
		taskID, subject, body, htmlValue, send.createdAt).Scan(&rowID); err != nil {
		t.Fatal(err)
	}
	return taskID, rowID
}

type contentAnswer struct {
	ID              uuid.UUID  `json:"id"`
	TaskID          uuid.UUID  `json:"task_id"`
	Access          string     `json:"access"`
	Subject         *string    `json:"subject"`
	PlainText       *string    `json:"plain_text"`
	HTML            *string    `json:"html"`
	ExpiresAt       *time.Time `json:"expires_at"`
	MaskedVariables []string   `json:"masked_variables"`
	MaskedBy        *string    `json:"masked_by"`
}

func getAs(t *testing.T, app *fiber.App, path, sub string, roles ...string) (int, []byte) {
	t.Helper()
	request := httptest.NewRequest(fiber.MethodGet, path, nil)
	request.Header.Set("X-Test-Sub", sub)
	request.Header.Set("X-Test-Roles", strings.Join(roles, ","))
	response, err := app.Test(request)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	return response.StatusCode, body
}

func contentAs(t *testing.T, app *fiber.App, task, row uuid.UUID, sub string, roles ...string) contentAnswer {
	t.Helper()
	status, body := getAs(t, app, "/mail_tasks/"+task.String()+"/queue/"+row.String()+"/content", sub, roles...)
	if status != fiber.StatusOK {
		t.Fatalf("content status %d: %s", status, body)
	}
	var answer contentAnswer
	if err := json.Unmarshal(body, &answer); err != nil {
		t.Fatal(err)
	}
	return answer
}

// Who sees what (Yusuf, 2026-11-24): whoever holds skynotify:mails:read reads
// every send's content as sent — a list send, a single mail, a sensitive one —
// whoever sent it, with no other role. Each opening of a sensitive send's
// mail is recorded; of any other, not.
func TestEveryReaderOpensEverySendsContentAsSent(t *testing.T) {
	db := lifecycleHandlerStore(t)
	now := time.Date(2026, time.October, 12, 12, 0, 0, 0, time.UTC)
	app := contentApp(t, db, now)
	yes, no := true, false
	recent := now.Add(-time.Hour)

	listTask, listRow := seedContentSend(t, db, contentSend{list: true, sentBy: contentSender, createdAt: recent})
	singleTask, singleRow := seedContentSend(t, db, contentSend{sentBy: contentSender, createdAt: recent})
	shownTask, shownRow := seedContentSend(t, db, contentSend{sensitive: &no, sentBy: contentSender, createdAt: recent})
	markedTask, markedRow := seedContentSend(t, db, contentSend{sensitive: &yes, list: true, sentBy: contentSender, createdAt: recent})

	reader := []string{"skynotify:access", MailsReadRole}
	cases := []struct {
		name      string
		task, row uuid.UUID
		sub       string
		recorded  bool
	}{
		{"list send, a reader", listTask, listRow, contentOther, false},
		{"list send, its sender", listTask, listRow, contentSender, false},
		{"single, sensitive by default, a reader", singleTask, singleRow, contentOther, true},
		{"single, sensitive by default, its sender", singleTask, singleRow, contentSender, true},
		{"single shown, a reader", shownTask, shownRow, contentOther, false},
		{"list send marked sensitive, a reader", markedTask, markedRow, contentOther, true},
	}
	for _, tc := range cases {
		before := countViews(t, db, tc.task)
		answer := contentAs(t, app, tc.task, tc.row, tc.sub, reader...)
		if answer.Access != "available" {
			t.Errorf("%s: access %q, want available", tc.name, answer.Access)
			continue
		}
		if answer.ID != tc.row || answer.TaskID != tc.task {
			t.Errorf("%s: answered for %s/%s", tc.name, answer.TaskID, answer.ID)
		}
		if answer.Subject == nil || *answer.Subject != "Duyuru" || answer.PlainText == nil || *answer.PlainText != "Merhaba Ayşe" ||
			answer.HTML == nil || *answer.HTML != "<p>Merhaba <b>Ayşe</b></p>" {
			t.Errorf("%s: content %+v, want the mail as sent", tc.name, answer)
		}
		if answer.MaskedBy != nil || answer.MaskedVariables != nil {
			t.Errorf("%s: masked_by %v, masked_variables %v; want null", tc.name, answer.MaskedBy, answer.MaskedVariables)
		}
		if answer.ExpiresAt == nil || !answer.ExpiresAt.Equal(recent.Add(90*24*time.Hour)) {
			t.Errorf("%s: expires_at %v, want 90 days after the send", tc.name, answer.ExpiresAt)
		}
		want := before
		if tc.recorded {
			want++
		}
		if got := countViews(t, db, tc.task); got != want {
			t.Errorf("%s: openings recorded %d, want %d", tc.name, got, want)
		}
	}
}

func TestSentMailContentPastRetentionOrEmptiedIsExpired(t *testing.T) {
	db := lifecycleHandlerStore(t)
	now := time.Date(2026, time.October, 12, 12, 0, 0, 0, time.UTC)
	app := contentApp(t, db, now)
	writer := []string{"skynotify:access", MailsReadRole}

	// Past 90 days but not swept yet: expired all the same.
	oldTask, oldRow := seedContentSend(t, db, contentSend{list: true, sentBy: contentSender, createdAt: now.Add(-91 * 24 * time.Hour)})
	// Swept.
	sweptTask, sweptRow := seedContentSend(t, db, contentSend{list: true, sentBy: contentSender, createdAt: now.Add(-24 * time.Hour), cleared: true})
	for name, ids := range map[string][2]uuid.UUID{"past retention": {oldTask, oldRow}, "swept": {sweptTask, sweptRow}} {
		if answer := contentAs(t, app, ids[0], ids[1], contentOther, writer...); answer.Access != "expired" || answer.Subject != nil || answer.HTML != nil {
			t.Errorf("%s: %+v, want expired with no content", name, answer)
		}
	}

	// Emptied by Account erasure within the period: nothing to show, said so.
	task, row := seedContentSend(t, db, contentSend{list: true, sentBy: contentSender, createdAt: now.Add(-time.Hour)})
	if _, err := db.Conn.Exec(context.Background(),
		`UPDATE mail_queue SET subject = '', body = '', body_html = NULL WHERE id = $1`, row); err != nil {
		t.Fatal(err)
	}
	if answer := contentAs(t, app, task, row, contentOther, writer...); answer.Access != "unavailable" || answer.Subject != nil {
		t.Errorf("an erased row: %+v, want unavailable", answer)
	}

	// A row of another send, or none at all: 404.
	_, otherRow := seedContentSend(t, db, contentSend{list: true, sentBy: contentSender, createdAt: now.Add(-time.Hour)})
	for _, path := range []string{
		"/mail_tasks/" + task.String() + "/queue/" + otherRow.String() + "/content",
		"/mail_tasks/" + task.String() + "/queue/" + uuid.NewString() + "/content",
	} {
		if status, body := getAs(t, app, path, contentOther, writer...); status != fiber.StatusNotFound {
			t.Errorf("GET %s = %d %s, want 404", path, status, body)
		}
	}
	if status, _ := getAs(t, app, "/mail_tasks/"+task.String()+"/queue/not-a-uuid/content", contentOther, writer...); status == fiber.StatusOK {
		t.Error("a malformed row id answered 200")
	}
}

// A send says whether its content is kept, to every reader alike, and
// whether it is sensitive (content_sensitive: each opening of its content is
// recorded, so a screen shows who opened it). Its values are listed unless it
// is sensitive: a sensitive send's values (a code or a
// link for Keycloak's mails) are read one recipient's mail at a time, each
// opening recorded.
func TestSendCarriesContentAccessAndListsTheValuesOfSendsNotSensitive(t *testing.T) {
	db := lifecycleHandlerStore(t)
	now := time.Date(2026, time.October, 12, 12, 0, 0, 0, time.UTC)
	app := contentApp(t, db, now)
	recent := now.Add(-time.Hour)
	listTask, _ := seedContentSend(t, db, contentSend{list: true, sentBy: contentSender, createdAt: recent})
	singleTask, _ := seedContentSend(t, db, contentSend{sentBy: contentSender, createdAt: recent})
	yes, no := true, false
	markedTask, _ := seedContentSend(t, db, contentSend{sensitive: &yes, list: true, sentBy: contentSender, createdAt: recent})
	shownTask, _ := seedContentSend(t, db, contentSend{sensitive: &no, sentBy: contentSender, createdAt: recent})
	reader := []string{"skynotify:access", MailsReadRole}

	type send struct {
		ID               uuid.UUID       `json:"id"`
		ContentAccess    string          `json:"content_access"`
		ContentSensitive *bool           `json:"content_sensitive"`
		ContentExpiresAt *time.Time      `json:"content_expires_at"`
		BodyVariables    json.RawMessage `json:"body_variables"`
	}
	read := func(path string) map[uuid.UUID]send {
		status, body := getAs(t, app, path, contentOther, reader...)
		if status != fiber.StatusOK {
			t.Fatalf("GET %s = %d %s", path, status, body)
		}
		var sends []send
		if strings.HasPrefix(string(body), "{") {
			var one send
			if err := json.Unmarshal(body, &one); err != nil {
				t.Fatal(err)
			}
			sends = []send{one}
		} else if err := json.Unmarshal(body, &sends); err != nil {
			t.Fatal(err)
		}
		byID := map[uuid.UUID]send{}
		for _, s := range sends {
			byID[s.ID] = s
		}
		return byID
	}

	expires := recent.Add(90 * 24 * time.Hour)
	for _, path := range []string{"/mail_tasks", "/mail_tasks/" + listTask.String()} {
		if got := read(path)[listTask]; got.ContentAccess != "available" || string(got.BodyVariables) == "null" ||
			got.ContentExpiresAt == nil || !got.ContentExpiresAt.Equal(expires) {
			t.Errorf("%s, list send to a reader: %+v, want available with its values and when it expires", path, got)
		}
	}
	for _, path := range []string{"/mail_tasks", "/mail_tasks/" + singleTask.String()} {
		if got := read(path)[singleTask]; got.ContentAccess != "available" || string(got.BodyVariables) != "null" ||
			got.ContentExpiresAt == nil || !got.ContentExpiresAt.Equal(expires) {
			t.Errorf("%s, sensitive single mail to a reader: %+v, want available, no values listed, an expiry", path, got)
		}
	}
	// content_sensitive is mail_task_content_sensitive(): a list send is not
	// unless its template says so; a single mail is unless its template says
	// it is not.
	for _, path := range []string{"/mail_tasks", "/mail_tasks/" + listTask.String(), "/mail_tasks/" + singleTask.String(),
		"/mail_tasks/" + markedTask.String(), "/mail_tasks/" + shownTask.String()} {
		for id, got := range read(path) {
			want := id == singleTask || id == markedTask
			if got.ContentSensitive == nil || *got.ContentSensitive != want {
				t.Errorf("%s, send %s: content_sensitive %v, want %v", path, id, got.ContentSensitive, want)
			}
		}
	}
	if n := countViews(t, db, singleTask); n != 0 {
		t.Errorf("listing a sensitive send recorded %d openings, want 0", n)
	}
}
