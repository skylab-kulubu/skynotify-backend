package handlers

import (
	"context"
	"testing"
	"time"

	"github.com/skylab-kulubu/skynotify-backend/internal/database"
)

// A send's page counts its failed recipients by class, a row failed before
// the column by its error, and names the uncertain ones apart; each failed
// recipient carries its class, any other none.
func TestSendDetailCountsFailuresByClass(t *testing.T) {
	db := lifecycleHandlerStore(t)
	now := istanbulTime(2026, time.December, 2, 12, 0, 0)
	id := seedSend(t, db, seededSend{createdAt: now.Add(-time.Hour), recipients: recipientsWith(database.MailQueueStatusSent, 1)})
	if _, err := db.Conn.Exec(context.Background(), `
		INSERT INTO mail_queue (task_id, recipient_full_name, recipient_email, subject, body, status, error, failure_class) VALUES
		    ($1, 'T', 't@example.com', 'K', 'G', 'failed', 'smtp_deferred: RCPT TO 451 4.3.0', 'transient'),
		    ($1, 'U', 'u@example.com', 'K', 'G', 'failed', 'uncertain: lease_expired', 'uncertain'),
		    ($1, 'P', 'p@example.com', 'K', 'G', 'failed', 'smtp_rejected: RCPT TO 550 5.1.1', 'permanent'),
		    ($1, 'L', 'l@example.com', 'K', 'G', 'failed', 'suppressed: unsubscribed', NULL),
		    ($1, 'O', 'o@example.com', 'K', 'G', 'failed', 'an error from before', NULL)`, id); err != nil {
		t.Fatal(err)
	}
	app := sendSummaryApp(t, db, now, lifecycleKeycloakStub{})

	var detail struct {
		Failures  FailureCounts `json:"failures"`
		Uncertain int64         `json:"uncertain"`
	}
	getJSON(t, app, "/mail_tasks/"+id.String(), &detail)
	want := FailureCounts{Transient: 1, Permanent: 2, Preference: 1, Uncertain: 1}
	if detail.Failures != want || detail.Uncertain != 1 {
		t.Errorf("failures = %+v, uncertain %d; want %+v, 1", detail.Failures, detail.Uncertain, want)
	}

	var rows []struct {
		RecipientEmail string  `json:"recipient_email"`
		FailureClass   *string `json:"failure_class"`
	}
	getJSON(t, app, "/mail_tasks/"+id.String()+"/queue", &rows)
	classes := map[string]string{}
	for _, row := range rows {
		class := "null"
		if row.FailureClass != nil {
			class = *row.FailureClass
		}
		classes[row.RecipientEmail] = class
	}
	for email, class := range map[string]string{
		"alici1@example.com": "null", "t@example.com": "transient", "u@example.com": "uncertain",
		"p@example.com": "permanent", "l@example.com": "preference", "o@example.com": "permanent",
	} {
		if classes[email] != class {
			t.Errorf("%s: failure_class %s, want %s", email, classes[email], class)
		}
	}
}
