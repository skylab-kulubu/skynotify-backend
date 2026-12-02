package main

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/skynotify-backend/internal/handlers"
)

// The counts of every send go to anyone with mails:read (Yusuf, 2026-11-24):
// a send to fewer than 10 tracked people, mail the system sends, retained
// totals; withheld is kept for older clients and always false.
func TestTrackingCountsOfEverySendAreShownToMailsRead(t *testing.T) {
	w, _ := trackedWorldWith(t, true)
	ctx := context.Background()
	send := w.listSend()
	send["mail_list_id"] = w.group
	send["tracking"] = true
	var created struct {
		ID uuid.UUID `json:"id"`
	}
	if status, raw := w.call("yusuf", "POST", "/v1/mail_tasks", send, &created); status != 201 {
		t.Fatalf("create: %d %s", status, raw)
	}
	if _, err := w.store.Conn.Exec(ctx, `UPDATE mail_queue SET status='sent',sent_at=now()-interval '2 minutes' WHERE task_id=$1`, created.ID); err != nil {
		t.Fatal(err)
	}
	approvalPeople["takip_okur"] = approvalPerson{sub: uuid.NewString(), roles: []string{"skynotify:access", handlers.MailsReadRole, "skynotify:mails:tracking:read"}}
	approvalPeople["yusuf_okur"] = approvalPerson{sub: yusuf.sub, name: yusuf.name, email: yusuf.email, roles: append(append([]string{}, yusuf.roles...), "skynotify:mails:read")}
	defer delete(approvalPeople, "takip_okur")
	defer delete(approvalPeople, "yusuf_okur")
	base := "/v1/mail_tasks/" + created.ID.String() + "/tracking"

	read := func(who string) (withheld bool, report json.RawMessage) {
		t.Helper()
		var summary struct {
			Withheld bool            `json:"withheld"`
			Report   json.RawMessage `json:"report"`
		}
		if status, raw := w.call(who, "GET", base, nil, &summary); status != 200 {
			t.Fatalf("summary as %s: %d %s", who, status, raw)
		}
		return summary.Withheld, summary.Report
	}
	expect := func(stage, who string) {
		t.Helper()
		withheld, report := read(who)
		if withheld || string(report) == "null" {
			t.Errorf("%s, as %s: withheld %v, report %s; want the report", stage, who, withheld, report)
		}
	}
	everyone := []string{"baska", "yusuf_okur", "takip_okur"}

	// A person's small send: anyone with mails:read reads the counts, its
	// sender too.
	for _, who := range everyone {
		expect("small send", who)
	}

	// Mail the system sends: the same, the person it names as sender too.
	if _, err := w.store.Conn.Exec(ctx, `UPDATE mail_queue SET priority=1 WHERE task_id=$1`, created.ID); err != nil {
		t.Fatal(err)
	}
	for _, who := range everyone {
		expect("system mail", who)
	}

	// Retained system mail totals (>= 10): the same.
	if _, err := w.store.Conn.Exec(ctx, `UPDATE mail_queue SET sent_at=now()-interval '366 days' WHERE task_id=$1`, created.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := w.store.Conn.Exec(ctx, `INSERT INTO mail_task_tracking_totals(task_id,tracked_recipients,unique_opens,unique_likely_human_opens,unique_clickers) VALUES($1,10,8,5,3)`, created.ID); err != nil {
		t.Fatal(err)
	}
	for _, who := range everyone {
		expect("retained system mail", who)
	}
}
