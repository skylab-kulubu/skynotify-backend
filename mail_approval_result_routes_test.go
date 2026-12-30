package main

import (
	"context"
	"encoding/json"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/skynotify-backend/internal/handlers"
)

// An approved request tells its submitter how its sends went, in totals only,
// without skynotify:mails:read: sent, skipped,
// failed and pending over every send, one total for a request to people, and
// no person in it. Opens and clicks are never withheld:
// shown whatever the number of tracked recipients, to the submitter, an
// approver and a holder of skynotify:mails:read alike. A request that went nowhere has no result; who may read a request is
// unchanged.
func TestAnApprovedRequestTellsHowItWentInTotalsOnly(t *testing.T) {
	w := newApprovalWorld(t)
	ctx := context.Background()
	approvalPeople["takip_onayci"] = approvalPerson{sub: uuid.NewString(), name: "Takip Onaycısı", email: "takip@yildizskylab.com",
		roles: []string{"skynotify:access", "skynotify:mails:approve", handlers.MailsReadRole}}
	defer delete(approvalPeople, "takip_onayci")

	type result struct {
		Sent    int64 `json:"sent"`
		Skipped int64 `json:"skipped"`
		Failed  int64 `json:"failed"`
		Pending int64 `json:"pending"`
		// Null, not 0, while the bounces are not known.
		Undelivered *int64 `json:"undelivered"`
		Returned    *int64 `json:"returned"`
		Tracking    *struct {
			TrackedRecipients int `json:"tracked_recipients"`
			Opened            int `json:"opened"`
			Clicked           int `json:"clicked"`
		} `json:"tracking"`
		TrackingWithheld bool `json:"tracking_withheld"`
	}
	read := func(who string, id uuid.UUID) (json.RawMessage, *result) {
		t.Helper()
		var answer struct {
			Result json.RawMessage `json:"result"`
		}
		status, raw := w.call(who, fiber.MethodGet, "/v1/mail_approvals/"+id.String(), nil, &answer)
		mustStatus(t, "read as "+who, status, fiber.StatusOK, raw)
		if answer.Result == nil {
			return nil, nil
		}
		var r result
		if err := json.Unmarshal(answer.Result, &r); err != nil {
			t.Fatal(err)
		}
		return answer.Result, &r
	}

	send := w.listSend()
	delete(send, "mail_list_id")
	people := []approvalRecipient{
		{Email: "ayse@yildizskylab.com", FullName: "Ayşe Kaya"},
		{Email: "mehmet@yildizskylab.com", FullName: "Mehmet Demir"},
		{Email: "zeynep@yildizskylab.com", FullName: "Zeynep Ak"},
		{Email: "can@yildizskylab.com", FullName: "Can Er"},
	}
	send["recipients"] = people
	request := w.submit("elif", send)
	if raw, _ := read("elif", request.ID); raw != nil {
		t.Errorf("pending request has result %s", raw)
	}

	if status, _, failure := w.act("fatih", request.ID, "approve", nil); status != fiber.StatusOK {
		t.Fatalf("approve = %d %+v", status, failure)
	}
	_, approved := w.get("elif", request.ID)
	if len(approved.TaskIDs) != len(people) {
		t.Fatalf("task_ids = %v, want one send per person", approved.TaskIDs)
	}
	for i, outcome := range []struct{ status, err string }{
		{"sent", ""}, {"failed", "suppressed: unsubscribed"}, {"failed", "smtp_rejected: 550 5.1.1"}, {"pending", ""},
	} {
		if _, err := w.store.Conn.Exec(ctx, `UPDATE mail_queue SET status = $2::mail_queue_status, error = NULLIF($3::text, ''), sent_at = CASE WHEN $4::boolean THEN now() END WHERE task_id = $1`,
			approved.TaskIDs[i], outcome.status, outcome.err, outcome.status == "sent"); err != nil {
			t.Fatal(err)
		}
	}

	raw, got := read("elif", request.ID)
	if got == nil || got.Sent != 1 || got.Skipped != 1 || got.Failed != 1 || got.Pending != 1 || got.Tracking != nil || got.TrackingWithheld {
		t.Fatalf("submitter's result = %s, want 1 sent, 1 skipped, 1 failed, 1 pending, no tracking", raw)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	var keys []string
	for key := range fields {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	if want := []string{"failed", "inbox", "pending", "returned", "sent", "skipped", "tracking", "tracking_withheld", "undelivered"}; !reflect.DeepEqual(keys, want) {
		t.Errorf("result fields = %v, want %v: totals only, no row per send", keys, want)
	}
	for _, p := range people {
		if strings.Contains(string(raw), p.Email) || strings.Contains(string(raw), p.FullName) {
			t.Errorf("result %s names %s", raw, p.Email)
		}
	}
	if status, _ := w.get("uye", request.ID); status != fiber.StatusNotFound {
		t.Errorf("another member reads the request: %d, want 404", status)
	}

	// One refused while sending and one that came back later: both
	// undelivered, only the second returned, being in sent. Neither is known
	// while no bounces are read.
	if got.Undelivered != nil || got.Returned != nil {
		t.Errorf("result = %s, want undelivered and returned null", raw)
	}
	for _, sql := range []string{
		`INSERT INTO mail_bounce_reader_state (mailbox, mode, last_read_at, records_since)
		 VALUES ('hesap@bildirim.example.org', 'on', $2::timestamptz, $2::timestamptz - interval '200 days')`,
		`UPDATE mail_queue SET sent_at = $2::timestamptz WHERE status = 'sent' AND task_id = ANY($1)`,
		`INSERT INTO mail_bounces (queue_id, source, kind, action, status, ndr_id_sha256)
		 SELECT id, 'dsn', CASE status WHEN 'sent' THEN 'soft' ELSE 'hard' END, 'failed', '5.1.1', md5(id::text) || md5(id::text)
		 FROM mail_queue WHERE task_id = ANY($1) AND (status = 'sent' OR error LIKE 'smtp%') AND $2::timestamptz IS NOT NULL`,
	} {
		if _, err := w.store.Conn.Exec(ctx, `WITH args AS (SELECT $1::uuid[], $2::timestamptz) `+sql, approved.TaskIDs, w.now()); err != nil {
			t.Fatalf("%v\n%s", err, sql)
		}
	}
	raw, got = read("elif", request.ID)
	if got == nil || got.Undelivered == nil || *got.Undelivered != 2 || got.Returned == nil || *got.Returned != 1 || got.Sent != 1 || got.Failed != 1 {
		t.Errorf("result = %s, want 1 sent, 1 failed, 2 undelivered, 1 returned", raw)
	}

	// Tracked, four people: the submitter, an approver without the tracking
	// role and the role all read the counts.
	if _, err := w.store.Conn.Exec(ctx, `UPDATE mail_tasks SET tracking_requested = true WHERE id = ANY($1)`, approved.TaskIDs); err != nil {
		t.Fatal(err)
	}
	if _, err := w.store.Conn.Exec(ctx, `UPDATE mail_queue SET tracking_token = decode(md5(id::text), 'hex'), sent_at = now() WHERE task_id = ANY($1)`, approved.TaskIDs); err != nil {
		t.Fatal(err)
	}
	for who, withheld := range map[string]bool{"elif": false, "fatih": false, "takip_onayci": false} {
		raw, got := read(who, request.ID)
		if got == nil || got.TrackingWithheld != withheld || (got.Tracking == nil) != withheld ||
			(!withheld && got.Tracking.TrackedRecipients != len(people)) {
			t.Errorf("tracked result as %s = %s, want withheld %v", who, raw, withheld)
		}
	}

	// A rejected request went nowhere: no result.
	rejected := w.submit("elif", send)
	if status, _, failure := w.act("fatih", rejected.ID, "reject", map[string]any{"reason": "Tarih yanlış."}); status != fiber.StatusOK {
		t.Fatalf("reject = %d %+v", status, failure)
	}
	if raw, _ := read("elif", rejected.ID); raw != nil {
		t.Errorf("rejected request has result %s", raw)
	}
}

// Reading the result never fails the read of the request: while the opens and clicks cannot be read in time
// the request comes with its totals and tracking null, not withheld; while
// the totals cannot, it comes without result.
func TestAResultThatCannotBeReadLeavesTheRequestReadable(t *testing.T) {
	w := newApprovalWorld(t)
	ctx := context.Background()
	send := w.listSend()
	delete(send, "mail_list_id")
	send["recipients"] = []approvalRecipient{
		{Email: "ayse@yildizskylab.com", FullName: "Ayşe Kaya"},
		{Email: "mehmet@yildizskylab.com", FullName: "Mehmet Demir"},
	}
	request := w.submit("elif", send)
	if status, _, failure := w.act("fatih", request.ID, "approve", nil); status != fiber.StatusOK {
		t.Fatalf("approve = %d %+v", status, failure)
	}
	_, approved := w.get("elif", request.ID)
	if _, err := w.store.Conn.Exec(ctx, `UPDATE mail_tasks SET tracking_requested = true WHERE id = ANY($1)`, approved.TaskIDs); err != nil {
		t.Fatal(err)
	}
	if _, err := w.store.Conn.Exec(ctx, `UPDATE mail_queue SET status = 'sent', error = NULL, sent_at = now(), tracking_token = decode(md5(id::text), 'hex') WHERE task_id = ANY($1)`, approved.TaskIDs); err != nil {
		t.Fatal(err)
	}

	// readLocked reads the request as the tracking role, which would read
	// every count, while another session holds table locked.
	readLocked := func(table string) (int, json.RawMessage) {
		t.Helper()
		tx, err := w.store.Conn.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if _, err := tx.Exec(ctx, `LOCK TABLE `+table+` IN ACCESS EXCLUSIVE MODE`); err != nil {
			t.Fatal(err)
		}
		var answer struct {
			ID     uuid.UUID       `json:"id"`
			Result json.RawMessage `json:"result"`
		}
		status, raw := w.call("takip_onayci", fiber.MethodGet, "/v1/mail_approvals/"+request.ID.String(), nil, &answer)
		if status == fiber.StatusOK && answer.ID != request.ID {
			t.Fatalf("read = %s", raw)
		}
		return status, answer.Result
	}
	approvalPeople["takip_onayci"] = approvalPerson{sub: uuid.NewString(), name: "Takip Onaycısı", email: "takip@yildizskylab.com",
		roles: []string{"skynotify:access", "skynotify:mails:approve", handlers.MailsReadRole}}
	defer delete(approvalPeople, "takip_onayci")

	// The reports read the send's links: locked, tracking is unread.
	status, raw := readLocked("mail_task_links")
	var got struct {
		Sent             int64            `json:"sent"`
		Tracking         *json.RawMessage `json:"tracking"`
		TrackingWithheld bool             `json:"tracking_withheld"`
	}
	if status != fiber.StatusOK || raw == nil || json.Unmarshal(raw, &got) != nil || got.Sent != 2 || got.Tracking != nil || got.TrackingWithheld {
		t.Errorf("links locked: %d, result %s; want 200 with 2 sent, tracking null, not withheld", status, raw)
	}

	// The totals read the queue: locked, no result at all.
	if status, raw := readLocked("mail_queue"); status != fiber.StatusOK || raw != nil {
		t.Errorf("queue locked: %d, result %s; want 200 without result", status, raw)
	}

	// Unlocked, all of it.
	var answer struct {
		Result *struct {
			Tracking *struct {
				TrackedRecipients int `json:"tracked_recipients"`
			} `json:"tracking"`
		} `json:"result"`
	}
	if status, raw := w.call("takip_onayci", fiber.MethodGet, "/v1/mail_approvals/"+request.ID.String(), nil, &answer); status != fiber.StatusOK ||
		answer.Result == nil || answer.Result.Tracking == nil || answer.Result.Tracking.TrackedRecipients != 2 {
		t.Errorf("unlocked: %d %s; want the tracking of 2", status, raw)
	}
}
