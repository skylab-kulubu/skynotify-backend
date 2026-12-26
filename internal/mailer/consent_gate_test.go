package mailer_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/skynotify-backend/internal/consent"
	"github.com/skylab-kulubu/skynotify-backend/internal/database"
	"github.com/skylab-kulubu/skynotify-backend/internal/mailer"
)

// fakeConsents is core's consent audience and address directory.
type fakeConsents struct {
	mu        sync.Mutex
	audiences map[string][]consent.Item
	accounts  map[string]bool
	// subs are the accounts' subjects: address → sub.
	subs map[string]string
	// members are the accounts core says are a Member's; memberUnsaid is a
	// core from before it says so.
	members      map[string]bool
	memberUnsaid bool
	// yearMembers are the addresses core says are a year member's, with an
	// account or without; nil is a core that says nothing of the year.
	yearMembers map[string]bool
	// refused: "category address" → why core says that account's may not get
	// the category.
	refused map[string]string
	down    bool
	// resolveDown fails recipients:resolve alone.
	resolveDown bool
	// slow: core takes its time, until the caller gives up.
	slow  bool
	asked []string
	// turnedOn: "category sub" → when the person last turned that category on
	// themselves; goneCategory is one core does not know any more.
	turnedOn     map[string]time.Time
	goneCategory string
	// pause is how long an answer takes.
	pause time.Duration
	// atMost: a question about more addresses fails, as at a slow core.
	atMost int
}

func (f *fakeConsents) Audience(ctx context.Context, purpose string) ([]consent.Item, error) {
	time.Sleep(f.pause)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked = append(f.asked, "audience "+purpose)
	if f.slow {
		f.mu.Unlock()
		<-ctx.Done()
		f.mu.Lock()
		return nil, ctx.Err()
	}
	if f.down {
		return nil, errors.New("core answered 503")
	}
	return f.audiences[purpose], nil
}

func (f *fakeConsents) Matched(_ context.Context, category string, addresses []string) (map[string]consent.Match, error) {
	time.Sleep(f.pause)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked = append(f.asked, "resolve "+category+" "+strings.Join(addresses, ","))
	if f.down || f.resolveDown {
		return nil, errors.New("core answered 503")
	}
	if f.goneCategory != "" && category == f.goneCategory {
		return nil, consent.ErrCategoryUnknown
	}
	if f.atMost > 0 && len(addresses) > f.atMost {
		return nil, errors.New("core answered 503")
	}
	matched := map[string]consent.Match{}
	for _, address := range addresses {
		// The client asks nothing about no address, and answers nothing.
		if address == "" {
			continue
		}
		account, refused := f.accounts[address], f.refused[category+" "+address]
		matched[address] = consent.Match{Matched: account, Sub: f.subs[address], Member: account && !f.memberUnsaid && f.members[address],
			YearMember: f.yearMembers[address] && refused == "", MemberUnsaid: account && f.memberUnsaid, Refused: refused,
			TurnedOnAt: f.turnedOn[category+" "+f.subs[address]]}
	}
	return matched, nil
}

func (f *fakeConsents) set(change func(f *fakeConsents)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change(f)
}

func (f *fakeConsents) calls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.asked...)
}

const (
	ayseWithdraw  = "https://api.example.org/v1/consents/withdraw?token=ayse"
	denizWithdraw = "https://api.example.org/v1/consents/withdraw?token=deniz"
)

func promotionalAudience() *fakeConsents {
	return &fakeConsents{audiences: map[string][]consent.Item{
		consent.PurposePromotional: {
			{Email: "ayse@example.com", TextVersion: "tanitim-v1", WithdrawURL: ayseWithdraw},
			{Email: "ayse@example.com", TextVersion: "tanitim-v1", WithdrawURL: "https://api.example.org/v1/consents/withdraw?token=second"},
			// A link List-Unsubscribe cannot carry: no consent for SkyNotify.
			{Email: "baris@example.com", TextVersion: "tanitim-v1", WithdrawURL: "http://api.example.org/v1/consents/withdraw?token=baris"},
			{Email: "deniz@example.com", TextVersion: "tanitim-v1", WithdrawURL: denizWithdraw},
		},
	}}
}

func gatedMailer(t *testing.T, db *database.Store, gate mailer.ConsentGate, opts ...mailer.Option) mailer.Transactional {
	t.Helper()
	m := mailer.NewMailer(db, startFakeSMTP(t).config(), mailer.SenderOn, append(opts, mailer.WithConsentGate(gate))...)
	mailer.PrepareTurns(m, 10)
	// A row waiting for a fetch is due again at once: the next turn takes it.
	mailer.SetConsentTiming(m, time.Minute, 2*time.Second, 30*time.Second, 0, nil)
	return m
}

// gatedTurn is a turn, the consent fetch it started, and the next turn: the
// rows both took.
func gatedTurn(t *testing.T, m mailer.Transactional) []database.MailQueue {
	t.Helper()
	taken := mailer.Turn(context.Background(), m)
	mailer.WaitConsentFetches(m)
	return append(taken, mailer.Turn(context.Background(), m)...)
}

func duyuruSend(commercialAbsent bool) mailer.SendPurpose {
	purpose, category := mailer.PurposeDuyuru, "club:duyuru"
	return mailer.SendPurpose{Purpose: &purpose, Category: &category, CommercialContentAbsent: &commercialAbsent}
}

func enqueuePurposed(t *testing.T, m mailer.Transactional, purpose mailer.SendPurpose, recipients ...mailer.RecipientInfo) uuid.UUID {
	t.Helper()
	return enqueueTemplate(t, m, initialTemplate, purpose, recipients...)
}

func enqueueTemplate(t *testing.T, m mailer.Transactional, template uuid.UUID, purpose mailer.SendPurpose, recipients ...mailer.RecipientInfo) uuid.UUID {
	t.Helper()
	task, err := m.EnqueueWithRecipients(context.Background(), mailer.EnqueueWithRecipientsParams{
		SentBy: laneSender, TemplateID: template, BodyVariables: []byte(`{"code":"123456"}`), Recipients: recipients, Purpose: purpose,
	})
	if err != nil {
		t.Fatal(err)
	}
	return task
}

func takenTo(rows []database.MailQueue) map[string]database.MailQueue {
	taken := map[string]database.MailQueue{}
	for _, row := range rows {
		taken[row.RecipientEmail] = row
	}
	return taken
}

func storedLink(t *testing.T, db *database.Store, task uuid.UUID, email string) string {
	t.Helper()
	var link *string
	if err := db.Conn.QueryRow(context.Background(),
		`SELECT list_unsubscribe_url FROM mail_queue WHERE task_id = $1 AND recipient_email = $2`, task, email).Scan(&link); err != nil {
		t.Fatal(err)
	}
	if link == nil {
		return ""
	}
	return *link
}

// waitingRow says a row waits: pending, nothing tried, no error, due again
// no sooner than after.
func waitingRow(t *testing.T, db *database.Store, task uuid.UUID, email string, after time.Duration) {
	t.Helper()
	var status, failure string
	var attempts int
	var due bool
	if err := db.Conn.QueryRow(context.Background(), `
		SELECT status::text, coalesce(error, ''), attempts, next_attempt_at >= NOW() + $3 * INTERVAL '1 millisecond'
		FROM mail_queue WHERE task_id = $1 AND lower(recipient_email) = lower($2)`, task, email, int(after/time.Millisecond)).
		Scan(&status, &failure, &attempts, &due); err != nil {
		t.Fatal(err)
	}
	if status != "pending" || failure != "" || attempts != 0 || !due {
		t.Errorf("%s: %s %q, %d attempts, due later %v; want waiting, nothing tried, due no sooner than %s", email, status, failure, attempts, due, after)
	}
}

// A promotional mail goes only to an address in core's
// promotional audience, with that grant's withdraw link as its
// List-Unsubscribe; the others are written failed with nothing tried and
// never counted in the send budget. A duyuru with a sponsor's thanks (not
// promotional) goes to everyone, and core is not asked about it.
func TestAPromotionalMailGoesOnlyToThoseWhoConsented(t *testing.T) {
	logs := captureMailerLogs(t)
	db := suppressionQueue(t)
	core := promotionalAudience()
	clock := newTestClock()
	m := gatedMailer(t, db, mailer.ConsentGate{Promotional: true, Core: core}, mailer.WithRateBudget(mailer.RateBudget{PerMinute: 25}))
	mailer.SetClock(m, clock.now)

	ayse := mailer.RecipientInfo{FullName: "Ayşe", Email: "Ayse@Example.com"}
	baris := mailer.RecipientInfo{FullName: "Barış", Email: "baris@example.com"}
	zeynep := mailer.RecipientInfo{FullName: "Zeynep", Email: "zeynep@example.com"}
	thanks := enqueuePurposed(t, m, duyuruSend(true), ayse, baris, zeynep)
	if taken := takenTo(gatedTurn(t, m)); len(taken) != 3 {
		t.Fatalf("the sponsor's thanks: taken %d, want all three", len(taken))
	}
	if asked := core.calls(); len(asked) != 0 {
		t.Errorf("core asked %v about a mail that is not promotional", asked)
	}
	if link := storedLink(t, db, thanks, "zeynep@example.com"); link != "" {
		t.Errorf("the thanks got a link %q", link)
	}

	promo := enqueuePurposed(t, m, duyuruSend(false), ayse, baris, zeynep)
	taken := takenTo(gatedTurn(t, m))
	if len(taken) != 1 || taken["Ayse@Example.com"].ListUnsubscribeUrl == nil || *taken["Ayse@Example.com"].ListUnsubscribeUrl != ayseWithdraw {
		t.Fatalf("taken %+v, want Ayşe alone with her withdraw link", taken)
	}
	if link := storedLink(t, db, promo, "Ayse@Example.com"); link != ayseWithdraw {
		t.Errorf("Ayşe's row keeps %q, want her withdraw link", link)
	}
	for _, email := range []string{"baris@example.com", "zeynep@example.com"} {
		if got := rowTo(t, db, promo, email); got.status != "failed" || got.error != "suppressed: no_promotional_consent" || got.attempts != 0 {
			t.Errorf("%s: %+v, want failed with suppressed: no_promotional_consent and nothing tried", email, got)
		}
	}
	if status := sendStatus(t, db, promo); status != "sending" {
		t.Errorf("send status %q, want sending: the held are skipped, not failed", status)
	}
	if n := count(t, db, `SELECT coalesce(sum(taken), 0)::int FROM mail_send_windows WHERE lane = 0 AND span_seconds = 60`); n != 4 {
		t.Errorf("bulk rows counted %d, want the three thanks and Ayşe's", n)
	}
	logs.mu.Lock()
	logged := logs.buf.String()
	logs.mu.Unlock()
	if strings.Contains(strings.ToLower(logged), "zeynep") || strings.Contains(logged, "token=") {
		t.Errorf("the log names an address or a link:\n%s", logged)
	}
}

// The audience is read once and used for consentCacheTTL: a second send in
// that time does not ask core again; after it, core is asked again, and a
// consent withdrawn in between holds the mail.
func TestTheAudienceIsCachedForAMinute(t *testing.T) {
	captureMailerLogs(t)
	db := suppressionQueue(t)
	core := promotionalAudience()
	clock := newTestClock()
	m := gatedMailer(t, db, mailer.ConsentGate{Promotional: true, Core: core})
	mailer.SetConsentTiming(m, time.Minute, 2*time.Second, 30*time.Second, 0, clock.now)
	deniz := mailer.RecipientInfo{FullName: "Deniz", Email: "deniz@example.com"}

	enqueuePurposed(t, m, duyuruSend(false), deniz)
	if taken := gatedTurn(t, m); len(taken) != 1 {
		t.Fatalf("taken %d, want Deniz's", len(taken))
	}
	enqueuePurposed(t, m, duyuruSend(false), deniz)
	if taken := mailer.Turn(context.Background(), m); len(taken) != 1 {
		t.Errorf("within the minute: taken %d, want Deniz's from the cache", len(taken))
	}
	if asked := core.calls(); len(asked) != 1 {
		t.Errorf("core asked %v, want once", asked)
	}

	core.mu.Lock()
	core.audiences[consent.PurposePromotional] = core.audiences[consent.PurposePromotional][:1]
	core.mu.Unlock()
	clock.advance(61 * time.Second)
	late := enqueuePurposed(t, m, duyuruSend(false), deniz)
	if taken := gatedTurn(t, m); len(taken) != 0 {
		t.Errorf("after Deniz withdrew: taken %d", len(taken))
	}
	if got := rowTo(t, db, late, "deniz@example.com"); got.error != "suppressed: no_promotional_consent" {
		t.Errorf("Deniz: %+v", got)
	}
}

// Core not answering is not the consent's absence: the mail waits, nothing
// tried and nothing counted; core's breaker keeps it unasked a while, and the
// row backs off. Still unanswered 48 hours after core first failed, it is closed
// undecided (consent: unavailable, not skipped). Without CORE_URL too.
func TestAPromotionalMailWaitsForCore(t *testing.T) {
	captureMailerLogs(t)
	for name, gate := range map[string]mailer.ConsentGate{
		"core down":                    {Promotional: true, Core: &fakeConsents{down: true}},
		"switched off after queueing":  {Core: &fakeConsents{down: true}},
		"no CORE_URL, switch left off": {},
	} {
		t.Run(name, func(t *testing.T) {
			db := suppressionQueue(t)
			m := gatedMailer(t, db, gate)
			clock := newHandClock()
			mailer.SetConsentTiming(m, time.Minute, 2*time.Second, 30*time.Second, 0, clock.now)
			promo := enqueuePurposed(t, m, duyuruSend(false), mailer.RecipientInfo{FullName: "Ayşe", Email: "ayse@example.com"})
			if taken := gatedTurn(t, m); len(taken) != 0 {
				t.Errorf("taken %d rows", len(taken))
			}
			waitingRow(t, db, promo, "ayse@example.com", 50*time.Second)
			clock.advance(49 * time.Hour)
			if core, ok := gate.Core.(*fakeConsents); ok && len(core.calls()) != 1 {
				t.Errorf("core asked %v, want once: the breaker is open", core.calls())
			}

			if _, err := db.Conn.Exec(context.Background(),
				`UPDATE mail_queue SET next_attempt_at = NOW() WHERE task_id = $1`, promo); err != nil {
				t.Fatal(err)
			}
			if taken := gatedTurn(t, m); len(taken) != 0 {
				t.Errorf("after 48 hours: taken %d rows", len(taken))
			}
			if got := rowTo(t, db, promo, "ayse@example.com"); got.status != "failed" || got.error != "consent: unavailable" || got.attempts != 0 {
				t.Errorf("after 48 hours: %+v, want failed, consent: unavailable", got)
			}
			if status := sendStatus(t, db, promo); status == "sent" {
				t.Errorf("send status %q: an undecided row is not a sent one", status)
			}
		})
	}
}

// A promotional mail sent with a System account template (keycloak.*,
// account.*) is held all the same: the gate reads it before account mail.
func TestAPromotionalMailOnAnAccountTemplateIsHeld(t *testing.T) {
	captureMailerLogs(t)
	db := suppressionQueue(t)
	m := gatedMailer(t, db, mailer.ConsentGate{Promotional: true, Core: promotionalAudience()})
	promo := enqueueTemplate(t, m, accountTemplate, duyuruSend(false), mailer.RecipientInfo{FullName: "Zeynep", Email: "zeynep@example.com"})
	if taken := gatedTurn(t, m); len(taken) != 0 {
		t.Errorf("taken %d rows", len(taken))
	}
	if got := rowTo(t, db, promo, "zeynep@example.com"); got.error != "suppressed: no_promotional_consent" {
		t.Errorf("Zeynep: %+v, want held", got)
	}
}

// A slow core never holds up the turn: the system lane's rows and the bulk
// rows no consent applies to go at once, the promotional row waits, and the
// turn does not wait for core at all.
func TestASlowCoreHoldsUpNothingElse(t *testing.T) {
	captureMailerLogs(t)
	db := suppressionQueue(t)
	core := &fakeConsents{slow: true}
	m := gatedMailer(t, db, mailer.ConsentGate{Promotional: true, Core: core})
	mailer.SetConsentTiming(m, time.Minute, 300*time.Millisecond, 30*time.Second, 0, nil)
	promo := enqueuePurposed(t, m, duyuruSend(false), mailer.RecipientInfo{FullName: "Ayşe", Email: "ayse@example.com"})
	code := enqueueOne(t, m, accountTemplate, "deniz@example.com")
	thanks := enqueuePurposed(t, m, duyuruSend(true), mailer.RecipientInfo{FullName: "Zeynep", Email: "zeynep@example.com"})

	began := time.Now()
	taken := mailer.Turn(context.Background(), m)
	if took := time.Since(began); took > 200*time.Millisecond {
		t.Errorf("the turn took %s: it waited for core", took)
	}
	got := map[uuid.UUID]bool{}
	for _, row := range taken {
		got[row.TaskID] = true
	}
	if len(taken) != 2 || !got[code] || !got[thanks] {
		t.Errorf("taken %d rows, want the login code and the thanks", len(taken))
	}
	mailer.WaitConsentFetches(m)
	if again := mailer.Turn(context.Background(), m); len(again) != 0 {
		t.Errorf("after core timed out: taken %d rows", len(again))
	}
	waitingRow(t, db, promo, "ayse@example.com", 50*time.Second)
}

// One turn of mixed rows: a promotional mail, a list's duyuru and mail no
// consent applies to; each is decided on its own and the unrelated go first.
func TestAMixedTurn(t *testing.T) {
	captureMailerLogs(t)
	db := suppressionQueue(t)
	core := announcementCore()
	core.audiences[consent.PurposePromotional] = promotionalAudience().audiences[consent.PurposePromotional]
	m := gatedMailer(t, db, mailer.ConsentGate{Promotional: true, ListConsent: true, Core: core})
	mailer.PrepareTurns(m, 20) // room for the nine bulk rows in one turn
	list := enqueueToList(t, m, consentList(t, db))
	promo := enqueuePurposed(t, m, duyuruSend(false), mailer.RecipientInfo{FullName: "Ayşe", Email: "ayse@example.com"},
		mailer.RecipientInfo{FullName: "Zeynep", Email: "zeynep@example.com"})
	islem, statement := mailer.PurposeIslem, true
	other := enqueuePurposed(t, m, mailer.SendPurpose{Purpose: &islem, TransactionalStatement: &statement}, mailer.RecipientInfo{FullName: "Misafir", Email: "misafir@example.com"})

	first := takenTo(mailer.Turn(context.Background(), m))
	if len(first) != 1 || first["misafir@example.com"].TaskID != other {
		t.Errorf("first turn %v, want the islem mail alone", first)
	}
	mailer.WaitConsentFetches(m)
	second := takenTo(mailer.Turn(context.Background(), m))
	if len(second) != 3 || second["Uye@example.com"].TaskID != list || second["rizali@example.com"].TaskID != list || second["ayse@example.com"].TaskID != promo {
		t.Errorf("second turn %v, want the member, the guest who consented and Ayşe", second)
	}
	if got := rowTo(t, db, promo, "zeynep@example.com"); got.error != "suppressed: no_promotional_consent" {
		t.Errorf("Zeynep: %+v", got)
	}
	if got := rowTo(t, db, list, "misafir@example.com"); got.error != "suppressed: no_announcement_consent" {
		t.Errorf("the guest without consent: %+v", got)
	}
}

// consentList is an internal list of a member (an account), a guest who
// consented to announcements on davet-v2, a guest without consent, one
// whose consent was given on davet-v1 (invitations alone), one due the
// renewal question and one whose consent names no text. The names start
// with an ASCII letter: initialTemplate writes the first byte of the name.
func consentList(t *testing.T, db *database.Store) uuid.UUID {
	t.Helper()
	list := uuid.New()
	if _, err := db.Conn.Exec(context.Background(), `INSERT INTO mailing_lists (id, name) VALUES ($1, 'Çalıştay')`, list); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Conn.Exec(context.Background(), `
		WITH people AS (
			INSERT INTO recipients (full_name, email)
			VALUES ('Uye', 'Uye@example.com'), ('Rizali', 'rizali@example.com'), ('Misafir', 'misafir@example.com'),
			       ('Eski', 'eski@example.com'), ('Yenilenecek', 'yenilenecek@example.com'), ('Bos', 'bos@example.com')
			RETURNING id)
		INSERT INTO mailing_list_recipients (mail_list_id, recipient_id) SELECT $1, id FROM people`, list); err != nil {
		t.Fatal(err)
	}
	return list
}

func announcementCore() *fakeConsents {
	return &fakeConsents{
		accounts: map[string]bool{"uye@example.com": true},
		audiences: map[string][]consent.Item{consent.PurposeEventInvitations: {
			{Email: "rizali@example.com", TextVersion: "davet-v2", WithdrawURL: "https://api.example.org/v1/consents/withdraw?token=r"},
			{Email: "eski@example.com", TextVersion: "davet-v1", WithdrawURL: "https://api.example.org/v1/consents/withdraw?token=e"},
			{Email: "yenilenecek@example.com", TextVersion: "davet-v2", WithdrawURL: "https://api.example.org/v1/consents/withdraw?token=y", RenewalDue: true},
			{Email: "bos@example.com", TextVersion: "", WithdrawURL: "https://api.example.org/v1/consents/withdraw?token=b"},
		}},
	}
}

func enqueueToList(t *testing.T, m mailer.Transactional, list uuid.UUID) uuid.UUID {
	t.Helper()
	purpose, category := mailer.PurposeDuyuru, "club:haber"
	task, err := m.Enqueue(context.Background(), database.CreateMailTaskParams{
		SentBy: laneSender, TemplateID: &initialTemplate, MailListID: &list, BodyVariables: []byte(`{}`),
		Purpose: &purpose, Category: &category,
	})
	if err != nil {
		t.Fatal(err)
	}
	return task
}

// With SKYNOTIFY_LIST_CONSENT on, a list's duyuru goes to an address that is
// an account's and to one whose announcement consent is open on a text that
// covers announcements; any other is written failed, "duyuru rızası yok".
// Core is asked for the accounts with club:duyuru, whatever the send's
// category (a team removed since cannot fail the question). A Keycloak
// group's members are accounts, and are not held.
func TestAListAnnouncementToAnAddressWithoutAnAccountNeedsTheConsent(t *testing.T) {
	captureMailerLogs(t)
	db := suppressionQueue(t)
	core := announcementCore()
	m := gatedMailer(t, db, mailer.ConsentGate{ListConsent: true, Core: core})
	list := consentList(t, db)
	task := enqueueToList(t, m, list)

	taken := takenTo(gatedTurn(t, m))
	if len(taken) != 2 || taken["Uye@example.com"].ID == uuid.Nil || taken["rizali@example.com"].ID == uuid.Nil {
		t.Fatalf("taken %v, want the member and the guest who consented", taken)
	}
	if taken["rizali@example.com"].ListUnsubscribeUrl != nil {
		t.Errorf("an announcement got the consent's withdraw link")
	}
	for _, email := range []string{"misafir@example.com", "eski@example.com", "yenilenecek@example.com", "bos@example.com"} {
		if got := rowTo(t, db, task, email); got.status != "failed" || got.error != "suppressed: no_announcement_consent" || got.attempts != 0 {
			t.Errorf("%s: %+v, want failed with suppressed: no_announcement_consent", email, got)
		}
	}
	asked := core.calls()
	if len(asked) != 2 || asked[0] != "audience event_invitations" || !strings.HasPrefix(asked[1], "resolve club:duyuru ") {
		t.Errorf("core asked %v", asked)
	}

	sub := uuid.New()
	group := enqueuePurposed(t, m, duyuruSend(true), mailer.RecipientInfo{FullName: "Grup üyesi", Email: "misafir@example.com", Sub: &sub})
	if taken := mailer.Turn(context.Background(), m); len(taken) != 1 {
		t.Errorf("taken %d, want the group member's", len(taken))
	}
	if got := rowTo(t, db, group, "misafir@example.com"); got.error != "" {
		t.Errorf("the group member: %+v", got)
	}
}

// A notification states no purpose, so the consent of an address without an
// account is not asked: core sent it to somebody who is, or was, a member, and
// who closed the stream is held by the unsubscribe record.
func TestANotificationToAnAddressWithoutAnAccountNeedsNoConsent(t *testing.T) {
	captureMailerLogs(t)
	db := suppressionQueue(t)
	core := announcementCore()
	m := gatedMailer(t, db, mailer.ConsentGate{ListConsent: true, Core: core}, purposesOn())
	task := enqueuePurposed(t, m, mailer.SendPurpose{}, mailer.RecipientInfo{FullName: "Misafir", Email: "misafir@example.com"})
	if taken := gatedTurn(t, m); len(taken) != 1 {
		t.Errorf("taken %d, want the notification's mail", len(taken))
	}
	if got := rowTo(t, db, task, "misafir@example.com"); got.error != "" {
		t.Errorf("%+v, want it sent", got)
	}
	if asked := core.calls(); len(asked) != 0 {
		t.Errorf("core asked %v", asked)
	}
}

// purposesOn is SKYNOTIFY_MAIL_PURPOSE on, every lane off: what
// SKYNOTIFY_LIST_CONSENT=on needs, as production runs it.
func purposesOn() mailer.Option { return mailer.WithSendLanes(mailer.SendLanes{Purpose: true}) }

// queueToOne queues a mail to one person as POST /v1/mail_tasks/single does:
// a person's duyuru, and a person's tracked islem, in the bulk lane
// (EnqueueTrackedSingle); a service's mail (a Forms confirmation), always
// islem, in the system lane (EnqueueSingle).
func queueToOne(t *testing.T, m mailer.Transactional, template uuid.UUID, purpose mailer.SendPurpose, bulk bool, name, email string) uuid.UUID {
	t.Helper()
	arg := database.CreateSingleMailTaskParams{
		SentBy: laneSender, TemplateID: &template, BodyVariables: []byte(`{}`), RecipientFullName: name, RecipientEmail: email,
		Purpose: purpose.Purpose, Category: purpose.Category, TransactionalStatement: purpose.TransactionalStatement,
		CommercialContentAbsent: purpose.CommercialContentAbsent, TrackingRequested: bulk && purpose.Purpose != nil && *purpose.Purpose == mailer.PurposeIslem,
	}
	var task uuid.UUID
	var err error
	if bulk {
		task, err = m.EnqueueTrackedSingle(context.Background(), arg, nil)
	} else {
		task, err = m.EnqueueSingle(context.Background(), arg)
	}
	if err != nil {
		t.Fatal(err)
	}
	return task
}

// With SKYNOTIFY_LIST_CONSENT on the rule a list's duyuru follows holds for
// every duyuru: a send
// to people and a person's mail to one address go to
// an address without an account only with its announcement consent;
// "suppressed: no_announcement_consent" otherwise. An account's address
// goes, and so does a mail to a row that knows its account. islem mail is
// not held, whoever sends it: a Forms source's islem send, a person's
// tracked islem mail and a service's mail (Forms' confirmation, a
// forms.* template) go to the guest without consent, and core is not asked
// about them. Nor is a test mail to its own sender (self_test).
func TestEveryAnnouncementToAnAddressWithoutAnAccountNeedsTheConsent(t *testing.T) {
	captureMailerLogs(t)
	db := suppressionQueue(t)
	core := announcementCore()
	m := gatedMailer(t, db, mailer.ConsentGate{ListConsent: true, Core: core}, purposesOn())

	respondents := enqueuePurposed(t, m, duyuruSend(true),
		mailer.RecipientInfo{FullName: "Uye", Email: "uye@example.com"},
		mailer.RecipientInfo{FullName: "Rizali", Email: "rizali@example.com"},
		mailer.RecipientInfo{FullName: "Misafir", Email: "misafir@example.com"},
		mailer.RecipientInfo{FullName: "Eski", Email: "eski@example.com"})
	toGuest := queueToOne(t, m, initialTemplate, duyuruSend(true), true, "Misafir", "misafir@example.com")
	toConsented := queueToOne(t, m, initialTemplate, duyuruSend(true), true, "Rizali", "rizali@example.com")
	sub := uuid.New()
	known := enqueuePurposed(t, m, duyuruSend(true), mailer.RecipientInfo{FullName: "Hesapli", Email: "misafir@example.com", Sub: &sub})

	taken := gatedTurn(t, m)
	if len(taken) != 4 {
		t.Errorf("taken %d, want the member's, the consented guest's two and the row that knows its account", len(taken))
	}
	for _, sent := range []struct {
		task  uuid.UUID
		email string
	}{{respondents, "uye@example.com"}, {respondents, "rizali@example.com"}, {toConsented, "rizali@example.com"}, {known, "misafir@example.com"}} {
		if got := rowTo(t, db, sent.task, sent.email); got.error != "" || got.status == "failed" {
			t.Errorf("%s: %+v, want it sent", sent.email, got)
		}
	}
	for _, held := range []struct {
		task  uuid.UUID
		email string
	}{{respondents, "misafir@example.com"}, {respondents, "eski@example.com"}, {toGuest, "misafir@example.com"}} {
		if got := rowTo(t, db, held.task, held.email); got.status != "failed" || got.error != "suppressed: no_announcement_consent" || got.attempts != 0 {
			t.Errorf("%s: %+v, want failed with suppressed: no_announcement_consent", held.email, got)
		}
	}

	asked := len(core.calls())
	formIslem := enqueuePurposed(t, m, islemSend(), mailer.RecipientInfo{FullName: "Misafir", Email: "misafir@example.com"})
	personIslem := queueToOne(t, m, initialTemplate, islemSend(), true, "Misafir", "misafir@example.com")
	formsConfirmation := queueToOne(t, m, formsTemplate, islemSend(), false, "Misafir", "misafir@example.com")
	selfTest, err := m.EnqueueWithRecipients(context.Background(), mailer.EnqueueWithRecipientsParams{
		SentBy: laneSender, TemplateID: initialTemplate, BodyVariables: []byte(`{}`), SelfTest: true, Purpose: duyuruSend(true),
		Recipients: []mailer.RecipientInfo{{FullName: "Misafir", Email: "misafir@example.com"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if taken := gatedTurn(t, m); len(taken) != 4 {
		t.Errorf("taken %d, want the three islem mails and the test mail", len(taken))
	}
	for name, task := range map[string]uuid.UUID{"a Forms source's islem send": formIslem, "a person's islem mail": personIslem,
		"Forms' confirmation": formsConfirmation, "a test mail": selfTest} {
		if got := rowTo(t, db, task, "misafir@example.com"); got.error != "" || got.status == "failed" {
			t.Errorf("%s: %+v, want it sent", name, got)
		}
	}
	if calls := core.calls(); len(calls) != asked {
		t.Errorf("core asked %v about islem mail and a test mail", calls[asked:])
	}
}

// A send without a purpose (queued before purposes: an old Forms source
// send, an old tracked mail to one person) is not a duyuru the gate knows
// of, and goes to a guest without consent; core is not asked about it. An
// old list send without a purpose is a list's, and still needs the consent.
func TestASendWithoutAPurposeIsNotHeld(t *testing.T) {
	captureMailerLogs(t)
	db := suppressionQueue(t)
	core := announcementCore()
	m := gatedMailer(t, db, mailer.ConsentGate{ListConsent: true, Core: core}, purposesOn())
	toPeople := enqueuePurposed(t, m, mailer.SendPurpose{}, mailer.RecipientInfo{FullName: "Misafir", Email: "misafir@example.com"})
	toOne := queueToOne(t, m, initialTemplate, mailer.SendPurpose{}, true, "Misafir", "misafir@example.com")
	if taken := gatedTurn(t, m); len(taken) != 2 {
		t.Errorf("taken %d, want both", len(taken))
	}
	for name, task := range map[string]uuid.UUID{"to people": toPeople, "to one": toOne} {
		if got := rowTo(t, db, task, "misafir@example.com"); got.error != "" || got.status == "failed" {
			t.Errorf("%s: %+v, want it sent", name, got)
		}
	}
	if asked := core.calls(); len(asked) != 0 {
		t.Errorf("core asked %v", asked)
	}

	listID := consentList(t, db)
	list, err := m.Enqueue(context.Background(), database.CreateMailTaskParams{
		SentBy: laneSender, TemplateID: &initialTemplate, MailListID: &listID, BodyVariables: []byte(`{}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	gatedTurn(t, m)
	if got := rowTo(t, db, list, "misafir@example.com"); got.status != "failed" || got.error != "suppressed: no_announcement_consent" {
		t.Errorf("an old list send's guest: %+v, want failed with suppressed: no_announcement_consent", got)
	}
}

// The own event statement counts on a list's or a group's send alone (it
// is about the list's own event): a duyuru to people that carries
// one still needs the guest's consent.
func TestTheOwnEventStatementCountsOnAListAlone(t *testing.T) {
	captureMailerLogs(t)
	db := suppressionQueue(t)
	m := gatedMailer(t, db, mailer.ConsentGate{ListConsent: true, Core: announcementCore()}, purposesOn())
	stated := duyuruSend(true)
	own := true
	stated.OwnEventStatement = &own
	task := enqueuePurposed(t, m, stated,
		mailer.RecipientInfo{FullName: "Misafir", Email: "misafir@example.com"},
		mailer.RecipientInfo{FullName: "Rizali", Email: "rizali@example.com"})
	if taken := gatedTurn(t, m); len(taken) != 1 {
		t.Errorf("taken %d, want the consented guest's", len(taken))
	}
	if got := rowTo(t, db, task, "misafir@example.com"); got.status != "failed" || got.error != "suppressed: no_announcement_consent" {
		t.Errorf("the guest without consent: %+v, want failed with suppressed: no_announcement_consent", got)
	}
}

// Core not answering holds no duyuru to one address back for good: it
// waits, as a list's does, and is written "consent: unavailable" (never
// sent) once core has failed for 48 hours.
func TestAnAnnouncementToOneAddressWaitsForCore(t *testing.T) {
	captureMailerLogs(t)
	db := suppressionQueue(t)
	m := gatedMailer(t, db, mailer.ConsentGate{ListConsent: true, Core: &fakeConsents{down: true}}, purposesOn())
	clock := newHandClock()
	mailer.SetConsentTiming(m, time.Minute, 2*time.Second, 30*time.Second, 0, clock.now)
	task := queueToOne(t, m, initialTemplate, duyuruSend(true), true, "Misafir", "misafir@example.com")
	if taken := gatedTurn(t, m); len(taken) != 0 {
		t.Errorf("taken %d, want none", len(taken))
	}
	waitingRow(t, db, task, "misafir@example.com", 0)

	clock.advance(49 * time.Hour)
	if _, err := db.Conn.Exec(context.Background(),
		`UPDATE mail_queue SET next_attempt_at = NOW() WHERE task_id = $1`, task); err != nil {
		t.Fatal(err)
	}
	if taken := gatedTurn(t, m); len(taken) != 0 {
		t.Errorf("taken %d, want none", len(taken))
	}
	if got := rowTo(t, db, task, "misafir@example.com"); got.status != "failed" || got.error != "consent: unavailable" || got.attempts != 0 {
		t.Errorf("%+v, want failed, consent: unavailable, nothing tried", got)
	}
}

// respondentsCore knows a Member, two accounts that are no Member's, one of
// which consented to announcements, and a guest who consented.
func respondentsCore() *fakeConsents {
	core := announcementCore()
	core.accounts = map[string]bool{"uye@example.com": true, "hesapli@example.com": true, "onayli@example.com": true}
	core.members = map[string]bool{"uye@example.com": true}
	core.audiences[consent.PurposeEventInvitations] = append(core.audiences[consent.PurposeEventInvitations],
		consent.Item{Email: "onayli@example.com", TextVersion: "davet-v2", WithdrawURL: "https://api.example.org/v1/consents/withdraw?token=o"})
	return core
}

// respondents are the people respondentsCore knows and a guest it does not;
// the row of the account without a consent knows its account, as a tracked
// send's does.
func respondents() []mailer.RecipientInfo {
	sub := uuid.New()
	return []mailer.RecipientInfo{
		{FullName: "Uye", Email: "Uye@example.com"},
		{FullName: "Hesapli", Email: "hesapli@example.com", Sub: &sub},
		{FullName: "Onayli", Email: "onayli@example.com"},
		{FullName: "Rizali", Email: "rizali@example.com"},
		{FullName: "Misafir", Email: "misafir@example.com"},
	}
}

// enqueueToForm queues a send to a Forms source of recipients.
func enqueueToForm(t *testing.T, db *database.Store, m mailer.Transactional, template uuid.UUID, purpose mailer.SendPurpose, recipients ...mailer.RecipientInfo) uuid.UUID {
	t.Helper()
	return enqueueToFormWithInbox(t, db, m, template, purpose, nil, recipients...)
}

func enqueueToFormWithInbox(t *testing.T, db *database.Store, m mailer.Transactional, template uuid.UUID, purpose mailer.SendPurpose, inbox *mailer.InboxSend, recipients ...mailer.RecipientInfo) uuid.UUID {
	t.Helper()
	source := uuid.New()
	emails, names := make([]string, len(recipients)), make([]string, len(recipients))
	for i, r := range recipients {
		emails[i], names[i] = r.Email, r.FullName
	}
	if _, err := db.Conn.Exec(context.Background(), `
		WITH source AS (
			INSERT INTO mail_form_sources (id, owner_sub, form_id, form_title, prepared_at, expires_at, response_count,
			                               recipient_count, skipped_count, duplicate_count, snapshot_hash)
			VALUES ($1, 'gonderen', gen_random_uuid(), 'Form', NOW(), NOW() + INTERVAL '30 minutes', cardinality($2::text[]),
			        cardinality($2::text[]), 0, 0, sha256('form'::bytea))
			RETURNING id)
		INSERT INTO mail_form_source_recipients (source_id, position, email, full_name)
		SELECT source.id, person.position, person.email, person.name
		FROM source, unnest($2::text[], $3::text[]) WITH ORDINALITY AS person(email, name, position)`, source, emails, names); err != nil {
		t.Fatal(err)
	}
	params := mailer.EnqueueWithRecipientsParams{
		SentBy: laneSender, TemplateID: template, FormSourceID: &source, BodyVariables: []byte(`{"code":"123456"}`),
		Recipients: recipients, Purpose: purpose, Inbox: inbox,
	}
	if m.OperatorTrackingAlways() {
		params.Tracking, params.Preferences = true, m.ResolvePeopleTracking(context.Background(), recipients)
	}
	task, err := m.EnqueueWithRecipients(context.Background(), params)
	if err != nil {
		t.Fatal(err)
	}
	return task
}

// A Forms source's duyuru goes to a respondent who is no Member, with an
// account or without, only with the announcement consent, whatever
// SKYNOTIFY_LIST_CONSENT and the template say; a Member goes without one. A
// row that knows its account is not a Member's for that.
func TestAFormsAnnouncementNeedsTheConsentOfWhoIsNoMember(t *testing.T) {
	captureMailerLogs(t)
	for name, tc := range map[string]struct {
		listConsent bool
		template    uuid.UUID
	}{
		"list consent off":    {false, initialTemplate},
		"list consent on":     {true, initialTemplate},
		"an account template": {false, accountTemplate},
	} {
		t.Run(name, func(t *testing.T) {
			db := suppressionQueue(t)
			m := gatedMailer(t, db, mailer.ConsentGate{ListConsent: tc.listConsent, Core: respondentsCore()}, purposesOn())
			task := enqueueToForm(t, db, m, tc.template, duyuruSend(true), respondents()...)
			taken := takenTo(gatedTurn(t, m))
			if len(taken) != 3 {
				t.Errorf("taken %d, want the Member and the two who consented", len(taken))
			}
			for _, email := range []string{"Uye@example.com", "onayli@example.com", "rizali@example.com"} {
				if taken[email].ID == uuid.Nil {
					t.Errorf("%s: %+v, want it sent", email, rowTo(t, db, task, email))
				}
			}
			for _, email := range []string{"hesapli@example.com", "misafir@example.com"} {
				if got := rowTo(t, db, task, email); got.status != "failed" || got.error != "suppressed: no_announcement_consent" || got.attempts != 0 {
					t.Errorf("%s: %+v, want failed with suppressed: no_announcement_consent", email, got)
				}
			}
			if status := sendStatus(t, db, task); status != "sending" {
				t.Errorf("send status %q, want sending: the held are skipped, not failed", status)
			}
		})
	}
}

const denizSub = "7d3c1f6e-0000-4000-8000-000000000001"

// denizCore knows Deniz, no Member, who consented to the announcements in
// their account, by three verified addresses: the primary (deniz@), the School
// e-mail and a personal one.
func denizCore() *fakeConsents {
	return &fakeConsents{
		accounts: map[string]bool{"deniz@example.com": true, "deniz@std.example.edu": true, "deniz.kisisel@example.com": true},
		subs:     map[string]string{"deniz@example.com": denizSub, "deniz@std.example.edu": denizSub, "deniz.kisisel@example.com": denizSub},
		audiences: map[string][]consent.Item{consent.PurposeEventInvitations: {
			{Email: "deniz@example.com", Sub: denizSub, TextVersion: "davet-v2", WithdrawURL: denizWithdraw},
		}},
	}
}

func answeredWith(addresses ...string) []mailer.RecipientInfo {
	people := make([]mailer.RecipientInfo, len(addresses))
	for i, address := range addresses {
		people[i] = mailer.RecipientInfo{FullName: "Deniz", Email: address}
	}
	return people
}

// An account's own announcement consent covers the School e-mail a form was
// answered with, and one mail goes to a person however many of their addresses
// answered: to the consent's own address when it did, else to the first in
// order.
func TestAnAccountsConsentCoversTheirVerifiedAddresses(t *testing.T) {
	captureMailerLogs(t)
	for name, tc := range map[string]struct {
		answered []string
		goes     string
	}{
		"the School e-mail":                {[]string{"Deniz@std.example.edu"}, "Deniz@std.example.edu"},
		"the primary and the School":       {[]string{"deniz@std.example.edu", "deniz@example.com"}, "deniz@example.com"},
		"the School and a personal":        {[]string{"deniz@std.example.edu", "deniz.kisisel@example.com"}, "deniz.kisisel@example.com"},
		"all three":                        {[]string{"deniz.kisisel@example.com", "deniz@std.example.edu", "deniz@example.com"}, "deniz@example.com"},
		"the School beside someone else's": {[]string{"baska@example.com", "deniz@std.example.edu"}, "deniz@std.example.edu"},
	} {
		t.Run(name, func(t *testing.T) {
			db := suppressionQueue(t)
			m := gatedMailer(t, db, mailer.ConsentGate{Core: denizCore()}, purposesOn())
			task := enqueueToForm(t, db, m, initialTemplate, duyuruSend(true), answeredWith(tc.answered...)...)
			taken := takenTo(append(gatedTurn(t, m), gatedTurn(t, m)...))
			if len(taken) != 1 || taken[tc.goes].ID == uuid.Nil {
				t.Errorf("taken %d, want %s alone", len(taken), tc.goes)
			}
			for _, email := range tc.answered {
				if email == tc.goes {
					continue
				}
				why := samePerson
				if email == "baska@example.com" {
					why = "suppressed: no_announcement_consent"
				}
				if got := rowTo(t, db, task, email); got.status != "failed" || got.error != why || got.attempts != 0 {
					t.Errorf("%s: %+v, want failed with %s", email, got, why)
				}
			}
		})
	}
}

// The mail that went to one of the person's addresses keeps the one that comes
// after it back, though it waits no more.
func TestAPersonsAddressAfterTheirMailWentGetsNone(t *testing.T) {
	captureMailerLogs(t)
	db := suppressionQueue(t)
	m := gatedMailer(t, db, mailer.ConsentGate{Core: denizCore()}, purposesOn())
	task := enqueueToForm(t, db, m, initialTemplate, duyuruSend(true), answeredWith("deniz@std.example.edu", "deniz.kisisel@example.com")...)
	exec := func(sql string) {
		t.Helper()
		if _, err := db.Conn.Exec(context.Background(), sql, task); err != nil {
			t.Fatal(err)
		}
	}
	exec(`UPDATE mail_queue SET next_attempt_at = NOW() + INTERVAL '1 hour' WHERE task_id = $1 AND recipient_email = 'deniz@std.example.edu'`)
	if taken := takenTo(append(gatedTurn(t, m), gatedTurn(t, m)...)); len(taken) != 1 || taken["deniz.kisisel@example.com"].ID == uuid.Nil {
		t.Fatalf("the personal address: taken %d, want it alone", len(taken))
	}
	exec(`UPDATE mail_queue SET status = 'sent', sent_at = NOW() WHERE task_id = $1 AND recipient_email = 'deniz.kisisel@example.com'`)
	exec(`UPDATE mail_queue SET next_attempt_at = NOW() WHERE task_id = $1 AND recipient_email = 'deniz@std.example.edu'`)
	if taken := append(gatedTurn(t, m), gatedTurn(t, m)...); len(taken) != 0 {
		t.Errorf("the School e-mail after it: taken %d, want none", len(taken))
	}
	if got := rowTo(t, db, task, "deniz@std.example.edu"); got.status != "failed" || got.error != samePerson {
		t.Errorf("the School e-mail: %+v, want it held", got)
	}
}

// Of the person's addresses of one turn, the one that goes without the
// account's consent, by a consent of its own or by the year's fee recorded for
// it, is the one that goes, whatever the order.
func TestAPersonsAddressThatGoesByItselfIsTheirMail(t *testing.T) {
	captureMailerLogs(t)
	const school, personal = "deniz@std.example.edu", "deniz.kisisel@example.com"
	for name, change := range map[string]func(core *fakeConsents){
		"a consent of its own": func(core *fakeConsents) {
			core.audiences[consent.PurposeEventInvitations] = append(core.audiences[consent.PurposeEventInvitations],
				consent.Item{Email: school, TextVersion: "davet-v2", WithdrawURL: denizWithdraw})
		},
		"the year's fee": func(core *fakeConsents) { core.yearMembers = map[string]bool{school: true} },
	} {
		t.Run(name, func(t *testing.T) {
			db := suppressionQueue(t)
			core := denizCore()
			change(core)
			m := gatedMailer(t, db, mailer.ConsentGate{Core: core}, purposesOn())
			enqueueToForm(t, db, m, initialTemplate, duyuruSend(true), answeredWith(personal, school)...)
			if taken := takenTo(append(gatedTurn(t, m), gatedTurn(t, m)...)); len(taken) != 1 || taken[school].ID == uuid.Nil {
				t.Errorf("taken %d, want the School e-mail alone", len(taken))
			}
		})
	}
}

// A row Account erasure emptied has no address to ask core about: the person
// beside it gets their mail and the send ends.
func TestAnErasedRespondentsRowHoldsNoOneUp(t *testing.T) {
	captureMailerLogs(t)
	db := suppressionQueue(t)
	m := gatedMailer(t, db, mailer.ConsentGate{Core: denizCore()}, purposesOn())
	task := enqueueToForm(t, db, m, initialTemplate, duyuruSend(true), answeredWith("silinen@example.com", "deniz@std.example.edu")...)
	if _, err := db.Conn.Exec(context.Background(),
		`UPDATE mail_queue SET status = 'sent', sent_at = NOW(), recipient_email = '', subject = '', body = '' WHERE task_id = $1 AND recipient_email = 'silinen@example.com'`, task); err != nil {
		t.Fatal(err)
	}
	if taken := takenTo(append(gatedTurn(t, m), gatedTurn(t, m)...)); len(taken) != 1 || taken["deniz@std.example.edu"].ID == uuid.Nil {
		t.Errorf("taken %d, want the School e-mail", len(taken))
	}
	if n := count(t, db, `SELECT count(*)::int FROM mail_queue WHERE status = 'pending'`); n != 0 {
		t.Errorf("%d rows still wait", n)
	}
}

// Nothing else reaches the other address: not a consent that does not cover
// the announcements or waits for its renewal, not one given for an address
// alone, not a person who turned the announcements off, at core or at the
// address their consent mails, and not an address core has not verified as
// theirs.
func TestAnAccountsConsentReachesNoFurther(t *testing.T) {
	captureMailerLogs(t)
	const school = "deniz@std.example.edu"
	grant := func(core *fakeConsents) *consent.Item { return &core.audiences[consent.PurposeEventInvitations][0] }
	for name, tc := range map[string]struct {
		change func(core *fakeConsents)
		closed string
		error  string
	}{
		"invitations alone":           {change: func(core *fakeConsents) { grant(core).TextVersion = consent.TextInvitationsOnly }},
		"due its renewal question":    {change: func(core *fakeConsents) { grant(core).RenewalDue = true }},
		"given for the address alone": {change: func(core *fakeConsents) { grant(core).Sub = "" }},
		"withdrawn":                   {change: func(core *fakeConsents) { core.audiences = nil }},
		"turned off at core": {change: func(core *fakeConsents) {
			core.refused = map[string]string{"club:duyuru " + school: consent.ReasonOptedOut}
		}},
		"another account's address":  {change: func(core *fakeConsents) { core.subs[school] = "7d3c1f6e-0000-4000-8000-000000000002" }},
		"an unverified address":      {change: func(core *fakeConsents) { delete(core.accounts, school); delete(core.subs, school) }},
		"the consent's address left": {closed: "deniz@example.com", error: "suppressed: unsubscribed"},
	} {
		t.Run(name, func(t *testing.T) {
			db := suppressionQueue(t)
			core := denizCore()
			if tc.change != nil {
				tc.change(core)
			}
			if tc.closed != "" {
				if _, err := db.Conn.Exec(context.Background(),
					`INSERT INTO mail_unsubscribes (address, stream, source) VALUES ($1, 'duyuru', 'link')`, tc.closed); err != nil {
					t.Fatal(err)
				}
			}
			want := tc.error
			if want == "" {
				want = "suppressed: no_announcement_consent"
			}
			m := gatedMailer(t, db, mailer.ConsentGate{Core: core}, purposesOn())
			task := enqueueToForm(t, db, m, initialTemplate, duyuruSend(true), answeredWith(school)...)
			if taken := gatedTurn(t, m); len(taken) != 0 {
				t.Errorf("taken %d, want none", len(taken))
			}
			if got := rowTo(t, db, task, school); got.status != "failed" || got.error != want || got.attempts != 0 {
				t.Errorf("%+v, want failed with %s", got, want)
			}
		})
	}
}

// The person's last word decides: who left the stream at any of their verified
// addresses, one they did not answer with among them, gets the send at none,
// until they turn the send's own category on themselves after that. A team's
// category is not the club's, and a team deleted since was turned on by nobody.
func TestAPersonsLastWordDecidesAboutAFormsAnnouncement(t *testing.T) {
	captureMailerLogs(t)
	const club, team, gone = "club:duyuru", "team:9b1f6c1e-0000-4000-8000-0000000000aa:duyuru", "team:9b1f6c1e-0000-4000-8000-0000000000bb:duyuru"
	closed := time.Now().Add(-2 * time.Hour)
	before, since := closed.Add(-time.Hour), closed.Add(time.Hour)
	for name, tc := range map[string]struct {
		closed, answered, category string
		turnedOn                   map[string]time.Time
		goes                       bool
	}{
		"left at the consent's address":          {closed: denizPrimary, answered: denizSchool, category: club},
		"left at the School's":                   {closed: denizSchool, answered: denizPrimary, category: club},
		"turned on, then left":                   {closed: denizPrimary, answered: denizSchool, category: club, turnedOn: map[string]time.Time{club: before}},
		"left, then turned it on":                {closed: denizPrimary, answered: denizSchool, category: club, turnedOn: map[string]time.Time{club: since}, goes: true},
		"left at the School's, then turned on":   {closed: denizSchool, answered: denizPrimary, category: club, turnedOn: map[string]time.Time{club: since}, goes: true},
		"the club's turned on, a team's send":    {closed: denizPrimary, answered: denizSchool, category: team, turnedOn: map[string]time.Time{club: since}},
		"the team's turned on, the team's send":  {closed: denizPrimary, answered: denizSchool, category: team, turnedOn: map[string]time.Time{team: since}, goes: true},
		"the team's turned on, the club's send":  {closed: denizPrimary, answered: denizSchool, category: club, turnedOn: map[string]time.Time{team: since}},
		"a team deleted since":                   {closed: denizPrimary, answered: denizSchool, category: gone, turnedOn: map[string]time.Time{club: since}},
		"somebody else's address, a team's send": {closed: "baska@example.com", answered: denizSchool, category: team, goes: true},
	} {
		t.Run(name, func(t *testing.T) {
			db := suppressionQueue(t)
			if _, err := db.Conn.Exec(context.Background(),
				`INSERT INTO mail_unsubscribes (address, stream, source, created_at) VALUES ($1, 'duyuru', 'link', $2)`, tc.closed, closed); err != nil {
				t.Fatal(err)
			}
			core := denizCore()
			core.goneCategory = gone
			core.turnedOn = map[string]time.Time{}
			for category, at := range tc.turnedOn {
				core.turnedOn[category+" "+denizSub] = at
			}
			m := gatedMailer(t, db, mailer.ConsentGate{Core: core}, purposesOn())
			purpose := duyuruSend(true)
			purpose.Category = &tc.category
			task := enqueueToForm(t, db, m, initialTemplate, purpose, answeredWith(tc.answered)...)
			var rows []database.MailQueue
			for range 4 { // whose the address is, whose the closed one, when it was turned on
				rows = append(rows, gatedTurn(t, m)...)
				mailer.WaitConsentFetches(m)
			}
			taken := takenTo(rows)
			if !tc.goes {
				if len(taken) != 0 {
					t.Errorf("taken %d, want none", len(taken))
				}
				expectHeld(t, db, "the form", task, tc.answered, "suppressed: unsubscribed")
				return
			}
			if len(taken) != 1 || taken[tc.answered].ID == uuid.Nil {
				t.Errorf("taken %d, want %s", len(taken), tc.answered)
			}
		})
	}
}

// Whoever left at one of the two addresses they answered with, and turned the
// announcements on themselves since, gets one mail and one inbox item; whoever
// only left gets neither. With the bulk preference check and without it.
func TestTheLastWordHoldsForTheMailAndTheInboxItem(t *testing.T) {
	captureMailerLogs(t)
	left := time.Now().Add(-16 * 24 * time.Hour)
	for name, tc := range map[string]struct {
		since, preferences bool
		// alone: they answered with the address they left at and no other.
		alone bool
		want  int
	}{
		"left":                                   {preferences: true},
		"left, then turned it on":                {since: true, preferences: true, want: 1},
		"left, no preference check":              {},
		"left, then turned it on, without check": {since: true, want: 1},
		"one address, left, then turned it on":   {since: true, preferences: true, alone: true, want: 1},
		// Without the check nobody tells the queue it is on again.
		"one address, left, then turned it on, without check": {since: true, alone: true},
	} {
		t.Run(name, func(t *testing.T) {
			db := suppressionQueue(t)
			if _, err := db.Conn.Exec(context.Background(),
				`INSERT INTO mail_unsubscribes (address, stream, source, created_at) VALUES ($1, 'duyuru', 'link', $2)`, denizSchool, left); err != nil {
				t.Fatal(err)
			}
			core, verdicts := denizCore(), preferenceCore()
			verdicts.accounts = map[string]string{denizPrimary: denizSub, denizSchool: denizSub}
			if tc.since {
				at := left.Add(10 * 24 * time.Hour)
				core.turnedOn = map[string]time.Time{"club:duyuru " + denizSub: at}
				verdicts.turnedOn = map[string]time.Time{denizSub: at}
			}
			opts := []mailer.Option{purposesOn()}
			if tc.preferences {
				opts = append(opts, mailer.WithPreferenceGate(mailer.PreferenceGate{On: true, Core: verdicts, Links: skynotifyLinks(t)}))
			}
			m := gatedMailer(t, db, mailer.ConsentGate{Core: core}, opts...)
			mailer.SetPreferenceTiming(m, time.Minute, 2*time.Second, 30*time.Second, 0, nil)
			people := answeredWith(denizSchool, denizPrimary)
			if tc.alone {
				people = people[:1]
			}
			accounts, err := m.ResolveInboxAccounts(context.Background(), duyuruSend(true), people)
			if err != nil {
				t.Fatal(err)
			}
			task := enqueueToFormWithInbox(t, db, m, initialTemplate, duyuruSend(true),
				&mailer.InboxSend{Type: mailer.InboxTypeOperator, Message: mailer.InboxMessage{Title: "Buluşma"}, Accounts: accounts}, people...)
			var taken []database.MailQueue
			for range 3 {
				taken = append(taken, gatedTurn(t, m)...)
				mailer.WaitPreferenceFetches(m)
				mailer.WaitConsentFetches(m)
			}
			if len(taken) != tc.want {
				t.Errorf("%d mails, want %d", len(taken), tc.want)
			}
			if n := count(t, db, `SELECT count(*)::int FROM inbox_items WHERE task_id = '`+task.String()+`' AND user_id = '`+denizSub+`'`); n != tc.want {
				t.Errorf("%d items, want %d", n, tc.want)
			}
			if n := count(t, db, `SELECT count(*)::int FROM mail_queue WHERE status = 'pending'`); n != 0 {
				t.Errorf("%d rows still wait", n)
			}
		})
	}
}

// Calls at the same time each get their own questions answered: none takes
// another's away and leaves it with nothing asked.
func TestInboxAccountsAreResolvedSideBySide(t *testing.T) {
	db := suppressionQueue(t)
	if _, err := db.Conn.Exec(context.Background(), `INSERT INTO mail_unsubscribes (address, stream, source) VALUES ($1, 'duyuru', 'link')`, denizSchool); err != nil {
		t.Fatal(err)
	}
	core := denizCore()
	core.pause = 20 * time.Millisecond
	m := gatedMailer(t, db, mailer.ConsentGate{Core: core}, purposesOn())
	start := make(chan struct{})
	var calls sync.WaitGroup
	for i := range 24 {
		calls.Go(func() {
			<-start
			if _, err := m.ResolveInboxAccounts(context.Background(), duyuruSend(true), answeredWith(fmt.Sprintf("kisi%d@example.com", i))); err != nil {
				t.Errorf("call %d: %v", i, err)
			}
		})
	}
	close(start)
	calls.Wait()
}

// While core does not answer whose an address closed meanwhile is, the person's
// other address waits, however the send stands; once it does, it is theirs.
func TestAClosedAddressWaitsForWhoseItIs(t *testing.T) {
	captureMailerLogs(t)
	db := suppressionQueue(t)
	core := denizCore()
	m := gatedMailer(t, db, mailer.ConsentGate{Core: core}, purposesOn())
	task := enqueueToForm(t, db, m, initialTemplate, duyuruSend(true), answeredWith(denizPrimary)...)
	if taken := mailer.Turn(context.Background(), m); len(taken) != 0 { // core is asked whose the primary is
		t.Fatalf("taken %d before core answered", len(taken))
	}
	mailer.WaitConsentFetches(m)
	if _, err := db.Conn.Exec(context.Background(), `INSERT INTO mail_unsubscribes (address, stream, source) VALUES ($1, 'duyuru', 'link')`, denizSchool); err != nil {
		t.Fatal(err)
	}
	core.set(func(f *fakeConsents) { f.resolveDown = true })
	mailer.SetConsentTiming(m, time.Minute, 2*time.Second, 0, 0, nil)
	for range 2 {
		if taken := gatedTurn(t, m); len(taken) != 0 {
			t.Errorf("taken %d while core is down, want none", len(taken))
		}
		mailer.WaitConsentFetches(m)
		waitingRow(t, db, task, denizPrimary, -time.Minute) // due at once: core is asked again
	}
	core.set(func(f *fakeConsents) { f.resolveDown = false })
	if taken := append(gatedTurn(t, m), gatedTurn(t, m)...); len(taken) != 0 {
		t.Errorf("taken %d, want none", len(taken))
	}
	expectHeld(t, db, "the form", task, denizPrimary, "suppressed: unsubscribed")
}

// The rule is a Forms source's duyuru's alone: its islem send goes to every
// respondent, and so does a duyuru to people who are no Forms source's while
// SKYNOTIFY_LIST_CONSENT is off. Core is asked about neither.
func TestTheRespondentRuleHoldsNothingElse(t *testing.T) {
	captureMailerLogs(t)
	db := suppressionQueue(t)
	core := respondentsCore()
	m := gatedMailer(t, db, mailer.ConsentGate{Core: core}, purposesOn())
	mailer.PrepareTurns(m, 30) // room for the eleven bulk rows in one turn
	enqueueToForm(t, db, m, initialTemplate, islemSend(), respondents()...)
	enqueuePurposed(t, m, duyuruSend(true), respondents()...)
	queueToOne(t, m, formsTemplate, islemSend(), false, "Misafir", "misafir@example.com")
	if taken := mailer.Turn(context.Background(), m); len(taken) != 11 {
		t.Errorf("taken %d, want all eleven", len(taken))
	}
	if asked := core.calls(); len(asked) != 0 {
		t.Errorf("core asked %v", asked)
	}
}

// Core not answering holds no respondent for good: each waits, the Member too.
func TestAFormsAnnouncementWaitsForCore(t *testing.T) {
	captureMailerLogs(t)
	db := suppressionQueue(t)
	m := gatedMailer(t, db, mailer.ConsentGate{Core: &fakeConsents{down: true}}, purposesOn())
	task := enqueueToForm(t, db, m, initialTemplate, duyuruSend(true), respondents()...)
	if taken := gatedTurn(t, m); len(taken) != 0 {
		t.Errorf("taken %d, want none", len(taken))
	}
	for _, r := range respondents() {
		waitingRow(t, db, task, r.Email, 50*time.Second)
	}
}

// A core that does not say who is a Member exempts no one: a respondent with
// an account and without a consent waits, backed off, and is closed undecided
// after 48 hours; the consented go and the guest without one is held. A
// list's account holder still goes, and so does Forms' own mail.
func TestACoreThatDoesNotSayWhoIsAMemberExemptsNoRespondent(t *testing.T) {
	captureMailerLogs(t)
	db := suppressionQueue(t)
	core := respondentsCore()
	core.memberUnsaid = true
	m := gatedMailer(t, db, mailer.ConsentGate{ListConsent: true, Core: core}, purposesOn())
	mailer.PrepareTurns(m, 20)
	task := enqueueToForm(t, db, m, initialTemplate, duyuruSend(true), respondents()...)
	toAccount := queueToOne(t, m, initialTemplate, duyuruSend(true), true, "Uye", "uye@example.com")
	confirmation := queueToOne(t, m, formsTemplate, islemSend(), false, "Hesapli", "hesapli@example.com")

	sent := map[uuid.UUID][]string{}
	for _, row := range gatedTurn(t, m) {
		sent[row.TaskID] = append(sent[row.TaskID], row.RecipientEmail)
	}
	if len(sent[task]) != 2 || len(sent[toAccount]) != 1 || len(sent[confirmation]) != 1 {
		t.Errorf("taken %v, want the two who consented, the mail to an account and the confirmation", sent)
	}
	unsaid := []string{"Uye@example.com", "hesapli@example.com"}
	for _, email := range unsaid {
		waitingRow(t, db, task, email, 50*time.Second)
	}
	if got := rowTo(t, db, task, "misafir@example.com"); got.error != "suppressed: no_announcement_consent" {
		t.Errorf("the guest without consent: %+v", got)
	}

	if _, err := db.Conn.Exec(context.Background(),
		`UPDATE mail_queue SET created_at = NOW() - INTERVAL '49 hours', next_attempt_at = NOW() WHERE task_id = $1 AND status = 'pending'`, task); err != nil {
		t.Fatal(err)
	}
	if taken := gatedTurn(t, m); len(taken) != 0 {
		t.Errorf("after 48 hours: taken %d, want none", len(taken))
	}
	for _, email := range unsaid {
		if got := rowTo(t, db, task, email); got.status != "failed" || got.error != "consent: unavailable" || got.attempts != 0 {
			t.Errorf("%s after 48 hours: %+v, want failed, consent: unavailable", email, got)
		}
	}
}

// SKYNOTIFY_LIST_CONSENT off (the default): a list's mail goes to every
// address as before, and core is not asked.
func TestListConsentOffSendsAsBefore(t *testing.T) {
	captureMailerLogs(t)
	db := suppressionQueue(t)
	core := announcementCore()
	m := gatedMailer(t, db, mailer.ConsentGate{Core: core})
	enqueueToList(t, m, consentList(t, db))
	if taken := mailer.Turn(context.Background(), m); len(taken) != 6 {
		t.Errorf("taken %d, want all six", len(taken))
	}
	if asked := core.calls(); len(asked) != 0 {
		t.Errorf("core asked %v", asked)
	}
}

// Core not answering: no list recipient is dropped. One whose consent core
// still shows goes; the others, the member among them, wait for core.
func TestAListAnnouncementWithoutCoreWaits(t *testing.T) {
	captureMailerLogs(t)
	for name, core := range map[string]*fakeConsents{"core down": {down: true}, "resolve down": nil} {
		t.Run(name, func(t *testing.T) {
			if core == nil {
				core = announcementCore()
				core.resolveDown = true
			}
			db := suppressionQueue(t)
			m := gatedMailer(t, db, mailer.ConsentGate{ListConsent: true, Core: core})
			task := enqueueToList(t, m, consentList(t, db))
			taken := takenTo(gatedTurn(t, m))
			waiting := []string{"Uye@example.com", "misafir@example.com", "eski@example.com"}
			if core.resolveDown {
				if len(taken) != 1 || taken["rizali@example.com"].ID == uuid.Nil {
					t.Errorf("taken %v, want the guest whose consent core holds", taken)
				}
			} else {
				if len(taken) != 0 {
					t.Errorf("taken %v, want none", taken)
				}
				waiting = append(waiting, "rizali@example.com")
			}
			for _, email := range waiting {
				waitingRow(t, db, task, email, 0)
			}
		})
	}
}

// SKYNOTIFY_PROMOTIONAL and SKYNOTIFY_LIST_CONSENT are off unless they say on;
// anything else stops startup.
func TestTheConsentSwitches(t *testing.T) {
	gate, err := mailer.ConsentGateFromEnv(getenv(map[string]string{}))
	if err != nil || gate.Promotional || gate.ListConsent {
		t.Errorf("unset: %+v %v, want both off", gate, err)
	}
	gate, err = mailer.ConsentGateFromEnv(getenv(map[string]string{"SKYNOTIFY_PROMOTIONAL": " On ", "SKYNOTIFY_LIST_CONSENT": "on"}))
	if err != nil || !gate.Promotional || !gate.ListConsent {
		t.Errorf("on: %+v %v", gate, err)
	}
	for _, name := range []string{"SKYNOTIFY_PROMOTIONAL", "SKYNOTIFY_LIST_CONSENT"} {
		if _, err := mailer.ConsentGateFromEnv(getenv(map[string]string{name: "yes"})); err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("%s=yes: %v, want startup stopped", name, err)
		}
	}
}

// A promotional mail's footer line says what its link does: it withdraws
// the promotional consent.
func TestThePromotionalFooterLine(t *testing.T) {
	if got := mailer.PlainWithUnsubscribeFooter("Metin", ayseWithdraw); got != "Metin\n\nTanıtım içerikli e-postaları almak istemiyorsan: İzni geri al <"+ayseWithdraw+">\n" {
		t.Errorf("plain %q", got)
	}
	if got := mailer.HTMLWithUnsubscribeFooter("<p>x</p>", ayseWithdraw); !strings.Contains(got, ">İzni geri al</a>") {
		t.Errorf("html %q", got)
	}
	if got := mailer.PlainWithUnsubscribeFooter("Metin", "https://x.example.org/u/a"); !strings.Contains(got, "Abonelikten çık") {
		t.Errorf("a duyuru link's line %q", got)
	}
}

// A list's mail its sender stated is about the list's own event or work
// (own_event_statement) goes to every address, with or
// without an account or a consent, and core is not asked.
func TestAListsOwnEventMailNeedsNoConsent(t *testing.T) {
	captureMailerLogs(t)
	db := suppressionQueue(t)
	core := announcementCore()
	m := gatedMailer(t, db, mailer.ConsentGate{ListConsent: true, Core: core})
	list := consentList(t, db)
	purpose, category, own := mailer.PurposeDuyuru, "club:duyuru", true
	task, err := m.Enqueue(context.Background(), database.CreateMailTaskParams{
		SentBy: laneSender, TemplateID: &initialTemplate, MailListID: &list, BodyVariables: []byte(`{}`),
		Purpose: &purpose, Category: &category, OwnEventStatement: &own,
	})
	if err != nil {
		t.Fatal(err)
	}
	if taken := mailer.Turn(context.Background(), m); len(taken) != 6 {
		t.Errorf("taken %d, want all six", len(taken))
	}
	if asked := core.calls(); len(asked) != 0 {
		t.Errorf("core asked %v", asked)
	}
	if got := rowTo(t, db, task, "misafir@example.com"); got.error != "" {
		t.Errorf("the guest without consent: %+v", got)
	}
}

// SKYNOTIFY_PROMOTIONAL=on needs purposes, List-Unsubscribe and a duyuru lane
// that writes it, SKYNOTIFY_LIST_CONSENT=on purposes; anything less stops
// startup. Off asks for nothing.
func TestPromotionalNeedsItsWayOut(t *testing.T) {
	graph := map[mailer.Lane]mailer.LaneConfig{mailer.LaneDuyuru: {Transport: mailer.TransportGraph}}
	off := map[mailer.Lane]mailer.LaneConfig{mailer.LaneDuyuru: {Transport: mailer.TransportOff}}
	for _, tc := range []struct {
		name  string
		gate  mailer.ConsentGate
		lanes mailer.SendLanes
		want  string
	}{
		{"off", mailer.ConsentGate{}, mailer.SendLanes{}, ""},
		{"list consent without purposes", mailer.ConsentGate{ListConsent: true}, mailer.SendLanes{}, "SKYNOTIFY_MAIL_PURPOSE"},
		{"list consent with purposes", mailer.ConsentGate{ListConsent: true}, mailer.SendLanes{Purpose: true}, ""},
		{"all there", mailer.ConsentGate{Promotional: true}, mailer.SendLanes{Purpose: true, ListUnsubscribe: true, Lanes: graph}, ""},
		{"no purposes", mailer.ConsentGate{Promotional: true}, mailer.SendLanes{ListUnsubscribe: true, Lanes: graph}, "SKYNOTIFY_MAIL_PURPOSE"},
		{"no List-Unsubscribe", mailer.ConsentGate{Promotional: true}, mailer.SendLanes{Purpose: true, Lanes: graph}, "SKYNOTIFY_LIST_UNSUBSCRIBE"},
		{"the duyuru lane off", mailer.ConsentGate{Promotional: true}, mailer.SendLanes{Purpose: true, ListUnsubscribe: true, Lanes: off}, "SKYNOTIFY_SEND_DUYURU"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.gate.CheckWith(tc.lanes)
			if (tc.want == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), tc.want)) {
				t.Errorf("%v, want %q", err, tc.want)
			}
		})
	}
}

// A row older than 48 hours whose answer the cache does not hold (a cold
// cache, a healthy core) is asked about, not closed: only core failing
// closes it.
func TestAnOldRowIsAskedAboutWhileCoreIsHealthy(t *testing.T) {
	captureMailerLogs(t)
	db := suppressionQueue(t)
	m := gatedMailer(t, db, mailer.ConsentGate{Promotional: true, Core: promotionalAudience()})
	promo := enqueuePurposed(t, m, duyuruSend(false), mailer.RecipientInfo{FullName: "Ayşe", Email: "ayse@example.com"})
	if _, err := db.Conn.Exec(context.Background(),
		`UPDATE mail_queue SET created_at = NOW() - INTERVAL '49 hours' WHERE task_id = $1`, promo); err != nil {
		t.Fatal(err)
	}
	if taken := gatedTurn(t, m); len(taken) != 1 {
		t.Errorf("taken %d, want Ayşe's: core answered", len(taken))
	}
	if got := rowTo(t, db, promo, "ayse@example.com"); got.error != "" {
		t.Errorf("Ayşe: %+v", got)
	}
}
