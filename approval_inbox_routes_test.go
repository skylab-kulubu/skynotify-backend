package main

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Nerzal/gocloak/v13"
	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/skynotify-backend/internal/handlers"
)

// Mail onayı's notifications in the people's inboxes (SKYNOTIFY_APPROVAL_INBOX),
// beside the mail the other approval tests hold.

// approvalInboxTypes are the two types as the Template seed writes them.
const approvalInboxTypes = `
INSERT INTO notification_types (key, required, default_channels, lane)
VALUES ('mail.approval-requested', true, '{email,inbox}', 'system'),
       ('mail.approval-resolved', true, '{email,inbox}', 'system');
INSERT INTO notification_variants (type, channel, title, summary, link)
VALUES ('mail.approval-requested', 'inbox', 'Bekliyor', '{{.TemplateName}}', 'https://notify.yildizskylab.com/mail-approvals/show/{{.RequestId}}'),
       ('mail.approval-resolved', 'inbox', 'Sonuç: {{.Decision}}', '{{.TemplateName}}', '');`

// addressless is an approver without an e-mail address.
var addressless = approvalPerson{sub: "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb", name: "Adressiz Onaycı"}

// newApprovalInboxWorld is an approval world with the inbox on, its clock at
// the real time (an item's expiry is the database's).
func newApprovalInboxWorld(t *testing.T, types string) *approvalWorld {
	t.Helper()
	w := newApprovalWorld(t)
	w.clock = time.Now().UTC().Truncate(time.Microsecond)
	w.directory.approvers = append(w.directory.approvers, addressless.user())
	if _, err := w.store.Conn.Exec(context.Background(), types); err != nil {
		t.Fatal(err)
	}
	w.serve(handlers.MailApprovalOptions{Inbox: true})
	return w
}

// inboxOf is what the person's inbox shows now, newest first: type, title,
// summary and link of each item.
func (w *approvalWorld) inboxOf(sub string) []string {
	w.t.Helper()
	rows, err := w.store.Conn.Query(context.Background(), `
		SELECT concat_ws('|', notification_type, title, summary, link) FROM inbox_items
		WHERE user_id = $1 AND expires_at > now() ORDER BY created_at DESC, id`, sub)
	if err != nil {
		w.t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var item string
		if err := rows.Scan(&item); err != nil {
			w.t.Fatal(err)
		}
		out = append(out, item)
	}
	return out
}

func (w *approvalWorld) wantInbox(when string, who approvalPerson, want ...string) {
	w.t.Helper()
	if got := w.inboxOf(who.sub); strings.Join(got, "\n") != strings.Join(want, "\n") {
		w.t.Errorf("%s: %s's inbox = %q, want %q", when, who.name, got, want)
	}
}

func waitingItem(id uuid.UUID) string {
	return "mail.approval-requested|Bekliyor|Serbest Gönderim|https://notify.yildizskylab.com/mail-approvals/show/" + id.String()
}

// The type's text gives no link: the item opens the request all the same.
func resolvedItem(id uuid.UUID, decision string) string {
	return "mail.approval-resolved|Sonuç: " + decision + "|Serbest Gönderim|https://notify.yildizskylab.com/mail-approvals/show/" + id.String()
}

// Every approver hears a request waits, one without an address too; when one
// of them decides it the others' items go, and the submitter hears how it
// ended, once.
func TestApprovalInboxFollowsTheRequest(t *testing.T) {
	w := newApprovalInboxWorld(t, approvalInboxTypes)
	request := w.submit("elif", w.listSend())
	for _, approver := range []approvalPerson{fatih, yusuf, addressless} {
		w.wantInbox("submitted", approver, waitingItem(request.ID))
	}
	w.wantInbox("submitted", elif)
	if got := strings.Join(emails(w.mail.of(w.requested.ID)), ","); got != "fatih@yildizskylab.com,yusuf@yildizskylab.com" {
		t.Errorf("approval-requested mailed to %s", got)
	}

	for range 2 {
		if status, _, failure := w.act("fatih", request.ID, "approve", nil); status != fiber.StatusOK {
			t.Fatalf("approve = %d %+v", status, failure)
		}
	}
	for _, approver := range []approvalPerson{fatih, yusuf, addressless} {
		w.wantInbox("approved", approver)
	}
	w.wantInbox("approved twice", elif, resolvedItem(request.ID, "approved"))
	if n := len(w.mail.of(w.resolved.ID)); n != 1 {
		t.Errorf("approval-resolved mails = %d, want 1", n)
	}
}

// Each round of a request — submitted, returned, resubmitted — tells its own.
func TestApprovalInboxTellsEachRound(t *testing.T) {
	w := newApprovalInboxWorld(t, approvalInboxTypes)
	request := w.submit("elif", w.listSend())
	if status, _, failure := w.act("fatih", request.ID, "reject", map[string]any{"reason": "Elif Yıldız, tarih yanlış."}); status != fiber.StatusOK {
		t.Fatalf("reject = %d %+v", status, failure)
	}
	w.wantInbox("rejected", elif, resolvedItem(request.ID, "rejected"))
	w.wantInbox("rejected", yusuf)

	w.advance(time.Second)
	if status, _, failure := w.act("elif", request.ID, "resubmit", w.listSend()); status != fiber.StatusOK {
		t.Fatalf("resubmit = %d %+v", status, failure)
	}
	w.wantInbox("resubmitted", yusuf, waitingItem(request.ID))
	edited := w.listSend()["body_variables"].(map[string]any)
	edited["Heading"] = "GECEKODU 2027"
	if status, _, failure := w.act("fatih", request.ID, "return", map[string]any{"body_variables": edited}); status != fiber.StatusOK {
		t.Fatalf("return = %d %+v", status, failure)
	}
	w.wantInbox("returned", yusuf)
	w.wantInbox("returned", elif, resolvedItem(request.ID, "returned"), resolvedItem(request.ID, "rejected"))
	// The submitter accepts it: their own act, nothing more to hear.
	if status, _, failure := w.act("elif", request.ID, "accept", nil); status != fiber.StatusOK {
		t.Fatalf("accept = %d %+v", status, failure)
	}
	if n := len(w.inboxOf(elif.sub)); n != 2 {
		t.Errorf("after their own acceptance the submitter has %d items, want 2", n)
	}
}

// An approver's own request: the others hear it, they do not, nor when they
// decide it themselves.
func TestApprovalInboxLeavesOutOnesOwnAct(t *testing.T) {
	w := newApprovalInboxWorld(t, approvalInboxTypes)
	request := w.submit("yusuf", w.listSend())
	w.wantInbox("own request", yusuf)
	w.wantInbox("another's request", fatih, waitingItem(request.ID))
	if status, _, failure := w.act("yusuf", request.ID, "approve", nil); status != fiber.StatusOK {
		t.Fatalf("approve = %d %+v", status, failure)
	}
	w.wantInbox("own decision", yusuf)
	w.wantInbox("decided", fatih)

	second := w.submit("yusuf", w.listSend())
	if status, _, failure := w.act("fatih", second.ID, "approve", nil); status != fiber.StatusOK {
		t.Fatalf("approve = %d %+v", status, failure)
	}
	w.wantInbox("another's decision", yusuf, resolvedItem(second.ID, "approved"))
}

// A submitter no mail reaches hears it in their inbox.
func TestApprovalInboxNeedsNoAddress(t *testing.T) {
	w := newApprovalInboxWorld(t, approvalInboxTypes)
	for who, person := range map[string]approvalPerson{"adsiz": adsiz, "dogrulanmamis": dogrulanmamis} {
		request := w.submit(who, w.listSend())
		status, answer, failure := w.act("fatih", request.ID, "approve", nil)
		if status != fiber.StatusOK || answer.Notification == nil || answer.Notification.Problem == nil {
			t.Fatalf("approve = %d %+v %+v", status, answer.Notification, failure)
		}
		w.wantInbox("approved", person, resolvedItem(request.ID, "approved"))
	}

	// No approver has an address: no mail, the item all the same.
	w.directory.approvers = []*gocloak.User{addressless.user()}
	request := w.submit("elif", w.listSend())
	if request.Notification == nil || request.Notification.Problem == nil || *request.Notification.Problem != "no_approvers" {
		t.Errorf("notification = %+v, want no_approvers", request.Notification)
	}
	w.wantInbox("submitted", addressless, waitingItem(request.ID))
}

// A request past its deadline: the sweep takes the approvers' items back and
// tells the submitter, once.
func TestApprovalInboxTellsOfAnExpiry(t *testing.T) {
	w := newApprovalInboxWorld(t, approvalInboxTypes)
	request := w.submit("elif", w.listSend())
	w.advance(8 * 24 * time.Hour)
	for range 2 {
		if _, err := w.handler.ExpireDue(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	w.wantInbox("expired", elif, resolvedItem(request.ID, "expired"))
	w.wantInbox("expired", fatih)

	// Whether or not the sweep runs, an item about waiting goes at the
	// request's deadline.
	var late int
	if err := w.store.Conn.QueryRow(context.Background(), `
		SELECT count(*) FROM inbox_items i JOIN notifications n ON n.id = i.notification_id
		JOIN mail_approvals a ON a.id::text = n.source_ref
		WHERE i.notification_type = 'mail.approval-requested' AND i.expires_at > a.deadline_at`).Scan(&late); err != nil || late != 0 {
		t.Errorf("%d items outlive their request's deadline (%v)", late, err)
	}
}

// A request decided while the approvers are being looked up: no one is told it
// waits.
func TestApprovalInboxSkipsARequestDecidedMeanwhile(t *testing.T) {
	w := newApprovalInboxWorld(t, approvalInboxTypes)
	w.directory.onRole = func() {
		var id uuid.UUID
		if err := w.store.Conn.QueryRow(context.Background(), `SELECT id FROM mail_approvals WHERE state = 'pending'`).Scan(&id); err != nil {
			t.Error(err)
			return
		}
		if status, _, failure := w.act("fatih", id, "approve", nil); status != fiber.StatusOK {
			t.Errorf("approve = %d %+v", status, failure)
		}
	}
	request := w.submit("elif", w.listSend())
	w.wantInbox("decided meanwhile", yusuf)
	w.wantInbox("decided meanwhile", elif, resolvedItem(request.ID, "approved"))
}

// An item written while the switch was on goes when its request is decided,
// though the switch is off by then; the submitter then gets only the mail.
func TestApprovalInboxClearsItemsAfterTheSwitchIsOff(t *testing.T) {
	w := newApprovalInboxWorld(t, approvalInboxTypes)
	request := w.submit("elif", w.listSend())
	w.wantInbox("on", yusuf, waitingItem(request.ID))
	w.serve(handlers.MailApprovalOptions{})
	if status, _, failure := w.act("fatih", request.ID, "approve", nil); status != fiber.StatusOK {
		t.Fatalf("approve = %d %+v", status, failure)
	}
	w.wantInbox("off", yusuf)
	w.wantInbox("off", elif)
}

// Without the types, with one that does not go to the inbox or whose text asks
// for what is not given, with the database refusing the items, and with the
// switch off, the mail goes as before and nothing is written.
func TestApprovalInboxLeavesTheMailAlone(t *testing.T) {
	for name, types := range map[string]string{
		"no type":    `SELECT 1`,
		"email only": `INSERT INTO notification_types (key, default_channels) VALUES ('mail.approval-requested', '{email}'), ('mail.approval-resolved', '{email}')`,
		"archived":   approvalInboxTypes + `UPDATE notification_types SET archived_at = now();`,
		"bad text":   approvalInboxTypes + `UPDATE notification_variants SET summary = '{{.RequesterName}}';`,
		"db error":   approvalInboxTypes + `ALTER TABLE inbox_items ADD CONSTRAINT refuse_all CHECK (false);`,
		"off":        approvalInboxTypes,
	} {
		t.Run(name, func(t *testing.T) {
			w := newApprovalInboxWorld(t, types)
			if name == "off" {
				w.serve(handlers.MailApprovalOptions{})
			}
			request := w.submit("elif", w.listSend())
			if status, _, failure := w.act("fatih", request.ID, "approve", nil); status != fiber.StatusOK {
				t.Fatalf("approve = %d %+v", status, failure)
			}
			var written int
			if err := w.store.Conn.QueryRow(context.Background(), `SELECT (SELECT count(*) FROM inbox_items) + (SELECT count(*) FROM notifications)`).Scan(&written); err != nil || written != 0 {
				t.Errorf("%d rows written (%v)", written, err)
			}
			if requested, resolved := len(w.mail.of(w.requested.ID)), len(w.mail.of(w.resolved.ID)); requested != 2 || resolved != 1 {
				t.Errorf("mails: %d requested, %d resolved; want 2 and 1", requested, resolved)
			}
		})
	}
}

func TestApprovalInboxSwitch(t *testing.T) {
	for raw, want := range map[string]bool{"": false, "off": false, " ON ": true} {
		if got, err := handlers.ApprovalInboxFromEnv(func(string) string { return raw }); err != nil || got != want {
			t.Errorf("%q = %v, %v", raw, got, err)
		}
	}
	if _, err := handlers.ApprovalInboxFromEnv(func(string) string { return "yes" }); err == nil {
		t.Error("an unknown value was taken")
	}
}
