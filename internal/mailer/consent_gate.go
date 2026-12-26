package mailer

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/rs/zerolog"
	"github.com/skylab-kulubu/skynotify-backend/internal/consent"
	"github.com/skylab-kulubu/skynotify-backend/internal/database"
	"github.com/skylab-kulubu/skynotify-backend/internal/unsubscribe"
)

// The contact consents applied (README, "Tanıtım
// postası ve hesapsız liste alıcısı"). Four kinds of duyuru mail go only to
// people core holds a consent for:
//
//   - a promotional mail (a duyuru send with commercial_content_absent
//     false: its main purpose is promoting a product or a service, such as
//     a discount code, a company's job posting, a sale or a raffle) goes
//     only to an address in core's promotional audience, and carries that
//     grant's withdraw link as its List-Unsubscribe and footer link: one
//     click ends the promotional consent. Always applied, whatever the
//     switches say now, so that a promotional mail queued while they were
//     on never goes to everyone;
//   - a duyuru mail to a Forms source's respondents goes to a respondent who
//     is neither a Member nor a member of the current membership year, with an
//     account or without, only with the announcement consent of the next rule.
//     An account's own consent covers each address core has verified as its
//     person's (a form answered with the School e-mail); a consent given for
//     an address covers it alone. One mail a person, whatever lets it go
//     (one_mail_a_person.go).
//     Always applied, whatever the switches say. The two go without it, a year
//     member at the address of their record though it has no account: who
//     turned the mail off is held by core's preference (preference_gate.go) or
//     by SkyNotify's own unsubscribe record. Only core's own word makes a
//     respondent either (consent.Match): what it does not say never lifts the
//     consent;
//   - a News send's mail to a member who has no account goes to the address of
//     their record while core says it is a member's of the current membership
//     year, whatever the switches say. An address that is not any more (the
//     record was cancelled, the year is over) gets it only with the
//     announcement consent of the next rule. One that has become an account's
//     since the mail was queued obeys that account's preference for the send's
//     own category, as core says it now: no consent goes past the person's no;
//   - with SKYNOTIFY_LIST_CONSENT on, any other duyuru mail (to an internal
//     list, a person's mail to one address, an approved send; a list's
//     queued before purposes too), to an address
//     that is no account's (core's recipients:resolve), goes only to an
//     address in core's event_invitations audience on a text that covers
//     announcements (not davet-v1), and not to one due
//     its renewal question. The switch keeps its name from its first scope,
//     the list. A Keycloak group's members and a News send's other recipients
//     are accounts, and a row that knows its recipient's account is not held.
//     Nor is an islem mail (a service's, such as Forms' confirmations, or a
//     person's stated transactional), a test mail to its own sender
//     (self_test), or a list or group mail its sender stated is about the
//     list's own event or work (own_event_statement): that still goes in the duyuru stream, with its way out.
//
// The check is made where the dispatcher takes the bulk rows, in the same
// transaction and before the send budget counts them, every turn: a consent
// withdrawn after the send was queued holds the mail too. Core is never
// asked inside that transaction or under the budget's lock: the gate reads what core said from a cache (consentCacheTTL), and
// what it does not know yet is fetched after the transaction, in the
// background (at most consentRoundTimeout), the next rows' with it
// (ask_together.go), while the dispatcher goes on.
//
//   - Held: a row core's answer says no to is written failed with nothing
//     tried, its error counted skipped (suppressedErrorPrefix), never sent.
//   - Waiting: a row whose answer is not known yet (not fetched, or core did
//     not answer) goes back to pending, nothing tried and nothing counted,
//     and is taken again later: at once while the answer is being fetched,
//     with a backoff by its age while core does not answer (a circuit
//     breaker keeps core unasked for consentBreakerOpen after a failure).
//     Not knowing a consent is not its absence: a list's member is never
//     held because core was down. A row that waited consentUndecidedAfter of
//     core's failure, from its first (its breaker open), is written failed,
//     consent: unavailable (no suppressed: prefix: it was never decided). A respondent's row waits the same way, breaker
//     open or not, while core knows their account and does not say whether it
//     is a Member's, unless they consented. A core that says nothing of the
//     membership year holds nothing up: nobody is its member then.
//
// Every duyuru mail is queued in the bulk lane, so the system lane is not
// checked; its rows are handed to the workers before the bulk lane is taken.

const (
	// noPromotionalConsentError: the address gave no promotional consent.
	noPromotionalConsentError = suppressedErrorPrefix + "no_promotional_consent"
	// noAnnouncementConsentError: an address without an account (a News
	// send's: that is no year member's), or a Forms source's respondent who
	// is no Member and no year member, gave no consent to the club's
	// announcements ("duyuru rızası yok").
	noAnnouncementConsentError = suppressedErrorPrefix + "no_announcement_consent"
	// consentUndecidedError: core did not answer for consentUndecidedAfter,
	// so no consent is known; not skipped, undecided.
	consentUndecidedError = "consent: unavailable"
)

// clubAnnouncements is the category of a send that names none.
const clubAnnouncements = "club:duyuru"

const (
	// consentRoundTimeout bounds one fetch from core (a
	// turn waits at most 5 seconds).
	consentRoundTimeout = 5 * time.Second
	// consentCacheTTL is how long an answer is used: a consent withdrawn
	// counts at most this late, well within Google's and Yahoo's two days.
	consentCacheTTL = 60 * time.Second
	// consentBreakerOpen is how long core is not asked after it failed.
	consentBreakerOpen = 30 * time.Second
	// consentUndecidedAfter is how long a row waits for core's answer.
	consentUndecidedAfter = 48 * time.Hour
	// consentFetchDelay is how soon a row waiting for a fetch under way is
	// taken again.
	consentFetchDelay = time.Second
)

// ConsentReader is what the gate asks core (consent.Client).
type ConsentReader interface {
	Audience(ctx context.Context, purpose string) ([]consent.Item, error)
	Matched(ctx context.Context, category string, addresses []string) (map[string]consent.Match, error)
}

// ConsentGate is the gate's configuration (ConsentGateFromEnv).
type ConsentGate struct {
	// Promotional is SKYNOTIFY_PROMOTIONAL: a duyuru send may say it is
	// promotional (commercial_content_absent false). Off, it is refused.
	Promotional bool
	// ListConsent is SKYNOTIFY_LIST_CONSENT: a duyuru mail's address without
	// an account needs the announcement consent, whatever the send (named
	// for its first scope, the list).
	ListConsent bool
	// Core is nil without CORE_URL: then nothing a consent holds is sent.
	Core ConsentReader
}

const (
	// PromotionalEnv lets a duyuru send be promotional: off (the default,
	// also when unset) or on.
	PromotionalEnv = "SKYNOTIFY_PROMOTIONAL"
	// ListConsentEnv holds a duyuru mail's address without an account to
	// the announcement consent: off (the default, also when unset) or on.
	ListConsentEnv = "SKYNOTIFY_LIST_CONSENT"
)

// ConsentGateFromEnv reads both switches; anything but off or on stops
// startup.
func ConsentGateFromEnv(getenv func(string) string) (ConsentGate, error) {
	var gate ConsentGate
	for name, on := range map[string]*bool{PromotionalEnv: &gate.Promotional, ListConsentEnv: &gate.ListConsent} {
		switch raw := strings.ToLower(strings.TrimSpace(getenv(name))); raw {
		case "", "off":
		case "on":
			*on = true
		default:
			return ConsentGate{}, fmt.Errorf("%s must be off or on, not %q", name, raw)
		}
	}
	return gate, nil
}

// CheckWith says whether the gate can run with lanes: a promotional mail
// must carry its withdraw link both ways (footer and RFC 8058 header), so
// SKYNOTIFY_PROMOTIONAL=on needs SKYNOTIFY_MAIL_PURPOSE=on (a send names its
// purpose, and the visible footer line is added), SKYNOTIFY_LIST_UNSUBSCRIBE=on
// and a duyuru lane that is not off (List-Unsubscribe is written only
// there). Anything less stops startup: SkyNotify never says promotional sends
// are on while their mail would go out without its one-click way out.
//
// SKYNOTIFY_LIST_CONSENT=on needs SKYNOTIFY_MAIL_PURPOSE=on too: without
// purposes no send can state that it is about the list's own event, so the
// gate would hold every such mail to a guest.
func (g ConsentGate) CheckWith(lanes SendLanes) error {
	if g.ListConsent && !lanes.Purpose {
		return fmt.Errorf("%s=on needs %s=on", ListConsentEnv, PurposeEnv)
	}
	if !g.Promotional {
		return nil
	}
	switch {
	case !lanes.Purpose:
		return fmt.Errorf("%s=on needs %s=on", PromotionalEnv, PurposeEnv)
	case !lanes.ListUnsubscribe:
		return fmt.Errorf("%s=on needs %s=on", PromotionalEnv, ListUnsubscribeEnv)
	case lanes.Lane(LaneDuyuru).Transport == TransportOff:
		return fmt.Errorf("%s=on needs %s=graph or xoauth2: List-Unsubscribe is written only on the duyuru lane", PromotionalEnv, sendEnv(LaneDuyuru))
	}
	return nil
}

// WithConsentGate applies the contact consents (ConsentGateFromEnv). Without
// it both switches are off and no reader is set: a promotional mail is
// never sent.
func WithConsentGate(gate ConsentGate) Option {
	return func(m *mailerImpl) { m.consents = gate }
}

// PromotionalAvailable says SKYNOTIFY_PROMOTIONAL is on: a duyuru send may be
// promotional.
func (m *mailerImpl) PromotionalAvailable() bool { return m.consents.Promotional }

// ListConsentAvailable says SKYNOTIFY_LIST_CONSENT is on: every duyuru's
// address without an account needs the announcement consent.
func (m *mailerImpl) ListConsentAvailable() bool { return m.consents.ListConsent }

// consentCache is what core said, shared by the dispatcher and the fetch
// that runs after its transaction.
type consentCache struct {
	mu sync.Mutex
	// promotional: address → withdraw link; invited: the addresses whose
	// announcement consent counts; accounts: category and address
	// (verdictKey) → whose core says it is. Each with when it was read.
	promotional   map[string]string
	promotionalAt time.Time
	invited       map[string]bool
	// grants: account → the address its own announcement consent mails, one
	// of invited: read together, at invitedAt.
	grants    map[string]string
	invitedAt time.Time
	accounts  map[string]cachedAccount
	// openUntil: core failed, and is not asked again before then; failing is
	// since when it has (failingSince).
	openUntil, failing time.Time
	// needs is what the dispatcher's last turns found unknown, for its next
	// fetch; a caller that asks at once keeps its own (consentsNow).
	needs consentNeeds
	// fetching: a fetch is under way.
	fetching bool
	// size is how many recipients a question of the next fetch holds.
	size askSize

	ttl, roundTimeout, breakerOpen, fetchDelay time.Duration
	now                                        func() time.Time
}

type cachedAccount struct {
	consent.Match
	at time.Time
}

// exempts says the account gets a duyuru without the announcement consent: any
// account does, but a Forms source's respondent only as a Member or as a
// member of the membership year, and the latter without an account too; and a
// News send's recipient without one only as the latter.
func (a cachedAccount) exempts(row gatedRow) bool {
	switch {
	case row.respondent:
		return a.Member || a.YearMember
	case row.news:
		return a.YearMember
	}
	return a.Matched
}

// consentNeeds is what a fetch reads.
type consentNeeds struct {
	promotional, invited bool
	// addresses: category → the addresses to ask about in it.
	addresses map[string]map[string]bool
	// closed are those among them that closed a stream (verdictKey).
	closed map[string]bool
}

func (n consentNeeds) empty() bool { return !n.promotional && !n.invited && len(n.addresses) == 0 }

func newConsentCache() *consentCache {
	return &consentCache{accounts: map[string]cachedAccount{}, size: askSize{most: consent.ResolveBatch}, ttl: consentCacheTTL, roundTimeout: consentRoundTimeout,
		breakerOpen: consentBreakerOpen, fetchDelay: consentFetchDelay, now: time.Now}
}

func (c *consentCache) fresh(at time.Time) bool { return !at.IsZero() && c.now().Sub(at) < c.ttl }

// lately says an answer read at at is good for a while yet: a round asking about
// others leaves it.
func (c *consentCache) lately(at time.Time) bool { return !at.IsZero() && c.now().Sub(at) < c.ttl/2 }

// ask notes that whose address is is not known in category, for the next fetch.
func (n *consentNeeds) ask(category, address string) {
	if n.addresses == nil {
		n.addresses = map[string]map[string]bool{}
	}
	if n.addresses[category] == nil {
		n.addresses[category] = map[string]bool{}
	}
	n.addresses[category][address] = true
}

// askAbout notes row's address for the next fetch in every category its
// decision may need: whose it is, and a respondent's send's own at once, so that
// one who left and turned it on since does not wait for a second answer.
func (n *consentNeeds) askAbout(row gatedRow) {
	n.ask(row.asked(), row.address)
	if row.respondent {
		n.ask(cmp.Or(row.sendCategory, clubAnnouncements), row.address)
	}
}

// gatedRow is a claimed row the gate decides about.
type gatedRow struct {
	id uuid.UUID
	// task is the row's send; read for a respondent alone.
	task    uuid.UUID
	address string
	queued  time.Time
	// respondent: a Forms source's respondent, whom an account alone does not
	// exempt from the announcement consent.
	respondent bool
	// news: a News send's recipient without an account, whom only the
	// membership year exempts from it.
	news bool
	// category is the category core is asked about the address in: a News
	// send's own, club:duyuru for every other (empty).
	category string
	// sendCategory is a respondent's send's own category, which the person may
	// have turned on themselves (settlePersons); empty is club:duyuru.
	sendCategory string
	// unsaid: core answered without the part the decision needs, so asking
	// again at once would not help.
	unsaid bool
	// person is the account a respondent's address belongs to (uuid.Nil: core
	// names none), consented the address that account's own consent mails, empty
	// without one, and granted says the row goes by that consent alone.
	person    uuid.UUID
	consented string
	granted   bool
}

// asked is the category core is asked about the row's address in. Whose an
// address is and Member do not depend on it, and a team deleted since would
// fail the question: only a News send, whose category is the club's when it
// has recipients without an account, asks in its own.
func (r gatedRow) asked() string {
	if r.category == "" {
		return clubAnnouncements
	}
	return r.category
}

// asksIn says the gate asks core about the row's address in category: the
// category whose it is is asked in, or a respondent's send's own (settlePersons).
func (r gatedRow) asksIn(category string) bool {
	return r.asked() == category || (r.respondent && cmp.Or(r.sendCategory, clubAnnouncements) == category)
}

// verdict is what the gate decides about a row.
type verdict struct {
	held    map[uuid.UUID]string
	links   map[uuid.UUID]string
	waiting []gatedRow
	// persons are the respondents' rows that go and whose account core names:
	// settlePersons holds those who left the stream at another address, and
	// oneMailAPerson decides which of a person's rows goes.
	persons []gatedRow
	// members is how many respondents' rows passed this gate this turn without
	// a consent, as Members; yearMembers how many of them, and of the News
	// sends' recipients without an account, as members of the membership year
	// alone. Not how many mails go: the preference check and the send budget
	// come after, and a row taken again counts again.
	members, yearMembers int
}

// gateConsents decides (in q's transaction, from the cache alone) about the
// bulk rows this process just took that a contact consent applies to: it
// writes the held failed, puts the waiting back, gives the promotional ones
// their withdraw link and returns the rows to send, and whose the respondents'
// among them are (oneMailAPerson).
func (m *mailerImpl) gateConsents(ctx context.Context, q *database.Queries, logger *zerolog.Logger, rows []database.MailQueue) ([]database.MailQueue, []gatedRow, error) {
	if len(rows) == 0 {
		return rows, nil, nil
	}
	ids := make([]uuid.UUID, 0, len(rows))
	for _, row := range rows {
		ids = append(ids, row.ID)
	}
	found, err := q.GetConsentGateClaimedRows(ctx, database.GetConsentGateClaimedRowsParams{Ids: ids, ClaimedBy: m.claimant})
	if err != nil {
		return nil, nil, fmt.Errorf("read the sends contact consents apply to: %w", err)
	}
	var promotional, announcements []gatedRow
	tests := map[uuid.UUID]bool{}
	tasks := make(map[uuid.UUID]uuid.UUID, len(rows))
	for _, row := range rows {
		tasks[row.ID] = row.TaskID
	}
	for _, row := range found {
		tests[row.ID] = row.TestSend
		gated, need := m.gatedRowOf(row)
		gated.task = tasks[row.ID]
		switch need {
		case consentPromotional:
			promotional = append(promotional, gated)
		case consentAnnouncement:
			announcements = append(announcements, gated)
		}
	}
	if len(promotional) == 0 && len(announcements) == 0 {
		return rows, nil, nil
	}

	needs := &m.consentCache.needs
	v := m.consentCache.decide(needs, promotional, announcements)
	if err := m.settlePersons(ctx, q, m.consentCache, needs, &v); err != nil {
		return nil, nil, err
	}
	if v.members > 0 {
		// Who is a Member is core's to define: a definition that grows shows
		// here, not only in who gets the mail.
		logger.Info().Int("count", v.members).
			Msg("Respondents' rows taken this turn that need no consent, as Members (core): not how many mails go, the preference check and the budget come next")
	}
	if v.yearMembers > 0 {
		logger.Info().Int("count", v.yearMembers).
			Msg("Rows taken this turn that need no consent, as members of the membership year (core): not how many mails go, the preference check and the budget come next")
	}
	if err := m.writeHeld(ctx, q, logger, v.held); err != nil {
		return nil, nil, err
	}
	if err := m.writeWaiting(ctx, q, logger, v.waiting); err != nil {
		return nil, nil, err
	}
	// A test mail carries no one's own link: its sample link is in its body
	// (test_mail.go).
	for id := range v.links {
		if tests[id] {
			delete(v.links, id)
		}
	}
	if len(v.links) > 0 {
		linkIDs := make([]uuid.UUID, 0, len(v.links))
		linkValues := make([]string, 0, len(v.links))
		for id, link := range v.links {
			linkIDs = append(linkIDs, id)
			linkValues = append(linkValues, link)
		}
		if _, err := q.SetClaimedRowsUnsubscribeURL(ctx, database.SetClaimedRowsUnsubscribeURLParams{
			Ids: linkIDs, Links: linkValues, ClaimedBy: m.claimant,
		}); err != nil {
			return nil, nil, fmt.Errorf("give promotional mail its withdraw link: %w", err)
		}
	}
	waiting := make(map[uuid.UUID]bool, len(v.waiting))
	for _, row := range v.waiting {
		waiting[row.id] = true
	}
	kept := make([]database.MailQueue, 0, len(rows))
	for _, row := range rows {
		if _, ok := v.held[row.ID]; ok || waiting[row.ID] {
			continue
		}
		if link, ok := v.links[row.ID]; ok {
			row.ListUnsubscribeUrl = &link
		}
		kept = append(kept, row)
	}
	return kept, v.persons, nil
}

// gatedRowOf is row as the gate decides about it, and which consent it needs.
func (m *mailerImpl) gatedRowOf(row database.GetConsentGateClaimedRowsRow) (gatedRow, consentNeed) {
	if m.checkRow != nil {
		m.checkRow(row.ID)
	}
	gated := gatedRow{id: row.ID, address: consent.NormalizeAddress(row.RecipientEmail), queued: m.consentCache.now()}
	if row.CreatedAt != nil {
		gated.queued = *row.CreatedAt
	}
	gated.respondent, gated.news = row.ToForm, row.News
	if row.ToForm && row.Category != nil {
		gated.sendCategory = *row.Category
	}
	if row.News && row.RecipientSub == nil && row.Category != nil {
		gated.category = *row.Category
	}
	return gated, m.consentNeedOf(consentFacts{
		promotional: row.Promotional, key: row.Key, system: row.System, toList: row.ToList, toForm: row.ToForm, news: row.News, purpose: row.Purpose,
		hasAccount: row.RecipientSub != nil, ownEvent: row.OwnEvent, test: row.SelfTest || row.TestSend, priority: Priority(row.Priority),
	})
}

// consentNeed is which contact consent a row's mail needs.
type consentNeed int

const (
	consentNone consentNeed = iota
	consentPromotional
	consentAnnouncement
)

// consentFacts is what the rule reads of a row and its send
// (GetConsentGateClaimedRows; a send counted before it is queued,
// skip_count.go).
type consentFacts struct {
	// promotional: a duyuru send with commercial_content_absent false.
	promotional bool
	key         *string
	system      bool
	// toList: the send is to an internal list.
	toList bool
	// toForm: the send is to a Forms source's respondents.
	toForm bool
	// news: the send is a News record's.
	news       bool
	purpose    *string
	hasAccount bool
	// ownEvent: a list's or a group's send stated to be about the list's
	// own event or work.
	ownEvent bool
	// test: a test mail, to its own sender or to addresses they picked.
	test     bool
	priority Priority
}

// consentNeedOf is the rule the gate applies: which consent the mail needs,
// if any.
func (m *mailerImpl) consentNeedOf(f consentFacts) consentNeed {
	switch {
	// Before account mail: a promotional mail is held whatever its
	// template, a System template's too.
	case f.promotional:
		return consentPromotional
	// Before account mail too, and whatever the switches say: the sender
	// called the mail duyuru, whatever its template. That the row knows the
	// respondent's account says nothing of a Member, so it is not read.
	case f.toForm && isDuyuruPurpose(f.purpose) && !f.test:
		return consentAnnouncement
	// Whatever the switches say too: only the membership year sends News to an
	// address without an account.
	case f.news && isDuyuruPurpose(f.purpose) && !f.hasAccount && !f.test:
		return consentAnnouncement
	case AccountMail(f.key, f.system):
	// A duyuru mail, or a list's queued before purposes, to an address
	// the row knows no account for. A list's or a group's mail stated
	// to be about the list's own event or work goes without the consent
	// (the query counts the statement on no other send), in the duyuru
	// stream still; a test mail goes to its own sender or to addresses they
	// picked (test_mail.go). A send without a purpose to no list (queued
	// before purposes) is not read at all.
	case m.consents.ListConsent && (f.toList || isDuyuruPurpose(f.purpose)) && !f.hasAccount &&
		!f.ownEvent && !f.test &&
		LaneOf(m.lanes.purposeOf(f.purpose), f.key, f.system, f.priority) == LaneDuyuru:
		return consentAnnouncement
	}
	return consentNone
}

// isDuyuruPurpose says a send's purpose is duyuru.
func isDuyuruPurpose(purpose *string) bool { return purpose != nil && *purpose == PurposeDuyuru }

// decide sorts the rows by what the cache knows, and notes in needs, which c's
// lock guards when it is c's, what it does not.
func (c *consentCache) decide(needs *consentNeeds, promotional, announcements []gatedRow) verdict {
	c.mu.Lock()
	defer c.mu.Unlock()
	v := verdict{held: map[uuid.UUID]string{}, links: map[uuid.UUID]string{}}
	for _, row := range promotional {
		promotionalKnown := c.fresh(c.promotionalAt)
		link, consented := c.promotional[row.address]
		if promotionalKnown && !consented {
			v.held[row.id] = noPromotionalConsentError
			continue
		}
		account, accountKnown := c.accountOf(row)
		if !promotionalKnown {
			needs.promotional = true
		}
		// Whose a respondent's address is decides whether another of theirs
		// goes.
		if !accountKnown && row.respondent {
			needs.askAbout(row)
		}
		if !promotionalKnown || (!accountKnown && row.respondent) {
			v.waiting = append(v.waiting, row)
			continue
		}
		v.links[row.id] = link
		c.goes(&v, row, account)
	}
	invitedKnown := c.fresh(c.invitedAt)
	for _, row := range announcements {
		account, accountKnown := c.accountOf(row)
		switch {
		case accountKnown && row.news && account.Refused != "":
			v.held[row.id] = preferenceErrorPrefix + account.Refused
		case accountKnown && account.exempts(row):
			switch {
			case row.respondent && account.Member:
				v.members++
			case row.respondent, row.news:
				v.yearMembers++
			}
			c.goes(&v, row, account)
		// Whose it is comes first for a News send's, whose account may have said
		// no, and for a respondent's, who may have answered with another address.
		case invitedKnown && c.invited[row.address] && (accountKnown || !row.news && !row.respondent):
			c.goes(&v, row, account)
		// The consent is the person's, not the address's: it covers the other
		// addresses core has verified as theirs, unless they turned it off.
		case accountKnown && invitedKnown && row.respondent && account.Refused == "" && c.grants[account.Sub] != "":
			row.granted = true
			c.goes(&v, row, account)
		case accountKnown && invitedKnown && row.respondent && account.MemberUnsaid:
			row.unsaid = true
			v.waiting = append(v.waiting, row)
		case accountKnown && invitedKnown:
			v.held[row.id] = noAnnouncementConsentError
		default:
			if !accountKnown {
				needs.askAbout(row)
			}
			if !invitedKnown {
				needs.invited = true
			}
			v.waiting = append(v.waiting, row)
		}
	}
	return v
}

// accountOf is what core said of the row's address, when it did and it is still
// fresh.
func (c *consentCache) accountOf(row gatedRow) (account cachedAccount, known bool) {
	account, known = c.accounts[verdictKey(row.asked(), row.address)]
	return account, known && c.fresh(account.at)
}

// goes notes whose a respondent's row that goes is, when core names an account
// (a Keycloak subject).
func (c *consentCache) goes(v *verdict, row gatedRow, account cachedAccount) {
	if !row.respondent {
		return
	}
	person, err := uuid.Parse(account.Sub)
	if err != nil {
		return
	}
	row.person, row.consented = person, c.grants[account.Sub]
	v.persons = append(v.persons, row)
}

// settlePersons decides (in q's transaction, from c alone) about the respondents
// whose account core names. Who left the duyuru stream at any of their
// addresses left it, so the send mails them at no other, unless they turned its
// own category on themselves after that: the one rule of every duyuru send
// (unsubscribe.PeopleWhoClosed), kept here whether the bulk preference check is
// on or not. The address the account's consent mails counts too, theirs still
// or not. While core has not said whose a closed address is, or whether the
// person turned the category on, the row waits. A bounce is an address's alone
// and holds no other back.
func (m *mailerImpl) settlePersons(ctx context.Context, q *database.Queries, c *consentCache, needs *consentNeeds, v *verdict) error {
	// Also for those who only wait yet: whose the closed addresses are is then
	// asked with whose theirs is, and they wait one turn, not two.
	if len(v.persons) == 0 && !slices.ContainsFunc(v.waiting, func(row gatedRow) bool { return row.respondent }) {
		return nil
	}
	closures, err := q.ListClosedAddresses(ctx)
	if err != nil {
		return fmt.Errorf("read the addresses closed to the duyuru stream: %w", err)
	}
	leftAt := make(map[string]time.Time, len(closures))
	for _, closure := range closures {
		leftAt[closure.Address] = closure.CreatedAt
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	people := unsubscribe.PeopleWhoClosed(closures, func(address string) (string, bool) {
		account, known := c.ownerOf(needs, clubAnnouncements, address)
		if !known {
			if needs.closed == nil {
				needs.closed = map[string]bool{}
			}
			needs.closed[verdictKey(clubAnnouncements, consent.NormalizeAddress(address))] = true
		}
		return account.Sub, known
	})
	for _, row := range v.persons {
		at := people.LastClosed(row.person.String())
		if left := leftAt[row.consented]; left.After(at) {
			at = left
		}
		if !at.IsZero() {
			category := cmp.Or(row.sendCategory, clubAnnouncements)
			account, known := c.ownerOf(needs, category, row.address)
			if !known {
				v.waiting = append(v.waiting, row)
				continue
			}
			turnedOnAt := account.TurnedOnAt
			if !strings.EqualFold(account.Sub, row.person.String()) {
				turnedOnAt = time.Time{} // another account's by now
			}
			if unsubscribe.Closed(at, turnedOnAt) {
				v.held[row.id] = unsubscribedError
				continue
			}
		}
		if people.Unknown {
			v.waiting = append(v.waiting, row)
		}
	}
	return nil
}

// ownerOf is what core said of address in category; not known, it is noted for
// the next fetch.
func (c *consentCache) ownerOf(needs *consentNeeds, category, address string) (account cachedAccount, known bool) {
	address = consent.NormalizeAddress(address)
	account, known = c.accounts[verdictKey(category, address)]
	if known = known && c.fresh(account.at); !known {
		needs.ask(category, address)
	}
	return account, known
}

// writeWaiting puts the waiting rows back to pending, nothing tried: at once
// while core may be asked, with a backoff by how long they have waited while its
// breaker is open or core's answer does not say what the row needs; a row
// waiting past consentUndecidedAfter is written failed, undecided.
func (m *mailerImpl) writeWaiting(ctx context.Context, q *database.Queries, logger *zerolog.Logger, rows []gatedRow) error {
	c := m.consentCache
	c.mu.Lock()
	now, open, failing, fetchDelay := c.now(), c.now().Before(c.openUntil), c.failing, c.fetchDelay
	c.mu.Unlock()
	unsaid := 0
	for _, row := range rows {
		if row.unsaid {
			unsaid++
		}
	}
	if unsaid > 0 {
		logger.Warn().Int("count", unsaid).
			Msg("Core does not say whether respondents with an account are Members (recipients:resolve, member): without a consent their duyuru mail waits")
	}
	return m.deferWaiting(ctx, q, logger, rows, waitingRule{
		now: now, open: open, failing: failing, fetchDelay: fetchDelay, undecidedAfter: consentUndecidedAfter, undecidedError: consentUndecidedError,
		undecidedMessage: "Core never said whether recipients consented: written failed, undecided, never sent",
		waitingMessage:   "Recipients wait for core's consent answer: put back, nothing tried",
	})
}

// waitingRule is how rows waiting for core are put back at now: open says
// core's breaker is open and failing since when core has failed, fetchDelay how
// soon a row is taken again while core may be asked, and a row that waited
// undecidedAfter (zero: however long) of core's failure is written failed with
// undecidedError. A row core answered about without saying what it needs
// (gatedRow.unsaid) waits as while the breaker is open, from when it was queued.
type waitingRule struct {
	now, failing                     time.Time
	open                             bool
	fetchDelay, undecidedAfter       time.Duration
	undecidedError                   string
	undecidedMessage, waitingMessage string
}

// deferWaiting puts rows waiting for an answer of core back to pending,
// nothing tried, as rule says (the contact consents', consent_gate.go, and
// the bulk preference check's, preference_gate.go).
func (m *mailerImpl) deferWaiting(ctx context.Context, q *database.Queries, logger *zerolog.Logger, rows []gatedRow, rule waitingRule) error {
	if len(rows) == 0 {
		return nil
	}
	now := rule.now
	byDelay := map[time.Duration][]uuid.UUID{}
	var undecided []uuid.UUID
	for _, row := range rows {
		// A row queued before core began to fail (a full day's budget, a
		// paused sender) has waited for core only since then.
		waited := now.Sub(row.queued)
		if !row.unsaid && rule.failing.After(row.queued) {
			waited = now.Sub(rule.failing)
		}
		open := rule.open || row.unsaid
		switch {
		// Only while core really fails: a cold or stale cache is no
		// failure, and an old row is asked about like any other.
		case open && rule.undecidedAfter > 0 && waited >= rule.undecidedAfter:
			undecided = append(undecided, row.id)
		case open:
			byDelay[consentBackoff(waited)] = append(byDelay[consentBackoff(waited)], row.id)
		default:
			byDelay[rule.fetchDelay] = append(byDelay[rule.fetchDelay], row.id)
		}
	}
	for delay, ids := range byDelay {
		if _, err := q.DeferClaimedRows(ctx, database.DeferClaimedRowsParams{
			Ids: ids, ClaimedBy: m.claimant, DelayMs: int(delay / time.Millisecond),
		}); err != nil {
			return fmt.Errorf("put back rows waiting for core's answer: %w", err)
		}
	}
	if len(undecided) > 0 {
		if _, err := q.SkipUnsubscribedClaimedRows(ctx, database.SkipUnsubscribedClaimedRowsParams{
			Ids: undecided, ClaimedBy: m.claimant, Error: rule.undecidedError, FailureClass: failureClassOf(rule.undecidedError),
		}); err != nil {
			return fmt.Errorf("close rows core never answered for: %w", err)
		}
		logger.Warn().Int("count", len(undecided)).Dur("waited", rule.undecidedAfter).Msg(rule.undecidedMessage)
	}
	if waiting := len(rows) - len(undecided); waiting > 0 {
		logger.Info().Int("count", waiting).Bool("core_breaker_open", rule.open).Msg(rule.waitingMessage)
	}
	return nil
}

// consentBackoff is how long a row that waited so long waits on while core does
// not answer: 1, 2, 5, 10, then 15 minutes.
func consentBackoff(waited time.Duration) time.Duration {
	switch {
	case waited < 2*time.Minute:
		return time.Minute
	case waited < 5*time.Minute:
		return 2 * time.Minute
	case waited < 15*time.Minute:
		return 5 * time.Minute
	case waited < 30*time.Minute:
		return 10 * time.Minute
	default:
		return 15 * time.Minute
	}
}

// fetchConsents starts, unless one is under way or core's breaker is open,
// a fetch of what the last turns found unknown, outside any transaction and
// the dispatcher's turn; it wakes the dispatcher when it is done.
func (m *mailerImpl) fetchConsents(ctx context.Context, logger *zerolog.Logger) {
	c := m.consentCache
	c.mu.Lock()
	if c.fetching || c.needs.empty() || c.now().Before(c.openUntil) {
		c.mu.Unlock()
		return
	}
	needs, most := c.needs, c.size.most
	c.needs = consentNeeds{}
	c.fetching = true
	c.mu.Unlock()
	m.consentFetches.Add(1)
	go func() {
		defer m.consentFetches.Done()
		err := m.withoutPanic(logger, duringConsents, func() error {
			m.addNextAddresses(ctx, logger, needs, most)
			return m.fetchInto(ctx, c, needs)
		})
		c.mu.Lock()
		c.fetching, c.size, c.failing = false, c.size.after(err), failingSince(c.failing, c.openUntil, err, c.now())
		if err != nil {
			c.openUntil = c.now().Add(c.breakerOpen)
		}
		c.mu.Unlock()
		if err != nil {
			logger.Warn().Err(err).Dur("breaker_open", c.breakerOpen).
				Msg("Core did not say who consented: the rows that need it wait")
		}
		m.wake()
	}()
}

// addNextAddresses adds to the addresses needs asks about, in the same
// categories, those of the next rows the lane takes (ask_together.go), at most
// most in all. The waiting rows are asked about without them when they cannot
// be read.
func (m *mailerImpl) addNextAddresses(ctx context.Context, logger *zerolog.Logger, needs consentNeeds, most int) {
	room := map[string]int{}
	for category, named := range needs.addresses {
		closed := func(address string) bool { return needs.closed[verdictKey(category, address)] }
		if left := roomToAsk(named, closed, most); left > 0 {
			room[category] = left
		}
	}
	if len(room) == 0 {
		return
	}
	c := m.consentCache
	reading, cancel := context.WithTimeout(ctx, c.roundTimeout)
	defer cancel()
	rows, err := m.db.GetConsentGateNextRows(reading, database.GetConsentGateNextRowsParams{After: m.lastSend(), MaxRows: nextRowsRead})
	if err != nil {
		logger.Warn().Err(err).Msg("Contact consents: the next rows not read, core is asked about the waiting ones alone")
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	id := func(row database.GetConsentGateNextRowsRow) uuid.UUID { return row.ID }
	readNextRows(m, logger, rows, id, func(row database.GetConsentGateNextRowsRow) {
		gated, need := m.gatedRowOf(database.GetConsentGateClaimedRowsRow(row))
		if need == consentNone || (need == consentPromotional && !gated.respondent) {
			return
		}
		for category, left := range room {
			if left == 0 || !gated.asksIn(category) || c.lately(c.accounts[verdictKey(category, gated.address)].at) {
				continue
			}
			if asked := needs.addresses[category]; !asked[gated.address] {
				asked[gated.address] = true
				room[category]--
			}
		}
	})
}

// fetchInto reads what needs names from core, within consentRoundTimeout, and
// keeps it in c: the dispatcher's cache, or a
// count's own (skip_count.go).
func (m *mailerImpl) fetchInto(ctx context.Context, c *consentCache, needs consentNeeds) error {
	if m.consents.Core == nil {
		return errors.New("no core to ask (CORE_URL)")
	}
	asking, cancel := context.WithTimeout(ctx, c.roundTimeout)
	defer cancel()
	if needs.promotional {
		audience, err := m.promotionalAudience(asking)
		if err != nil {
			return err
		}
		c.mu.Lock()
		c.promotional, c.promotionalAt = audience, c.now()
		c.mu.Unlock()
	}
	if needs.invited {
		invited, grants, err := m.announcementAudience(asking)
		if err != nil {
			return err
		}
		c.mu.Lock()
		c.invited, c.grants, c.invitedAt = invited, grants, c.now()
		c.mu.Unlock()
	}
	for category, wanted := range needs.addresses {
		addresses := make([]string, 0, len(wanted))
		for address := range wanted {
			addresses = append(addresses, address)
		}
		// YearMember depends on the category: whoever turned it off is not
		// exempt by the fee.
		matched, err := m.consents.Core.Matched(asking, category, addresses)
		// A team deleted since: nobody turned its category on. Only
		// settlePersons asks in a team's.
		if errors.Is(err, consent.ErrCategoryUnknown) && !strings.HasPrefix(category, "club:") {
			matched, err = make(map[string]consent.Match, len(addresses)), nil
			for _, address := range addresses {
				matched[address] = consent.Match{}
			}
		}
		if err != nil {
			return err
		}
		c.mu.Lock()
		at := c.now()
		for address, match := range matched {
			c.accounts[verdictKey(category, address)] = cachedAccount{Match: match, at: at}
		}
		for key, account := range c.accounts {
			if !c.fresh(account.at) {
				delete(c.accounts, key)
			}
		}
		c.mu.Unlock()
	}
	return nil
}

// promotionalAudience is the addresses that consented to promotional mail,
// each with its grant's withdraw link. A grant whose link cannot go into
// List-Unsubscribe (ValidUnsubscribeURL) does not count: the mail would have
// no way out.
func (m *mailerImpl) promotionalAudience(ctx context.Context) (map[string]string, error) {
	items, err := m.consents.Core.Audience(ctx, consent.PurposePromotional)
	if err != nil {
		return nil, err
	}
	audience := make(map[string]string, len(items))
	for _, item := range items {
		if _, ok := audience[item.Email]; !ok && ValidUnsubscribeURL(item.WithdrawURL) {
			audience[item.Email] = item.WithdrawURL
		}
	}
	return audience, nil
}

// announcementAudience is the addresses that consented to the club's other
// events and announcements: a grant on davet-v1 named invitations alone, one
// that names no text is not known to cover them, and one due its renewal
// question gets that question, not announcements. grants names, for each
// account that gave its own, the address it mails.
func (m *mailerImpl) announcementAudience(ctx context.Context) (invited map[string]bool, grants map[string]string, err error) {
	items, err := m.consents.Core.Audience(ctx, consent.PurposeEventInvitations)
	if err != nil {
		return nil, nil, err
	}
	invited, grants = make(map[string]bool, len(items)), map[string]string{}
	for _, item := range items {
		if item.TextVersion != "" && item.TextVersion != consent.TextInvitationsOnly && !item.RenewalDue {
			invited[item.Email] = true
			if item.Sub != "" {
				grants[item.Sub] = item.Email
			}
		}
	}
	return invited, grants, nil
}

// writeHeld writes the held rows failed with their reason, nothing tried.
func (m *mailerImpl) writeHeld(ctx context.Context, q *database.Queries, logger *zerolog.Logger, held map[uuid.UUID]string) error {
	byReason := map[string][]uuid.UUID{}
	for id, reason := range held {
		byReason[reason] = append(byReason[reason], id)
	}
	for reason, ids := range byReason {
		if _, err := q.SkipUnsubscribedClaimedRows(ctx, database.SkipUnsubscribedClaimedRowsParams{
			Ids: ids, ClaimedBy: m.claimant, Error: reason, FailureClass: failureClassOf(reason),
		}); err != nil {
			return fmt.Errorf("hold rows without a consent: %w", err)
		}
		logger.Info().Int("count", len(ids)).Str("reason", reason).
			Msg("Recipients without the contact consent their mail needs, whose account turned it off, or whom the send mails at another address: written failed, never sent")
	}
	return nil
}
