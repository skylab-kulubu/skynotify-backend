package mailer_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/skynotify-backend/internal/database"
	"github.com/skylab-kulubu/skynotify-backend/internal/handlers"
	"github.com/skylab-kulubu/skynotify-backend/internal/mailer"
)

// The largest file SkyNotify takes (handlers.MaxAttachmentBytes, 2 MB), a
// certificate PDF with its background image, goes in one Graph JSON sendMail
// with a 200 KB HTML: the request stays under Graph's 4 MB and the mail is
// sent, not refused as too large.
func TestAGraphMailCarriesTheLargestAttachment(t *testing.T) {
	captureMailerLogs(t)
	task := uuid.New()
	l := newLaneMailer(t, decidedEnv(), map[uuid.UUID]struct {
		key    *string
		system bool
	}{task: {ptr("certificate.issued"), true}})
	pdf := make([]byte, handlers.MaxAttachmentBytes)
	copy(pdf, "%PDF-1.7\n")
	for i := 9; i < len(pdf); i++ {
		pdf[i] = byte(i * 31)
	}
	files := []mailer.Attachment{{Filename: "SKY-LAB-sertifika-ABC123.pdf", ContentType: "application/pdf", Content: pdf}}
	mailer.SetAttachments(l.m, func(context.Context, uuid.UUID) ([]mailer.Attachment, error) { return files, nil })
	job := database.MailQueue{ID: uuid.New(), TaskID: task, Channel: mailer.ChannelEmail, Priority: int16(mailer.PrioritySystem),
		RecipientFullName: "Ayşe Kaya", RecipientEmail: "ayse@example.com", Subject: "Sertifikan hazır", Body: "Sertifikan ekte.",
		BodyHtml: html("<p>" + strings.Repeat("Sertifikan ekte. ", 200<<10/17) + "</p>")}
	if err := mailer.SendOnce(context.Background(), l.m, job); err != nil {
		t.Fatalf("a mail with a %d KB file was not sent: %v", len(pdf)>>10, err)
	}
	calls := l.graph.taken()
	if len(calls) != 1 || calls[0].contentType != "application/json" {
		t.Fatalf("Graph took %d requests (%+v), want one JSON sendMail", len(calls), calls)
	}
	message, _ := calls[0].body["message"].(map[string]any)
	got, _ := json.Marshal(message["attachments"])
	want, _ := json.Marshal([]map[string]any{{"@odata.type": "#microsoft.graph.fileAttachment",
		"name": "SKY-LAB-sertifika-ABC123.pdf", "contentType": "application/pdf", "contentBytes": base64.StdEncoding.EncodeToString(pdf)}})
	if string(got) != string(want) {
		t.Errorf("the file did not go whole (%d bytes of JSON, want %d)", len(got), len(want))
	}
}
