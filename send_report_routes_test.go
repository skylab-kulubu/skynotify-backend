package main

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/skylab-kulubu/skynotify-backend/internal/database"
	"github.com/skylab-kulubu/skynotify-backend/internal/handlers"
)

// reportApp is searchApp with what the report counts:
//   - A (a list, duyuru by its lane; sent yesterday): Üye 5 has no such
//     address and Üye 6 a full mailbox; Üye 7's mail is late and Üye 8's came
//     back about another address, so both count as delivered; Üye 1 clicked the mail's own link, Üye 2 only the theme's;
//     Üye 1 left the stream an hour ago, Üye 3 had left before the mail;
//   - N (a News send, sent 12 hours ago): Üye 2 left an hour ago, after both
//     mails, so N is the last one they had;
//   - E's mail went out yesterday and its events are closed (searchApp): its
//     counts are the retained ones;
//   - D (none of its mail went out): the relay refused Ali's address;
//   - the NDR reader reads two mailboxes and has every report of 120 days.
func reportApp(t *testing.T) (*fiber.App, *database.Store, func(sql string, args ...any)) {
	t.Helper()
	app, store := searchApp(t)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := store.Conn.Exec(context.Background(), sql, args...); err != nil {
			t.Fatalf("%v\n%s", err, sql)
		}
	}
	exec(`INSERT INTO mail_bounces (queue_id, source, kind, action, status, recipient_matched, ndr_id_sha256)
	      SELECT q.id, 'dsn', r.kind, r.action, r.status, r.matched, md5(q.id::text) || md5(q.id::text)
	      FROM (VALUES ('uye5@%', 'hard', 'failed', '5.1.1', true), ('uye6@%', 'soft', 'failed', '5.2.2', true),
	                   ('uye7@%', 'delay', 'delayed', '4.4.7', true), ('uye8@%', 'hard', 'failed', '5.1.1', false))
	               AS r (address, kind, action, status, matched)
	               JOIN mail_queue q ON q.recipient_email LIKE r.address
	      WHERE q.task_id = $1`, searchSendA)
	exec(`INSERT INTO mail_bounces (queue_id, source, kind, action, status, smtp_code)
	      SELECT id, 'smtp', 'hard', 'failed', '5.1.1', 550 FROM mail_queue WHERE task_id = $1 AND recipient_email LIKE 'ali@%'`, searchSendD)
	exec(`INSERT INTO mail_bounce_reader_state (mailbox, mode, last_read_at, records_since) VALUES
	      ('hesap@bildirim.example.org', 'on', now(), now() - interval '200 days'),
	      ('bilgi@bildirim.example.org', 'on', now(), now() - interval '120 days'),
	      ('bilgi@bildirim.example.org', 'dry-run', now() - interval '91 days', now() - interval '300 days')`)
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
		Recipients, Sent                              int64
		Delivered, Undelivered, Refused, Unsubscribed *int64
		Tracking                                      *handlers.SendReportTracking
	}{item.Recipients, item.Sent, item.Delivered, item.Undelivered, item.Refused, item.Unsubscribed, item.Tracking})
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
	// The ones none of whose mail went out are asked by when they were made.
	exec(`UPDATE mail_tasks SET created_at = now() - interval '2 days' WHERE id = ANY ($1::uuid[])`, []string{searchSendD, searchSendF, searchSendG})
	expect("first year", map[string]string{
		"A": `{"Recipients":12,"Sent":12,"Delivered":10,"Undelivered":2,"Refused":0,"Unsubscribed":1,"Tracking":{"retained":false,"tracked_recipients":12,"unique_likely_human_opens":3,"unique_clickers":1}}`,
		// Outside the duyuru stream: Ayşe's leaving is not this mail's.
		"B": `{"Recipients":1,"Sent":1,"Delivered":1,"Undelivered":0,"Refused":0,"Unsubscribed":null,"Tracking":{"retained":false,"tracked_recipients":1,"unique_likely_human_opens":1,"unique_clickers":0}}`,
		"C": `{"Recipients":1,"Sent":1,"Delivered":1,"Undelivered":0,"Refused":0,"Unsubscribed":null,"Tracking":null}`,
		"D": `{"Recipients":2,"Sent":0,"Delivered":0,"Undelivered":1,"Refused":1,"Unsubscribed":0,"Tracking":null}`,
		"E": `{"Recipients":1,"Sent":1,"Delivered":1,"Undelivered":0,"Refused":0,"Unsubscribed":0,"Tracking":{"retained":true,"tracked_recipients":10,"unique_likely_human_opens":5,"unique_clickers":1}}`,
		"N": `{"Recipients":2,"Sent":2,"Delivered":2,"Undelivered":0,"Refused":0,"Unsubscribed":1,"Tracking":null}`,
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

	// The count of what came back is known only while the reader records it, on
	// the send list too; what the relay refused while sending is known anyway.
	unknown := func(stage string, letters ...string) {
		t.Helper()
		rows := readReport(t, app, "?_end=50")
		_, raw, _ := searchGet(t, app, searchReader, "/v1/mail_tasks?_end=50")
		var listed []handlers.MailTaskItem
		if err := json.Unmarshal([]byte(raw), &listed); err != nil {
			t.Fatal(err)
		}
		if len(listed) != len(rows) {
			t.Fatalf("%s: the list has %d sends, the report %d", stage, len(listed), len(rows))
		}
		for _, send := range listed {
			letter, counts := sendLetter[send.ID.String()], send.RecipientCounts
			row := rows[letter]
			known := !slices.Contains(letters, letter)
			if (row.Delivered != nil) != known || (row.Undelivered != nil) != known || row.Refused == nil {
				t.Errorf("%s, %s: %s, want known %v and refused", stage, letter, outcome(t, row), known)
			}
			if !reflect.DeepEqual(counts.Undelivered, row.Undelivered) || !reflect.DeepEqual(counts.Refused, row.Refused) {
				t.Errorf("%s, %s: the send list's undelivered or refused is not the report's", stage, letter)
			}
		}
	}
	exec(`UPDATE mail_queue SET sent_at = now() - interval '45 days' WHERE task_id = $1`, searchSendA)
	unknown("the reader on")

	// A's first mail went out before bilgi's reports were read, and D was made
	// then.
	exec(`UPDATE mail_bounce_reader_state SET records_since = now() - interval '40 days' WHERE mode = 'on' AND mailbox LIKE 'bilgi@%'`)
	exec(`UPDATE mail_tasks SET created_at = now() - interval '45 days' WHERE id = $1`, searchSendD)
	unknown("before the reader", "A", "D")

	// bilgi was last read a week ago and its polls have failed since: what came
	// back since is not known.
	exec(`UPDATE mail_bounce_reader_state SET last_polled_at = now(), last_error = 'graph: 401 InvalidAuthenticationToken',
	             last_read_at = now() - interval '7 days' WHERE mode = 'on' AND mailbox LIKE 'bilgi@%'`)
	unknown("a mailbox not read", "A", "B", "C", "D", "E", "F", "G", "N")

	// A send that had ended by then is still known, one whose last mail went out
	// since is not.
	exec(`UPDATE mail_bounce_reader_state SET records_since = now() - interval '120 days' WHERE mode = 'on' AND mailbox LIKE 'bilgi@%'`)
	unknown("a send that ended before", "B", "C", "E", "F", "G", "N")
	exec(`UPDATE mail_queue SET sent_at = now() - interval '2 days' WHERE task_id = $1 AND recipient_email LIKE 'uye5@%'`, searchSendA)
	unknown("a send that went on after", "A", "B", "C", "E", "F", "G", "N")

	// A mailbox never read to the end, or a reader that was only ever counting.
	exec(`UPDATE mail_bounce_reader_state SET last_read_at = NULL, records_since = NULL WHERE mode = 'on' AND mailbox LIKE 'bilgi@%'`)
	unknown("a mailbox never read", "A", "B", "C", "D", "E", "F", "G", "N")
	exec(`DELETE FROM mail_bounce_reader_state WHERE mode = 'on'`)
	unknown("the reader off", "A", "B", "C", "D", "E", "F", "G", "N")
	if rows := readReport(t, app, "?_end=50"); rows["D"].Refused == nil || *rows["D"].Refused != 1 {
		t.Errorf("the relay's refusal without the reader: %s", outcome(t, rows["D"]))
	}

	// Past a year: the bounces and the content are gone, and a count SkyNotify
	// no longer knows is null, not 0.
	exec(`UPDATE mail_queue SET sent_at = now() - interval '366 days' WHERE task_id = $1`, searchSendA)
	exec(`UPDATE mail_tasks SET content_cleared_at = now() WHERE id = $1`, searchSendA)
	expect("past a year", map[string]string{
		"A": `{"Recipients":12,"Sent":12,"Delivered":null,"Undelivered":null,"Refused":null,"Unsubscribed":null,"Tracking":null}`,
	})
}

// setQueue replaces a send's queue rows: counts by status, cancelled being
// failed with the error a cancel writes.
func setQueue(exec func(sql string, args ...any), send string, counts map[string]int) {
	exec(`DELETE FROM mail_queue WHERE task_id = $1`, send)
	for state, count := range counts {
		status, reason := state, any(nil)
		switch state {
		case "failed":
			reason = "smtp: RCPT TO 550 5.1.1"
		case "cancelled":
			status, reason = "failed", "cancelled"
		}
		exec(`INSERT INTO mail_queue (task_id, recipient_full_name, recipient_email, subject, body, status, error, priority, sent_at)
		      SELECT $1, $2::text || n, $2::text || n || '@durum.example.net', '', '', $3::text::mail_queue_status, $4::text, 0,
		             CASE WHEN $3::text = 'sent' THEN now() - interval '1 hour' END
		      FROM generate_series(1, $5::int) AS n`, send, state, status, reason, count)
	}
}

// The status alone does not say that a send is done: it is failed from the
// first failure on, and sent for a send cancelled on the way. pending and
// cancelled_at do, and tracking_requested why there is no tracking.
func TestSendReportSaysWhatIsStillPending(t *testing.T) {
	app, _, exec := reportApp(t)
	setQueue(exec, searchSendD, map[string]int{"sent": 3, "processing": 1, "pending": 5, "failed": 1})
	setQueue(exec, searchSendE, map[string]int{"sent": 4, "cancelled": 6})
	exec(`UPDATE mail_tasks SET cancelled_at = now() WHERE id = $1`, searchSendE)
	// Past retention: the content and the counts are gone.
	exec(`UPDATE mail_queue SET sent_at = now() - interval '366 days' WHERE task_id = $1`, searchSendB)
	exec(`UPDATE mail_tasks SET content_cleared_at = now(), tracking_closed_at = now() WHERE id = $1`, searchSendB)

	rows := readReport(t, app, "?_end=50")
	for _, tc := range []struct {
		name, letter              string
		status                    handlers.SendStatus
		recipients, sent, pending int64
		cancelled                 bool
		requested, tracked        bool
	}{
		{"one failure while the rest goes out", "D", "failed", 10, 3, 6, false, false, false},
		{"cancelled on the way", "E", "sent", 10, 4, 0, true, true, true},
		{"finished", "A", "sent", 12, 12, 0, false, true, true},
		{"finished, its counts gone", "B", "sent", 1, 1, 0, false, true, false},
		{"finished, never tracked", "C", "sent", 1, 1, 0, false, false, false},
		{"nothing out yet", "F", "sending", 1, 0, 1, false, false, false},
	} {
		row := rows[tc.letter]
		if row.Status != tc.status || row.Recipients != tc.recipients || row.Sent != tc.sent || row.Pending != tc.pending {
			t.Errorf("%s: status %s, recipients %d, sent %d, pending %d; want %s, %d, %d, %d",
				tc.name, row.Status, row.Recipients, row.Sent, row.Pending, tc.status, tc.recipients, tc.sent, tc.pending)
		}
		if (row.CancelledAt != nil) != tc.cancelled {
			t.Errorf("%s: cancelled_at %v, want set %v", tc.name, row.CancelledAt, tc.cancelled)
		}
		if row.TrackingRequested != tc.requested || (row.Tracking != nil) != tc.tracked {
			t.Errorf("%s: tracking_requested %v, tracking %v; want %v, counts %v", tc.name, row.TrackingRequested, row.Tracking, tc.requested, tc.tracked)
		}
	}
}

// A paused send says so on the report as on the send list, and in the file.
func TestSendReportSaysASendIsPaused(t *testing.T) {
	app, _, exec := csvApp(t)
	setQueue(exec, searchSendD, map[string]int{"sent": 3, "pending": 6, "failed": 1})
	exec(`UPDATE mail_tasks SET paused_at = '2026-11-16 09:00+03', paused_reason = 'failure_rate' WHERE id = $1`, searchSendD)

	rows := readReport(t, app, "?_end=50")
	if row := rows["D"]; row.PausedAt == nil || row.PausedReason == nil || *row.PausedReason != "failure_rate" {
		t.Errorf("paused send: paused_at %v, paused_reason %v", row.PausedAt, row.PausedReason)
	}
	if row := rows["A"]; row.PausedAt != nil || row.PausedReason != nil {
		t.Errorf("a send not paused: paused_at %v, paused_reason %v", row.PausedAt, row.PausedReason)
	}
	for reason, want := range map[string]string{"failure_rate": "Otomatik duraklatıldı", "operator": "Duraklatıldı"} {
		exec(`UPDATE mail_tasks SET paused_reason = $2 WHERE id = $1`, searchSendD, reason)
		states := map[string]string{}
		for _, row := range download(t, app, searchReader, "/v1/mail_tasks.csv?status=failed")[1:] {
			states[row[0]] = row[4]
		}
		if got, found := states["15.11.2026 23:30"]; !found || got != want {
			t.Errorf("paused by %q: status %q (in the file: %t), want %q", reason, got, found, want)
		}
	}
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
