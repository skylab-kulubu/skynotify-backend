package mailer_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/mail"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/skynotify-backend/internal/database"
	"github.com/skylab-kulubu/skynotify-backend/internal/handlers"
	"github.com/skylab-kulubu/skynotify-backend/internal/mailer"
	"github.com/skylab-kulubu/skynotify-backend/internal/news"
)

type oneRecord struct{ record news.Record }

func (o oneRecord) Get(context.Context, string) (news.Record, error) { return o.record, nil }

type onePerson struct{ person news.Person }

func (o onePerson) Resolve(context.Context, news.AudienceRequest) (news.Audience, error) {
	return news.Audience{People: []news.Person{o.person}, Counts: news.Counts{Members: 1, Total: 1}}, nil
}

func (o onePerson) Count(context.Context, news.AudienceRequest) (news.Counts, news.Skipped, error) {
	return news.Counts{Members: 1, Total: 1}, news.Skipped{}, nil
}

// The mail of a record approved in core (POST /v1/news_sends/approved) leaves
// with the recipient's own one-click unsubscribe headers (RFC 8058), from the
// request to the mail as the relay takes it.
func TestAnApprovedNewsMailCarriesOneClickUnsubscribe(t *testing.T) {
	captureMailerLogs(t)
	ctx := context.Background()
	db := initialQueue(t)
	if _, err := db.Conn.Exec(ctx, `
		INSERT INTO templates (key, name, system, subject, html_content, plain_text_content, react_email_content)
		VALUES ('club.news', 'Haber ve duyuru', true, '{{.Subject}}', '<a href="{{.UnsubscribeUrl}}">Çık</a>', '{{.Title}}', '')`); err != nil {
		t.Fatal(err)
	}
	sends := handlers.NewNewsSendHandler(db, mailer.NewMailer(db, mailer.SMTPConfig{}, mailer.SenderPaused, purposesOn()),
		oneRecord{news.Record{Slug: "a", Version: 1, Title: "Haber", Body: "b", Kind: news.KindNews, Audience: news.AudiencePublic}},
		onePerson{news.Person{UserID: uuid.NewString(), Email: "ayse@example.net", Name: "Ayşe", UnsubscribeURL: coreLink}},
		handlers.NewsSendOptions{Enabled: true})
	app := fiber.New()
	app.Post("/", func(c fiber.Ctx) error { c.Locals("user_id", uuid.NewString()); return sends.SendApproved(c) })
	request := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"slug":"a","audience":{"type":"members"},"format":"summary",
		"commercial_content_absent":true,"expected_version":1,"approved_in":"core","approved_by":"`+uuid.NewString()+`"}`))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Idempotency-Key", "news:1:v1:members")
	response, err := app.Test(request)
	if err != nil || response.StatusCode != fiber.StatusCreated {
		t.Fatalf("send: %v %+v", err, response)
	}

	job := database.MailQueue{Channel: mailer.ChannelEmail}
	if err := db.Conn.QueryRow(ctx, `SELECT id, task_id, priority, recipient_full_name, recipient_email, subject, body, body_html, list_unsubscribe_url
		FROM mail_queue`).Scan(&job.ID, &job.TaskID, &job.Priority, &job.RecipientFullName, &job.RecipientEmail, &job.Subject, &job.Body,
		&job.BodyHtml, &job.ListUnsubscribeUrl); err != nil {
		t.Fatal(err)
	}
	l := newLaneMailer(t, graphEnv("on"), map[uuid.UUID]struct {
		key    *string
		system bool
	}{job.TaskID: {ptr(news.TemplateKey), true}})
	sendEach(t, l.m, job)
	calls := l.graph.taken()
	if len(calls) != 1 {
		t.Fatalf("Graph took %d requests, want 1", len(calls))
	}
	msg, err := mail.ReadMessage(strings.NewReader(calls[0].mime))
	if err != nil {
		t.Fatalf("the MIME body is not a mail: %v", err)
	}
	if got, post := msg.Header.Get("List-Unsubscribe"), msg.Header.Get("List-Unsubscribe-Post"); got != "<"+coreLink+">" || post != "List-Unsubscribe=One-Click" {
		t.Fatalf("List-Unsubscribe %q, List-Unsubscribe-Post %q", got, post)
	}
}
