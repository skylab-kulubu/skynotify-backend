package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/skylab-kulubu/skynotify-backend/internal/consent"
	"github.com/skylab-kulubu/skynotify-backend/internal/handlers"
	"github.com/skylab-kulubu/skynotify-backend/internal/mailer"
)

// POST /mail_tasks/skip-count: who a send would not reach, counted by the
// send's own rules before it goes, nothing written.

func (w *approvalWorld) countSkips(who string, send map[string]any) (int, handlers.SkipCount) {
	w.t.Helper()
	raw, err := json.Marshal(send)
	if err != nil {
		w.t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/v1/mail_tasks/skip-count", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Test-User", who)
	resp, err := w.app.Test(req, fiber.TestConfig{Timeout: 0})
	if err != nil {
		w.t.Fatal(err)
	}
	defer resp.Body.Close()
	var count handlers.SkipCount
	if resp.StatusCode == fiber.StatusOK {
		if err := json.NewDecoder(resp.Body).Decode(&count); err != nil {
			w.t.Fatal(err)
		}
	}
	return resp.StatusCode, count
}

func (w *approvalWorld) nothingWritten() {
	w.t.Helper()
	var sends, rows int
	if err := w.store.Conn.QueryRow(context.Background(), `SELECT (SELECT count(*) FROM mail_tasks), (SELECT count(*) FROM mail_queue)`).Scan(&sends, &rows); err != nil {
		w.t.Fatal(err)
	}
	if sends != 0 || rows != 0 {
		w.t.Errorf("%d sends and %d rows written, want none", sends, rows)
	}
}

func (w *approvalWorld) suppress(address string) {
	w.t.Helper()
	if _, err := w.store.Conn.Exec(context.Background(),
		`INSERT INTO mail_suppressions (address, source, reason_code, count) VALUES ($1, 'dsn', '5.1.1', 1)`, address); err != nil {
		w.t.Fatal(err)
	}
}

// A suppressed member of a list is counted, by class only; the count writes
// nothing, and a list or a group alike.
func TestTheSkipCountCountsASuppressedAddressAndWritesNothing(t *testing.T) {
	w := newApprovalWorld(t)
	w.suppress("mehmet@example.com")

	status, count := w.countSkips("yusuf", w.listSend())
	if status != fiber.StatusOK {
		t.Fatalf("count = %d", status)
	}
	if count.Recipients != 2 || count.NotSent != 1 || count.Classes["suppressed"] != 1 || count.Classes["preference"] != 0 ||
		count.Classes["reserved"] != 0 || count.Classes["render"] != 0 || count.NoConsent != 0 || len(count.Unknown) != 0 {
		t.Errorf("count = %+v, want 2 recipients, 1 suppressed", count)
	}
	w.nothingWritten()

	group := w.listSend()
	group["mail_list_id"] = w.group
	if status, count := w.countSkips("yusuf", group); status != fiber.StatusOK || count.Recipients != 2 || count.NotSent != 0 {
		t.Errorf("group: %d %+v, want 2 recipients, none skipped", status, count)
	}
	w.nothingWritten()
}

// A list takes what submitting it takes: templates:read and lists:read, or
// mails:write. People take what sending to them takes.
func TestTheSkipCountNeedsTheRolesOfTheAudience(t *testing.T) {
	w := newApprovalWorld(t)
	people := map[string]any{"template_id": w.freeBasic.ID, "recipients": []map[string]string{{"email": "ayse@example.com"}},
		"body_variables": w.listSend()["body_variables"]}
	for _, c := range []struct {
		who  string
		send map[string]any
		want int
	}{
		{"elif", w.listSend(), fiber.StatusOK},
		{"okur", w.listSend(), fiber.StatusForbidden},
		{"baska", w.listSend(), fiber.StatusForbidden},
		{"elif", people, fiber.StatusForbidden},
		{"yusuf", people, fiber.StatusOK},
		{"yusuf", map[string]any{"template_id": w.freeBasic.ID}, fiber.StatusBadRequest},
		{"yusuf", with(w.listSend(), map[string]any{"recipients": []map[string]string{{"email": "ayse@example.com"}}}), fiber.StatusBadRequest},
	} {
		if status, _ := w.countSkips(c.who, c.send); status != c.want {
			t.Errorf("%s %v = %d, want %d", c.who, c.send, status, c.want)
		}
	}
	w.nothingWritten()
}

// core's preferences count as the send's queueing would apply them; core
// not answering leaves them out and says so, never failing the count.
func TestTheSkipCountCountsCorePreferences(t *testing.T) {
	core := &routeVerdicts{reasons: map[string]string{"ayse@example.com": "", "mehmet@example.com": "opted_out"}}
	w := preferenceWorld(t, core)
	status, count := w.countSkips("yusuf", with(w.listSend(), duyuruFields))
	if status != fiber.StatusOK || count.Recipients != 2 || count.NotSent != 1 || count.Classes["preference"] != 1 || len(count.Unknown) != 0 {
		t.Errorf("count = %d %+v, want 1 preference", status, count)
	}
	core.set(func(f *routeVerdicts) { f.down = true })
	status, count = w.countSkips("yusuf", with(w.listSend(), duyuruFields))
	if status != fiber.StatusOK || count.NotSent != 0 || len(count.Unknown) != 1 || count.Unknown[0] != "preference" {
		t.Errorf("core down: %d %+v, want nothing counted, preference unknown", status, count)
	}
	w.nothingWritten()
}

// skipConsents is core's consent audiences: the addresses with an
// announcement consent, and those core matches to an account.
type skipConsents struct {
	invited  map[string]bool
	accounts map[string]bool
	down     bool
	asked    int
}

func (f *skipConsents) Audience(_ context.Context, purpose string) ([]consent.Item, error) {
	f.asked++
	if f.down {
		return nil, context.DeadlineExceeded
	}
	var items []consent.Item
	if purpose == consent.PurposeEventInvitations {
		for address := range f.invited {
			items = append(items, consent.Item{Email: address, TextVersion: "duyuru-v1"})
		}
	}
	return items, nil
}

func (f *skipConsents) Matched(_ context.Context, _ string, addresses []string) (map[string]consent.Match, error) {
	f.asked++
	if f.down {
		return nil, context.DeadlineExceeded
	}
	matched := map[string]consent.Match{}
	for _, address := range addresses {
		matched[address] = consent.Match{Matched: f.accounts[address]}
	}
	return matched, nil
}

// An internal list's address without an account and without the
// announcement consent is counted as the dispatcher would hold it; the own
// event statement lifts it, as it lifts the gate. The counts share what core
// said for a minute: core down then still counts from it; core down with
// nothing said leaves consents uncounted, and says so.
func TestTheSkipCountCountsAMissingConsent(t *testing.T) {
	core := &skipConsents{invited: map[string]bool{"ayse@example.com": true}}
	w := newFormSourceWorld(t, purposesOn(), mailer.WithConsentGate(mailer.ConsentGate{ListConsent: true, Core: core}))
	status, count := w.countSkips("yusuf", with(w.listSend(), duyuruFields))
	if status != fiber.StatusOK || count.NotSent != 1 || count.NoConsent != 1 || count.Classes["preference"] != 1 || len(count.Unknown) != 0 {
		t.Errorf("count = %d %+v, want 1 without consent", status, count)
	}
	ownEvent := with(with(w.listSend(), duyuruFields), map[string]any{"own_event_statement": true})
	if status, count := w.countSkips("yusuf", ownEvent); status != fiber.StatusOK || count.NotSent != 0 {
		t.Errorf("own event: %d %+v, want none held", status, count)
	}
	core.down = true
	asked := core.asked
	if status, count := w.countSkips("yusuf", with(w.listSend(), duyuruFields)); status != fiber.StatusOK || count.NoConsent != 1 ||
		len(count.Unknown) != 0 || core.asked != asked {
		t.Errorf("core down, answers fresh: %d %+v (core asked %d more), want counted from what core said", status, count, core.asked-asked)
	}
	w.nothingWritten()

	down := &skipConsents{down: true}
	w = newFormSourceWorld(t, purposesOn(), mailer.WithConsentGate(mailer.ConsentGate{ListConsent: true, Core: down}))
	if status, count := w.countSkips("yusuf", with(w.listSend(), duyuruFields)); status != fiber.StatusOK || count.NotSent != 0 ||
		len(count.Unknown) != 1 || count.Unknown[0] != "consent" {
		t.Errorf("core down: %d %+v, want consent unknown", status, count)
	}
	w.nothingWritten()
}

// A promotional count of an account template is refused as the send would
// be: the count never says a send that would not be queued would reach
// anyone.
func TestTheSkipCountRefusesWhatTheSendRefuses(t *testing.T) {
	w := newFormSourceWorld(t, purposesOn(), mailer.WithConsentGate(mailer.ConsentGate{Promotional: true}))
	account := w.seedTemplate("account.notice", "Hesap bildirimi", "Hesap", "<p>{{.Subject}}</p>", "{{.Subject}}", `[]`)
	if _, err := w.store.Conn.Exec(context.Background(), `UPDATE templates SET system = true WHERE id = $1`, account.ID); err != nil {
		t.Fatal(err)
	}
	send := with(w.listSend(), map[string]any{"template_id": account.ID, "purpose": "duyuru", "category": "club:duyuru", "commercial_content_absent": false})
	raw, err := json.Marshal(send)
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/v1/mail_tasks/skip-count", "/v1/mail_tasks"} {
		req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Test-User", "yusuf")
		resp, err := w.app.Test(req, fiber.TestConfig{Timeout: 0})
		if err != nil {
			t.Fatal(err)
		}
		var failure apiError
		_ = json.NewDecoder(resp.Body).Decode(&failure)
		resp.Body.Close()
		if resp.StatusCode != fiber.StatusBadRequest || failure.Code != "mail_task.promotional_account_template" {
			t.Errorf("%s = %d %s, want 400 mail_task.promotional_account_template", path, resp.StatusCode, failure.Code)
		}
	}
	w.nothingWritten()
}
