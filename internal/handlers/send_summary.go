package handlers

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/rs/zerolog/log"
	"github.com/skylab-kulubu/skynotify-backend/internal/apperrors"
	"github.com/skylab-kulubu/skynotify-backend/internal/bounce"
	"github.com/skylab-kulubu/skynotify-backend/internal/database"
	"github.com/skylab-kulubu/skynotify-backend/internal/mailer"
)

// summaryTimeZone is where the club is. "Sent today" on the home screen has to
// be a Turkish operator's today, whatever zone the server runs in.
const summaryTimeZone = "Europe/Istanbul"

// The home screen charts 30 days and lists 5 sends. The bounds keep a request
// to a few index range scans and a short list: a quarter of daily points, and
// no more recent sends than fit a screen.
const (
	defaultSummaryDays   = 30
	maxSummaryDays       = 90
	defaultSummaryRecent = 5
	maxSummaryRecent     = 20
)

// keycloakGroupNameBudget is all the time a response gives Keycloak to name the
// groups among its sends, however many there are.
const keycloakGroupNameBudget = 2 * time.Second

// SendStatus is a send's status. A mail task has none of its own; the database
// function mail_task_status derives it from the task's recipients, and it is
// the only definition. The send list filters and the summary counts by
// mail_task_list_status, the same but for a send whose every recipient was
// skipped: skipped there, apart from the failed ones.
type SendStatus string

const (
	// SendStatusFailed: at least one recipient failed, whatever the others did,
	// other than one skipped: a reserved domain (reserved_domain) or a
	// suppressed address (suppressed); or every recipient was skipped; or no
	// recipient was queued and a minute has passed since the send.
	SendStatusFailed SendStatus = "failed"
	// SendStatusSending: none failed and at least one is pending or processing;
	// or no recipient is queued yet, within a minute of the send.
	SendStatusSending SendStatus = "sending"
	// SendStatusSent: none failed, none queued, at least one sent.
	SendStatusSent SendStatus = "sent"
	// SendStatusScheduled: a scheduled send that has not gone out yet, its
	// recipients not read.
	SendStatusScheduled SendStatus = "scheduled"
	// SendStatusFireFailed: a scheduled send that could not go out and will
	// not: it reached nobody (SendSchedule.Error says why).
	SendStatusFireFailed SendStatus = "fire_failed"
	// SendStatusCancelled: a scheduled send cancelled before its time: it
	// reached nobody. One cancelled after it went out reads by its recipients.
	SendStatusCancelled SendStatus = "cancelled"
)

// sendListedSkipped is what a send whose every recipient was skipped on
// purpose is listed and counted under: nobody was tried. No SendStatus, as
// the send's own status is failed.
const sendListedSkipped = "skipped"

const (
	audienceMailingList = "mailing_list"
	audienceSingle      = "single"
	// Only a Mail onayı request goes to several people at once; each is sent
	// to on their own, a single send each.
	audiencePeople = "people"

	// The same source values as MailingListItem.
	sourceInternal = "internal"
	sourceKeycloak = "keycloak"
)

// boundedQueryInt reads an optional whole-number query parameter between 1 and
// upper, falling back to fallback when it is absent.
func boundedQueryInt(c fiber.Ctx, name string, fallback, upper int) (int, error) {
	raw := strings.TrimSpace(c.Query(name))
	if raw == "" {
		return fallback, nil
	}
	value, err := strconv.Atoi(raw)
	if err != nil || value < 1 || value > upper {
		return 0, apperrors.ErrValidation.WithParams(map[string]interface{}{
			name: fmt.Sprintf("must be a whole number from 1 to %d", upper),
		})
	}
	return value, nil
}

// parseSendStatusFilter reads the send list's status filter; an empty value
// lists every send.
func parseSendStatusFilter(raw string) (*string, error) {
	status := SendStatus(strings.ToLower(strings.TrimSpace(raw)))
	switch status {
	case "":
		return nil, nil
	case SendStatusFailed, SendStatusSending, SendStatusSent, SendStatusScheduled, SendStatusFireFailed, SendStatusCancelled, sendListedSkipped:
		value := string(status)
		return &value, nil
	default:
		return nil, apperrors.ErrValidation.WithParams(map[string]interface{}{
			"status": "must be one of failed, skipped, sending, sent, scheduled, fire_failed, cancelled",
		})
	}
}

// parseRecipientStatusFilter reads a send's recipient filter: a queue status,
// not a send's derived one. An empty value lists every recipient.
func parseRecipientStatusFilter(raw string) (database.NullMailQueueStatus, error) {
	status := database.MailQueueStatus(strings.ToLower(strings.TrimSpace(raw)))
	switch status {
	case "":
		return database.NullMailQueueStatus{}, nil
	case database.MailQueueStatusPending, database.MailQueueStatusProcessing,
		database.MailQueueStatusSent, database.MailQueueStatusFailed:
		return database.NullMailQueueStatus{MailQueueStatus: status, Valid: true}, nil
	default:
		return database.NullMailQueueStatus{}, apperrors.ErrValidation.WithParams(map[string]interface{}{
			"status": "must be one of pending, processing, sent, failed",
		})
	}
}

// QueueCounts counts queue rows — one per recipient of a send — by the status
// the mailer left them in.
type QueueCounts struct {
	Pending    int64 `json:"pending"`
	Processing int64 `json:"processing"`
	Sent       int64 `json:"sent"`
	Failed     int64 `json:"failed"`
}

// QueueTotals is a send's recipients by status, and how many of them the
// suppression list touched: suppressed (written failed, never sent: their
// address is suppressed; counted in failed too), suppressed_but_sent (account
// mail sent to a suppressed address anyway, flagged; counted in their status),
// undelivered (the mail definitely did not reach, refused while sending or
// reported so later) and refused (the ones refused while sending).
type QueueTotals struct {
	QueueCounts
	// Not sent on purpose, nothing tried: a suppressed or unsubscribed address, a missing consent, a preference, another address of the same person, a reserved domain, a cancelled send (in failed too). failed without them is the mail that was tried and failed.
	Skipped int64 `json:"skipped"`
	// Skipped, never sent: an address in a domain reserved for examples and tests (in skipped and failed too).
	Reserved int64 `json:"reserved"`
	// Written failed, never sent, skipped: the address is suppressed — a bounce, an unsubscribe, a missing contact consent (in failed too).
	Suppressed int64 `json:"suppressed"`
	// Skipped, never sent: the person turned the send's category off in core (communication preferences; in failed too).
	OptedOut int64 `json:"opted_out"`
	// Skipped, never sent: the address left SkyNotify's duyuru stream through its own link (in suppressed and failed too).
	Unsubscribed int64 `json:"unsubscribed"`
	// Skipped, never sent: core says the account is disabled or being erased (in failed too).
	Inactive int64 `json:"inactive"`
	// Skipped, never sent: two or more accounts hold the address, so no one preference stands for it (in failed too).
	Ambiguous int64 `json:"ambiguous"`
	// Account mail sent to a suppressed address anyway, flagged (in its status too).
	SuppressedButSent int64 `json:"suppressed_but_sent"`
	// The mail definitely did not reach: the relay refused the address while sending (refused; in failed too), or a report said later that the delivery failed (no such address, a full mailbox, a refusal, a server not reached; in sent too). A delay report does not count. Null when they are not known: the NDR reader had not begun to record bounces when the send's first mail went out (it is off, or first read one of its mailboxes more than 30 days later), one of them has not been read for a day, or the first mail is more than a year old and they are deleted.
	Undelivered *int64 `json:"undelivered" extensions:"x-nullable"`
	// The relay refused the address for good while sending (in failed and undelivered too). Known without the NDR reader; null for a send whose first mail is from before 21 October 2026, when SkyNotify began to record refusals, or more than a year old.
	Refused *int64 `json:"refused" extensions:"x-nullable"`
	// Skipped, never sent: the send was cancelled while the recipient was still pending (in failed too).
	Cancelled int64 `json:"cancelled"`
}

// SendCounts counts sends by the status they are listed under. Each number equals the
// X-Total-Count of the send list filtered by that status.
type SendCounts struct {
	// A recipient failed, or none was queued a minute after the send. Not the sends in skipped, whose status field says failed too.
	Failed int64 `json:"failed"`
	// Every recipient was skipped on purpose: nobody was tried. Not one cancelled before any mail went out (cancelled) or that wrote inbox items (sent).
	Skipped int64 `json:"skipped"`
	Sending int64 `json:"sending"`
	Sent    int64 `json:"sent"`
	// Scheduled for later and not gone out yet.
	Scheduled int64 `json:"scheduled"`
	// Scheduled sends that could not go out.
	FireFailed int64 `json:"fire_failed"`
	// Sends cancelled before any mail went out: a scheduled one before its time, or one whose every recipient was skipped by then (its status field says failed).
	Cancelled int64 `json:"cancelled"`
}

// DailySent is the mail sent on one calendar day in the summary's time zone.
type DailySent struct {
	Date string `json:"date" example:"2026-09-22"`
	Sent int64  `json:"sent"`
	// The day's sent mail by stream; the three add up to sent.
	ByStream StreamCounts `json:"by_stream"`
}

// StreamCounts is mail by stream: system (a System template's mail: account,
// ticket, Forms confirmation), duyuru (a duyuru send; one without a purpose
// when it went in the bulk lane) and islem (any other).
type StreamCounts struct {
	Duyuru int64 `json:"duyuru"`
	Islem  int64 `json:"islem"`
	System int64 `json:"system"`
}

// SendAudience is who a send went to: a mailing list — an internal one or a
// Keycloak group, told apart by source as in the mailing list API — or the one
// recipient of a single send, or a fixed Forms snapshot. Fields that do not
// apply to the kind are null; Forms-only fields are omitted on legacy audiences.
//
// A Mail onayı request's audience is this type too, so a request reads as the
// send it becomes, and one to several people is people, its recipients naming
// them. A send is never people: approving such a request queues one single
// send per person. A form source queues one bulk send for its fixed snapshot.
type SendAudience struct {
	// Present only for kind=form: the persistent source ID, distinct from form_id.
	FormSourceID *uuid.UUID `json:"form_source_id,omitempty"`
	// The original Forms form; clients construct the link from a fixed trusted origin.
	FormID *uuid.UUID `json:"form_id,omitempty"`
	// The original snapshot count, fixed when Forms prepared the source.
	RecipientCount *int       `json:"recipient_count,omitempty"`
	PreparedAt     *time.Time `json:"prepared_at,omitempty"`
	// mailing_list, single, form, or — only on a Mail onayı request — people. A News send is a mailing_list with a name alone, its audience's: "Kayıtlı herkes", "2026–2027 yılı üyeleri" or the teams; mail_list_id and source are null.
	Kind              string     `json:"kind" enums:"mailing_list,single,people,form"`
	MailListID        *uuid.UUID `json:"mail_list_id"`
	Name              *string    `json:"name"`
	Source            *string    `json:"source" enums:"internal,keycloak,forms"`
	RecipientFullName *string    `json:"recipient_full_name"`
	RecipientEmail    *string    `json:"recipient_email"`
}

// SendSummary is what the home screen shows: the queue as it stands, whether
// the sender is paused, sends by status, the mail sent per day, and the latest
// sends.
type SendSummary struct {
	TimeZone    string      `json:"time_zone" example:"Europe/Istanbul"`
	QueueCounts QueueCounts `json:"queue_counts"`
	// True while MAIL_SENDER=paused holds the sender back, as after a restore
	// from backup: mail is queued and stays pending, and none is sent until
	// the variable is removed and SkyNotify redeployed.
	SenderPaused bool `json:"sender_paused"`
	// True while SKYNOTIFY_TRACKING=on: a send may ask for open and click tracking. The send form shows its tracking box only then.
	TrackingAvailable bool `json:"tracking_available"`
	// True while SKYNOTIFY_TRACKING_OPERATOR=on with SKYNOTIFY_TRACKING=on: every person's send (a list, a group, people, a Forms source, a Mail onayı request) is tracked whether it asked or not, of any template. The send form then shows no tracking box: a send's tracking field is ignored.
	TrackingAlways bool `json:"tracking_always"`
	// True while SKYNOTIFY_MAIL_PURPOSE=on: a send names its purpose (islem or duyuru) and a duyuru send its category, and the purpose picks the mailbox it goes out from. The send form shows its purpose, category and statements only then; while it is false they are ignored.
	PurposeAvailable bool `json:"purpose_available"`
	// True while SKYNOTIFY_LIST_CONSENT=on, as tracking-mode says it: the list send form shows the own event statement box.
	ListConsentAvailable bool `json:"list_consent_available"`
	// Until when the bulk lane takes nothing because the relay throttled the account (SMTP 421, 432, 4.7.x; Graph 429, 503; SKYNOTIFY_THROTTLE_PAUSE): lists, groups and News sends wait, single mail goes. Null when not held.
	BulkHeldUntil *time.Time `json:"bulk_held_until"`
	// The sender engine as it stands: its lanes, the send budget, and what needs someone. kind does not narrow it.
	Engine      SendEngine     `json:"engine"`
	SendCounts  SendCounts     `json:"send_counts"`
	DailySent   []DailySent    `json:"daily_sent"`
	RecentSends []MailTaskItem `json:"recent_sends"`
}

// SendEngine is the sender engine as it stands: counts and times only, never a
// person, an address or a send.
type SendEngine struct {
	Lanes  EngineLanes  `json:"lanes"`
	Budget EngineBudget `json:"budget"`
	// The paused sends, by why.
	PausedSends EnginePausedSends `json:"paused_sends"`
	// Recipients of the last 7 days whose mail may have gone out: nobody sends them again unless someone retries their send's failures with include_uncertain.
	UncertainRecipients int64 `json:"uncertain_recipients"`
	// Failed recipients of the last 7 days a retry of their send's failures would put back now (retryable, over every send).
	RetryableRecipients int64 `json:"retryable_recipients"`
	// The scheduled sends that have not gone out yet.
	Schedules   EngineSchedules   `json:"schedules"`
	Last24Hours EngineLast24Hours `json:"last_24_hours"`
}

// EngineLanes are the queue's two lanes: bulk (lists, groups, approved and
// News sends) and system (single mail a person waits for). Their pending and
// processing add up to queue_counts.
type EngineLanes struct {
	Bulk   EngineLane `json:"bulk"`
	System EngineLane `json:"system"`
}

// EngineLane is one lane of the queue.
type EngineLane struct {
	// Recipients still to be sent, a paused send's too.
	Pending    int64 `json:"pending"`
	Processing int64 `json:"processing"`
	// For how many seconds the longest waiting recipient has been due; null when none is due (a paused send's are not, nor one waiting for its next attempt).
	OldestPendingSeconds *int64 `json:"oldest_pending_seconds"`
}

// EngineBudget is the send budget's two windows: the last minute
// (SKYNOTIFY_RATE_PER_MINUTE) and the last 24 hours
// (SKYNOTIFY_DAILY_RECIPIENT_BUDGET).
type EngineBudget struct {
	Minute EngineBudgetWindow `json:"minute"`
	Day    EngineBudgetWindow `json:"day"`
}

// EngineBudgetWindow is what one window of the send budget took, as the
// budget counts it, and its limit.
type EngineBudgetWindow struct {
	// What both lanes took. May pass limit: the system lane never waits for the budget.
	Used int `json:"used"`
	// 0: no limit.
	Limit int `json:"limit"`
	// What the bulk lane took.
	BulkUsed int `json:"bulk_used"`
	// The bulk lane's share of limit: at it, bulk mail waits. 0: no limit.
	BulkLimit int `json:"bulk_limit"`
}

// EnginePausedSends counts the paused sends by why.
type EnginePausedSends struct {
	Operator int64 `json:"operator"`
	// Paused by SkyNotify: too many recipients failed at the relay.
	FailureRate int64 `json:"failure_rate"`
}

// EngineSchedules is the scheduled sends still to go out.
type EngineSchedules struct {
	// How many wait for their time, or for another attempt.
	Waiting int64 `json:"waiting"`
	// How many of them go out within 7 days.
	Next7Days int64 `json:"next_7_days"`
	// When the next one is due; null with none waiting. Of one that could not go out yet it is the next attempt, of one going out now the time another process may take it over. More than a minute in the past: no process fires them.
	NextAt *time.Time `json:"next_at"`
}

// EngineLast24Hours counts what the engine lived through in the last 24
// hours.
type EngineLast24Hours struct {
	// Replies of the relay that held the bulk lane (bulk_held_until).
	Throttles int64 `json:"throttles"`
	// Sends that paused themselves, their failure rate past the threshold.
	FailurePauses int64 `json:"failure_pauses"`
	// Retries of a send's failures someone asked for.
	RetryRequests int64 `json:"retry_requests"`
	// Recipients whose mail may have gone out, written so.
	Uncertain int64 `json:"uncertain"`
	// Scheduled sends that went out at their time.
	SchedulesFired int64 `json:"schedules_fired"`
	// Scheduled sends given up on: they reached nobody.
	ScheduleFailures int64 `json:"schedule_failures"`
}

func sendEngine(state mailer.EngineState) SendEngine {
	lane := func(s mailer.LaneState) EngineLane {
		out := EngineLane{Pending: s.Pending, Processing: s.Processing}
		if s.OldestDue != nil {
			seconds := int64(s.OldestDue.Seconds())
			out.OldestPendingSeconds = &seconds
		}
		return out
	}
	return SendEngine{
		Lanes:               EngineLanes{Bulk: lane(state.Bulk), System: lane(state.System)},
		Budget:              EngineBudget{Minute: EngineBudgetWindow(state.Minute), Day: EngineBudgetWindow(state.Day)},
		PausedSends:         EnginePausedSends{Operator: state.PausedByOperator, FailureRate: state.PausedByFailureRate},
		UncertainRecipients: state.Uncertain,
		RetryableRecipients: state.Retryable,
		Schedules:           EngineSchedules{Waiting: state.Schedules.Waiting, Next7Days: state.Schedules.NextWeek, NextAt: state.Schedules.Next},
		Last24Hours:         EngineLast24Hours(state.Last24Hours),
	}
}

// TrackingMode is how SkyNotify tracks a person's send: what the send form needs
// to show its box, or to say that every send is tracked. It names no send and
// no person.
type TrackingMode struct {
	// True while SKYNOTIFY_TRACKING=on: a send may ask for open and click tracking.
	TrackingAvailable bool `json:"tracking_available"`
	// True while SKYNOTIFY_TRACKING_OPERATOR=on too: every person's send is tracked, the send form shows no box and a send's tracking field is ignored.
	TrackingAlways bool `json:"tracking_always"`
	// True while SKYNOTIFY_MAIL_PURPOSE=on: a send names its purpose (islem or duyuru), and a duyuru send its category; tracking follows tracking_available and tracking_always whatever the purpose. False: the fields are ignored.
	PurposeAvailable bool `json:"purpose_available"`
	// True while SKYNOTIFY_PROMOTIONAL=on (with purpose_available): a duyuru send may say it is promotional (commercial_content_absent false: its main purpose is promoting a product or a service, such as a discount code, a company's job posting, a sale or a raffle), and then goes only to those who consented to promotional mail, each with the link that withdraws that consent. False: such a send is refused (400 mail_task.commercial_content_not_allowed).
	PromotionalAvailable bool `json:"promotional_available"`
	// True while SKYNOTIFY_LIST_CONSENT=on: an address without an account gets a duyuru only with its announcement consent, whatever the send (a list, one person, an approved send); islem mail is not held. On or off, a duyuru to a Forms source goes to a respondent who is neither a Member nor a member of the current membership year, with an account or without, only with that consent. A list or group send that states own_event_statement (the mail is about the list's own event or work) needs none. The list send form shows that box only then.
	ListConsentAvailable bool `json:"list_consent_available"`
	// True while MANUAL_INBOX_CHANNEL=on: a send to a Keycloak group or a Forms source, and a News send, may name inbox among its channels. False: naming it is refused (400 send.inbox_not_enabled). The send form shows its channels only then.
	InboxAvailable bool `json:"inbox_available"`
	// True while SKYNOTIFY_NEWS_APPROVAL_SCHEDULE=on: a send submitted for approval may ask for a time (scheduled_at), and its approver may set one. False: a time is refused (409 schedule.not_supported). A direct send is scheduled whatever this says.
	ApprovalScheduleAvailable bool `json:"approval_schedule_available"`
}

// GetTrackingMode godoc
//
//	@Summary		How a person's send is tracked
//	@Description	tracking_available, tracking_always and purpose_available, as the summary says them, promotional_available, inbox_available and approval_schedule_available, for anyone who may use SkyNotify: someone who only submits a send for approval sees whether it will be tracked and whether it names a purpose. It is a setting of SkyNotify, not of any send.
//	@Tags			Mail gönderimleri
//	@Produce		json
//	@Success		200	{object}	handlers.TrackingMode
//	@Failure		403	{object}	apperrors.Problem	"Forbidden"
//	@ID				getTrackingMode
//	@Security		keycloak
//	@Router			/mail_tasks/tracking-mode [get]
func (h *mailHandlerImpl) GetTrackingMode(c fiber.Ctx) error {
	return c.JSON(TrackingMode{TrackingAvailable: h.mailer.TrackingAvailable(), TrackingAlways: h.mailer.OperatorTrackingAlways(), PurposeAvailable: h.mailer.PurposeAvailable(), PromotionalAvailable: h.mailer.PromotionalAvailable(), ListConsentAvailable: h.mailer.ListConsentAvailable(), InboxAvailable: h.manualInbox, ApprovalScheduleAvailable: h.approvalSchedule})
}

// GetSummary godoc
//
//	@Summary		Summarise mail sends
//	@Description	Queue rows (one per recipient) by status; sender_paused, true while MAIL_SENDER=paused holds the sender back (after a restore from backup: mail is queued and stays pending, none is sent); tracking_available, true while SKYNOTIFY_TRACKING=on (a send may ask for open and click tracking); tracking_always, true while SKYNOTIFY_TRACKING_OPERATOR=on too (every person's send is tracked, the field is ignored, the send form shows no box); sends by derived status, each equal to the X-Total-Count of the send list filtered by it; mail sent per Europe/Istanbul day over the last days (zero-filled, oldest first, ending today), each split by stream (by_stream: system, duyuru, islem); and the latest sends. kind, as the send list takes it (kind=bulk,single for what people sent), narrows send_counts, daily_sent and recent_sends to the sends of those kinds; queue_counts and engine stay the whole queue's. engine is the sender engine as it stands: each lane's waiting recipients and for how long the longest waiting one has been due, the minute's and the day's send budget (used and limit), the paused sends, the recipients that need someone (uncertain, retryable), and the last 24 hours' throttles, failure rate pauses, retries by hand, uncertain recipients and scheduled sends that went out or could not; engine.schedules are the scheduled sends still to go out. Derived status: failed (a recipient failed, other than one skipped: a reserved domain (reserved_domain) or a suppressed address (suppressed); every recipient was skipped; or none was queued a minute after the send), sending (none failed and some pending or processing, or none queued yet within that minute), sent (none failed or queued, some sent), scheduled (a send scheduled for later that has not gone out), fire_failed (one that could not go out and will not), cancelled (one cancelled before its time).
//	@Tags			Mail gönderimleri
//	@Produce		json
//	@Param			days	query		int			false	"Days in the daily series, ending today in Europe/Istanbul (1-90)"													default(30)
//	@Param			recent	query		int			false	"Latest sends to list, newest first (1-20)"																			default(5)
//	@Param			kind	query		[]string	false	"Only sends of any of these kinds, comma separated or repeated, as the send list takes them: bulk, single, system"	Enums(bulk,single,system)	collectionFormat(csv)
//	@Success		200		{object}	handlers.SendSummary
//	@Failure		400		{object}	apperrors.Problem	"Bad Request"
//	@Failure		403		{object}	apperrors.Problem	"Forbidden"
//	@Failure		500		{object}	apperrors.Problem	"Internal Server Error"
//	@ID				getMailTaskSummary
//	@Security		keycloak
//	@Router			/mail_tasks/summary [get]
func (h *mailHandlerImpl) GetSummary(c fiber.Ctx) error {
	days, err := boundedQueryInt(c, "days", defaultSummaryDays, maxSummaryDays)
	if err != nil {
		return err
	}
	recent, err := boundedQueryInt(c, "recent", defaultSummaryRecent, maxSummaryRecent)
	if err != nil {
		return err
	}
	kinds, ok := sendKindsParam(c)
	if !ok {
		return apperrors.ErrValidation.WithParams(map[string]interface{}{"kind": sendKindsRule})
	}

	counts, err := h.db.CountMailQueueByStatus(c.Context())
	if err != nil {
		return err
	}

	sendCounts, err := h.db.CountMailTasksByStatus(c.Context(), kinds)
	if err != nil {
		return err
	}

	series, err := h.db.GetDailySentCounts(c.Context(), database.GetDailySentCountsParams{
		TimeZone: summaryTimeZone,
		AsOf:     h.now(),
		Days:     days,
		Kinds:    kinds,
	})
	if err != nil {
		return err
	}
	dailySent := make([]DailySent, len(series))
	for i, day := range series {
		dailySent[i] = DailySent{Date: day.Day.Format("2006-01-02"), Sent: day.Sent,
			ByStream: StreamCounts{Duyuru: day.Duyuru, Islem: day.Islem, System: day.System}}
	}

	sends, err := h.db.ListMailTaskSends(c.Context(), database.ListMailTaskSendsParams{
		Limit: int32(recent),
		Kinds: kinds,
	})
	if err != nil {
		return err
	}

	var heldUntil *time.Time
	hold, err := h.db.BulkLaneHeldUntil(c.Context())
	switch {
	case err == nil && hold.HeldUntil.After(h.now()):
		heldUntil = &hold.HeldUntil
	case err != nil && !errors.Is(err, pgx.ErrNoRows):
		return err
	}

	engine, err := h.mailer.EngineState(c.Context())
	if err != nil {
		return err
	}

	recentSends, err := h.mailTaskItems(c.Context(), sends)
	if err != nil {
		return err
	}

	return c.JSON(SendSummary{
		TimeZone: summaryTimeZone,
		QueueCounts: QueueCounts{
			Pending:    counts.Pending,
			Processing: counts.Processing,
			Sent:       counts.Sent,
			Failed:     counts.Failed,
		},
		SenderPaused:         h.mailer.SenderPaused(),
		TrackingAvailable:    h.mailer.TrackingAvailable(),
		TrackingAlways:       h.mailer.OperatorTrackingAlways(),
		PurposeAvailable:     h.mailer.PurposeAvailable(),
		ListConsentAvailable: h.mailer.ListConsentAvailable(),
		BulkHeldUntil:        heldUntil,
		Engine:               sendEngine(engine),
		SendCounts: SendCounts{
			Failed:     sendCounts.Failed,
			Skipped:    sendCounts.Skipped,
			Sending:    sendCounts.Sending,
			Sent:       sendCounts.Sent,
			Scheduled:  sendCounts.Scheduled,
			FireFailed: sendCounts.FireFailed,
			Cancelled:  sendCounts.Cancelled,
		},
		DailySent:   dailySent,
		RecentSends: recentSends,
	})
}

// mailTaskItems shapes sends the one way every screen shows them, naming the
// Keycloak groups among them in one bounded lookup.
func (h *mailHandlerImpl) mailTaskItems(ctx context.Context, sends []database.ListMailTaskSendsRow) ([]MailTaskItem, error) {
	reader, err := bounce.ReadReader(ctx, h.db, h.bounceMailboxes)
	if err != nil {
		return nil, err
	}
	groupNames := h.keycloakGroupNames(ctx, sends)
	items := make([]MailTaskItem, len(sends))
	for i, send := range sends {
		access, expires := h.contentAccess(sendContent{
			sensitive: send.ContentSensitive,
			since:     send.ContentSince,
			clearedAt: send.ContentClearedAt,
			maskedAt:  send.ContentMaskedAt,
		})
		// A sensitive send's values (its code, its link) are not listed: its
		// content is opened one recipient at a time, as sent, and each opening
		// is recorded (GetQueueItemContent). Nothing is hidden by that.
		var variables []byte
		if access == ContentAvailable && !send.ContentSensitive {
			variables = send.BodyVariables
		}
		items[i] = MailTaskItem{
			ID:               send.ID,
			SentBy:           send.SentBy,
			TemplateID:       send.TemplateID,
			MailListID:       send.MailListID,
			BodyVariables:    variables,
			ContentAccess:    access,
			ContentSensitive: send.ContentSensitive,
			ContentExpiresAt: expires,
			CreatedAt:        send.CreatedAt,
			TemplateName:     send.TemplateName,
			MailListName:     send.MailListName,
			TemplateKey:      send.TemplateKey,
			Status:           SendStatus(send.Status),
			RecipientCounts:  recipientCounts(send, reader),
			Audience:         sendAudience(send, groupNames),
			Kind:             send.Kind,
			Tracking:         send.TrackingRequested,
			SendPurposeFields: SendPurposeFields{
				Purpose:                 send.Purpose,
				Category:                send.Category,
				TransactionalStatement:  send.TransactionalStatement,
				CommercialContentAbsent: send.CommercialContentAbsent,
				OwnEventStatement:       send.OwnEventStatement,
			},
			TeamMail:           send.TeamMail,
			TrackingSkipReason: trackingSkipReason(send.EraseAfterSend),
			Schedule:           sendSchedule(send),
			PausedAt:           send.PausedAt,
			PausedReason:       send.PausedReason,
			CancelledAt:        send.CancelledAt,
			Source:             sendSource(send),
			Channels:           send.Channels,
		}
		if counts := inboxOf[mailer.InboxCounts](send.InboxCounts); counts != nil {
			items[i].InboxWritten = counts.Written
		}
	}
	return items, nil
}

func recipientCounts(send database.ListMailTaskSendsRow, reader bounce.Reader) QueueTotals {
	now := time.Now()
	return QueueTotals{
		QueueCounts: QueueCounts{
			Pending:    send.Pending,
			Processing: send.Processing,
			Sent:       send.Sent,
			Failed:     send.Failed,
		},
		Suppressed:        send.Suppressed,
		OptedOut:          send.OptedOut,
		Unsubscribed:      send.Unsubscribed,
		Inactive:          send.Inactive,
		Ambiguous:         send.Ambiguous,
		Skipped:           send.Skipped,
		Reserved:          send.Reserved,
		SuppressedButSent: send.SuppressedButSent,
		Undelivered:       knownCount(reader.Known(send.FirstSentAt, send.LastSentAt, now), send.Undelivered),
		Refused:           knownCount(bounce.RefusalsKnown(send.FirstSentAt, now), send.Refused),
		Cancelled:         send.Cancelled,
	}
}

// orElse is a, or b without it: a scheduled single mail has no recipient row
// until it goes out, and says itself whom it is for.
func orElse(a, b *string) *string {
	if a == nil {
		return b
	}
	return a
}

// sendAudience is who a send went to. A News send went to its audience, never
// to a person: the rows of its people name none here.
func sendAudience(send database.ListMailTaskSendsRow, groupNames map[uuid.UUID]*string) SendAudience {
	switch {
	case send.SourceRef != nil:
		name := newsAudienceName(deref(send.SourceAudience), send.SourceCounts)
		return SendAudience{Kind: audienceMailingList, Name: &name}
	case send.FormSourceID != nil:
		source := "forms"
		return SendAudience{Kind: "form", Source: &source, Name: send.FormTitle, FormSourceID: send.FormSourceID,
			FormID: send.FormID, RecipientCount: send.FormRecipientCount, PreparedAt: send.FormPreparedAt}
	case send.MailListID == nil:
		return SendAudience{
			Kind:              audienceSingle,
			RecipientFullName: orElse(send.SingleRecipientFullName, send.ScheduleRecipientName),
			RecipientEmail:    orElse(send.SingleRecipientEmail, send.ScheduleRecipientEmail),
		}
	case send.InternalMailList:
		source := sourceInternal
		return SendAudience{Kind: audienceMailingList, MailListID: send.MailListID, Name: send.MailListName, Source: &source}
	default:
		source := sourceKeycloak
		return SendAudience{Kind: audienceMailingList, MailListID: send.MailListID, Name: groupNames[*send.MailListID], Source: &source}
	}
}

// keycloakGroupNames names the Keycloak groups among the sends, asking once
// per group. A name is a nicety, so a group Keycloak cannot name — gone, or
// Keycloak unreachable or too slow — is left unnamed rather than failing or
// holding up the response.
func (h *mailHandlerImpl) keycloakGroupNames(ctx context.Context, sends []database.ListMailTaskSendsRow) map[uuid.UUID]*string {
	ctx, cancel := context.WithTimeout(ctx, keycloakGroupNameBudget)
	defer cancel()

	names := map[uuid.UUID]*string{}
	for _, send := range sends {
		if ctx.Err() != nil {
			break
		}
		if send.MailListID == nil || send.InternalMailList {
			continue
		}
		id := *send.MailListID
		if _, done := names[id]; done {
			continue
		}
		names[id] = nil
		group, err := h.kc.GetGroup(ctx, id.String())
		if err != nil {
			log.Warn().Ctx(ctx).Err(err).Str("group_id", id.String()).Msg("could not name the Keycloak group of a recent send")
			continue
		}
		if group != nil && group.Name != nil {
			names[id] = group.Name
		}
	}
	return names
}
