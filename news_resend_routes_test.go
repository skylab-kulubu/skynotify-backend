package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/skynotify-backend/internal/database"
	"github.com/skylab-kulubu/skynotify-backend/internal/handlers"
	"github.com/skylab-kulubu/skynotify-backend/internal/mailer"
	"github.com/skylab-kulubu/skynotify-backend/internal/news"
)

// POST /v1/news_sends/{id}/resend-missing: a finished News send goes to who
// never got the record, and to nobody twice. The dispatcher does not run; a
// row's outcome is written as the dispatcher would write it.

const (
	resendAyse   = "1a000000-0000-4000-8000-000000000001"
	resendMehmet = "1a000000-0000-4000-8000-000000000002"
	resendZeynep = "1a000000-0000-4000-8000-000000000003"
)

func newMember(n string) news.Person {
	return member("1a000000-0000-4000-8000-0000000000"+n, "yeni"+n+"@example.org", "SKY LAB üyesi olduğun için", "club:duyuru")
}

func (w *newsWorld) resend(token string, id uuid.UUID) newsSent {
	w.t.Helper()
	return w.postTo("/v1/news_sends/"+id.String()+"/resend-missing", token, nil)
}

func (w *newsWorld) exec(query string, args ...any) {
	w.t.Helper()
	if _, err := w.store.Conn.Exec(context.Background(), query, args...); err != nil {
		w.t.Fatal(err)
	}
}

// audience changes who core answers for an audience.
func (w *newsWorld) audience(key string, change func(people []news.Person) []news.Person) {
	w.audiences.mu.Lock()
	defer w.audiences.mu.Unlock()
	answer := w.audiences.answers[key]
	answer.People = change(append([]news.Person(nil), answer.People...))
	answer.Counts.Total = len(answer.People)
	w.audiences.answers[key] = answer
}

func (w *newsWorld) joins(people ...news.Person) {
	w.audience("members", func(had []news.Person) []news.Person { return append(had, people...) })
}

// finish writes every row of the send still to go out sent.
func (w *newsWorld) finish(id uuid.UUID) {
	w.t.Helper()
	w.exec(`UPDATE mail_queue SET status = 'sent', sent_at = now() WHERE task_id = $1 AND status IN ('pending', 'processing')`, id)
}

// fails writes one row of the send failed.
func (w *newsWorld) fails(id uuid.UUID, email, reason, class string) {
	w.t.Helper()
	w.exec(`UPDATE mail_queue SET status = 'failed', error = $3, failure_class = $4, attempts = 5 WHERE task_id = $1 AND recipient_email = $2`, id, email, reason, class)
}

func (w *newsWorld) cancels(id uuid.UUID) {
	w.t.Helper()
	ctx := context.Background()
	if _, err := w.store.CancelMailTask(ctx, database.CancelMailTaskParams{ID: id, CancelledBy: yk}); err != nil {
		w.t.Fatal(err)
	}
	if _, err := w.store.CancelPendingRows(ctx, &id); err != nil {
		w.t.Fatal(err)
	}
}

// rowsThatMayReach counts the record's rows that went, may have gone, will go
// or can still be put back to go to a person, by address in any case.
func (w *newsWorld) rowsThatMayReach(email string) int {
	w.t.Helper()
	return w.count(`
		SELECT count(*) FROM mail_queue q JOIN mail_tasks t ON t.id = q.task_id
		WHERE t.source_ref = 'news:kayitlar' AND lower(q.recipient_email) = lower($1)
		  AND (q.status <> 'failed' OR q.failure_class = 'uncertain' OR (q.failure_class = 'transient' AND q.source_ref IS NOT NULL))`, email)
}

func (w *newsWorld) nobodyTwice() {
	w.t.Helper()
	if n := w.count(`
		SELECT count(*) FROM (
		    SELECT 1 FROM mail_queue q JOIN mail_tasks t ON t.id = q.task_id
		    WHERE t.source_ref IS NOT NULL
		      AND (q.status <> 'failed' OR q.failure_class = 'uncertain' OR (q.failure_class = 'transient' AND q.source_ref IS NOT NULL))
		    GROUP BY t.source_ref, COALESCE(q.recipient_sub::text, lower(q.recipient_email)) HAVING count(*) > 1) twice`); n != 0 {
		w.t.Fatalf("%d people get the record twice", n)
	}
}

// sent is a first send to every Member: Ayşe, Mehmet and Zeynep.
func (w *newsWorld) sent(token string) handlers.NewsSendResult {
	w.t.Helper()
	s := w.post(token, newsSend("kayitlar", "members"))
	if s.status != fiber.StatusCreated || s.result.Queued != 3 {
		w.t.Fatalf("first send: %d %s", s.status, s.raw)
	}
	return s.result
}

func resendWorld(t *testing.T) (*newsWorld, string) {
	t.Helper()
	w := newNewsWorld(t, true)
	w.seedTemplate()
	return w, bearer(t, yk, false, announcerRoles...)
}

// Who joined since gets the first send's own mail, whatever the record is
// now and with the CMS down; who got it does not. The extra send names the
// one it completes, a second one waits for it, and one of an extra send
// completes the first.
func TestResendMissingGoesToWhoJoinedSince(t *testing.T) {
	w, token := resendWorld(t)
	body := newsSend("kayitlar", "members")
	body["subject"] = "Kendi konum"
	s := w.post(token, body)
	if s.status != fiber.StatusCreated || s.result.Queued != 3 {
		t.Fatalf("first send: %d %s", s.status, s.raw)
	}
	first := s.result
	w.finish(first.ID)
	w.cms.mu.Lock()
	edited := w.cms.records["kayitlar"]
	edited.Version, edited.Title, edited.Body = 4, "Kayıtlar uzatıldı", "<p>Yeni gövde</p>"
	w.cms.records["kayitlar"] = edited
	w.cms.down = true
	asked := w.cms.asked
	w.cms.mu.Unlock()
	w.joins(newMember("51"))

	extra := w.resend(token, first.ID)
	if extra.status != fiber.StatusCreated || extra.result.Queued != 1 || extra.result.Failed != 0 || extra.result.Counts.AlreadyReceived != 3 {
		t.Fatalf("resend: %d %s", extra.status, extra.raw)
	}
	if extra.result.Source != first.Source || extra.result.Counts.ResendOf == nil || *extra.result.Counts.ResendOf != first.ID {
		t.Fatalf("resend result = %+v, want the first send's source and id", extra.result)
	}
	if extra.result.Category == nil || first.Category == nil || *extra.result.Category != *first.Category {
		t.Fatalf("category = %v, want the first send's", extra.result.Category)
	}
	if w.cms.asked != asked {
		t.Fatal("the CMS was asked: the extra send is made of the first one's content")
	}
	if n := w.count(`SELECT count(*) FROM mail_queue WHERE task_id = $1 AND recipient_email = 'yeni51@example.org' AND status = 'pending'
		AND source_ref = 'news:kayitlar' AND subject = 'Kendi konum' AND body_html LIKE '%<s>gelme</s>%' AND body LIKE 'Kayıtlar açıldı %'
		AND list_unsubscribe_url LIKE '%?t=51'`, extra.result.ID); n != 1 {
		t.Fatal("the new member's mail is not the first send's, with their own link")
	}
	if n := w.count(`
		SELECT count(*) FROM mail_tasks e JOIN mail_tasks f ON f.id = $2
		WHERE e.id = $1 AND e.source_audience = 'members#ek-1' AND e.source_version = 3 AND e.source_snapshot = f.source_snapshot
		  AND e.body_variables = f.body_variables AND e.source_counts ->> 'resend_of' = f.id::text AND e.commercial_content_absent`,
		extra.result.ID, first.ID); n != 1 {
		t.Fatal("the extra send does not keep the first one's record")
	}

	if again := w.resend(token, first.ID); again.status != fiber.StatusConflict || again.error.Code != "news_send.resend_open" || again.error.Params["task_id"] != extra.result.ID.String() {
		t.Fatalf("while the extra send goes out: %d %s", again.status, again.raw)
	}
	if again := w.resend(token, extra.result.ID); again.status != fiber.StatusConflict || again.error.Code != "news_send.still_sending" {
		t.Fatalf("the extra send itself: %d %s", again.status, again.raw)
	}
	w.finish(extra.result.ID)
	if nobody := w.resend(token, first.ID); nobody.status != fiber.StatusUnprocessableEntity || nobody.error.Code != "news_send.no_recipients" {
		t.Fatalf("nobody missing: %d %s", nobody.status, nobody.raw)
	}

	w.joins(newMember("52"))
	second := w.resend(token, extra.result.ID)
	if second.status != fiber.StatusCreated || second.result.Queued != 1 || second.result.Counts.ResendOf == nil || *second.result.Counts.ResendOf != first.ID {
		t.Fatalf("resend of the extra send: %d %s", second.status, second.raw)
	}
	if n := w.count(`SELECT count(*) FROM mail_tasks WHERE id = $1 AND source_audience = 'members#ek-2'`, second.result.ID); n != 1 {
		t.Fatal("the second extra send is not #ek-2")
	}
	w.nobodyTwice()

	// The record to the same audience again is still the first send's 409.
	w.cms.mu.Lock()
	w.cms.down = false
	w.cms.mu.Unlock()
	if s := w.post(token, newsSend("kayitlar", "members")); s.status != fiber.StatusConflict || s.error.Code != "news_send.already_sent" || s.error.Params["task_id"] != first.ID.String() {
		t.Fatalf("the audience again: %d %s", s.status, s.raw)
	}
}

// A teams send's missing are asked for with the same teams, and the extra
// send keeps its category.
func TestResendMissingAsksForTheSameTeams(t *testing.T) {
	w, token := resendWorld(t)
	first := w.post(token, newsSend("kayitlar", "teams", "/UYELER/ARGE/WEBLAB"))
	if first.status != fiber.StatusCreated {
		t.Fatalf("team send: %d %s", first.status, first.raw)
	}
	w.finish(first.result.ID)
	w.audience("teams:/UYELER/ARGE/WEBLAB", func(people []news.Person) []news.Person { return append(people, newMember("51")) })
	extra := w.resend(token, first.result.ID)
	if extra.status != fiber.StatusCreated || extra.result.Queued != 1 || extra.result.Category == nil || *extra.result.Category != "team:"+webTeam+":duyuru" {
		t.Fatalf("resend: %d %s", extra.status, extra.raw)
	}
	asked := w.audiences.asked[len(w.audiences.asked)-1]
	if asked.Type != "teams" || len(asked.Teams) != 1 || asked.Teams[0] != "/UYELER/ARGE/WEBLAB" || asked.NewsKind != "duyuru" || asked.Visibility != "herkes" {
		t.Fatalf("core asked %+v", asked)
	}
}

// While any mail of the send is still to go out nothing is resent: queued,
// being sent, or finishing after its cancel; and not when a retry of its
// failures starts while core is being asked.
func TestResendMissingWaitsForTheSendToFinish(t *testing.T) {
	w, token := resendWorld(t)
	first := w.sent(token)
	w.joins(newMember("51"))
	stillSending := func(when string) {
		t.Helper()
		s := w.resend(token, first.ID)
		if s.status != fiber.StatusConflict || s.error.Code != "news_send.still_sending" || s.error.Params["task_id"] != first.ID.String() {
			t.Fatalf("%s: %d %s", when, s.status, s.raw)
		}
	}
	asked := len(w.audiences.asked)
	stillSending("queued")
	w.exec(`UPDATE mail_queue SET status = 'sent', sent_at = now() WHERE task_id = $1 AND recipient_email <> 'zeynep@example.org'`, first.ID)
	w.exec(`UPDATE mail_queue SET status = 'processing', claimed_at = now(), claimed_by = 'replika-1' WHERE task_id = $1 AND status = 'pending'`, first.ID)
	stillSending("being sent")
	w.cancels(first.ID)
	stillSending("finishing after a cancel")
	if len(w.audiences.asked) != asked {
		t.Fatal("core was asked for a send that was refused")
	}

	w.finish(first.ID)
	w.audiences.during = func() {
		w.exec(`UPDATE mail_queue SET status = 'pending' WHERE task_id = $1 AND recipient_email = 'zeynep@example.org'`, first.ID)
	}
	stillSending("retried while core was asked")
	if n := w.count(`SELECT count(*) FROM mail_tasks`); n != 1 {
		t.Fatalf("a refused resend wrote %d sends", n-1)
	}
}

// Requests that race: six extra sends at once are one, and one racing a new
// send of the record to a team of the same new people reaches each of them
// once.
func TestResendMissingIsOnceUnderConcurrentRequests(t *testing.T) {
	w, token := resendWorld(t)
	first := w.sent(token)
	w.finish(first.ID)
	w.joins(newMember("51"), newMember("52"))

	answers := make([]newsSent, 6)
	var wait sync.WaitGroup
	for i := range answers {
		wait.Add(1)
		go func() {
			defer wait.Done()
			answers[i] = w.resend(token, first.ID)
		}()
	}
	wait.Wait()
	var made uuid.UUID
	created := 0
	for _, s := range answers {
		if s.status == fiber.StatusCreated {
			created++
			made = s.result.ID
		}
	}
	for _, s := range answers {
		if s.status != fiber.StatusCreated && (s.status != fiber.StatusConflict || s.error.Code != "news_send.resend_open" || s.error.Params["task_id"] != made.String()) {
			t.Errorf("a losing request: %d %s", s.status, s.raw)
		}
	}
	if created != 1 {
		t.Fatalf("%d extra sends made, want 1", created)
	}
	if n := w.count(`SELECT count(*) FROM mail_queue WHERE recipient_email LIKE 'yeni%'`); n != 2 {
		t.Fatalf("rows to the two new members = %d, want 2", n)
	}
	w.finish(made)

	newPeople := []news.Person{newMember("61"), newMember("62"), newMember("63")}
	w.joins(newPeople...)
	w.audience("teams:/UYELER/ARGE/YENI", func([]news.Person) []news.Person { return newPeople })
	var both sync.WaitGroup
	both.Add(2)
	go func() { defer both.Done(); w.resend(token, first.ID) }()
	go func() {
		defer both.Done()
		w.post(token, newsSend("kayitlar", "teams", "/UYELER/ARGE/YENI"))
	}()
	both.Wait()
	for _, p := range newPeople {
		if n := w.count(`SELECT count(*) FROM mail_queue WHERE recipient_email = $1`, p.Email); n != 1 {
			t.Errorf("%s has %d rows, want 1", p.Email, n)
		}
	}
	w.nobodyTwice()
}

// A mail that may have gone out (uncertain) is one its recipient got; one
// whose attempts ran out is retried on the first send, never by an extra
// one, so a retry after the extra send mails nobody twice.
func TestResendMissingLeavesUncertainAndFailedRecipientsToTheFirstSend(t *testing.T) {
	w, token := resendWorld(t)
	first := w.sent(token)
	w.fails(first.ID, "mehmet@example.org", "uncertain: lease_expired", "uncertain")
	w.fails(first.ID, "zeynep@example.org", "smtp_deferred: 421 4.3.2", "transient")
	w.finish(first.ID)
	w.joins(newMember("51"))

	extra := w.resend(token, first.ID)
	if extra.status != fiber.StatusCreated || extra.result.Queued != 1 || extra.result.Counts.AlreadyReceived != 3 {
		t.Fatalf("resend: %d %s", extra.status, extra.raw)
	}
	if n := w.count(`SELECT count(*) FROM mail_queue WHERE task_id = $1 AND recipient_email <> 'yeni51@example.org'`, extra.result.ID); n != 0 {
		t.Fatalf("the extra send wrote %d rows to people of the first", n)
	}

	overseer := bearer(t, yk, false, append([]string{"skynotify:mails:approve"}, announcerRoles...)...)
	retried := w.postTo("/v1/mail_tasks/"+first.ID.String()+"/retry-failed", overseer, map[string]any{"include_uncertain": true})
	if retried.status != fiber.StatusOK {
		t.Fatalf("retry after the extra send: %d %s", retried.status, retried.raw)
	}
	for _, email := range []string{"mehmet@example.org", "zeynep@example.org"} {
		if n := w.count(`SELECT count(*) FROM mail_queue WHERE recipient_email = $1`, email); n != 1 {
			t.Errorf("%s has %d rows, want the first send's one", email, n)
		}
	}
	w.nobodyTwice()
}

// A send cancelled after its uncertain recipients were put back: their first
// mail may have gone out, so they keep their place among who got the record, as
// do those whose attempt got no answer; one put back after a failure that sent
// nothing does not.
func TestResendMissingAfterACancelOfRetriedRecipients(t *testing.T) {
	w, token := resendWorld(t)
	w.joins(newMember("51"), newMember("52"), newMember("53"), newMember("54"), newMember("55"))
	s := w.post(token, newsSend("kayitlar", "members"))
	if s.status != fiber.StatusCreated || s.result.Queued != 8 {
		t.Fatalf("first send: %d %s", s.status, s.raw)
	}
	first := s.result
	noAnswer := mailer.SendFailedPrefix + " graph: context deadline exceeded"
	w.fails(first.ID, "yeni53@example.org", noAnswer, "transient")
	w.fails(first.ID, "yeni54@example.org", noAnswer, "transient")
	w.fails(first.ID, "yeni55@example.org", "smtp_deferred: 421 4.3.2", "transient")
	w.fails(first.ID, "mehmet@example.org", "uncertain: lease_expired", "uncertain")
	w.fails(first.ID, "zeynep@example.org", "smtp_deferred: 421 4.3.2", "transient")
	w.fails(first.ID, "yeni51@example.org", "uncertain: lease_expired", "uncertain")
	w.fails(first.ID, "yeni52@example.org", "smtp_deferred: 421 4.3.2", "transient")
	w.finish(first.ID)
	overseer := bearer(t, yk, false, append([]string{"skynotify:mails:approve"}, announcerRoles...)...)
	retry := func() {
		t.Helper()
		if s := w.postTo("/v1/mail_tasks/"+first.ID.String()+"/retry-failed", overseer, map[string]any{"include_uncertain": true}); s.status != fiber.StatusOK {
			t.Fatalf("retry: %d %s", s.status, s.raw)
		}
	}
	retry()
	// yeni51's second round fails for now and is put back again: its last
	// failure alone no longer says that the first mail may have gone out.
	w.fails(first.ID, "yeni51@example.org", "smtp_deferred: 421 4.3.2", "transient")
	retry()
	// yeni55's automatic attempt got no answer and waits for the next one.
	w.exec(`UPDATE mail_queue SET error = $2, attempts = 1 WHERE task_id = $1 AND recipient_email = 'yeni55@example.org'`, first.ID, noAnswer)
	// The take holds three rows as the send is cancelled; the rest are pending.
	w.exec(`UPDATE mail_queue SET status = 'processing', claimed_at = now(), claimed_by = 'replika-1'
		WHERE task_id = $1 AND recipient_email IN ('mehmet@example.org', 'yeni52@example.org', 'yeni54@example.org')`, first.ID)
	w.cancels(first.ID)
	rows, err := w.store.Conn.Query(context.Background(), `SELECT id FROM mail_queue WHERE task_id = $1 AND status = 'processing'`, first.ID)
	if err != nil {
		t.Fatal(err)
	}
	var held []uuid.UUID
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		held = append(held, id)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if n, err := w.store.CancelClaimedRows(context.Background(), database.CancelClaimedRowsParams{Ids: held, ClaimedBy: "replika-1"}); err != nil || n != 3 {
		t.Fatalf("cancel the rows held: %d, %v", n, err)
	}

	extra := w.resend(token, first.ID)
	if extra.status != fiber.StatusCreated || extra.result.Queued != 2 || extra.result.Counts.AlreadyReceived != 6 {
		t.Fatalf("resend: %d %s", extra.status, extra.raw)
	}
	for email, want := range map[string]int{"ayse@example.org": 0, "mehmet@example.org": 0, "yeni51@example.org": 0,
		"yeni53@example.org": 0, "yeni54@example.org": 0, "yeni55@example.org": 0, "zeynep@example.org": 1, "yeni52@example.org": 1} {
		if n := w.count(`SELECT count(*) FROM mail_queue WHERE task_id = $1 AND recipient_email = $2`, extra.result.ID, email); n != want {
			t.Errorf("%s has %d rows in the extra send, want %d", email, n, want)
		}
	}
}

// Who left since is not mailed: turned the category off at core, left
// SkyNotify's duyuru stream, or is suppressed. An address no longer
// suppressed gets the mail it missed.
func TestResendMissingObeysUnsubscribesAndSuppressions(t *testing.T) {
	w, token := resendWorld(t)
	w.exec(`INSERT INTO mail_suppressions (address, source, reason_code) VALUES ('mehmet@example.org', 'smtp', '550 5.1.1')`)
	s := w.post(token, newsSend("kayitlar", "members"))
	if s.status != fiber.StatusCreated || s.result.Queued != 2 || s.result.Failed != 1 {
		t.Fatalf("first send: %d %s", s.status, s.raw)
	}
	first := s.result
	w.finish(first.ID)

	left, bounced := newMember("51"), newMember("52")
	w.joins(left, bounced)
	w.exec(`INSERT INTO mail_unsubscribes (address, stream, source) VALUES ('yeni51@example.org', 'duyuru', 'link')`)
	w.exec(`INSERT INTO mail_suppressions (address, source, reason_code) VALUES ('yeni52@example.org', 'smtp', '550 5.1.1')`)
	w.exec(`DELETE FROM mail_suppressions WHERE address = 'mehmet@example.org'`)
	// core leaves who turned the category off out of its answer.
	w.audiences.mu.Lock()
	answer := w.audiences.answers["members"]
	answer.Skipped.OptedOut = 4
	w.audiences.answers["members"] = answer
	w.audiences.mu.Unlock()

	extra := w.resend(token, first.ID)
	if extra.status != fiber.StatusCreated || extra.result.Queued != 1 || extra.result.Failed != 2 || extra.result.Counts.AlreadyReceived != 2 || extra.result.Counts.Skipped.OptedOut != 4 {
		t.Fatalf("resend: %d %s", extra.status, extra.raw)
	}
	if n := w.rowsThatMayReach("mehmet@example.org"); n != 1 {
		t.Errorf("Mehmet, suppressed then: %d rows that may reach him, want 1", n)
	}
	for _, email := range []string{left.Email, bounced.Email} {
		if n := w.count(`SELECT count(*) FROM mail_queue WHERE recipient_email = $1 AND status = 'failed' AND error LIKE 'suppressed:%' AND source_ref IS NULL`, email); n != 1 {
			t.Errorf("%s: %d rows written failed, want 1", email, n)
		}
	}
	// Asked again, they are again not mailed, and no empty extra send is left.
	w.finish(extra.result.ID)
	sends := w.count(`SELECT count(*) FROM mail_tasks`)
	for range 2 {
		again := w.resend(token, first.ID)
		if again.status != fiber.StatusUnprocessableEntity || again.error.Code != "news_send.no_recipients" || again.error.Params["failed"] != float64(2) {
			t.Fatalf("again: %d %s", again.status, again.raw)
		}
	}
	if n := w.count(`SELECT count(*) FROM mail_tasks`); n != sends {
		t.Fatalf("extra sends to nobody wrote %d sends", n-sends)
	}
	for _, email := range []string{left.Email, bounced.Email} {
		if n := w.rowsThatMayReach(email); n != 0 {
			t.Errorf("%s: %d rows that may reach them, want none", email, n)
		}
	}
	w.nobodyTwice()
}

// The same person at another address, or the same address in another case,
// got the record already; one whose old address refused it for good did not.
func TestResendMissingKnowsThePersonBehindAChangedAddress(t *testing.T) {
	w, token := resendWorld(t)
	first := w.sent(token)
	w.fails(first.ID, "mehmet@example.org", "550 5.1.1 no such user", "permanent")
	w.finish(first.ID)
	w.audience("members", func(people []news.Person) []news.Person {
		for i := range people {
			switch people[i].UserID {
			case resendAyse:
				people[i].Email = "ayse.yeni@example.org"
			case resendMehmet:
				people[i].Email = "mehmet.yeni@example.org"
			case resendZeynep:
				people[i].Email = "Zeynep@Example.org"
			}
		}
		return people
	})
	extra := w.resend(token, first.ID)
	if extra.status != fiber.StatusCreated || extra.result.Queued != 1 || extra.result.Counts.AlreadyReceived != 2 {
		t.Fatalf("resend: %d %s", extra.status, extra.raw)
	}
	if n := w.count(`SELECT count(*) FROM mail_queue WHERE task_id = $1 AND recipient_email = 'mehmet.yeni@example.org'`, extra.result.ID); n != 1 {
		t.Fatal("the extra send did not go to Mehmet's new address")
	}
	w.nobodyTwice()
}

// Who a cancelled send, or one past its retry window, failed for a while is
// missing the record: no retry puts them back, so an extra send reaches them,
// once. An uncertain failure never is.
func TestResendMissingReachesFailuresNoRetryTakesBack(t *testing.T) {
	for name, over := range map[string]func(w *newsWorld, id uuid.UUID){
		"cancelled": func(w *newsWorld, id uuid.UUID) { w.cancels(id) },
		"retry window passed": func(w *newsWorld, id uuid.UUID) {
			w.exec(`UPDATE mail_tasks SET created_at = now() - interval '7 days 1 minute' WHERE id = $1`, id)
		},
	} {
		t.Run(name, func(t *testing.T) {
			w, token := resendWorld(t)
			w.joins(newMember("51"), newMember("52"), newMember("53"))
			s := w.post(token, newsSend("kayitlar", "members"))
			if s.status != fiber.StatusCreated || s.result.Queued != 6 {
				t.Fatalf("first send: %d %s", s.status, s.raw)
			}
			first := s.result
			w.fails(first.ID, "mehmet@example.org", "uncertain: lease_expired", "uncertain")
			w.fails(first.ID, "zeynep@example.org", "smtp_deferred: 421 4.3.2", "transient")
			// Put back once after an uncertain failure, then failed for a while.
			w.fails(first.ID, "yeni51@example.org", "smtp_deferred: 421 4.3.2", "transient")
			w.exec(`UPDATE mail_queue SET manual_retries = 1, last_failure = 'uncertain: lease_expired' WHERE task_id = $1 AND recipient_email = 'yeni51@example.org'`, first.ID)
			// Graph's answer never came, the last time or the time before: it
			// may have taken the mail.
			w.fails(first.ID, "yeni52@example.org", mailer.SendFailedPrefix+" graph: context deadline exceeded", "transient")
			w.fails(first.ID, "yeni53@example.org", "smtp_deferred: 421 4.3.2", "transient")
			w.exec(`UPDATE mail_queue SET manual_retries = 1, last_failure = $2 WHERE task_id = $1 AND recipient_email = 'yeni53@example.org'`, first.ID, mailer.SendFailedPrefix+" graph: EOF")
			w.finish(first.ID)
			if nobody := w.resend(token, first.ID); nobody.status != fiber.StatusUnprocessableEntity {
				t.Fatalf("while they can be retried: %d %s", nobody.status, nobody.raw)
			}
			over(w, first.ID)

			extra := w.resend(token, first.ID)
			if extra.status != fiber.StatusCreated || extra.result.Queued != 1 || extra.result.Counts.AlreadyReceived != 5 {
				t.Fatalf("resend: %d %s", extra.status, extra.raw)
			}
			if n := w.count(`SELECT count(*) FROM mail_queue WHERE task_id = $1 AND recipient_email = 'zeynep@example.org' AND status = 'pending'`, extra.result.ID); n != 1 {
				t.Fatal("the extra send did not go to Zeynep")
			}

			// No retry of the first send puts her row back, not even one whose
			// checks were made just before the window closed.
			overseer := bearer(t, yk, false, append([]string{"skynotify:mails:approve"}, announcerRoles...)...)
			if s := w.postTo("/v1/mail_tasks/"+first.ID.String()+"/retry-failed", overseer, map[string]any{"include_uncertain": true}); s.status != fiber.StatusConflict {
				t.Fatalf("retry of the first send: %d %s", s.status, s.raw)
			}
			if _, err := w.store.RequeueFailedRows(context.Background(), database.RequeueFailedRowsParams{TaskID: first.ID, MaxManualRetries: 3}); err != nil {
				t.Fatal(err)
			}
			if n := w.count(`SELECT count(*) FROM mail_queue WHERE task_id = $1 AND recipient_email = 'zeynep@example.org' AND status = 'failed'`, first.ID); n != 1 {
				t.Fatal("a late retry put back a row whose recipient has the extra send")
			}
			// It put back the rows that kept the record, whose people the extra
			// send left out.
			w.finish(first.ID)
			w.finish(extra.result.ID)
			if nobody := w.resend(token, first.ID); nobody.status != fiber.StatusUnprocessableEntity {
				t.Fatalf("asked again: %d %s", nobody.status, nobody.raw)
			}
			w.nobodyTwice()
		})
	}
}

// The mail of an address that came back for good (a hard bounce matched to
// it) never reached the person: at their new address they get it. An
// unmatched or soft bounce says nothing of the kind.
func TestResendMissingReachesTheNewAddressAfterAHardBounce(t *testing.T) {
	w, token := resendWorld(t)
	first := w.sent(token)
	w.finish(first.ID)
	for email, bounce := range map[string][2]any{"mehmet@example.org": {"hard", true}, "ayse@example.org": {"hard", false}, "zeynep@example.org": {"soft", true}} {
		w.exec(`
			INSERT INTO mail_bounces (queue_id, source, kind, action, status, smtp_code, recipient_matched, ndr_id_sha256, received_at)
			SELECT id, 'dsn', $3::text, 'failed', '5.1.10', 550, $4::boolean, encode(sha256(id::text::bytea), 'hex'), now() FROM mail_queue WHERE task_id = $1 AND recipient_email = $2`, first.ID, email, bounce[0], bounce[1])
	}
	w.audience("members", func(people []news.Person) []news.Person {
		for i := range people {
			people[i].Email = "yeni." + people[i].Email
		}
		return people
	})
	extra := w.resend(token, first.ID)
	if extra.status != fiber.StatusCreated || extra.result.Queued != 1 || extra.result.Counts.AlreadyReceived != 2 {
		t.Fatalf("resend: %d %s", extra.status, extra.raw)
	}
	if n := w.count(`SELECT count(*) FROM mail_queue WHERE task_id = $1 AND recipient_email = 'yeni.mehmet@example.org'`, extra.result.ID); n != 1 {
		t.Fatal("the extra send did not go to Mehmet's new address")
	}
}

// A cancelled send's cancelled recipients get an extra send, who got the
// mail does not; the record to the audience again then finds nobody.
func TestResendMissingOfACancelledSend(t *testing.T) {
	w, token := resendWorld(t)
	first := w.sent(token)
	w.exec(`UPDATE mail_queue SET status = 'sent', sent_at = now() WHERE task_id = $1 AND recipient_email = 'ayse@example.org'`, first.ID)
	w.cancels(first.ID)
	extra := w.resend(token, first.ID)
	if extra.status != fiber.StatusCreated || extra.result.Queued != 2 || extra.result.Counts.AlreadyReceived != 1 {
		t.Fatalf("resend: %d %s", extra.status, extra.raw)
	}
	if n := w.count(`SELECT count(*) FROM mail_queue WHERE task_id = $1 AND recipient_email = 'ayse@example.org'`, extra.result.ID); n != 0 {
		t.Fatal("Ayşe gets the record twice")
	}
	if s := w.post(token, newsSend("kayitlar", "members")); s.status != fiber.StatusUnprocessableEntity || s.error.Code != "news_send.no_recipients" {
		t.Fatalf("the audience again: %d %s", s.status, s.raw)
	}
	w.nobodyTwice()
}

// What is refused, and that nothing is written when it is.
func TestResendMissingRefusals(t *testing.T) {
	w, token := resendWorld(t)
	first := w.sent(token)
	w.finish(first.ID)
	w.joins(newMember("51"))
	var other uuid.UUID
	if err := w.store.Conn.QueryRow(context.Background(), `
		INSERT INTO mail_tasks (sent_by, template_id, body_variables) SELECT $1, id, '{}' FROM templates WHERE key = 'club.news' RETURNING id`, yk).Scan(&other); err != nil {
		t.Fatal(err)
	}
	sends := w.count(`SELECT count(*) FROM mail_tasks`)
	refused := func(name string, s newsSent, status int, code string) {
		t.Helper()
		if s.status != status || (code != "" && s.error.Code != code) {
			t.Errorf("%s: %d %s, want %d %s", name, s.status, s.raw, status, code)
		}
	}
	refused("mails:write alone", w.resend(bearer(t, yk, false, "skynotify:access", "skynotify:mails:write"), first.ID), fiber.StatusForbidden, "")
	refused("mails:send alone", w.resend(bearer(t, yk, false, "skynotify:access", handlers.MailsSendRole), first.ID), fiber.StatusForbidden, "")
	refused("a service account", w.resend(bearer(t, yk, true, announcerRoles...), first.ID), fiber.StatusForbidden, "")
	refused("an unknown send", w.resend(token, uuid.New()), fiber.StatusNotFound, "")
	refused("not an id", w.postTo("/v1/news_sends/kayitlar/resend-missing", token, nil), fiber.StatusBadRequest, "")
	refused("not a News send", w.resend(token, other), fiber.StatusConflict, "news_send.not_a_news_send")

	w.audiences.err = errors.New("core did not answer")
	refused("core down", w.resend(token, first.ID), fiber.StatusServiceUnavailable, "news_send.audience_unavailable")
	w.audiences.err = news.ErrTeamUnknown
	refused("a team gone", w.resend(token, first.ID), fiber.StatusBadRequest, "news_send.team_unknown")
	w.audiences.err = nil
	w.exec(`UPDATE templates SET archived_at = now() WHERE key = 'club.news'`)
	refused("no template", w.resend(token, first.ID), fiber.StatusConflict, "news_send.template_missing")
	w.exec(`UPDATE templates SET archived_at = NULL WHERE key = 'club.news'`)
	w.exec(`UPDATE mail_tasks SET body_variables = '{}', content_cleared_at = now() WHERE id = $1`, first.ID)
	refused("its content emptied", w.resend(token, first.ID), fiber.StatusConflict, "news_send.content_cleared")
	if n := w.count(`SELECT count(*) FROM mail_tasks`); n != sends {
		t.Fatalf("a refused resend wrote %d sends", n-sends)
	}

	off := newNewsWorld(t, false)
	refused("off", off.resend(token, first.ID), fiber.StatusServiceUnavailable, "news_send.not_enabled")
}

type newsSource struct {
	ID     uuid.UUID            `json:"id"`
	Source *handlers.SendSource `json:"source"`
}

func (w *newsWorld) get(path, token string, into any) (int, http.Header) {
	w.t.Helper()
	request := httptest.NewRequest(http.MethodGet, path, nil)
	request.Header.Set("Authorization", "Bearer "+token)
	response, err := w.app.Test(request, fiber.TestConfig{Timeout: 30 * time.Second})
	if err != nil {
		w.t.Fatal(err)
	}
	raw, _ := io.ReadAll(response.Body)
	if response.StatusCode == fiber.StatusOK {
		if err := json.Unmarshal(raw, into); err != nil {
			w.t.Fatalf("decode %s: %v", raw, err)
		}
	}
	return response.StatusCode, response.Header
}

// A News send's page shows the version sent and the record's version now,
// and never fails or waits long for the CMS; the list filters by the record
// and never reads the CMS.
func TestANewsSendShowsItsVersionAndTheRecordsVersionNow(t *testing.T) {
	w, token := resendWorld(t)
	first := w.sent(token)
	w.finish(first.ID)
	w.joins(newMember("51"))
	extra := w.resend(token, first.ID)
	if extra.status != fiber.StatusCreated {
		t.Fatalf("resend: %d %s", extra.status, extra.raw)
	}
	w.exec(`INSERT INTO mail_tasks (sent_by, template_id, body_variables) SELECT $1, id, '{}' FROM templates WHERE key = 'club.news'`, yk)
	reader := bearer(t, yk, false, "skynotify:access", "skynotify:mails:read")

	page := func(id uuid.UUID) *handlers.SendSource {
		t.Helper()
		var send newsSource
		if status, _ := w.get("/v1/mail_tasks/"+id.String(), reader, &send); status != fiber.StatusOK || send.Source == nil {
			t.Fatalf("the send's page: %d, source %v", status, send.Source)
		}
		return send.Source
	}
	state := func(s *handlers.SendSource) string {
		if s.CurrentState == nil {
			return ""
		}
		return *s.CurrentState
	}
	set := func(change func()) {
		w.cms.mu.Lock()
		defer w.cms.mu.Unlock()
		change()
	}
	if s := page(first.ID); s.Kind != "news" || s.Ref != "news:kayitlar" || s.Slug != "kayitlar" || s.Version != 3 || s.CurrentVersion == nil || *s.CurrentVersion != 3 || state(s) != "published" ||
		s.AudienceType != "members" || len(s.Teams) != 0 || s.ResendOf != nil {
		t.Fatalf("source = %+v", s)
	}
	set(func() {
		edited := w.cms.records["kayitlar"]
		edited.Version = 4
		w.cms.records["kayitlar"] = edited
	})
	if s := page(extra.result.ID); s.Version != 3 || s.CurrentVersion == nil || *s.CurrentVersion != 4 || s.AudienceType != "members" || s.ResendOf == nil || *s.ResendOf != first.ID {
		t.Fatalf("the extra send's source = %+v", s)
	}
	set(func() { w.cms.down = true })
	if s := page(first.ID); s.Version != 3 || s.CurrentVersion != nil || state(s) != "unavailable" {
		t.Fatalf("CMS down: %+v", s)
	}
	set(func() { w.cms.down, w.cms.hangs = false, true })
	began := time.Now()
	if s := page(first.ID); s.CurrentVersion != nil || state(s) != "unavailable" {
		t.Fatalf("CMS silent: %+v", s)
	}
	if took := time.Since(began); took > 10*time.Second {
		t.Fatalf("the page waited %s for a silent CMS", took)
	}
	set(func() {
		w.cms.hangs = false
		w.cms.records = map[string]news.Record{}
	})
	if s := page(first.ID); s.CurrentVersion != nil || state(s) != "not_published" {
		t.Fatalf("the record gone: %+v", s)
	}

	asked := w.cms.asked
	for _, query := range []string{"source=news:kayitlar", "source=news:kayitlar&_sort=open_rate", "source=news%3Akayitlar&_order=asc"} {
		var sends []newsSource
		status, header := w.get("/v1/mail_tasks?"+query, reader, &sends)
		if status != fiber.StatusOK || len(sends) != 2 || header.Get("X-Total-Count") != "2" {
			t.Fatalf("%s: %d, %d sends, total %s; want the send and its extra one", query, status, len(sends), header.Get("X-Total-Count"))
		}
		for _, send := range sends {
			if send.Source == nil || send.Source.Version != 3 || send.Source.CurrentVersion != nil || send.Source.CurrentState != nil || (send.ID == extra.result.ID) != (send.Source.ResendOf != nil) {
				t.Errorf("%s: %s source = %+v", query, send.ID, send.Source)
			}
		}
	}
	var sends []newsSource
	if status, _ := w.get("/v1/mail_tasks?source=news:yok", reader, &sends); status != fiber.StatusOK || len(sends) != 0 {
		t.Errorf("another record: %d, %d sends", status, len(sends))
	}
	if status, _ := w.get("/v1/mail_tasks", reader, &sends); status != fiber.StatusOK || len(sends) != 3 {
		t.Errorf("every send: %d, %d sends, want 3", status, len(sends))
	}
	for _, send := range sends {
		if send.ID != first.ID && send.ID != extra.result.ID && send.Source != nil {
			t.Errorf("a send of no record has source %+v", send.Source)
		}
	}
	for _, bad := range []string{"kayitlar", "news:", "form:x", "news:" + strings.Repeat("a", 201)} {
		if status, _ := w.get("/v1/mail_tasks?source="+bad, reader, nil); status != fiber.StatusBadRequest {
			t.Errorf("source=%.20s: %d, want 400", bad, status)
		}
	}
	if w.cms.asked != asked {
		t.Fatal("the list read the CMS")
	}
}
