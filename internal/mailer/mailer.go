package mailer

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	htmlt "html/template"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	textt "text/template"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"github.com/skylab-kulubu/skynotify-backend/internal/database"
	"github.com/wneessen/go-mail"
)

// A mail carries the same template twice, once as markup and once as text, and
// safeHTML has to mean a different thing in each. The two maps differ only in
// that; everything else belongs in both.
var (
	htmlFuncs = map[string]any{
		"add1": add1,
		// safeHTML lets a template interpolate markup instead of escaping it.
		// html/template escapes every variable by default, which is what we want
		// everywhere except the free-form template, whose body is rich text the
		// sender wrote. That body is sanitised against an allowlist before it is
		// ever stored, so what reaches here is already narrowed markup.
		"safeHTML": func(v any) htmlt.HTML {
			return htmlt.HTML(sanitizeEmailHTML(textValue(v)))
		},
	}

	textFuncs = map[string]any{
		"add1": add1,
		// The same body, for the plain-text alternative. Printing the markup
		// there would show the recipient `<p>…</p>`, so it is turned into text
		// the same shape html-to-text gives the rest of the mail.
		"safeHTML": func(v any) string {
			return plainTextFromHTML(sanitizeEmailHTML(textValue(v)))
		},
	}
)

func add1(i int) int { return i + 1 }

const (
	// A transient SMTP failure (greylisting, a dropped connection, a rate limit)
	// should not lose the mail. Five tries over ~8 minutes covers the usual
	// hiccup; past that the address or the relay is the problem, not the moment.
	maxSendAttempts = 5
	baseRetryDelay  = 30 * time.Second
)

// retryDelay backs off 30s, 60s, 2m, 4m.
func retryDelay(attempts int) time.Duration {
	delay := baseRetryDelay << attempts
	if max := 10 * time.Minute; delay > max {
		delay = max
	}
	return delay
}

// Priority is a queue row's lane (mail_queue.priority). The dispatcher takes
// the system lane first and gives the bulk lane at most BulkSharePercent of
// its workers and of the send budget (RateBudget), so a send to a list or a
// group never holds back a mail a person is waiting for. A row queued without
// one (an image from before the lanes) is in the system lane.
type Priority int16

const (
	// PriorityBulk is a send to a mailing list or a Keycloak group, an
	// approved send, and a single mail a person sends asking for tracking
	// (every one, with SKYNOTIFY_TRACKING_OPERATOR on): an operator's mail,
	// which can wait a moment.
	PriorityBulk Priority = 0
	// PrioritySystem is a single mail (POST /mail_tasks/single): a login
	// code, a certificate, a Forms confirmation, a notification. It is
	// tracked only as a service's mail, with SKYNOTIFY_TRACKING_SYSTEM on
	// (EnqueueSystemSingle).
	PrioritySystem Priority = 1
)

// BulkSharePercent is the most of a process's workers the bulk lane may hold
// at once, and the most of each send budget limit it may take; the rest is
// kept for the system lane. With three workers bulk sends hold two and a
// single mail always finds the third free; of 25 mails a minute bulk sends
// take 17.
const BulkSharePercent = 70

// bulkShare is the bulk lane's share of n workers or of a limit of n:
// BulkSharePercent of it, rounded down, and at least one, or a lone worker
// or a limit of one would never send a list.
func bulkShare(n int) int {
	if share := n * BulkSharePercent / 100; share > 0 {
		return share
	}
	return 1
}

// bulkSlotsFor is how many of workers the bulk lane may hold.
func bulkSlotsFor(workers int) int { return bulkShare(workers) }

type RecipientInfo struct {
	FullName string
	Email    string
	// Sub is the person's Keycloak subject when the send knows it (a
	// Keycloak group's member), written to mail_queue.recipient_sub; nil
	// when only an address is known. A mail never renders it.
	Sub *uuid.UUID
	// UnsubscribeURL is the person's one-click unsubscribe link when core
	// gave one (a notification's unsubscribe_url): the row keeps it for
	// List-Unsubscribe (list_unsubscribe.go) and the mail renders it as
	// .UnsubscribeUrl. Empty for none.
	UnsubscribeURL string
	// Variables are this recipient's own, over the send's (a News send's
	// AudienceReason and CategoryLabel, core's words for why the person gets
	// it). Email, FullName and UnsubscribeUrl are always the recipient's
	// fields above: a variable of those names here is ignored.
	Variables map[string]string
	// UnsubscribeInBodyOnly renders UnsubscribeURL in the mail but keeps it
	// off the row (no List-Unsubscribe): a News send's test mail, whose link
	// is a sample that changes nothing.
	UnsubscribeInBodyOnly bool
	// InboxOnly: no mail can go to the person, only the send's inbox item
	// (EnqueueWithRecipientsParams.Inbox); so it is of one without an
	// address, whatever this says.
	InboxOnly bool
	// TurnedOnAt is when the account's person last turned the send's category on
	// themselves (news.Person.TurnedOnAt): an address closed before then gets
	// the send. Zero for none; core's answer about the recipient, when it is
	// asked, says it too (queue.turnedOnAt).
	TurnedOnAt time.Time
}

type EnqueueWithRecipientsParams struct {
	FormSourceID  *uuid.UUID
	SentBy        string
	TemplateID    uuid.UUID
	MailListID    *uuid.UUID
	BodyVariables []byte
	Recipients    []RecipientInfo
	// Tracking asks for open and click tracking (tracking.go); it is ignored
	// while SKYNOTIFY_TRACKING is off.
	Tracking bool
	// System says the send is a service's mail (core's notification): with
	// SKYNOTIFY_TRACKING_SYSTEM on it is tracked whatever Tracking says, its
	// Preferences what ResolveSystemTracking said; off, it is not tracked.
	System bool
	// Preferences is whom core lets be tracked, asked before the send's
	// transaction (ResolveTracking, ResolveSystemTracking).
	// Mailer.EnqueueWithRecipients asks itself when it is nil; a send queued
	// in a caller's transaction (Queue) never asks, and tracks no one core was
	// not asked about.
	Preferences *TrackingPreferences
	// Purpose is the send's purpose and category (ADR 0072),
	// written on the send; the zero value is none, the rule of before.
	Purpose SendPurpose
	// SelfTest says the send goes to its own sender's verified address alone
	// (a News send's test mail): the bulk preference check neither asks core
	// about it nor holds it for a missing link (preference_gate.go). The
	// caller sees to it that the only recipient is the sender.
	SelfTest bool
	// SourceRef is a News send's news:<slug>, written on every row queued to
	// go (mail_queue.source_ref, the record's once-per-mailbox index); nil
	// for any other send.
	SourceRef *string
	// Inbox asks for inbox items beside the mail, or instead of it
	// (inbox_channel.go); nil for none. Recipients then name the people
	// without an address too.
	Inbox *InboxSend
}

type Mailer interface {
	// Start puts back to pending the processing rows whose lease has run out,
	// keeps doing so while ctx lives, and, unless the sender is paused, starts
	// the dispatcher and workerCount workers.
	Start(ctx context.Context, workerCount int)
	// SenderPaused says MAIL_SENDER=paused holds this process's sender back:
	// mail is queued but none is sent.
	SenderPaused() bool
	// EngineState is the sender engine as it stands (engine.go): each lane's
	// queue, the send budget, the paused sends, the rows that need someone,
	// and the last 24 hours' events. Counts only; the same on every replica.
	EngineState(ctx context.Context) (EngineState, error)
	// TrackingAvailable says SKYNOTIFY_TRACKING=on: a send may ask for open
	// and click tracking. Off, the request is ignored.
	TrackingAvailable() bool
	// SystemTrackingAvailable says SKYNOTIFY_TRACKING_SYSTEM is on with
	// SKYNOTIFY_TRACKING: the mail services send (EnqueueSystemSingle,
	// EnqueueWithRecipientsParams.System) is tracked without asking.
	SystemTrackingAvailable() bool
	// OperatorTrackingAlways says SKYNOTIFY_TRACKING_OPERATOR is on with
	// SKYNOTIFY_TRACKING: every send a person queues (an operator's mail) is
	// tracked whether it asked or not, whatever its template; its callers
	// ask for tracking on every one. A sensitive mail gets the pixel only,
	// any other a click address on the links every recipient gets alike,
	// never on one made from the recipient.
	OperatorTrackingAlways() bool
	// PurposeAvailable says SKYNOTIFY_MAIL_PURPOSE is on: a send may name its
	// purpose and category, and its purpose picks its stream (LaneOf). Off,
	// the fields are ignored and no send is written with one.
	PurposeAvailable() bool
	// PromotionalAvailable says SKYNOTIFY_PROMOTIONAL is on: a duyuru send may
	// be promotional (commercial_content_absent false), and goes only to
	// those who consented to promotional mail (consent_gate.go).
	PromotionalAvailable() bool
	// ListConsentAvailable says SKYNOTIFY_LIST_CONSENT is on: a list's
	// address without an account needs its announcement consent, unless the
	// send states it is about the list's own event (consent_gate.go).
	ListConsentAvailable() bool
	// PreferenceAvailable says SKYNOTIFY_BULK_PREFERENCE is on: every duyuru
	// send obeys core's preferences when it is queued and again right before
	// each mail goes out (preference_gate.go); a duyuru send must state that
	// its main purpose is not promotion.
	PreferenceAvailable() bool
	Enqueue(ctx context.Context, arg database.CreateMailTaskParams) (uuid.UUID, error)
	EnqueueSingle(ctx context.Context, arg database.CreateSingleMailTaskParams) (uuid.UUID, error)
	// EnqueueSystemSingle queues a mail a service sends one person (a login
	// code, a Forms confirmation, an approval notice) in the system lane, as
	// EnqueueSingle does, and with SKYNOTIFY_TRACKING_SYSTEM on tracks it:
	// before the transaction the person's account is found in Keycloak by
	// address and core is asked (ResolveSystemTracking); the mail gets the
	// pixel, and a click address only on the links its template writes out
	// as they are, none in a sensitive mail. preferences is what
	// ResolveSystemTracking said about the recipient (one answer for many
	// notices: Keycloak and core asked once); nil, and it asks itself. It
	// says whether the recipient is tracked (has a token: everyone but whom
	// core said no for); off, it is EnqueueSingle.
	EnqueueSystemSingle(ctx context.Context, arg database.CreateSingleMailTaskParams, preferences *TrackingPreferences) (uuid.UUID, bool, error)
	// EnqueueTrackedSingle queues a mail a person sends one person and asks
	// tracking for (POST /mail_tasks/single with tracking, or any with
	// SKYNOTIFY_TRACKING_OPERATOR on): an operator's mail, so in the bulk lane.
	// preferences is what ResolveTracking said about the
	// recipient; nil, and it asks itself before the transaction begins
	// (finds their account by address, asks core).
	EnqueueTrackedSingle(ctx context.Context, arg database.CreateSingleMailTaskParams, preferences *TrackingPreferences) (uuid.UUID, error)
	EnqueueWithRecipients(ctx context.Context, params EnqueueWithRecipientsParams) (uuid.UUID, error)
	// Schedule writes a send that goes out at params.At (schedule.go): its
	// template version, its variables and whom it is for, but no queue row.
	// ErrScheduleTooSoon, ErrScheduleTooFar and ErrScheduleContent refuse it;
	// pgx.ErrNoRows when the template or the internal list is archived or not
	// there.
	Schedule(ctx context.Context, params ScheduleParams) (Scheduled, error)
	// EnqueuePeople queues one mail a person sends to several people, a send
	// of its own for each and in their order, all of them or none
	// (people.go). bulk picks the lane, as POST /mail_tasks/single does for
	// one. SchedulePeople schedules them so. hook, if any, runs in the same
	// transaction.
	EnqueuePeople(ctx context.Context, sends []database.CreateSingleMailTaskParams, bulk bool, hook SendsHook) ([]uuid.UUID, error)
	SchedulePeople(ctx context.Context, sends []ScheduleParams, hook SendsHook) ([]Scheduled, error)
}

// Mailer's ways to queue a send pick the lane: Enqueue (a list),
// EnqueueWithRecipients (a group) and EnqueueTrackedSingle the bulk lane,
// EnqueueSingle the system lane.

// Queue is the send path inside a caller's transaction: the same ways
// to queue a send as Mailer's, written through that transaction, so the send
// and its queue rows exist only if it commits, and nothing is dispatched
// before it has. All queue in the lane the caller chose. The caller
// wakes the dispatcher once it has committed.
type Queue interface {
	Enqueue(ctx context.Context, arg database.CreateMailTaskParams) (uuid.UUID, error)
	EnqueueSingle(ctx context.Context, arg database.CreateSingleMailTaskParams) (uuid.UUID, error)
	// EnqueueTrackedSingle queues a mail to one person that asked for
	// tracking, with what ResolveTracking said about them before the
	// transaction (their account by address, core's answer). Keycloak and
	// core are never asked here: nil tracks no one.
	EnqueueTrackedSingle(ctx context.Context, arg database.CreateSingleMailTaskParams, preferences *TrackingPreferences) (uuid.UUID, error)
	EnqueueWithRecipients(ctx context.Context, params EnqueueWithRecipientsParams) (uuid.UUID, error)
	// WithPreferences is this Queue writing a duyuru send with what core said
	// about its recipients before the transaction (ResolvePreferences): their
	// links, and the recipients it holds back. Without it, while the bulk
	// preference check is on, a duyuru send's rows get no link and the
	// dispatcher never sends them (unsubscribe_missing).
	WithPreferences(verdicts *PreferenceVerdicts) Queue
	// Schedule opens a send that goes out later (schedule.go).
	Schedule(ctx context.Context, params ScheduleParams) (Scheduled, error)
}

// Transactional is a Mailer that can also queue a send in a caller's
// transaction. Mailer's own methods write through the pool, statement by
// statement, and wake the dispatcher, as they always have.
type Transactional interface {
	Mailer
	// Queue writes sends through q, a transaction's queries, in the lane
	// priority.
	Queue(q *database.Queries, priority Priority) Queue
	// ResolveTracking asks core whom of recipients a send may track. Call it
	// before the transaction a Queue writes in and pass the answer as EnqueueWithRecipientsParams.Preferences:
	// SkyNotify never waits for core holding a transaction.
	ResolveTracking(ctx context.Context, recipients []RecipientInfo) *TrackingPreferences
	// ResolvePeopleTracking is ResolveTracking for people a send names one
	// by one: their accounts are first found in Keycloak by address. Call it
	// before the transaction too, and pass the answer to
	// Queue.EnqueueTrackedSingle.
	ResolvePeopleTracking(ctx context.Context, recipients []RecipientInfo) *TrackingPreferences
	// ResolveSystemTracking asks Keycloak (for those known only by address)
	// and core whom of the recipients of a service's mail it may track, all
	// within 2 seconds; nil when SKYNOTIFY_TRACKING_SYSTEM is off. Call it
	// before the transaction and pass the answer with
	// EnqueueWithRecipientsParams.System.
	ResolveSystemTracking(ctx context.Context, recipients []RecipientInfo) *TrackingPreferences
	// ResolvePreferences asks core, while the bulk preference check is on,
	// about the recipients of a duyuru send of purpose (preference_gate.go).
	// Call it before the transaction a Queue writes in and pass the answer to
	// Queue.WithPreferences; its errors refuse the send (503
	// mail_task.preference_unavailable, 400 mail_task.category_unknown). Nil
	// with no error when the check is off or the send is not duyuru.
	ResolvePreferences(ctx context.Context, purpose SendPurpose, recipients []RecipientInfo) (*PreferenceVerdicts, error)
	// ResolveInboxAccounts asks core whose addresses a Forms source's
	// respondents' are, for the inbox channel of a send of purpose to them
	// (inbox_accounts.go). Call it before the transaction and pass the answer
	// as InboxSend.Accounts; its error refuses the send (503
	// send.inbox_accounts_unavailable).
	ResolveInboxAccounts(ctx context.Context, purpose SendPurpose, respondents []RecipientInfo) (*InboxAccounts, error)
	// ClaimSchedule, FireSchedule, FireNewsSchedule, FailSchedule and ReleaseSchedule fire the
	// scheduled sends (schedule.go; handlers.ScheduleRunner is their caller).
	ClaimSchedule(ctx context.Context) (*ScheduleClaim, error)
	FireSchedule(ctx context.Context, claim *ScheduleClaim, internalList bool, members []RecipientInfo) error
	FireNewsSchedule(ctx context.Context, claim *ScheduleClaim, news FiringNews) error
	// CountScheduleFailure counts a schedule given up elsewhere (an approved
	// Mail onayı request) in this process's metrics.
	CountScheduleFailure()
	FailSchedule(ctx context.Context, claim *ScheduleClaim, failure *ScheduleFailure) (ScheduleOutcome, error)
	ReleaseSchedule(ctx context.Context, claim *ScheduleClaim) error
	// Wake asks the dispatcher to look at the queue now. Call it after the
	// transaction a Queue wrote in commits; the dispatcher's tick finds the
	// rows anyway, only later.
	Wake()
	// Prometheus is the engine's series on /v1/metrics (engine_metrics.go).
	Prometheus() string
	// CountSkips is how many recipients of a send would get no mail, and
	// why, before it is sent (skip_count.go): counts only, nothing queued.
	CountSkips(ctx context.Context, params SkipCountParams) (SkipCount, error)
	// SendTest sends a test mail (test_mail.go): what one recipient of a send
	// not made yet would get, to a few addresses its sender picks.
	// ErrTestMailRate, ErrTestMailVersion, ErrTestMailContent and
	// ErrPreferenceUnavailable refuse it; pgx.ErrNoRows when the template is
	// archived or not there.
	SendTest(ctx context.Context, test TestMail) (TestMailResult, error)
	// Stop stops sending for shutdown (docs/health-and-shutdown.md): the
	// dispatcher takes no more rows; the rows it took that no worker has
	// begun go back to pending at once, so another process sends them
	// without waiting out the lease; the sends in progress finish and record
	// their outcome; the reaper stops. It returns once all that is done, or
	// with ctx's error when ctx ends first: a send still in progress then
	// keeps its row until the lease runs out, and ending Start's context
	// cuts it off without counting a failed attempt. Queueing still works.
	Stop(ctx context.Context) error
	// Stopped closes once the dispatcher, the workers and the reaper Start
	// began have all returned: after Stop, or once Start's context has ended
	// and the sends it cut off have given up. It never closes without Start.
	Stopped() <-chan struct{}
}

type mailerImpl struct {
	db         *database.Store
	jobs       chan database.MailQueue
	nudge      chan struct{}
	logger     *zerolog.Logger
	smtpConfig SMTPConfig
	sender     Sender

	// claimant names this process in the rows it takes (claimed_by); lease is
	// how long a taken row stays its own.
	claimant string
	lease    time.Duration
	// workers is how many rows this process sends at once, and taken how many
	// rows it holds now, in the channel or with a worker. The dispatcher takes
	// only workers - taken rows, so no taken row waits in this process.
	workers int
	taken   atomic.Int32
	// bulkSlots is how many rows of the bulk lane this process holds at most
	// (bulkSlotsFor), and takenBulk how many of taken are bulk rows.
	bulkSlots int
	takenBulk atomic.Int32
	// sendBudget bounds one SMTP send from dial to QUIT (SendBudget).
	sendBudget time.Duration
	// budget is the send budget all processes share (RateBudget); clock,
	// when a test sets it, is the instant the budget reads instead of the
	// database's clock.
	budget RateBudget
	clock  func() time.Time
	// checkRow is a test's: called with each row the gates read, taken or next.
	checkRow func(id uuid.UUID)
	// guard is the bulk lane's guards (WithBulkGuard; bulk_guard.go): the
	// throttling hold and the failure rate pause, off by default.
	guard BulkGuard
	// metrics are what this process counted for /v1/metrics
	// (engine_metrics.go).
	metrics engineMetrics
	// channels makes a worker's sender of each channel it sends (channel.go);
	// tests replace them.
	channels map[string]newChannelSender
	// requestDSN asks the relay, when it offers DSN (RFC 3461), for a report
	// of a failure only, with the headers only (WithDSNRequest).
	requestDSN bool
	// clientOptions are added to the workers' SMTP client options; tests
	// set them.
	clientOptions []mail.Option
	// tracking is open and click tracking (WithTracking); off by default.
	tracking Tracking
	// consents are the contact consents applied (WithConsentGate;
	// consent_gate.go).
	consents ConsentGate
	// consentCache is what core said about consents (consent_gate.go), and
	// consentFetches the fetches under way.
	consentCache   *consentCache
	consentFetches sync.WaitGroup
	// countConsents is what core said about consents to the counts of who
	// a send would not reach (skip_count.go): kept apart from the
	// dispatcher's, shared by the counts for consentCacheTTL.
	countConsents *consentCache
	// preferences is the bulk preference check (WithPreferenceGate;
	// preference_gate.go), preferenceCache what core said in the
	// dispatcher's turns and preferenceFetches the fetches under way.
	preferences       PreferenceGate
	preferenceCache   *preferenceCache
	preferenceFetches sync.WaitGroup
	// refuseReserved writes a recipient in a reserved domain failed when a
	// send is queued (WithReservedDomainsRefused); off by default.
	refuseReserved bool
	// inboxWritten hears of a send's inbox items (WithInboxWritten).
	inboxWritten func(n int)
	// lanes are the sender lanes (WithSendLanes; lanes.go): every lane off
	// by default. templateKey reads a send's template for a mail's lane;
	// graphTokens and exchangeTokens are the application's tokens, shared
	// by the workers; graphURL and graphClient are where Graph is.
	lanes       SendLanes
	templateKey templateKeyOf
	// attachments reads a queue row's Mail attachments (attachment.go).
	attachments    attachmentsOf
	graphTokens    tokenSource
	exchangeTokens tokenSource
	graphURL       string
	graphClient    *http.Client

	// stop closes when Stop is called; stopOnce closes it. dispatching,
	// sending and reaping are the dispatcher, the workers and the reaper,
	// which Stop waits for.
	stop        chan struct{}
	stopOnce    sync.Once
	dispatching sync.WaitGroup
	sending     sync.WaitGroup
	reaping     sync.WaitGroup
	// stopped closes once the dispatcher, the workers and the reaper have
	// all returned.
	stopped chan struct{}
}

type SMTPConfig struct {
	FromEmail string
	Host      string
	Port      int
	User      string
	Password  string
	FQDN      string
	Plain     bool
}

// NewMailer makes the mailer. sender is MAIL_SENDER (SenderFromEnv); anything
// but SenderPaused sends.
func NewMailer(db *database.Store, smtpConfig SMTPConfig, sender Sender, opts ...Option) Transactional {
	logger := log.With().Str("component", "mailer").Logger()
	if sender != SenderPaused {
		sender = SenderOn
	}

	m := &mailerImpl{
		db:         db,
		nudge:      make(chan struct{}, 1),
		logger:     &logger,
		smtpConfig: smtpConfig,
		sender:     sender,
		claimant:   newClaimant(),
		lease:      DefaultQueueLease,
		sendBudget: SendBudget,
		stop:       make(chan struct{}),
		stopped:    make(chan struct{}),
		graphURL:   DefaultGraphURL,
		// Each request is bounded by the send's own context (sendBudget).
		graphClient: &http.Client{},
	}
	m.templateKey = m.databaseTemplateKey
	m.attachments = m.databaseAttachments
	m.consentCache = newConsentCache()
	m.countConsents = newConsentCache()
	m.preferenceCache = newPreferenceCache()
	m.channels = map[string]newChannelSender{ChannelEmail: m.newEmailSender}
	for _, opt := range opts {
		opt(m)
	}
	return m
}

func (m *mailerImpl) SenderPaused() bool { return m.sender == SenderPaused }

func (m *mailerImpl) Start(ctx context.Context, workerCount int) {
	m.start(ctx, workerCount, workerCount)
}

// start takes rows for slots workers at a time and runs workers of them;
// Start runs one per slot. Tests run none, to hold taken rows in the channel.
func (m *mailerImpl) start(ctx context.Context, slots, workers int) {
	workerCount := slots
	if m.SenderPaused() {
		m.logger.Warn().Str("sender", string(m.sender)).Str("claimant", m.claimant).
			Msg("Mail sender paused by MAIL_SENDER=paused: mail is queued but nothing will be sent until MAIL_SENDER is removed and the service redeployed")
	} else {
		m.logger.Info().Int("workers", workerCount).Int("bulk_slots", bulkSlotsFor(workerCount)).
			Str("sender", string(m.sender)).Str("claimant", m.claimant).Dur("lease", m.lease).
			Int("rate_per_minute", m.budget.PerMinute).Int("daily_recipient_budget", m.budget.PerDay).
			Dur("throttle_pause", m.guard.ThrottlePause).Int("failure_pause_count", m.guard.FailureCount).
			Int("failure_pause_percent", m.guard.FailurePercent).
			Msg("Starting up")
	}

	// A row still processing past its lease was taken by a process that is
	// gone, or a restored dump holds it so. A row within its lease is left
	// alone: under a start-first deploy the old task is still sending what it
	// took. Paused too an expired row goes back to pending: the erase endpoint
	// deletes a pending row to the person, but waits (202) on a processing
	// one, which no worker would ever finish. Rows a process leaves behind
	// while this one runs are found by the reaper.
	m.reclaimExpired(ctx)
	m.reaping.Add(1)
	go func() {
		defer m.reaping.Done()
		m.startReaper(ctx)
	}()

	if m.SenderPaused() {
		m.closeWhenStopped()
		return
	}

	m.workers = workerCount
	m.bulkSlots = bulkSlotsFor(workerCount)
	m.jobs = make(chan database.MailQueue, workerCount)
	for i := 0; i < workers; i++ {
		m.sending.Add(1)
		go func() {
			defer m.sending.Done()
			m.startWorker(ctx, i)
		}()
	}

	m.dispatching.Add(1)
	go func() {
		defer m.dispatching.Done()
		m.startDispatcher(ctx)
	}()
	m.closeWhenStopped()
}

// closeWhenStopped closes stopped once everything start began has returned.
func (m *mailerImpl) closeWhenStopped() {
	go func() {
		m.dispatching.Wait()
		m.sending.Wait()
		m.reaping.Wait()
		close(m.stopped)
	}()
}

func (m *mailerImpl) Stopped() <-chan struct{} { return m.stopped }

// stopping reports whether Stop was called.
func (m *mailerImpl) stopping() bool {
	select {
	case <-m.stop:
		return true
	default:
		return false
	}
}

func (m *mailerImpl) Stop(ctx context.Context) error {
	m.stopOnce.Do(func() { close(m.stop) })
	started := time.Now()

	// The dispatcher finishes the take it is in, if any, and puts what it
	// took in the channel; after it nothing more is taken.
	if err := waitGroup(ctx, &m.dispatching); err != nil {
		m.logger.Warn().Err(err).Msg("Stop: the dispatcher did not stop in time")
		return err
	}
	released := m.releaseWaiting(ctx)
	if err := waitGroup(ctx, &m.sending); err != nil {
		m.logger.Warn().Err(err).Int("released", released).Int32("in_progress", m.taken.Load()).
			Dur("lease", m.lease).
			Msg("Stop: sends still in progress at the deadline keep their rows until the lease runs out")
		return err
	}
	// A worker that stopped between taking a row and seeing the stop gave
	// it back itself; one that saw the stop first left the row here.
	released += m.releaseWaiting(ctx)
	if err := waitGroup(ctx, &m.reaping); err != nil {
		return err
	}
	m.logger.Info().Int("released", released).Dur("took", time.Since(started).Round(time.Millisecond)).
		Msg("Stopped: rows taken and not begun are pending again; sends in progress finished")
	return nil
}

// waitGroup waits for group until ctx ends.
func waitGroup(ctx context.Context, group *sync.WaitGroup) error {
	done := make(chan struct{})
	go func() {
		group.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// releaseWaiting gives back every row waiting in the workers' channel and
// returns how many it gave back.
func (m *mailerImpl) releaseWaiting(ctx context.Context) int {
	released := 0
	for {
		select {
		case job := <-m.jobs:
			if m.release(ctx, m.logger, job) {
				released++
			}
		default:
			return released
		}
	}
}

// release gives back a row this process took and has not begun to send: it
// is pending again, unclaimed, with no attempt counted.
func (m *mailerImpl) release(ctx context.Context, logger *zerolog.Logger, job database.MailQueue) bool {
	defer m.untake(job)
	return m.giveBack(ctx, logger, job)
}

// giveBack puts job back to pending, unclaimed, its send start cleared, with
// no attempt counted (ReleaseMailQueueItem, fenced by the claim).
func (m *mailerImpl) giveBack(ctx context.Context, logger *zerolog.Logger, job database.MailQueue) bool {
	n, err := m.db.ReleaseMailQueueItem(ctx, database.ReleaseMailQueueItemParams{
		ID:        job.ID,
		ClaimedBy: m.claimant,
		ClaimedAt: claimedAt(job),
	})
	if err != nil {
		logger.Err(err).Str("job_id", job.ID.String()).Dur("lease", m.lease).
			Msg("Failed to give back a mail queue item at shutdown: it is sent after its lease runs out")
		return false
	}
	if n == 0 {
		m.lostLease(logger, job, "released")
		return false
	}
	return true
}

// reapEvery is how often a process looks for rows whose lease has run out: a
// fifth of the lease, so a dead process's rows wait at most a lease and a fifth.
func (m *mailerImpl) reapEvery() time.Duration {
	if every := m.lease / 5; every >= time.Second {
		return every
	}
	return time.Second
}

func (m *mailerImpl) startReaper(ctx context.Context) {
	ticker := time.NewTicker(m.reapEvery())
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-m.stop:
			return
		case <-ticker.C:
			m.reclaimExpired(ctx)
			m.pruneSendWindows(ctx)
			m.sweepCancelled(ctx)
			m.unparkResumed(ctx)
		}
	}
}

// reclaimExpired starts the lease of every processing row that has none (taken
// by an image from before the lease) and puts back to pending every processing
// row whose lease has run out, but a bulk row whose send began: that one may
// have gone out, and is written failed, uncertain (ResetDeadJobs,
// docs/delivery-failures.md).
func (m *mailerImpl) reclaimExpired(ctx context.Context) {
	stamped, err := m.db.StartLeaseOnUnclaimedJobs(ctx)
	if err != nil {
		m.logger.Err(err).Msg("Failed to start the lease of unclaimed jobs")
	} else if stamped > 0 {
		m.logger.Info().Int64("count", stamped).Dur("lease", m.lease).
			Msg("Processing rows without a claim: their lease starts now")
	}

	reset, err := m.db.ResetDeadJobs(ctx, int(m.lease.Seconds()))
	if err != nil {
		m.logger.Err(err).Msg("Failed to reset dead jobs")
		return
	}
	if reset.Uncertain > 0 {
		m.metrics.failed(PriorityBulk, FailureUncertain, reset.Uncertain)
		m.logger.Warn().Int64("count", reset.Uncertain).Dur("lease", m.lease).Str("event", "mail_rows_uncertain").
			Msg("Bulk rows whose send began and whose lease ran out: written failed, uncertain, never sent again on their own")
	}
	if reset.Pending > 0 {
		m.logger.Warn().Int64("count", reset.Pending).Dur("lease", m.lease).
			Msg("Put processing rows whose lease ran out back to pending")
		m.wake()
	}
}

type commonMailRow struct {
	TaskID            uuid.UUID
	BodyVariables     []byte
	TemplateSubject   string
	HtmlContent       string
	PlainTextContent  string
	RecipientFullName string
	RecipientEmail    string
	RecipientSub      *uuid.UUID
	UnsubscribeURL    string
	// RecipientVariables are the recipient's own variables
	// (RecipientInfo.Variables).
	RecipientVariables map[string]string
	// SourceRef is a News send's news:<slug> (EnqueueWithRecipientsParams).
	SourceRef *string
	// UnsubscribeInBodyOnly: RecipientInfo.UnsubscribeInBodyOnly.
	UnsubscribeInBodyOnly bool
	// Purpose is the send's purpose as it is queued (mail_tasks.purpose):
	// which stream's unsubscribe record applies (unsubscribe.go).
	Purpose *string
	// SelfTest: EnqueueWithRecipientsParams.SelfTest.
	SelfTest bool
	// EraseAfterSend: the send keeps no record of its recipient (core's
	// account deletion notices), so it goes to an erased person too.
	EraseAfterSend bool
	// InboxOnly: RecipientInfo.InboxOnly, or no address.
	InboxOnly bool
	// TurnedOnAt: queue.turnedOnAt.
	TurnedOnAt time.Time
}

// queue writes sends through q: the pool's queries, or a transaction's, in
// the lane priority.
type queue struct {
	q        *database.Queries
	logger   *zerolog.Logger
	priority Priority
	tracking *Tracking
	// refuseReserved is the mailer's (WithReservedDomainsRefused).
	refuseReserved bool
	// lanes are the mailer's (WithSendLanes): whether a send's purpose picks
	// its stream (SKYNOTIFY_MAIL_PURPOSE).
	lanes SendLanes
	// preferences is the mailer's bulk preference check, and verdicts what
	// core said about this send's recipients (WithPreferences).
	preferences *PreferenceGate
	verdicts    *PreferenceVerdicts
}

func (m *mailerImpl) Queue(q *database.Queries, priority Priority) Queue {
	return m.queueOf(q, priority, nil)
}

func (m *mailerImpl) queueOf(q *database.Queries, priority Priority, verdicts *PreferenceVerdicts) *queue {
	return &queue{q: q, logger: m.logger, priority: priority, tracking: &m.tracking, refuseReserved: m.refuseReserved, lanes: m.lanes,
		preferences: &m.preferences, verdicts: verdicts}
}

func (q *queue) WithPreferences(verdicts *PreferenceVerdicts) Queue {
	with := *q
	with.verdicts = verdicts
	return &with
}

func (m *mailerImpl) Wake() { m.wake() }

// Sent is a send as a SendHook sees it, in the transaction that queued it.
type Sent struct {
	TaskID uuid.UUID
	// Whether its pending row got a tracking token: what EnqueueSystemSingle
	// answers. false for any send that is not one mail to one person.
	Tracked bool
}

// SendHook writes what belongs with a send in the transaction that queues
// it, after its rows: the send and what the hook wrote exist together or not
// at all. An error rolls the send back and is what Mailer's method returns.
type SendHook func(ctx context.Context, q *database.Queries, sent Sent) error

// ErrNobody says a send with a SendHook was not made: its list is empty, or it or
// the template was archived meanwhile.
var ErrNobody = errors.New("mailer: the send has no audience")

type sendHookKey struct{}

// WithSendHook is ctx carrying hook to the next send Mailer's methods queue
// or schedule with it (POST /mail_tasks/single writes its caller's
// Idempotency-Key so). A send that would reach nobody does not call it: it is
// not made, and Mailer's method returns ErrNobody.
func WithSendHook(ctx context.Context, hook SendHook) context.Context {
	return context.WithValue(ctx, sendHookKey{}, hook)
}

func sendHookOf(ctx context.Context) SendHook {
	hook, _ := ctx.Value(sendHookKey{}).(SendHook)
	return hook
}

// pooled writes a send in the lane priority in a transaction of its own, so
// the send and its queue rows exist together or not at all: a send that fails
// to queue leaves no send without rows behind. It wakes the dispatcher once
// rows are queued. ctx's SendHook, if any, runs in the same transaction.
func (m *mailerImpl) pooled(ctx context.Context, priority Priority, write func(*queue) (uuid.UUID, queueResult, error)) (uuid.UUID, error) {
	return m.pooledWith(ctx, priority, nil, write)
}

// pooledWith is pooled for a send core was asked about (ResolvePreferences).
func (m *mailerImpl) pooledWith(ctx context.Context, priority Priority, verdicts *PreferenceVerdicts, write func(*queue) (uuid.UUID, queueResult, error)) (uuid.UUID, error) {
	var id uuid.UUID
	var result queueResult
	hook := sendHookOf(ctx)
	err := m.db.InTx(ctx, func(q *database.Queries) error {
		var err error
		if id, result, err = write(m.queueOf(q, priority, verdicts)); err != nil {
			return err
		}
		if hook == nil {
			return nil
		}
		if id == uuid.Nil {
			return ErrNobody
		}
		return hook(ctx, q, Sent{TaskID: id, Tracked: result.tracked})
	})
	if err != nil {
		return uuid.Nil, err
	}
	m.wakeIf(result.queued)
	m.wroteInbox(result.inbox)
	return id, nil
}

func (m *mailerImpl) Enqueue(ctx context.Context, arg database.CreateMailTaskParams) (uuid.UUID, error) {
	verdicts, err := m.listVerdicts(ctx, arg)
	if err != nil {
		return uuid.Nil, err
	}
	return m.pooledWith(ctx, PriorityBulk, verdicts, func(q *queue) (uuid.UUID, queueResult, error) {
		id, queued, err := q.enqueue(ctx, arg)
		return id, queueResult{queued: queued}, err
	})
}

// listVerdicts is what core says about an internal list's send's
// recipients (ResolvePreferences): a list's addresses are read, and core
// asked, before the transaction; the send's insert reads the list again.
func (m *mailerImpl) listVerdicts(ctx context.Context, arg database.CreateMailTaskParams) (*PreferenceVerdicts, error) {
	if !m.gatedPurpose(arg.Purpose) || arg.MailListID == nil {
		return nil, nil
	}
	addresses, err := m.db.GetMailingListAddresses(ctx, *arg.MailListID)
	if err != nil {
		return nil, err
	}
	recipients := make([]RecipientInfo, len(addresses))
	for i, address := range addresses {
		recipients[i] = RecipientInfo{Email: address}
	}
	return m.ResolvePreferences(ctx, SendPurpose{Purpose: arg.Purpose, Category: arg.Category}, recipients)
}

func (m *mailerImpl) EnqueueSingle(ctx context.Context, arg database.CreateSingleMailTaskParams) (uuid.UUID, error) {
	// Keycloak and core are asked before the transaction begins.
	var preferences *TrackingPreferences
	if arg.TrackingRequested {
		preferences = m.ResolvePeopleTracking(ctx, []RecipientInfo{{FullName: arg.RecipientFullName, Email: arg.RecipientEmail}})
	}
	return m.pooled(ctx, PrioritySystem, func(q *queue) (uuid.UUID, queueResult, error) {
		return q.enqueueSingle(ctx, arg, preferences, false)
	})
}

func (m *mailerImpl) EnqueueSystemSingle(ctx context.Context, arg database.CreateSingleMailTaskParams, preferences *TrackingPreferences) (uuid.UUID, bool, error) {
	if !m.SystemTrackingAvailable() || arg.TemplateID == nil {
		id, err := m.EnqueueSingle(ctx, arg)
		return id, false, err
	}
	// Keycloak and core are asked before the transaction begins.
	if preferences == nil {
		preferences = m.ResolveSystemTracking(ctx, []RecipientInfo{{FullName: arg.RecipientFullName, Email: arg.RecipientEmail}})
	}
	var tracked bool
	id, err := m.pooled(ctx, PrioritySystem, func(q *queue) (uuid.UUID, queueResult, error) {
		id, result, err := q.enqueueSingle(ctx, arg, preferences, true)
		tracked = result.tracked
		return id, result, err
	})
	return id, err == nil && tracked, err
}

func (m *mailerImpl) EnqueueTrackedSingle(ctx context.Context, arg database.CreateSingleMailTaskParams, preferences *TrackingPreferences) (uuid.UUID, error) {
	// Keycloak and core are asked before the transaction begins.
	if preferences == nil && arg.TrackingRequested {
		preferences = m.ResolvePeopleTracking(ctx, []RecipientInfo{{FullName: arg.RecipientFullName, Email: arg.RecipientEmail}})
	}
	verdicts, err := m.ResolvePreferences(ctx, SendPurpose{Purpose: arg.Purpose, Category: arg.Category},
		[]RecipientInfo{{FullName: arg.RecipientFullName, Email: arg.RecipientEmail}})
	if err != nil {
		return uuid.Nil, err
	}
	return m.pooledWith(ctx, PriorityBulk, verdicts, func(q *queue) (uuid.UUID, queueResult, error) {
		return q.enqueueSingle(ctx, arg, preferences, false)
	})
}

func (m *mailerImpl) EnqueueWithRecipients(ctx context.Context, params EnqueueWithRecipientsParams) (uuid.UUID, error) {
	// Core is asked before the transaction begins.
	switch {
	case params.Preferences != nil:
	case params.System:
		params.Preferences = m.ResolveSystemTracking(ctx, params.Recipients)
	case params.Tracking && !params.Inbox.only() && m.TrackingAvailable():
		params.Preferences = m.ResolveTracking(ctx, Addressed(params.Recipients))
	}
	var verdicts *PreferenceVerdicts
	if !params.SelfTest {
		var err error
		if verdicts, err = m.ResolvePreferences(ctx, params.Purpose, params.Recipients); err != nil {
			return uuid.Nil, err
		}
	}
	return m.pooledWith(ctx, PriorityBulk, verdicts, func(q *queue) (uuid.UUID, queueResult, error) {
		id, result, err := q.enqueueWithRecipients(ctx, params)
		if err != nil {
			return uuid.Nil, queueResult{}, err
		}
		return id, result, inboxNobody(params.Inbox, result)
	})
}

func (m *mailerImpl) wakeIf(queued bool) {
	if queued {
		m.wake()
	}
}

func (q *queue) Enqueue(ctx context.Context, arg database.CreateMailTaskParams) (uuid.UUID, error) {
	id, _, err := q.enqueue(ctx, arg)
	return id, err
}

func (q *queue) EnqueueSingle(ctx context.Context, arg database.CreateSingleMailTaskParams) (uuid.UUID, error) {
	id, _, err := q.enqueueSingle(ctx, arg, nil, false)
	return id, err
}

func (q *queue) EnqueueTrackedSingle(ctx context.Context, arg database.CreateSingleMailTaskParams, preferences *TrackingPreferences) (uuid.UUID, error) {
	id, _, err := q.enqueueSingle(ctx, arg, preferences, false)
	return id, err
}

func (q *queue) EnqueueWithRecipients(ctx context.Context, params EnqueueWithRecipientsParams) (uuid.UUID, error) {
	id, _, err := q.enqueueWithRecipients(ctx, params)
	return id, err
}

// The three ways to queue a send return the send and whether queue rows were
// written, which is when the dispatcher has something to do; a single mail
// says too whether its recipient is tracked.

// queueResult is what renderAndQueue wrote: whether a row is pending, and
// whether a pending row got a tracking token.
type queueResult struct {
	queued  bool
	tracked bool
	// inbox is what a send with an inbox channel wrote there.
	inbox *InboxCounts
}

// A send is queued in two steps (audience.go): it is opened, which writes its
// row, and its audience is resolved, which writes a queue row per recipient.
// The three functions below take both, one after the other, in the caller's
// transaction.

func (q *queue) enqueue(ctx context.Context, arg database.CreateMailTaskParams) (uuid.UUID, bool, error) {
	send, err := q.openToList(ctx, arg)
	if errors.Is(err, pgx.ErrNoRows) {
		// The template or the list was archived after the caller read it.
		q.logger.Warn().Msg("No mail queue items were created")
		return uuid.Nil, false, nil
	}
	if err != nil {
		q.logger.Err(err).Msg("Failed to enqueue mail task")
		return uuid.Nil, false, err
	}
	audience, err := q.listAudience(ctx, *arg.MailListID)
	if err != nil {
		q.logger.Err(err).Msg("Failed to enqueue mail task")
		return uuid.Nil, false, err
	}
	if len(audience) == 0 {
		q.logger.Warn().Msg("No mail queue items were created")
		return uuid.Nil, false, nil
	}
	result, err := q.queueAudience(ctx, send, audience, nil)
	return send.taskID, result.queued, err
}

// enqueueSingle queues a mail to one person; system says it is a service's
// mail, tracked as the system (SKYNOTIFY_TRACKING_SYSTEM) and never as asked.
// preferences, when it is tracked, is what ResolveTracking or
// ResolveSystemTracking found: the person's account, if Keycloak found one
// by address, becomes the row's recipient_sub.
func (q *queue) enqueueSingle(ctx context.Context, arg database.CreateSingleMailTaskParams, preferences *TrackingPreferences, system bool) (uuid.UUID, queueResult, error) {
	send, err := q.openSingle(ctx, arg, system)
	if err != nil {
		q.logger.Err(err).Msg("Failed to enqueue single mail task")
		return uuid.Nil, queueResult{}, err
	}
	result, err := q.queueAudience(ctx, send, []RecipientInfo{{FullName: arg.RecipientFullName, Email: arg.RecipientEmail}}, preferences)
	return send.taskID, result, err
}

// ErrSelfTestRecipients refuses a test mail (SelfTest) with other than one
// recipient: the bulk preference check leaves a test mail be only because it
// goes to its own sender alone.
var ErrSelfTestRecipients = errors.New("mailer: a test mail (SelfTest) goes to exactly one recipient, its sender")

func (q *queue) enqueueWithRecipients(ctx context.Context, params EnqueueWithRecipientsParams) (uuid.UUID, queueResult, error) {
	if params.SelfTest && len(params.Recipients) != 1 {
		return uuid.Nil, queueResult{}, ErrSelfTestRecipients
	}
	send, err := q.openToRecipients(ctx, params)
	if err != nil {
		return uuid.Nil, queueResult{}, err
	}
	result, err := q.queueAudience(ctx, send, params.Recipients, params.Preferences)
	return send.taskID, result, err
}

// mailTemplates holds one template's three parsed parts.
type mailTemplates struct {
	subject *textt.Template
	text    *textt.Template
	html    *htmlt.Template
	// names are the send variables the recipient's name tags are filled in
	// (recipient_name.go).
	names nameFields
}

// MailPart is one of the three parts of a Mail template a send parses.
type MailPart string

const (
	PartSubject   MailPart = "subject"
	PartPlainText MailPart = "plain text"
	PartHTML      MailPart = "html"
)

// ParseError is a part of a Mail template that does not parse.
type ParseError struct {
	Part MailPart
	Err  error
}

func (e *ParseError) Error() string {
	return fmt.Sprintf("invalid %s template: %v", e.Part, e.Err)
}

func (e *ParseError) Unwrap() error { return e.Err }

// CheckTemplate parses a Mail template's subject, plain text and HTML the way
// a send parses them, and returns a *ParseError for the first part that does
// not parse: a template stored like that would fail every send of it.
func CheckTemplate(subject, plainText, html string) error {
	_, err := parseMailTemplates(subject, plainText, html)
	return err
}

// parseMailTemplates parses all three parts or returns the first failure,
// naming the part that failed. Returning is the whole point: a Parse error
// hands back a nil template, so a part whose error is merely logged reaches
// Execute and dereferences nil. Keeping the three together means no caller can
// reintroduce that by handling one of them differently.
func parseMailTemplates(subject, plainText, html string) (mailTemplates, error) {
	subjectTemplate, err := textt.New("subject").Funcs(textFuncs).Parse(subject)
	if err != nil {
		return mailTemplates{}, &ParseError{Part: PartSubject, Err: err}
	}
	textTemplate, err := textt.New("text").Funcs(textFuncs).Parse(plainText)
	if err != nil {
		return mailTemplates{}, &ParseError{Part: PartPlainText, Err: err}
	}
	htmlTemplate, err := htmlt.New("html").Funcs(htmlFuncs).Parse(html)
	if err != nil {
		return mailTemplates{}, &ParseError{Part: PartHTML, Err: err}
	}
	printMissingAsNothing(subjectTemplate)
	printMissingAsNothing(textTemplate)
	return mailTemplates{subject: subjectTemplate, text: textTemplate, html: htmlTemplate, names: nameFieldsOf(subject, html)}, nil
}

// Rendered is one recipient's mail as a send queues it.
type Rendered struct {
	Subject string `json:"subject"`
	// The subject came out empty: a variable it prints is empty or was not given. The mail would go out without one.
	SubjectEmpty bool   `json:"subject_empty"`
	PlainText    string `json:"plain_text"`
	HTML         string `json:"html"`
}

// Render renders a Mail template's subject, plain text and HTML for one
// recipient exactly as a send renders what it queues: the send's variables —
// a JSON object, as a mail task keeps them — with the recipient's Email and
// FullName over them, and UnsubscribeUrl as the recipient's link (empty
// when they have none, whatever the send's variables say), the recipient's
// name filled in the name tags of the variables the subject and safeHTML
// print (recipient_name.go). A part that does not parse is a *ParseError.
func Render(subject, plainText, html string, variables []byte, recipient RecipientInfo) (Rendered, error) {
	parsed, err := parseMailTemplates(subject, plainText, html)
	if err != nil {
		return Rendered{}, err
	}
	var vars map[string]interface{}
	if err := json.Unmarshal(variables, &vars); err != nil {
		return Rendered{}, fmt.Errorf("invalid json variables: %w", err)
	}
	return parsed.render(vars, recipient)
}

// errHalfALetter is a part that is not UTF-8, which the queue cannot hold:
// slice counts bytes, and a letter like Ş is two.
var errHalfALetter = errors.New(`the text is not valid UTF-8: slice cuts by bytes, not letters; {{printf "%.1s" .FullName}} is the first letter`)

// render executes the three parts for one recipient. It is the one place a
// send and a preview render, so a preview is what the send would queue.
func (t mailTemplates) render(vars map[string]interface{}, recipient RecipientInfo) (Rendered, error) {
	return t.renderWith(vars, vars, recipient)
}

// renderWith renders the subject and the plain text with textVars and the
// HTML with htmlVars: a masked mail (mask.go) marks what it hid in the HTML
// only. A send passes the same variables to both.
func (t mailTemplates) renderWith(textVars, htmlVars map[string]interface{}, recipient RecipientInfo) (Rendered, error) {
	name := recipientName(recipient.FullName)
	withRecipient := func(vars map[string]interface{}) map[string]interface{} {
		data := make(map[string]interface{}, len(vars)+len(recipient.Variables)+3)
		for k, v := range vars {
			// The recipient's name tags in the subject's and the markup's
			// variables (recipient_name.go); every other value as it is.
			data[k] = t.names.withName(k, v, name)
		}
		for k, v := range recipient.Variables {
			data[k] = v
		}
		data["Email"] = recipient.Email
		data["FullName"] = recipient.FullName
		// Always the recipient's, empty when they have none: a send's own
		// UnsubscribeUrl variable never reaches the footer's link.
		data["UnsubscribeUrl"] = recipient.UnsubscribeURL
		return data
	}
	textData, htmlData := withRecipient(textVars), withRecipient(htmlVars)

	var subject, text, html bytes.Buffer
	if err := t.subject.Execute(&subject, textData); err != nil {
		return Rendered{}, fmt.Errorf("render %s: %w", PartSubject, err)
	}
	if err := t.text.Execute(&text, textData); err != nil {
		return Rendered{}, fmt.Errorf("render %s: %w", PartPlainText, err)
	}
	if err := t.html.Execute(&html, htmlData); err != nil {
		return Rendered{}, fmt.Errorf("render %s: %w", PartHTML, err)
	}
	for _, part := range []struct {
		name MailPart
		out  []byte
	}{{PartSubject, subject.Bytes()}, {PartPlainText, text.Bytes()}, {PartHTML, html.Bytes()}} {
		if !utf8.Valid(part.out) {
			return Rendered{}, fmt.Errorf("render %s: %w", part.name, errHalfALetter)
		}
	}
	return Rendered{Subject: subject.String(), SubjectEmpty: strings.TrimSpace(subject.String()) == "",
		PlainText: text.String(), HTML: html.String()}, nil
}

// renderAndQueue renders each row's mail and writes the queue rows, saying
// whether any is pending. A recipient whose mail does not render (a template
// that slices an empty name) is written failed with the render error, and the
// others are queued: one recipient never holds back a send to the rest. With
// strict, a mail that does not render is returned as the error and nothing is
// written. With refuseReserved, a recipient in a reserved domain (a seed
// account at example.com) is written failed with reservedDomainError, strict
// or not, and never reaches the relay. A recipient at a suppressed address
// (suppression.go) is written failed with suppressedError the same way,
// unless the send is account mail (AccountMail): then it is queued, its row
// flagged suppressed_but_sent. A recipient whose address left the duyuru
// stream is written failed with unsubscribedError when the send is in it
// (unsubscribe.go). kind says how the send is tracked (asked for
// with the flag on, every person's send with SKYNOTIFY_TRACKING_OPERATOR on, or
// a service's mail with SKYNOTIFY_TRACKING_SYSTEM on): each queued row gets a
// token or why not, as preferences — what core said before the transaction —
// allows, and the links a click is counted on are registered (tracking.go). A
// recipient whose account is being erased gets no row at all (withoutErased).
func (q *queue) renderAndQueue(ctx context.Context, rows []commonMailRow, strict bool, kind trackingKind, preferences *TrackingPreferences) (queueResult, error) {
	rows, err := q.withoutErased(ctx, rows)
	if err != nil {
		return queueResult{}, err
	}
	if len(rows) == 0 {
		return queueResult{}, nil
	}

	var taskVars map[string]interface{}
	if err := json.Unmarshal(rows[0].BodyVariables, &taskVars); err != nil {
		return queueResult{}, fmt.Errorf("invalid json variables: %w", err)
	}

	parsed, err := parseMailTemplates(rows[0].TemplateSubject, rows[0].PlainTextContent, rows[0].HtmlContent)
	if err != nil {
		return queueResult{}, err
	}

	suppressed, accountMail, err := q.suppressionsOf(ctx, rows)
	if err != nil {
		return queueResult{}, err
	}
	unsubscribed, err := q.unsubscribesOf(ctx, rows)
	if err != nil {
		return queueResult{}, err
	}
	gated, err := q.gated(ctx, rows)
	if err != nil {
		return queueResult{}, err
	}
	var flagged []string
	held := map[string]int{}

	queueItems := make([]database.CreateMailQueueItemsParams, 0, len(rows))
	var failed []database.CreateFailedMailQueueItemParams
	for _, row := range rows {
		if q.refuseReserved && reservedDomain(row.RecipientEmail) {
			q.logger.Warn().Str("task_id", row.TaskID.String()).
				Msg("A recipient is in a reserved domain: written failed, never sent; the others are queued")
			failed = append(failed, database.CreateFailedMailQueueItemParams{
				TaskID:            row.TaskID,
				RecipientFullName: row.RecipientFullName,
				RecipientEmail:    row.RecipientEmail,
				Priority:          int16(q.priority),
				Error:             reservedDomainError,
				RecipientSub:      row.RecipientSub,
				FailureClass:      FailureReserved,
			})
			continue
		}
		suppression, isSuppressed := suppressed[suppressionAddress(row.RecipientEmail)]
		if isSuppressed && !accountMail {
			q.logger.Warn().Str("task_id", row.TaskID.String()).Str("suppression", suppression.Source+" "+suppression.ReasonCode).
				Msg("A recipient's address is suppressed: written failed, never sent; the others are queued")
			failed = append(failed, database.CreateFailedMailQueueItemParams{
				TaskID:            row.TaskID,
				RecipientFullName: row.RecipientFullName,
				RecipientEmail:    row.RecipientEmail,
				Priority:          int16(q.priority),
				Error:             suppressedError(suppression),
				RecipientSub:      row.RecipientSub,
				FailureClass:      FailureSuppressed,
			})
			continue
		}
		if row.unsubscribed(unsubscribed) {
			q.logger.Warn().Str("task_id", row.TaskID.String()).
				Msg("A recipient left the duyuru stream: written failed, never sent; the others are queued")
			failed = append(failed, database.CreateFailedMailQueueItemParams{
				TaskID:            row.TaskID,
				RecipientFullName: row.RecipientFullName,
				RecipientEmail:    row.RecipientEmail,
				Priority:          int16(q.priority),
				Error:             unsubscribedError,
				RecipientSub:      row.RecipientSub,
				FailureClass:      FailurePreference,
			})
			continue
		}
		// The bulk preference check (preference_gate.go): the link core gave
		// for the person, SkyNotify's own for an address without an account,
		// or core's no.
		var checked *time.Time
		if gated {
			outcome := q.preferenceOf(row.RecipientSub, row.RecipientEmail)
			if outcome.skip != "" {
				held[outcome.skip]++
				failed = append(failed, database.CreateFailedMailQueueItemParams{
					TaskID:            row.TaskID,
					RecipientFullName: row.RecipientFullName,
					RecipientEmail:    row.RecipientEmail,
					Priority:          int16(q.priority),
					Error:             outcome.skip,
					RecipientSub:      row.RecipientSub,
					FailureClass:      failureClassOf(outcome.skip),
				})
				continue
			}
			if outcome.link != "" {
				row.UnsubscribeURL = outcome.link
			}
			checked = outcome.checked
		}
		rendered, err := parsed.render(taskVars, RecipientInfo{FullName: row.RecipientFullName, Email: row.RecipientEmail,
			UnsubscribeURL: row.UnsubscribeURL, Variables: row.RecipientVariables})
		if err != nil {
			if strict {
				return queueResult{}, err
			}
			q.logger.Err(err).Str("task_id", row.TaskID.String()).
				Msg("A recipient's mail did not render: written failed, the others are queued")
			failed = append(failed, database.CreateFailedMailQueueItemParams{
				TaskID:            row.TaskID,
				RecipientFullName: row.RecipientFullName,
				RecipientEmail:    row.RecipientEmail,
				Priority:          int16(q.priority),
				Error:             err.Error(),
				RecipientSub:      row.RecipientSub,
				FailureClass:      FailureRender,
			})
			continue
		}

		htmlRes := rendered.HTML

		queueItems = append(queueItems, database.CreateMailQueueItemsParams{
			TaskID:              row.TaskID,
			RecipientFullName:   row.RecipientFullName,
			RecipientEmail:      row.RecipientEmail,
			Subject:             rendered.Subject,
			Body:                rendered.PlainText,
			BodyHtml:            &htmlRes,
			Priority:            int16(q.priority),
			RecipientSub:        row.RecipientSub,
			SuppressedButSent:   isSuppressed,
			ListUnsubscribeUrl:  listUnsubscribeOf(row),
			SourceRef:           row.SourceRef,
			PreferenceCheckedAt: checked,
		})
		if isSuppressed {
			q.logger.Warn().Str("task_id", row.TaskID.String()).Str("suppression", suppression.Source+" "+suppression.ReasonCode).
				Msg("Account mail to a suppressed address: queued and flagged")
			flagged = append(flagged, suppression.Address)
		}
	}

	for reason, count := range held {
		q.logger.Info().Str("task_id", rows[0].TaskID.String()).Str("reason", reason).Int("count", count).
			Msg("Bulk preference check: recipients core holds back, written failed, never sent; the others are queued")
	}

	tracked := false
	if kind != trackNone && len(queueItems) > 0 {
		rule, err := q.planTracking(ctx, rows[0].TaskID, queueItems, preferences, kind)
		if err != nil {
			return queueResult{}, err
		}
		var probes []string
		if rule == linksSendLevel {
			probes = parsed.operatorProbes(taskVars)
		}
		if err := q.registerLinks(ctx, rows[0].TaskID, queueItems, rule, rows[0].HtmlContent, probes); err != nil {
			return queueResult{}, err
		}
		for _, item := range queueItems {
			tracked = tracked || item.TrackingToken != nil
		}
	}
	if len(queueItems) > 0 {
		if _, err = q.q.CreateMailQueueItems(ctx, queueItems); err != nil {
			return queueResult{}, err
		}
	}
	for _, item := range failed {
		if err := q.q.CreateFailedMailQueueItem(ctx, item); err != nil {
			return queueResult{}, err
		}
	}
	if len(flagged) > 0 {
		if err := q.q.FlagSuppressionsExempt(ctx, flagged); err != nil {
			return queueResult{}, err
		}
	}
	return queueResult{queued: len(queueItems) > 0, tracked: tracked}, nil
}

// dispatcherLogger is the dispatcher's: the mailer's (component mailer)
// with part dispatcher, never a second component member.
func (m *mailerImpl) dispatcherLogger() zerolog.Logger {
	return m.logger.With().Str("part", "dispatcher").Logger()
}

// workerLogger is worker id's: the mailer's with part worker and worker_id.
func (m *mailerImpl) workerLogger(id int) zerolog.Logger {
	return m.logger.With().Str("part", "worker").Int("worker_id", id).Logger()
}

func (m *mailerImpl) startDispatcher(ctx context.Context) {
	logger := m.dispatcherLogger()

	ticker := time.NewTicker(10 * time.Second)
	defer ticker.Stop()

	logger.Info().Msg("Started up")

	for {
		select {
		case <-ctx.Done():
			logger.Info().Msg("Shutting down")
			return

		case <-m.stop:
			logger.Info().Msg("Stopped: taking no more rows")
			return

		case <-ticker.C:
			if !m.drainQueue(ctx, &logger) {
				return
			}

		case <-m.nudge:
			// A single send should not wait out the tick: Keycloak's password
			// reset and verification mails are the ones a person is staring at.
			if !m.drainQueue(ctx, &logger) {
				return
			}
		}
	}
}

// drainQueue takes as many due rows as this process has idle workers: the
// system lane's first, then bulk rows while the bulk lane holds fewer than
// bulkSlots and the send budget leaves room. A worker that finishes a row
// wakes the dispatcher, which takes the next. A bulk lane at its budget waits
// for the tick: room opens as the windows slide.
func (m *mailerImpl) drainQueue(ctx context.Context, logger *zerolog.Logger) bool {
	// The tick or a nudge may win the select over a stop already made.
	if m.stopping() {
		return false
	}
	idle := m.workers - int(m.taken.Load())
	if idle <= 0 {
		return true
	}

	// The system lane's rows go to the workers before the bulk lane is
	// taken: nothing the bulk lane waits for holds back a login code.
	system := m.claim(ctx, logger, true, idle)
	if !m.dispatch(ctx, logger, system) {
		return false
	}
	// Counted once they are with the workers: the budget never holds a
	// system row back.
	m.countSystem(ctx, logger, len(system))
	bulkRoom := min(idle-len(system), m.bulkSlots-int(m.takenBulk.Load()))
	if bulkRoom > 0 {
		bulk := m.claimBulk(ctx, logger, bulkRoom)
		m.takenBulk.Add(int32(len(bulk)))
		if !m.dispatch(ctx, logger, bulk) {
			return false
		}
	}
	// What the contact consents of this turn's rows needed and core has not
	// said yet is fetched in the background, outside the transaction.
	m.fetchConsents(ctx, logger)
	// So is what the bulk preference check needed (preference_gate.go).
	m.fetchPreferences(ctx, logger)
	return true
}

// dispatch hands items, which this process took, to the workers. The
// channel holds a row per worker and no more rows are taken than workers
// are idle, so this never waits on a worker; at a stop the rows are in the
// channel, where Stop gives them back.
func (m *mailerImpl) dispatch(ctx context.Context, logger *zerolog.Logger, items []database.MailQueue) bool {
	if len(items) == 0 {
		return true
	}
	m.taken.Add(int32(len(items)))
	logger.Debug().Int("count", len(items)).Msg("Pulled pending jobs from database")
	for _, item := range items {
		select {
		case m.jobs <- item:
			logger.Debug().Str("job_id", item.ID.String()).Msg("Dispatched job to worker channel")
		case <-ctx.Done():
			logger.Info().Msg("Shutting down")
			return false
		}
	}
	return true
}

// claim takes up to maxRows due rows of one lane for this process, outside
// the send budget: the system lane always, the bulk lane when there is no
// budget (claimBulk).
func (m *mailerImpl) claim(ctx context.Context, logger *zerolog.Logger, systemLane bool, maxRows int) []database.MailQueue {
	var items []database.MailQueue
	var err error
	if systemLane {
		items, err = m.db.ProcessSystemQueueItems(ctx, database.ProcessSystemQueueItemsParams{
			ClaimedBy: m.claimant,
			MaxRows:   maxRows,
		})
	} else {
		items, err = m.db.ProcessBulkQueueItems(ctx, database.ProcessBulkQueueItemsParams{
			ClaimedBy: m.claimant,
			MaxRows:   maxRows,
		})
	}
	if err != nil {
		logger.Err(err).Bool("system_lane", systemLane).Msg("Failed to process queue items")
	}
	return items
}

// untake counts job, which this process took, as no longer held: sent,
// failed, put back for a retry or given back.
func (m *mailerImpl) untake(job database.MailQueue) {
	if Priority(job.Priority) <= PriorityBulk {
		m.takenBulk.Add(-1)
	}
	m.taken.Add(-1)
}

// wake asks the dispatcher to look at the queue now. It never blocks: a nudge
// already waiting is as good as a second one.
func (m *mailerImpl) wake() {
	select {
	case m.nudge <- struct{}{}:
	default:
	}
}

func (m *mailerImpl) startWorker(ctx context.Context, id int) {
	logger := m.workerLogger(id)

	senders, err := m.newSenders()
	if err != nil {
		logger.Fatal().Err(err).Msg("Failed to create SMTP client")
		return
	}

	logger.Info().Msg("Started up")

	for {
		select {
		case <-ctx.Done():
			logger.Info().Msg("Shutting down")
			return
		case <-m.stop:
			logger.Info().Msg("Stopped")
			return
		case job := <-m.jobs:
			if m.stopping() {
				// The row and the stop came together: give the row back
				// rather than begin it.
				m.release(ctx, &logger, job)
				continue
			}
			logger.Debug().Str("job_id", job.ID.String()).Msg("Worker picked up job")
			m.send(ctx, senders, &logger, job)

			// This worker is idle again: the dispatcher may take a row for it.
			m.untake(job)
			m.wake()
		}
	}
}

// outcomeTimeout bounds writing a send's outcome.
const outcomeTimeout = 5 * time.Second

// send sends job through its channel's sender and records the outcome. The
// outcome is written even when ctx ended as the send finished: a mail the
// relay took and the row not saying so would go out again after the lease. A
// send cut off because ctx ended (the process going away) is no failed
// attempt: the row keeps its claim and is put back when the lease runs out. A
// row of a channel this process has no sender for fails for good. A send that
// panics failed (errSendPanicked).
func (m *mailerImpl) send(ctx context.Context, senders map[string]ChannelSender, logger *zerolog.Logger, job database.MailQueue) {
	sender, known := senders[job.Channel]
	var err error
	if known {
		rowLogger := logger.With().Str("job_id", job.ID.String()).Logger()
		if err = m.withoutPanic(&rowLogger, duringSend, func() error { return sender.Send(ctx, job) }); errors.Is(err, errPanicked) {
			err = errSendPanicked
		}
	} else {
		err = unknownChannel(job.Channel)
	}
	if errors.Is(err, errSendLeaseLost) {
		// The claim was no longer this process's when the send was to begin:
		// nothing was sent, and the row is another claim's.
		m.lostLease(logger, job, "begin")
		return
	}
	record, cancel := context.WithTimeout(context.WithoutCancel(ctx), outcomeTimeout)
	defer cancel()
	if err != nil && known && ctx.Err() != nil {
		var dial dialError
		if errors.As(err, &dial) {
			// Cut off before the relay took the connection (the dial,
			// STARTTLS or AUTH): not even MAIL FROM went out. The row is
			// given back at once, its send start cleared, instead of being
			// written uncertain after its lease.
			if m.giveBack(record, logger, job) {
				logger.Warn().Err(err).Str("job_id", job.ID.String()).
					Msg("Send cut off by shutdown before the relay took the connection: the row is given back, no attempt counted")
			}
			return
		}
		logger.Warn().Err(err).Str("job_id", job.ID.String()).Dur("lease", m.lease).
			Msg("Send cut off by shutdown: no attempt counted; after its lease the row is sent again, or written uncertain if it is a bulk row whose send began")
		return
	}
	if err != nil {
		m.recordSendFailure(record, logger, job, err)
		return
	}
	m.metrics.sent(Priority(job.Priority), job.Channel)
	logger.Debug().Str("job_id", job.ID.String()).Msg("Sent email")

	n, err := m.db.SetMailQueueItemSent(record, database.SetMailQueueItemSentParams{
		ID:        job.ID,
		ClaimedBy: m.claimant,
		ClaimedAt: claimedAt(job),
	})
	if err != nil {
		logger.Err(err).Str("job_id", job.ID.String()).Msg("Failed to set mail queue item")
	} else if n == 0 {
		m.lostLease(logger, job, "sent")
	}
}

// claimedAt is when this claim of job began, which with the claimant fences
// its outcome: a later claim of the row, by this process too, has another.
func claimedAt(job database.MailQueue) time.Time {
	if job.ClaimedAt == nil {
		return time.Time{}
	}
	return *job.ClaimedAt
}

// errSendLeaseLost is a send that did not begin: when it was to stamp its
// start, the row's claim was no longer this process's (its lease ran out, or
// another process took it). Nothing was sent; nothing is recorded.
var errSendLeaseLost = errors.New("send not begun: the row's claim is no longer this process's")

// beginSend stamps the start of job's send (send_started_at), right before
// the mail is handed over: the relay dialled, Graph asked. From then on a
// lease that runs out makes a bulk row uncertain instead of putting it back
// (ResetDeadJobs): it may have gone out, and is not sent again on its own
// once its lease runs out. Only a bulk row this process took through a claim is stamped:
// the system lane is put back as ever after its lease, and a row without a
// claim (SendOnce) has none to fence on. A failed stamp sends nothing: the
// error is tried again later, or errSendLeaseLost when the claim is gone.
func (m *mailerImpl) beginSend(ctx context.Context, job database.MailQueue) error {
	if m.db == nil || job.ClaimedAt == nil || Priority(job.Priority) > PriorityBulk {
		return nil
	}
	n, err := m.db.StampMailQueueSendStarted(ctx, database.StampMailQueueSendStartedParams{
		ID:        job.ID,
		ClaimedBy: m.claimant,
		ClaimedAt: *job.ClaimedAt,
	})
	if err != nil {
		return fmt.Errorf("send failed: stamp the send's start: %w", err)
	}
	if n == 0 {
		return errSendLeaseLost
	}
	return nil
}

// lostLease logs an outcome this process could not record: the row's lease
// ran out and it was put back to pending (another process sends it and
// records the outcome), another process took it since, or, a bulk row whose
// send began, it was written uncertain. An uncertain row still takes this
// claim's sent or failed for good (SetMailQueueItemSent,
// SetMailQueueItemFailed), not a retry: it stays uncertain.
func (m *mailerImpl) lostLease(logger *zerolog.Logger, job database.MailQueue, outcome string) {
	logger.Warn().Str("job_id", job.ID.String()).Str("outcome", outcome).
		Str("claimant", m.claimant).Dur("lease", m.lease).
		Msg("Lease on the mail queue item ran out: outcome not recorded (the row was put back, taken again, or written uncertain)")
}

// permanentError marks a failure that retrying cannot fix — a malformed address
// will be just as malformed in four minutes.
type permanentError struct{ err error }

func (e permanentError) Error() string { return e.err.Error() }
func (e permanentError) Unwrap() error { return e.err }

func (m *mailerImpl) recordSendFailure(ctx context.Context, logger *zerolog.Logger, job database.MailQueue, sendErr error) {
	// The relay asking the account to slow down holds the bulk lane, and
	// costs a bulk row no attempt (bulk_guard.go).
	if m.deferThrottled(ctx, logger, job, sendErr) {
		return
	}
	reason := sendErr.Error()

	// The class says why (docs/delivery-failures.md): permanent when the
	// relay or Graph refused the address (permanentError), else transient
	// once the attempts ran out, or uncertain.
	class := sendFailureClass(sendErr)
	// A bulk row whose send panicked may have gone out: a second copy is worse
	// than a missing one. A login code is tried again.
	if errors.Is(sendErr, errSendPanicked) && Priority(job.Priority) <= PriorityBulk {
		class = FailureUncertain
	}
	givingUp := class != FailureTransient || job.Attempts+1 >= maxSendAttempts

	if givingUp {
		logger.Err(sendErr).
			Str("job_id", job.ID.String()).
			Int("attempts", job.Attempts+1).
			Str("failure_class", class).
			Msg("Giving up on email")

		n, err := m.db.SetMailQueueItemFailed(ctx, database.SetMailQueueItemFailedParams{
			ID:           job.ID,
			ClaimedBy:    m.claimant,
			ClaimedAt:    claimedAt(job),
			Error:        &reason,
			FailureClass: class,
		})
		if err != nil {
			logger.Err(err).Str("job_id", job.ID.String()).Msg("Failed to set mail queue item")
		} else if n == 0 {
			m.lostLease(logger, job, "failed")
		} else {
			m.metrics.failed(Priority(job.Priority), class, 1)
			if class == FailureUncertain {
				m.recordEngineEvent(ctx, logger, EngineUncertain)
			}
			m.suppressRefused(ctx, logger, job, sendErr)
			m.countSendFailure(ctx, logger, job)
		}
		return
	}

	delay := retryDelay(job.Attempts)
	// A relay that said when to come back (Graph's Retry-After on a 429 or
	// a 503) is not tried sooner.
	var later interface{ RetryAfter() time.Duration }
	if errors.As(sendErr, &later) && later.RetryAfter() > delay {
		delay = later.RetryAfter()
	}
	attempts, err := m.db.RescheduleMailQueueItem(ctx, database.RescheduleMailQueueItemParams{
		ID:           job.ID,
		ClaimedBy:    m.claimant,
		ClaimedAt:    claimedAt(job),
		Error:        &reason,
		DelaySeconds: int(delay.Seconds()),
	})
	if errors.Is(err, pgx.ErrNoRows) {
		m.lostLease(logger, job, "retry")
		return
	}
	if err != nil {
		logger.Err(err).Str("job_id", job.ID.String()).Msg("Failed to reschedule mail queue item")
		return
	}

	logger.Warn().Err(sendErr).
		Str("job_id", job.ID.String()).
		Int("attempts", attempts).
		Dur("retry_in", delay).
		Msg("Retrying email")
}

// nonEmpty is s, or nil when it is empty.
// listUnsubscribeOf is the link a row keeps for List-Unsubscribe: the
// recipient's, unless it goes in the body only.
func listUnsubscribeOf(row commonMailRow) *string {
	if row.UnsubscribeInBodyOnly {
		return nil
	}
	return nonEmpty(row.UnsubscribeURL)
}

func nonEmpty(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
