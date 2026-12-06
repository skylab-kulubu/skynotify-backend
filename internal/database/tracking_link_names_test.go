package database

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
)

// Clicks are counted on the mail's own links only (role content; hub ticket
// skynotify-frontend-rewrite 22): a click on a link the theme adds is no
// button's. A send with links none of which has a role (from before links
// were named, or whose theme's links could not be told apart) has its click
// counts null. Every link is listed, each with its label and role.
func TestClicksAreCountedOnTheMailsOwnLinks(t *testing.T) {
	s := erasureStore(t)
	ctx := context.Background()
	const (
		named    = "41000000-0000-4000-8000-000000000001"
		roleless = "41000000-0000-4000-8000-000000000002"
		r1       = "51000000-0000-4000-8000-000000000001"
		r2       = "51000000-0000-4000-8000-000000000002"
		r3       = "51000000-0000-4000-8000-000000000003"
		old1     = "51000000-0000-4000-8000-000000000004"
	)
	if _, err := s.Conn.Exec(ctx, `
		INSERT INTO mail_tasks (id, sent_by, template_id, body_variables, tracking_requested) VALUES
		    ('`+named+`', 'sender', '10000000-0000-4000-8000-000000000001', '{}', true),
		    ('`+roleless+`', 'sender', '10000000-0000-4000-8000-000000000001', '{}', true);
		INSERT INTO mail_queue (id, task_id, recipient_full_name, recipient_email, subject, body, status, sent_at, tracking_token) VALUES
		    ('`+r1+`', '`+named+`', 'Ayşe', 'ayse.isim@example.com', 'x', 'x', 'sent', now() - interval '1 hour', decode(md5('n1'), 'hex')),
		    ('`+r2+`', '`+named+`', 'Bora', 'bora.isim@example.com', 'x', 'x', 'sent', now() - interval '1 hour', decode(md5('n2'), 'hex')),
		    ('`+r3+`', '`+named+`', 'Cem', 'cem.isim@example.com', 'x', 'x', 'sent', now() - interval '1 hour', decode(md5('n3'), 'hex')),
		    ('`+old1+`', '`+roleless+`', 'Ayşe', 'ayse.isim@example.com', 'x', 'x', 'sent', now() - interval '2 hours', decode(md5('n4'), 'hex'));
		INSERT INTO mail_task_links (id, task_id, link_token, url, position, label, label_source, role) OVERRIDING SYSTEM VALUE VALUES
		    (71, '`+named+`', decode('0000000000000071', 'hex'), 'https://skylab.example/haber', 0, 'Haberi oku', 'text', 'content'),
		    (72, '`+named+`', decode('0000000000000072', 'hex'), 'https://skylab.example/haber', 1, 'Kapak', 'alt', 'content'),
		    (73, '`+named+`', decode('0000000000000073', 'hex'), 'https://skylab.example/web', 2, 'Tarayıcıda gör', 'text', 'system'),
		    (74, '`+roleless+`', decode('0000000000000074', 'hex'), 'https://skylab.example/haber', 0, 'Haberi oku', 'text', NULL),
		    (75, '`+roleless+`', decode('0000000000000075', 'hex'), 'https://yildizskylab.com/kvkk.pdf', 1, 'KVKK metni', 'text', NULL);
		INSERT INTO mail_tracking_events (queue_id, task_id, kind, link_id, source_class, automated_likely, classifier_version, occurred_at) VALUES
		    ('`+r1+`', '`+named+`', 'open', NULL, 'browser', false, 1, now() - interval '50 minutes'),
		    ('`+r1+`', '`+named+`', 'click', 72, 'browser', false, 1, now() - interval '40 minutes'),
		    ('`+r1+`', '`+named+`', 'click', 73, 'browser', false, 1, now() - interval '30 minutes'),
		    ('`+r2+`', '`+named+`', 'click', 73, 'browser', false, 1, now() - interval '20 minutes'),
		    ('`+old1+`', '`+roleless+`', 'click', 75, 'browser', false, 1, now() - interval '90 minutes');`); err != nil {
		t.Fatal(err)
	}

	type report struct {
		UniqueClickers *int `json:"unique_clickers"`
		ClicksByLink   []struct {
			ID     int64   `json:"id"`
			Clicks int     `json:"clicks"`
			Role   *string `json:"role"`
		} `json:"clicks_by_link"`
		Series []struct {
			LikelyHumanClicks *int `json:"likely_human_clicks"`
			AutomatedClicks   *int `json:"automated_clicks"`
		} `json:"series"`
	}
	read := func(task string) report {
		t.Helper()
		raw, err := s.GetTrackingReport(ctx, GetTrackingReportParams{TaskID: uuidOf(t, task), SentAt: time.Now().Add(-3 * time.Hour)})
		if err != nil {
			t.Fatal(err)
		}
		var r report
		if err := json.Unmarshal(raw, &r); err != nil {
			t.Fatal(err)
		}
		return r
	}

	got := read(named)
	if got.UniqueClickers == nil || *got.UniqueClickers != 1 {
		t.Errorf("unique_clickers = %v, want 1 (Ayşe; Bora clicked the theme's link only)", got.UniqueClickers)
	}
	if len(got.ClicksByLink) != 3 {
		t.Errorf("clicks_by_link = %+v, want all 3 links", got.ClicksByLink)
	}
	humanClicks := 0
	for _, p := range got.Series {
		if p.LikelyHumanClicks == nil || p.AutomatedClicks == nil {
			t.Fatalf("a named send's series has null clicks: %+v", got.Series)
		}
		humanClicks += *p.LikelyHumanClicks
	}
	if humanClicks != 1 {
		t.Errorf("series clicks = %d, want 1 (on the mail's own link)", humanClicks)
	}

	unnamed := read(roleless)
	if unnamed.UniqueClickers != nil {
		t.Errorf("a send whose links have no role: unique_clickers = %d, want null", *unnamed.UniqueClickers)
	}
	for _, p := range unnamed.Series {
		if p.LikelyHumanClicks != nil || p.AutomatedClicks != nil {
			t.Errorf("a send whose links have no role: series clicks %+v, want null", p)
		}
	}

	// The people: only Ayşe clicked one of the mail's own links; Bora's
	// click on the theme's link is listed, with its role, but is no click.
	raw, err := s.ListTrackingRecipients(ctx, ListTrackingRecipientsParams{TaskID: uuidOf(t, named), Filter: "", PageLimit: 10})
	if err != nil {
		t.Fatal(err)
	}
	var people struct {
		Items []struct {
			Email         string     `json:"recipient_email"`
			LastClickedAt *time.Time `json:"last_clicked_at"`
			ClickedLinks  []struct {
				LinkID int64 `json:"link_id"`
			} `json:"clicked_links"`
		} `json:"items"`
	}
	if err := json.Unmarshal(raw, &people); err != nil {
		t.Fatal(err)
	}
	for _, p := range people.Items {
		switch p.Email {
		case "ayse.isim@example.com":
			if p.LastClickedAt == nil || len(p.ClickedLinks) != 2 {
				t.Errorf("Ayşe = %+v, want a last click and both links", p)
			}
		case "bora.isim@example.com":
			if p.LastClickedAt != nil || len(p.ClickedLinks) != 1 || p.ClickedLinks[0].LinkID != 73 {
				t.Errorf("Bora = %+v, want no click, the theme's link listed", p)
			}
		}
	}
	raw, err = s.ListTrackingRecipients(ctx, ListTrackingRecipientsParams{TaskID: uuidOf(t, named), Filter: "clicked", PageLimit: 10})
	if err != nil {
		t.Fatal(err)
	}
	var clicked struct {
		Total int `json:"total"`
	}
	if err := json.Unmarshal(raw, &clicked); err != nil || clicked.Total != 1 {
		t.Errorf("filter clicked: %s (%v), want Ayşe alone", raw, err)
	}

	// Ayşe's history: one click on the named send, none known on the other.
	history, err := s.ListRecipientHistory(ctx, ListRecipientHistoryParams{Email: "ayse.isim@example.com", RowLimit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(history) != 2 {
		t.Fatalf("history = %d rows", len(history))
	}
	for _, row := range history {
		switch row.TaskID.String() {
		case named:
			if !row.ClicksKnown || row.ClickCount != 1 || row.LastClickedAt == nil {
				t.Errorf("named send's row: known %v, clicks %d, last %v", row.ClicksKnown, row.ClickCount, row.LastClickedAt)
			}
		case roleless:
			if row.ClicksKnown || row.ClickCount != 0 || row.LastClickedAt != nil {
				t.Errorf("unnamed send's row: known %v, clicks %d, last %v; want unknown", row.ClicksKnown, row.ClickCount, row.LastClickedAt)
			}
		}
	}

	// The totals kept after the events go: null for the send without roles.
	if _, err := s.Conn.Exec(ctx, `
		INSERT INTO mail_task_tracking_totals (task_id, tracked_recipients, unique_opens, unique_likely_human_opens, unique_clickers)
		VALUES ('`+named+`', 3, 1, 1, 1), ('`+roleless+`', 1, 0, 0, 1)`); err != nil {
		t.Fatal(err)
	}
	for task, want := range map[string]*int{named: intPtr(1), roleless: nil} {
		raw, err := s.GetRetainedTrackingReport(ctx, uuidOf(t, task))
		if err != nil {
			t.Fatal(err)
		}
		var r report
		if err := json.Unmarshal(raw, &r); err != nil {
			t.Fatal(err)
		}
		if (r.UniqueClickers == nil) != (want == nil) || (want != nil && *r.UniqueClickers != *want) {
			t.Errorf("retained %s: unique_clickers %v, want %v", task, r.UniqueClickers, want)
		}
	}
}

func intPtr(n int) *int { return &n }

func uuidOf(t *testing.T, s string) uuid.UUID {
	t.Helper()
	id, err := uuid.Parse(s)
	if err != nil {
		t.Fatal(err)
	}
	return id
}
