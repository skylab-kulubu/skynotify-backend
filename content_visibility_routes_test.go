package main

import (
	"context"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/skynotify-backend/internal/handlers"
)

// Whoever holds skynotify:mails:read sees every mail whole (Yusuf,
// 2026-11-24; ADR-0074 addendum 2026-11-24 item 3): with that role alone,
// Başka reads a sensitive single mail someone else sent — its recipients, its
// content with the code and the one-time link as sent, and who opened or
// clicked it. Her opening of the content is recorded.
func TestMailsReadAloneSeesASensitiveSingleMailWhole(t *testing.T) {
	w, _ := operatorTrackedWorld(t)
	sensitive := true
	w.setFreeBasic(false, &sensitive)
	send := w.singleSendTo(elif.email, "Elif", false)
	send["body_variables"].(map[string]any)["BodyHtml"] = `<p>Kodun 482913.</p><p><a href="https://e.yildizskylab.com/verify?key=tek-kullanimlik-anahtar">Doğrula</a></p>`
	created := w.sendSingle(send)
	if strings.Join(baska.roles, ",") != "skynotify:access,"+handlers.MailsReadRole {
		t.Fatalf("Başka holds %v; the test needs mails:read alone", baska.roles)
	}
	base := "/v1/mail_tasks/" + created.ID.String()

	var queue []struct {
		ID             uuid.UUID `json:"id"`
		RecipientEmail string    `json:"recipient_email"`
	}
	if status, raw := w.call("baska", fiber.MethodGet, base+"/queue", nil, &queue); status != fiber.StatusOK || len(queue) != 1 || queue[0].RecipientEmail != elif.email {
		t.Fatalf("recipients = %d %s, want Elif", status, raw)
	}

	var content struct {
		Access    string  `json:"access"`
		Subject   *string `json:"subject"`
		PlainText *string `json:"plain_text"`
		HTML      *string `json:"html"`
		MaskedBy  *string `json:"masked_by"`
	}
	status, raw := w.call("baska", fiber.MethodGet, base+"/queue/"+queue[0].ID.String()+"/content", nil, &content)
	if status != fiber.StatusOK || content.Access != "available" || content.HTML == nil || content.MaskedBy != nil {
		t.Fatalf("content = %d %s, want available", status, raw)
	}
	for _, sent := range []string{"482913", "verify?key=tek-kullanimlik-anahtar"} {
		if !strings.Contains(*content.HTML, sent) {
			t.Errorf("content lost %q: %s", sent, *content.HTML)
		}
	}
	if strings.Contains(*content.HTML, "••••••") {
		t.Errorf("content is masked: %s", *content.HTML)
	}

	var people struct {
		Total int `json:"total"`
		Items []struct {
			RecipientEmail string `json:"recipient_email"`
		} `json:"items"`
	}
	if status, raw := w.call("baska", fiber.MethodGet, base+"/tracking/recipients", nil, &people); status != fiber.StatusOK || people.Total != 1 || people.Items[0].RecipientEmail != elif.email {
		t.Errorf("tracking people = %d %s, want Elif", status, raw)
	}
	var summary struct {
		Withheld           bool `json:"withheld"`
		RecipientsReadable bool `json:"recipients_readable"`
	}
	if status, raw := w.call("baska", fiber.MethodGet, base+"/tracking", nil, &summary); status != fiber.StatusOK || summary.Withheld || !summary.RecipientsReadable {
		t.Errorf("tracking summary = %d %s, want not withheld, people readable", status, raw)
	}

	var actor, maskedBy string
	if err := w.store.Conn.QueryRow(context.Background(), `
		SELECT actor_sub, masked_by FROM sent_content_views WHERE task_id = $1`, created.ID).Scan(&actor, &maskedBy); err != nil {
		t.Fatalf("the opening was not recorded: %v", err)
	}
	if actor != baska.sub || maskedBy != "none" {
		t.Errorf("recorded %s %s, want Başka, none", actor, maskedBy)
	}
}

// The sender of a send to Forms respondents reads its recipients and who
// opened it, without skynotify:mails:read: the rule that a sender sees its
// totals only is gone (Yusuf, 2026-11-24; ADR-0087 decision 3, ADR-0074
// addendum 2026-11-24 item 4). Another sender without the role does not;
// mails:read does.
func TestAFormSourcesSenderReadsItsRespondents(t *testing.T) {
	w, _ := operatorFormSourceWorld(t)
	source := prepareSource(t, w, "source-sender", 3)
	var created createdSend
	if status, raw := w.call("source-sender", fiber.MethodPost, "/v1/mail_tasks/form-source", sourceSend(w, source.ID), &created); status != fiber.StatusCreated {
		t.Fatalf("form-source send = %d %s", status, raw)
	}
	path := "/v1/mail_tasks/" + created.ID.String() + "/tracking/recipients"
	for _, who := range []string{"source-sender", "baska"} {
		var people struct {
			Total int `json:"total"`
			Items []struct {
				RecipientEmail string `json:"recipient_email"`
			} `json:"items"`
		}
		status, raw := w.call(who, fiber.MethodGet, path, nil, &people)
		if status != fiber.StatusOK || people.Total != 3 {
			t.Errorf("respondents as %s = %d %s, want all 3", who, status, raw)
			continue
		}
		for i, item := range people.Items {
			if !strings.HasPrefix(item.RecipientEmail, "source-") {
				t.Errorf("respondent %d as %s: %q", i, who, item.RecipientEmail)
			}
		}
	}
	if status, raw := w.call("source-single-sender", fiber.MethodGet, path, nil, nil); status != fiber.StatusForbidden {
		t.Errorf("another sender without mails:read = %d %s, want 403", status, raw)
	}
}
