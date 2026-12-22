package main

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/skylab-kulubu/skynotify-backend/internal/database"
	"github.com/skylab-kulubu/skynotify-backend/internal/handlers"
)

// reportApp is searchApp with what the report counts:
//   - A (a list, duyuru by its lane; sent yesterday): Üye 5 bounced hard and
//     Üye 6 soft; Üye 1 clicked the mail's own link, Üye 2 only the theme's;
//     Üye 1 left the stream an hour ago, Üye 3 had left before the mail;
//   - N (a News send, sent 12 hours ago): Üye 2 left an hour ago, after both
//     mails, so N is the last one they had;
//   - E's mail went out yesterday and its events are closed (searchApp): its
//     counts are the retained ones.
func reportApp(t *testing.T) (*fiber.App, *database.Store, func(sql string, args ...any)) {
	t.Helper()
	app, store := searchApp(t)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := store.Conn.Exec(context.Background(), sql, args...); err != nil {
			t.Fatalf("%v\n%s", err, sql)
		}
	}
	exec(`INSERT INTO mail_bounces (queue_id, source, kind, action, status, ndr_id_sha256)
	      SELECT id, 'dsn', CASE WHEN recipient_email LIKE 'uye5@%' THEN 'hard' ELSE 'soft' END, 'failed', '5.1.1', md5(id::text) || md5(id::text)
	      FROM mail_queue WHERE task_id = $1 AND recipient_email ~ '^uye[56]@'`, searchSendA)
	exec(`INSERT INTO mail_task_links (task_id, link_token, url, position, role) VALUES
	      ($1, decode('0102030405060708', 'hex'), 'https://ornek.example.net/etkinlik', 0, 'content'),
	      ($1, decode('0102030405060709', 'hex'), 'https://ornek.example.net/', 1, 'system')`, searchSendA)
	exec(`INSERT INTO mail_tracking_events (queue_id, task_id, kind, link_id, source_class, automated_likely, classifier_version)
	      SELECT q.id, q.task_id, 'click', l.id, 'mail_client', false, 1
	      FROM mail_queue q
	               JOIN mail_task_links l ON l.task_id = q.task_id
	          AND l.position = CASE WHEN q.recipient_email LIKE 'uye1@%' THEN 0 ELSE 1 END
	      WHERE q.task_id = $1 AND q.recipient_email ~ '^uye[12]@'`, searchSendA)
	exec(`UPDATE mail_queue SET sent_at = now() - interval '12 hours' WHERE task_id = $1`, searchSendN)
	exec(`INSERT INTO mail_queue (task_id, recipient_full_name, recipient_email, subject, body, status, priority, sent_at)
	      VALUES ($1, 'Üye 2', 'Uye2@ornek.example.net', 'Haber', 'G', 'sent', 0, now() - interval '12 hours')`, searchSendN)
	exec(`UPDATE mail_queue SET sent_at = now() - interval '1 day' WHERE task_id = $1`, searchSendE)
	exec(`INSERT INTO mail_unsubscribes (address, stream, source, created_at) VALUES
	      ('uye1@ornek.example.net', 'duyuru', 'link', now() - interval '1 hour'),
	      ('uye2@ornek.example.net', 'duyuru', 'link', now() - interval '1 hour'),
	      ('uye3@ornek.example.net', 'duyuru', 'link', now() - interval '2 days'),
	      ('ayse@ornek.example.net', 'duyuru', 'link', now() - interval '1 hour')`)
	return app, store, exec
}

// readReport is the report's rows by the fixture's letters.
func readReport(t *testing.T, app *fiber.App, query string) map[string]handlers.SendReportItem {
	t.Helper()
	status, raw, _ := searchGet(t, app, searchReader, "/v1/mail_tasks/report"+query)
	if status != 200 {
		t.Fatalf("%s: %d %s", query, status, raw)
	}
	var items []handlers.SendReportItem
	if err := json.Unmarshal([]byte(raw), &items); err != nil {
		t.Fatalf("%v: %s", err, raw)
	}
	rows := make(map[string]handlers.SendReportItem, len(items))
	for _, item := range items {
		rows[sendLetter[item.ID.String()]] = item
	}
	return rows
}

// outcome is a row's counts as JSON.
func outcome(t *testing.T, item handlers.SendReportItem) string {
	t.Helper()
	raw, err := json.Marshal(struct {
		Recipients, Sent                     int64
		Delivered, Undelivered, Unsubscribed *int64
		Tracking                             *handlers.SendReportTracking
	}{item.Recipients, item.Sent, item.Delivered, item.Undelivered, item.Unsubscribed, item.Tracking})
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestSendReportCountsWhatCameOfEachSend(t *testing.T) {
	app, _, exec := reportApp(t)
	expect := func(stage string, want map[string]string) {
		t.Helper()
		rows := readReport(t, app, "?_end=50")
		if len(rows) != len(sendLetter) {
			t.Fatalf("%s: %d sends, want %d", stage, len(rows), len(sendLetter))
		}
		for letter, counts := range want {
			if got := outcome(t, rows[letter]); got != counts {
				t.Errorf("%s, %s:\n got %s\nwant %s", stage, letter, got, counts)
			}
		}
	}
	expect("first year", map[string]string{
		"A": `{"Recipients":12,"Sent":12,"Delivered":11,"Undelivered":1,"Unsubscribed":1,"Tracking":{"retained":false,"tracked_recipients":12,"unique_likely_human_opens":3,"unique_clickers":1}}`,
		// Outside the duyuru stream: Ayşe's leaving is not this mail's.
		"B": `{"Recipients":1,"Sent":1,"Delivered":1,"Undelivered":0,"Unsubscribed":null,"Tracking":{"retained":false,"tracked_recipients":1,"unique_likely_human_opens":1,"unique_clickers":0}}`,
		"C": `{"Recipients":1,"Sent":1,"Delivered":1,"Undelivered":0,"Unsubscribed":null,"Tracking":null}`,
		"D": `{"Recipients":2,"Sent":0,"Delivered":0,"Undelivered":0,"Unsubscribed":0,"Tracking":null}`,
		"E": `{"Recipients":1,"Sent":1,"Delivered":1,"Undelivered":0,"Unsubscribed":0,"Tracking":{"retained":true,"tracked_recipients":10,"unique_likely_human_opens":5,"unique_clickers":1}}`,
		"N": `{"Recipients":2,"Sent":2,"Delivered":2,"Undelivered":0,"Unsubscribed":1,"Tracking":null}`,
	})

	// A click count of links none of which has a role is not known.
	exec(`UPDATE mail_task_links SET role = NULL WHERE task_id = $1`, searchSendA)
	if rows := readReport(t, app, "?_end=50"); rows["A"].Tracking == nil || rows["A"].Tracking.UniqueClickers != nil {
		t.Errorf("clicks of links without a role: %s", outcome(t, rows["A"]))
	}

	// 91 days on, before any retention run: the live events are not read, and
	// there are no counts without people yet.
	exec(`UPDATE mail_queue SET sent_at = now() - interval '91 days' WHERE task_id = $1`, searchSendA)
	if rows := readReport(t, app, "?_end=50"); rows["A"].Tracking != nil {
		t.Errorf("91 days on: %s", outcome(t, rows["A"]))
	}

	// Sent before SkyNotify recorded bounces: whether any came back is not
	// known, on the send list too. A send none of whose mail went out has none.
	exec(`UPDATE mail_queue SET sent_at = '2026-10-20 23:00Z' WHERE task_id = $1 AND recipient_email LIKE 'uye1@%'`, searchSendA)
	rows := readReport(t, app, "?_end=50")
	if rows["A"].Delivered != nil || rows["A"].Undelivered != nil {
		t.Errorf("before bounces were recorded: %s", outcome(t, rows["A"]))
	}
	_, raw, _ := searchGet(t, app, searchReader, "/v1/mail_tasks?_end=50")
	var listed []handlers.MailTaskItem
	if err := json.Unmarshal([]byte(raw), &listed); err != nil {
		t.Fatal(err)
	}
	for _, send := range listed {
		letter := sendLetter[send.ID.String()]
		if got, want := send.RecipientCounts.Undelivered, rows[letter].Undelivered; (got == nil) != (want == nil) || got != nil && *got != *want {
			t.Errorf("%s: the send list's undelivered is not the report's", letter)
		}
	}

	// Past a year: the bounces and the content are gone, and a count SkyNotify
	// no longer knows is null, not 0.
	exec(`UPDATE mail_queue SET sent_at = now() - interval '366 days' WHERE task_id = $1`, searchSendA)
	exec(`UPDATE mail_tasks SET content_cleared_at = now() WHERE id = $1`, searchSendA)
	expect("past a year", map[string]string{
		"A": `{"Recipients":12,"Sent":12,"Delivered":null,"Undelivered":null,"Unsubscribed":null,"Tracking":null}`,
	})
}

// The report lists the send list's sends: the same filters, order and count.
func TestSendReportListsTheSendListsSends(t *testing.T) {
	app, _, _ := reportApp(t)
	for _, query := range []string{
		"?_end=50", "?_start=2&_end=5", "?kind=bulk&_end=50", "?kind=bulk,single&from=2026-11-10&to=2026-11-15",
		"?template_id=" + searchPanelTemplate + "&_end=50", "?list_id=" + searchList, "?sent_by=" + searchOther,
		"?q=bahar&_end=50", "?_sort=open_rate&_end=50", "?_order=asc&_end=50", "?q=yok",
	} {
		listStatus, list, listTotal := searchGet(t, app, searchReader, "/v1/mail_tasks"+query)
		status, report, total := searchGet(t, app, searchReader, "/v1/mail_tasks/report"+query)
		if listStatus != 200 || status != 200 {
			t.Fatalf("%s: list %d, report %d %s", query, listStatus, status, report)
		}
		if got, want := letters(t, report), letters(t, list); got != want || total != listTotal {
			t.Errorf("%s: report %q (%s); the list has %q (%s)", query, got, total, want, listTotal)
		}
	}
	if status, raw, _ := searchGet(t, app, searchReader, "/v1/mail_tasks/report?kind=list"); status != 400 {
		t.Errorf("unknown kind: %d %s", status, raw)
	}
	if status, _, _ := searchGet(t, app, "skynotify:mails:write,skynotify:lists:read", "/v1/mail_tasks/report"); status != 403 {
		t.Errorf("without mails:read: %d, want 403", status)
	}
}
