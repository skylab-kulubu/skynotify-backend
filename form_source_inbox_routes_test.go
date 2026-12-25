package main

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"sync"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/skynotify-backend/internal/consent"
	"github.com/skylab-kulubu/skynotify-backend/internal/handlers"
	"github.com/skylab-kulubu/skynotify-backend/internal/mailer"
)

// The inbox channel of a send to a Forms source's respondents: core says whose
// verified address each answered with.

const (
	uyeSub     = "30000000-0000-4000-8000-000000000001"
	izinsizSub = "30000000-0000-4000-8000-000000000002"
	izinliSub  = "30000000-0000-4000-8000-000000000003"
	kapaliSub  = "30000000-0000-4000-8000-000000000004"
)

// respondentsOfCore is core about source-0…source-6: a team's member with two
// addresses, an account that consented to nothing, someone without an account,
// an account that consented at another address, an address of two accounts and
// an account that is closed.
type respondentsOfCore struct {
	mu    sync.Mutex
	down  bool
	asked int
}

func (c *respondentsOfCore) Audience(context.Context, string) ([]consent.Item, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.asked++
	if c.down {
		return nil, errors.New("core answered 503")
	}
	return []consent.Item{{Email: "izinli@example.invalid", Sub: izinliSub, TextVersion: "davet-v2", WithdrawURL: "https://api.yildizskylab.com/x"}}, nil
}

func (c *respondentsOfCore) Matched(_ context.Context, _ string, addresses []string) (map[string]consent.Match, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.asked++
	if c.down {
		return nil, errors.New("core answered 503")
	}
	known := map[string]consent.Match{
		"source-0@example.invalid": {Matched: true, Sub: uyeSub, Member: true},
		"source-1@example.invalid": {Matched: true, Sub: uyeSub, Member: true},
		"source-2@example.invalid": {Matched: true, Sub: izinsizSub},
		"source-4@example.invalid": {Matched: true, Sub: izinliSub},
		"source-5@example.invalid": {Matched: true, Refused: consent.ReasonAmbiguous},
		"source-6@example.invalid": {Matched: true, Sub: kapaliSub, Refused: consent.ReasonInactive},
	}
	matched := map[string]consent.Match{}
	for _, address := range addresses {
		matched[address] = known[address]
	}
	return matched, nil
}

func (c *respondentsOfCore) calls() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.asked
}

func formInboxWorld(t *testing.T, core *respondentsOfCore, on bool) *approvalWorld {
	t.Helper()
	return newFormSourceWorldWith(t, on, purposesOn(), mailer.WithConsentGate(mailer.ConsentGate{Promotional: true, Core: core}))
}

func (w *approvalWorld) sourceInboxSend(id uuid.UUID, purpose map[string]any, channels ...string) map[string]any {
	return toInbox(with(sourceSend(w, id), purpose), channels...)
}

func (w *approvalWorld) inboxCounts(task uuid.UUID) (counts mailer.InboxCounts) {
	w.t.Helper()
	if err := w.store.Conn.QueryRow(context.Background(), `SELECT inbox_counts FROM mail_tasks WHERE id = $1`, task).Scan(&counts); err != nil {
		w.t.Fatal(err)
	}
	return counts
}

func (w *approvalWorld) rowsOf(query string, args ...any) (n int) {
	w.t.Helper()
	if err := w.store.Conn.QueryRow(context.Background(), query, args...).Scan(&n); err != nil {
		w.t.Fatal(err)
	}
	return n
}

func (w *approvalWorld) refusedWith(who, path string, body any, want int, code string) {
	w.t.Helper()
	var failure apiError
	if status, raw := w.call(who, http.MethodPost, path, body, &failure); status != want || failure.Code != code {
		w.t.Errorf("%s = %d %s, want %d %s", path, status, raw, want, code)
	}
}

const formSourcePath = "/v1/mail_tasks/form-source"

// The item follows the mail: a duyuru's goes to the respondents it may go to, a
// mail about their own application's to each. One item a person, none without an
// account; the mail's rows are what they were, and a retry writes nothing.
func TestAFormSendWritesItemsToRespondentsWithAnAccount(t *testing.T) {
	for name, tc := range map[string]struct {
		purpose map[string]any
		people  []string
		counts  mailer.InboxCounts
	}{
		"duyuru": {duyuruFields, []string{uyeSub, izinliSub},
			mailer.InboxCounts{Written: 2, Skipped: mailer.InboxSkipped{NoAccount: 2, NoConsent: 1, Disabled: 1}}},
		"islem": {islemFields, []string{uyeSub, izinsizSub, izinliSub},
			mailer.InboxCounts{Written: 3, Skipped: mailer.InboxSkipped{NoAccount: 2, Disabled: 1}}},
	} {
		t.Run(name, func(t *testing.T) {
			core := &respondentsOfCore{}
			w := formInboxWorld(t, core, true)
			source := prepareSource(t, w, "source-sender", 7)
			send := w.sourceInboxSend(source.ID, tc.purpose, "email", "inbox")
			var created, again handlers.CreatedMailTask
			if status, raw := w.call("source-sender", http.MethodPost, formSourcePath, send, &created); status != fiber.StatusCreated {
				t.Fatalf("send = %d %s", status, raw)
			}
			if got := inboxPeople(t, w.store, created.ID); !slices.Equal(got, tc.people) {
				t.Errorf("items to %v, want %v", got, tc.people)
			}
			if got := w.inboxCounts(created.ID); got != tc.counts {
				t.Errorf("counts %+v, want %+v", got, tc.counts)
			}
			if n := w.rowsOf(`SELECT count(*) FROM mail_queue WHERE task_id = $1 AND status = 'pending' AND recipient_sub IS NULL`, created.ID); n != 7 {
				t.Errorf("%d rows wait to go, want all 7 as without the inbox", n)
			}

			asked := core.calls()
			if status, raw := w.call("source-sender", http.MethodPost, formSourcePath, send, &again); status != fiber.StatusOK || again.ID != created.ID {
				t.Errorf("the retry = %d %s", status, raw)
			}
			if n := w.rowsOf(`SELECT count(*) FROM inbox_items`); n != len(tc.people) || core.calls() != asked {
				t.Errorf("the retry left %d items and asked core %d times", n, core.calls()-asked)
			}
			w.refusedWith("source-sender", formSourcePath, with(sourceSend(w, source.ID), tc.purpose), fiber.StatusConflict, "form_source.consumed")
		})
	}
}

// Core not answering sends nothing and leaves the source to try again; the mail
// alone does not wait for it.
func TestAFormSendWithInboxNeedsCoresAnswer(t *testing.T) {
	core := &respondentsOfCore{down: true}
	w := formInboxWorld(t, core, true)
	source := prepareSource(t, w, "source-sender", 2)
	w.refusedWith("source-sender", formSourcePath, w.sourceInboxSend(source.ID, duyuruFields, "email", "inbox"),
		fiber.StatusServiceUnavailable, "send.inbox_accounts_unavailable")
	if n := w.rowsOf(`SELECT count(*) FROM mail_tasks`) + w.rowsOf(`SELECT count(*) FROM inbox_items`); n != 0 {
		t.Errorf("%d sends and items are left", n)
	}
	if status, raw := w.call("source-sender", http.MethodPost, formSourcePath, with(sourceSend(w, source.ID), duyuruFields), nil); status != fiber.StatusCreated {
		t.Errorf("the mail alone = %d %s", status, raw)
	}
}

func TestAFormSendToTheInboxAlone(t *testing.T) {
	w := formInboxWorld(t, &respondentsOfCore{}, true)
	source := prepareSource(t, w, "source-sender", 7)
	send := with(w.sourceInboxSend(source.ID, duyuruFields, "inbox"), map[string]any{"body_variables": map[string]any{}})
	var created handlers.CreatedMailTask
	if status, raw := w.call("source-sender", http.MethodPost, formSourcePath, send, &created); status != fiber.StatusCreated {
		t.Fatalf("send = %d %s", status, raw)
	}
	if items, rows := len(inboxPeople(t, w.store, created.ID)), w.rowsOf(`SELECT count(*) FROM mail_queue WHERE task_id = $1`, created.ID); items != 2 || rows != 0 {
		t.Errorf("%d items and %d mails, want 2 and none", items, rows)
	}

	nobody := sourceRequest("source-sender", 1)
	nobody.Recipients[0].Email = "hesapsiz@example.invalid"
	if status, raw := w.call("yusuf", http.MethodPost, "/v1/form_mail_sources", nobody, &source); status != fiber.StatusCreated {
		t.Fatalf("prepare = %d %s", status, raw)
	}
	w.refusedWith("source-sender", formSourcePath, w.sourceInboxSend(source.ID, duyuruFields, "inbox"), fiber.StatusUnprocessableEntity, "send.inbox_no_recipients")
	if n := w.rowsOf(`SELECT count(*) FROM mail_tasks`); n != 1 {
		t.Errorf("%d sends, want the first alone", n)
	}
}

func TestAFormSendsInboxIsRefused(t *testing.T) {
	core := &respondentsOfCore{}
	w := formInboxWorld(t, core, true)
	source := prepareSource(t, w, "source-sender", 2)
	promotional := with(duyuruFields, map[string]any{"commercial_content_absent": false})
	w.refusedWith("source-sender", formSourcePath, w.sourceInboxSend(source.ID, promotional, "email", "inbox"), fiber.StatusBadRequest, "send.inbox_promotional")
	w = formInboxWorld(t, core, false)
	source = prepareSource(t, w, "source-sender", 2)
	w.refusedWith("source-sender", formSourcePath, w.sourceInboxSend(source.ID, duyuruFields, "email", "inbox"), fiber.StatusBadRequest, "send.inbox_not_enabled")
	w.refusedWith("source-single-sender", "/v1/mail_approvals", w.sourceInboxSend(source.ID, duyuruFields, "email", "inbox"), fiber.StatusBadRequest, "send.inbox_not_enabled")
	if core.calls() != 0 {
		t.Errorf("core was asked %d times about refused sends", core.calls())
	}
}

// A request to a form's respondents writes its items when it is approved, by
// what core says then; the approver sees how many may get one, and may put the
// inbox in or take it out.
func TestAnApprovedFormRequestWritesItsInboxItems(t *testing.T) {
	core := &respondentsOfCore{}
	w := formInboxWorld(t, core, true)
	source := prepareSource(t, w, "source-single-sender", 7)
	var request approvalAnswer
	if status, raw := w.call("source-single-sender", http.MethodPost, "/v1/mail_approvals", w.sourceInboxSend(source.ID, duyuruFields, "email", "inbox"), &request); status != fiber.StatusCreated {
		t.Fatalf("submit = %d %s", status, raw)
	}
	var seen channelAnswer
	if status, raw := w.call("fatih", http.MethodGet, "/v1/mail_approvals/"+request.ID.String(), nil, &seen); status != fiber.StatusOK {
		t.Fatalf("read = %d %s", status, raw)
	}
	if !slices.Equal(seen.Channels, []string{"email", "inbox"}) || seen.Inbox == nil || seen.ChannelCounts.Email == nil || *seen.ChannelCounts.Email != 7 ||
		seen.ChannelCounts.Inbox == nil || *seen.ChannelCounts.Inbox != 4 {
		t.Errorf("the approver reads %+v", seen)
	}
	for range 2 {
		if status, approved, failure := w.act("fatih", request.ID, "approve", nil); status != fiber.StatusOK || approved.State != "approved" {
			t.Fatalf("approve = %d %+v", status, failure)
		} else if got := inboxPeople(t, w.store, approved.send()); !slices.Equal(got, []string{uyeSub, izinliSub}) {
			t.Errorf("items to %v", got)
		}
	}
	if n := w.rowsOf(`SELECT count(*) FROM inbox_items`); n != 2 {
		t.Errorf("%d items, want 2", n)
	}

	source = prepareSource(t, w, "source-single-sender", 7)
	mailOnly := with(sourceSend(w, source.ID), duyuruFields)
	if status, raw := w.call("source-single-sender", http.MethodPost, "/v1/mail_approvals", mailOnly, &request); status != fiber.StatusCreated {
		t.Fatalf("submit = %d %s", status, raw)
	}
	put := map[string]any{"channels": []string{"email", "inbox"}, "inbox": map[string]any{"title": "Buluşma cumaya"}}
	if status, approved, failure := w.act("fatih", request.ID, "approve", put); status != fiber.StatusOK {
		t.Fatalf("approve with the inbox put in = %d %+v", status, failure)
	} else if got := inboxPeople(t, w.store, approved.send()); len(got) != 2 {
		t.Errorf("items to %v", got)
	}
}

// Whoever left the announcements by mail gets no item either: at the address
// their consent mails, or at each address they answered with. One address left
// of two leaves the mail, and the item, to the other.
func TestAFormSendWritesNoItemToWhoLeftTheAnnouncements(t *testing.T) {
	w := formInboxWorld(t, &respondentsOfCore{}, true)
	for _, left := range []string{"izinli@example.invalid", "source-0@example.invalid"} {
		if _, err := w.store.Conn.Exec(context.Background(), `INSERT INTO mail_unsubscribes (address, stream, source) VALUES ($1, 'duyuru', 'link')`, left); err != nil {
			t.Fatal(err)
		}
	}
	source := prepareSource(t, w, "source-sender", 7)
	var created handlers.CreatedMailTask
	if status, raw := w.call("source-sender", http.MethodPost, formSourcePath, w.sourceInboxSend(source.ID, duyuruFields, "email", "inbox"), &created); status != fiber.StatusCreated {
		t.Fatalf("send = %d %s", status, raw)
	}
	if got := inboxPeople(t, w.store, created.ID); !slices.Equal(got, []string{uyeSub}) {
		t.Errorf("items to %v, want the member alone, at the address still in", got)
	}
	if got := w.inboxCounts(created.ID).Skipped; got.Preference != 1 || got.NoConsent != 1 {
		t.Errorf("skipped %+v, want one who left and one without a consent", got)
	}
}
