package mailer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/skylab-kulubu/skynotify-backend/internal/apperrors"
	"github.com/skylab-kulubu/skynotify-backend/internal/database"
)

// Scheduled sends (docs/zamanlanmis-gonderim.md). A send with a time is opened
// now (audience.go: its row, its template version, its variables) and its
// audience resolved when the time comes: whoever is on the list then gets it,
// by the preferences, unsubscribes and suppressions of then.
//
// Firing is at most once and, while the club's services answer within
// ScheduleGiveUp, at least once:
//
//   - ClaimSchedule takes one due send for this process, under a lease, by the
//     database's clock. Two processes never hold one send at once.
//   - FireSchedule writes every queue row and "fired" in one transaction, and
//     only while the claim is still its own (the row is locked and compared
//     first). A process that dies on the way leaves no row and no mark, and
//     another takes the send when the lease runs out; one that was only slow
//     finds its claim gone and writes nothing.
//   - A failed attempt is put back for later (FailSchedule) or given up for
//     good. A send given up wrote no row.

const (
	// ScheduleMinAhead and ScheduleMaxAhead are how far ahead a send may be
	// scheduled.
	ScheduleMinAhead = 10 * time.Minute
	ScheduleMaxAhead = 30 * 24 * time.Hour
	// ScheduleGiveUp is how long after its time a send that could not fire is
	// still tried; its last attempt is made then. It is never sent later than
	// that on its own.
	ScheduleGiveUp = 2 * time.Hour
	// scheduleLease is how long a send taken to fire is this process's.
	scheduleLease = 5 * time.Minute
	// ScheduleAttemptTimeout bounds one attempt, from the first question to
	// Keycloak to the commit: less than the lease, so an attempt that hangs
	// ends before another process begins one.
	ScheduleAttemptTimeout = 4 * time.Minute
	// ScheduleTooLate is after how long no attempt is made any more. The last
	// one is due at ScheduleGiveUp and taken moments later; a send found later
	// than this was held by a process that died making it, or by none.
	ScheduleTooLate = ScheduleGiveUp + scheduleLease
)

// scheduleRetryDelays are the waits between attempts; the last one repeats.
var scheduleRetryDelays = []time.Duration{time.Minute, 2 * time.Minute, 5 * time.Minute, 10 * time.Minute}

// ScheduleRetryAt is when a send scheduled for scheduledAt is tried again
// after its attempts failed ones; false when that is past its time.
func ScheduleRetryAt(now, scheduledAt time.Time, attempts int) (time.Time, bool) {
	next, last := now.Add(scheduleRetryDelay(attempts)), scheduledAt.Add(ScheduleGiveUp)
	if !now.Before(last) {
		return time.Time{}, false
	}
	if next.After(last) {
		next = last
	}
	return next, true
}

func scheduleRetryDelay(attempts int) time.Duration {
	return scheduleRetryDelays[min(max(attempts, 1), len(scheduleRetryDelays))-1]
}

// Why a scheduled send did not fire (mail_tasks.fire_error).
const (
	// The sender's account is gone or disabled, or no longer holds the role
	// that sends to such an audience.
	FireSenderNotAllowed = "sender_not_allowed"
	// The list was archived, or the Keycloak group is gone.
	FireAudienceUnavailable = "audience_unavailable"
	// Nobody is on the list or in the group.
	FireAudienceEmpty = "audience_empty"
	// The template was archived.
	FireTemplateUnavailable = "template_unavailable"
	// The mail does not render.
	FireContentInvalid = "content_invalid"
	// The send's content is gone.
	FireContentGone = "content_gone"
	// core calls the category's team no team.
	FireCategoryUnknown = "category_unknown"
	// Keycloak or core did not answer, or something else went wrong here:
	// tried again.
	FireKeycloakUnavailable   = "keycloak_unavailable"
	FirePreferenceUnavailable = "preference_unavailable"
	FireInternalError         = "internal_error"
	// The News record is no longer published, or no longer public.
	FireRecordArchived = "record_archived"
	// A News send to a membership year's members: the year is not the current
	// one any more, or there is none now.
	FireMembershipYearOver = "membership_year_over"
	// The CMS did not answer the News record: tried again.
	FireRecordUnavailable = "record_unavailable"
	// Such sends are off on this SkyNotify now.
	FireNotEnabled = "not_enabled"
	// No process could try it in time.
	FireTooLate = "too_late"
	// Mail onayı: the time came before an approval; the template published
	// another version since; the submitter leads none of the Teams any more;
	// core did not say which they lead, tried again.
	FireApprovalMissing       = "approval_missing"
	FireTemplateRepublished   = "template_republished"
	FireLeadershipLost        = "leadership_lost"
	FireLeadershipUnavailable = "leadership_unavailable"
	// An erased person was its recipient, or its variables named them
	// (database.EraseAccount).
	FireAccountErased = "account_erased"
	// A restored dump held it (queue-close-restored).
	FireRestored = "restored"
)

var (
	// ErrScheduleTooSoon and ErrScheduleTooFar refuse a time outside
	// ScheduleMinAhead..ScheduleMaxAhead; their params name the bound.
	ErrScheduleTooSoon = apperrors.New("schedule.too_soon",
		"A send is scheduled at least 10 minutes ahead: params.earliest is the earliest time.", http.StatusBadRequest)
	ErrScheduleTooFar = apperrors.New("schedule.too_far",
		"A send is scheduled at most 30 days ahead: params.latest is the latest time.", http.StatusBadRequest)
	// ErrScheduleContent refuses a scheduled send whose mail does not render:
	// nobody would be there to see it fail.
	ErrScheduleContent = apperrors.New("schedule.content_invalid",
		"The template does not render with these variables. params.error is the renderer's message.", http.StatusUnprocessableEntity)
	// ErrScheduleVariables refuses a scheduled send that lacks a variable its
	// template uses: nobody would be there to see it go out with a gap.
	ErrScheduleVariables = apperrors.New("schedule.variables_missing",
		"The template uses variables body_variables does not have, or a Required one of them is empty: params.missing names them. Send a field left empty as \"\".",
		http.StatusBadRequest)
	// ErrScheduleLost says this process's claim of a send is over: another
	// process took it after the lease ran out, or it was given up on, and
	// nothing was written.
	ErrScheduleLost = errors.New("mailer: the scheduled send is not this process's any more")
)

// CheckScheduleTime refuses a time too near or too far from now.
func CheckScheduleTime(now, at time.Time) error {
	if earliest := now.Add(ScheduleMinAhead); at.Before(earliest) {
		return ErrScheduleTooSoon.WithParams(map[string]interface{}{"earliest": earliest.UTC()})
	}
	if latest := now.Add(ScheduleMaxAhead); at.After(latest) {
		return ErrScheduleTooFar.WithParams(map[string]interface{}{"latest": latest.UTC()})
	}
	return nil
}

// sampleRecipient is who a list's mail is rendered for before anyone on the
// list is known. The name starts with a letter of two bytes, so that a template
// that cuts it by bytes is refused before it waits.
var sampleRecipient = RecipientInfo{FullName: "Şule Kaya", Email: "sule.kaya@example.com"}

// NewsSample is who a scheduled News send's mail is rendered for before core
// has said who gets it: with a reason and a label as core writes them.
func NewsSample() *RecipientInfo {
	sample := sampleRecipient
	sample.Variables = map[string]string{"AudienceReason": "SKY LAB hesabın olduğu için", "CategoryLabel": "Kulüp geneli"}
	return &sample
}

// CheckContent holds a mail that goes out later to what it needs, as a send
// reads and renders it: every variable its subject and HTML use, a value for
// each of them that is required (ErrScheduleVariables), and a render, for its one recipient
// or, for a list (recipient nil), for a sample one (ErrScheduleContent). A mail
// that renders for one member of a list may still fail for another, which is
// that recipient's failed row.
func CheckContent(subject, plainText, html string, variables []byte, required []string, recipient *RecipientInfo) error {
	refused := func(err error) error {
		return ErrScheduleContent.WithParams(map[string]interface{}{"error": err.Error()})
	}
	parsed, err := parseMailTemplates(subject, plainText, html)
	if err != nil {
		return refused(err)
	}
	var vars map[string]interface{}
	if err := json.Unmarshal(variables, &vars); err != nil {
		return refused(fmt.Errorf("invalid json variables: %w", err))
	}
	if recipient == nil {
		recipient = &sampleRecipient
	}
	given := make(map[string]interface{}, len(vars)+len(recipient.Variables))
	for name, value := range vars {
		given[name] = value
	}
	for name, value := range recipient.Variables {
		given[name] = value
	}
	missing, err := missingVariables(subject, html, given, required)
	if err != nil {
		return refused(err)
	}
	if len(missing) > 0 {
		return ErrScheduleVariables.WithParams(map[string]interface{}{"missing": missing})
	}
	if _, err := parsed.render(vars, *recipient); err != nil {
		return refused(err)
	}
	return nil
}

// RequiredNames are the template's Required variables, both sets.
func RequiredNames(template database.Template) []string {
	names := make([]string, 0, len(template.ContractRequiredVariables)+len(template.OperatorRequiredVariables))
	for _, variable := range template.ContractRequiredVariables {
		names = append(names, variable.Name)
	}
	return append(names, template.OperatorRequiredVariables...)
}

// ScheduleParams is a send to go out at At.
type ScheduleParams struct {
	At time.Time
	// SentBy is the sender, whose account and role are asked for again when
	// the send fires; SentByName is for its record.
	SentBy     string
	SentByName *string
	TemplateID uuid.UUID
	// MailListID is an internal list or a Keycloak group (InternalList says
	// which); nil with a Recipient, the one person the mail is for.
	MailListID    *uuid.UUID
	InternalList  bool
	Recipient     *RecipientInfo
	BodyVariables []byte
	Tracking      bool
	Purpose       SendPurpose
	// Inbox is a Keycloak group's send's inbox channel (inbox_channel.go):
	// its items are written when it fires. nil for none.
	Inbox *InboxSend
	// News is a News send's record, which goes out as it is now; core says
	// who gets it when it fires (FireNewsSchedule). nil for any other send.
	News *NewsSource
}

// NewsSource is the News record a send is made of, and its audience, as
// mail_tasks keeps them.
type NewsSource struct {
	// news:<slug>.
	Ref      string
	Version  int
	Snapshot []byte
	Audience string
}

// Scheduled is a send just scheduled.
type Scheduled struct {
	ID uuid.UUID
	// At is its time as it was written.
	At time.Time
}

// Schedule opens a send that goes out later (Mailer.Schedule): one
// transaction, in which the template is held, so that the version checked and
// pinned is the one it publishes then. ctx's SendHook, if any, runs in it too.
func (m *mailerImpl) Schedule(ctx context.Context, params ScheduleParams) (Scheduled, error) {
	var scheduled Scheduled
	hook := sendHookOf(ctx)
	err := m.db.InTx(ctx, func(q *database.Queries) error {
		var err error
		if scheduled, err = m.queueOf(q, PriorityBulk, nil).Schedule(ctx, params); err != nil || hook == nil {
			return err
		}
		return hook(ctx, q, Sent{TaskID: scheduled.ID})
	})
	if err != nil {
		return Scheduled{}, err
	}
	return scheduled, nil
}

// Schedule is Mailer.Schedule in the Queue's transaction.
func (queue *queue) Schedule(ctx context.Context, params ScheduleParams) (Scheduled, error) {
	q := queue.q
	now, err := q.DatabaseNow(ctx)
	if err != nil {
		return Scheduled{}, err
	}
	if err := CheckScheduleTime(now, params.At); err != nil {
		return Scheduled{}, err
	}
	template, err := q.ShareLockTemplate(ctx, params.TemplateID)
	if err != nil {
		return Scheduled{}, err
	}
	if template.ArchivedAt != nil || template.PublishedVersionID == nil {
		return Scheduled{}, pgx.ErrNoRows
	}
	version, err := q.GetTemplateVersion(ctx, database.GetTemplateVersionParams{TemplateID: template.ID, ID: *template.PublishedVersionID})
	if err != nil {
		return Scheduled{}, err
	}
	// A send to the inbox alone renders no mail.
	if !params.Inbox.only() {
		reader := params.Recipient
		if params.News != nil {
			reader = NewsSample()
		}
		if err := CheckContent(version.TemplateVersionSummary.Subject, version.PlainTextContent, version.HtmlContent, params.BodyVariables, RequiredNames(template), reader); err != nil {
			return Scheduled{}, err
		}
	}
	send, err := queue.openScheduled(ctx, params)
	if err != nil {
		return Scheduled{}, err
	}
	if params.News != nil {
		if err := q.SetMailTaskNewsSource(ctx, database.SetMailTaskNewsSourceParams{
			ID: send.taskID, SourceRef: params.News.Ref, SourceVersion: params.News.Version,
			SourceSnapshot: params.News.Snapshot, SourceAudience: params.News.Audience,
		}); err != nil {
			return Scheduled{}, err
		}
	}
	pin := database.ScheduleMailTaskParams{ID: send.taskID, At: params.At, TemplateVersionID: version.TemplateVersionSummary.ID}
	if params.Recipient != nil {
		pin.RecipientName, pin.RecipientEmail = &params.Recipient.FullName, &params.Recipient.Email
	}
	row, err := q.ScheduleMailTask(ctx, pin)
	if err != nil {
		return Scheduled{}, err
	}
	return Scheduled{ID: row.ID, At: row.ScheduledAt}, q.RecordMailTaskEvent(ctx, database.RecordMailTaskEventParams{
		TaskID: row.ID, Kind: TaskEventScheduled, ActorSub: &params.SentBy, ActorName: params.SentByName, ScheduledAt: &row.ScheduledAt,
	})
}

// A scheduled send's own events (mail_task_events).
const (
	TaskEventScheduled      = "scheduled"
	TaskEventRescheduled    = "rescheduled"
	TaskEventScheduleFailed = "schedule_failed"
)

// openScheduled opens the send its audience asks for, as one that goes out now
// is opened.
func (q *queue) openScheduled(ctx context.Context, params ScheduleParams) (openedSend, error) {
	switch {
	case params.Recipient != nil:
		service := false
		return q.openSingle(ctx, database.CreateSingleMailTaskParams{
			SentBy:                  params.SentBy,
			TemplateID:              &params.TemplateID,
			BodyVariables:           params.BodyVariables,
			RecipientFullName:       params.Recipient.FullName,
			RecipientEmail:          params.Recipient.Email,
			TrackingRequested:       params.Tracking,
			Purpose:                 params.Purpose.Purpose,
			Category:                params.Purpose.Category,
			TransactionalStatement:  params.Purpose.TransactionalStatement,
			CommercialContentAbsent: params.Purpose.CommercialContentAbsent,
			SentByService:           &service,
		}, false)
	case params.InternalList:
		return q.openToList(ctx, database.CreateMailTaskParams{
			SentBy:                  params.SentBy,
			TemplateID:              &params.TemplateID,
			MailListID:              params.MailListID,
			BodyVariables:           params.BodyVariables,
			TrackingRequested:       params.Tracking,
			Purpose:                 params.Purpose.Purpose,
			Category:                params.Purpose.Category,
			TransactionalStatement:  params.Purpose.TransactionalStatement,
			CommercialContentAbsent: params.Purpose.CommercialContentAbsent,
			OwnEventStatement:       params.Purpose.OwnEventStatement,
		})
	}
	return q.openToRecipients(ctx, EnqueueWithRecipientsParams{
		SentBy:        params.SentBy,
		TemplateID:    params.TemplateID,
		MailListID:    params.MailListID,
		BodyVariables: params.BodyVariables,
		Tracking:      params.Tracking,
		Purpose:       params.Purpose,
		Inbox:         params.Inbox,
	})
}

// ScheduleClaim is a due send this process took to fire.
type ScheduleClaim struct {
	ID          uuid.UUID
	SentBy      string
	TemplateID  uuid.UUID
	ScheduledAt time.Time
	// MailListID is the list or group; nil with a Recipient, and for a News
	// send.
	MailListID *uuid.UUID
	Recipient  *RecipientInfo
	// A News send's news:<slug>, its audience as mail_tasks keeps it, and the
	// kind of its record; "" for any other send.
	SourceRef, SourceAudience, RecordKind string
	// Attempt counts this one, from 1.
	Attempt int
	// TooLate: its time is so long past that it must not go out any more.
	TooLate bool
	// Channels are where the send goes: email, inbox.
	Channels []string

	purpose  SendPurpose
	tracking bool
	at       time.Time
}

// ToEmail and ToInbox are the claimed send's channels.
func (c *ScheduleClaim) ToEmail() bool { return slices.Contains(c.Channels, ChannelEmail) }
func (c *ScheduleClaim) ToInbox() bool { return slices.Contains(c.Channels, ChannelInbox) }

// ClaimSchedule takes the send longest due for this process to fire; nil when
// none is due, or another process holds those that are.
func (m *mailerImpl) ClaimSchedule(ctx context.Context) (*ScheduleClaim, error) {
	row, err := m.db.ClaimDueSchedule(ctx, database.ClaimDueScheduleParams{
		ClaimedBy: m.claimant, LeaseSeconds: seconds(scheduleLease), TooLateSeconds: seconds(ScheduleTooLate),
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	claim := &ScheduleClaim{
		ID: row.ID, SentBy: row.SentBy, MailListID: row.MailListID, ScheduledAt: row.ScheduledAt,
		Attempt: row.FireAttempts, TooLate: row.TooLate, Channels: row.Channels,
		purpose: SendPurpose{Purpose: row.Purpose, Category: row.Category}, tracking: row.TrackingRequested, at: row.ClaimedAt,
	}
	if row.TemplateID != nil {
		claim.TemplateID = *row.TemplateID
	}
	switch {
	case row.SourceRef != nil:
		claim.SourceRef, claim.RecordKind = *row.SourceRef, row.SourceRecordKind
		if row.SourceAudience != nil {
			claim.SourceAudience = *row.SourceAudience
		}
	case row.MailListID == nil:
		claim.Recipient = &RecipientInfo{}
		if row.ScheduleRecipientName != nil {
			claim.Recipient.FullName = *row.ScheduleRecipientName
		}
		if row.ScheduleRecipientEmail != nil {
			claim.Recipient.Email = *row.ScheduleRecipientEmail
		}
	}
	return claim, nil
}

func seconds(d time.Duration) int { return int(math.Ceil(d.Seconds())) }

// ScheduleFailure is why a scheduled send did not fire. Final: no later
// attempt would change it.
type ScheduleFailure struct {
	Code  string
	Final bool
	Err   error
}

func (f *ScheduleFailure) Error() string {
	if f.Err == nil {
		return "scheduled send: " + f.Code
	}
	return "scheduled send: " + f.Code + ": " + f.Err.Error()
}

func (f *ScheduleFailure) Unwrap() error { return f.Err }

// scheduleFailureOf reads an error of FireSchedule; one that says nothing of
// itself is internal, and tried again.
func scheduleFailureOf(err error) *ScheduleFailure {
	var failure *ScheduleFailure
	switch {
	case errors.As(err, &failure):
		return failure
	case errors.Is(err, ErrPreferenceUnavailable):
		return &ScheduleFailure{Code: FirePreferenceUnavailable, Err: err}
	case errors.Is(err, ErrPreferenceCategoryUnknown):
		return &ScheduleFailure{Code: FireCategoryUnknown, Final: true, Err: err}
	case errors.Is(err, ErrScheduleContent), errors.Is(err, ErrScheduleVariables):
		return &ScheduleFailure{Code: FireContentInvalid, Final: true, Err: err}
	case errors.Is(err, ErrInboxNobody):
		return &ScheduleFailure{Code: FireAudienceEmpty, Final: true, Err: err}
	}
	return &ScheduleFailure{Code: FireInternalError, Err: err}
}

// FireSchedule resolves a claimed send's audience and queues it: members for a
// Keycloak group, as Keycloak answered now; an internal list's people
// (internalList) are read in the transaction; one person is the claim's own.
// The error is a *ScheduleFailure, or ErrScheduleLost when the claim was over;
// either way nothing was written, unless the commit itself was cut off: then
// FailSchedule finds the claim gone if it went through.
func (m *mailerImpl) FireSchedule(ctx context.Context, claim *ScheduleClaim, internalList bool, members []RecipientInfo) error {
	return m.fire(ctx, claim, internalList, members, nil)
}

// FiringNews is a claimed News send about to go out: core's people, asked
// before the transaction, and what the handler does in it.
type FiringNews struct {
	People []RecipientInfo
	// Before runs first: it holds the record's other sends off and leaves out
	// who already got it. inboxReceived got an item of the record already.
	Before func(ctx context.Context, q *database.Queries) (people []RecipientInfo, inboxReceived map[uuid.UUID]bool, err error)
	// After runs once the rows are written.
	After func(ctx context.Context, q *database.Queries) error
}

// FireNewsSchedule is FireSchedule for a News send. Its people come with
// core's unsubscribe links and its preferences applied, as when a record is
// sent at once, so neither is asked for again here.
func (m *mailerImpl) FireNewsSchedule(ctx context.Context, claim *ScheduleClaim, news FiringNews) error {
	return m.fire(ctx, claim, false, news.People, &news)
}

func (m *mailerImpl) fire(ctx context.Context, claim *ScheduleClaim, internalList bool, members []RecipientInfo, news *FiringNews) error {
	result, err := m.fireSchedule(ctx, claim, internalList, members, news)
	if errors.Is(err, ErrScheduleLost) {
		return err
	}
	if err != nil {
		return scheduleFailureOf(err)
	}
	m.wakeIf(result.queued)
	m.wroteInbox(result.inbox)
	return nil
}

func (m *mailerImpl) fireSchedule(ctx context.Context, claim *ScheduleClaim, internalList bool, members []RecipientInfo, news *FiringNews) (queueResult, error) {
	// As a send that goes out now decides them (handlers: operatorTracking,
	// SendSingle): with the flags of now.
	tracked := !slices.Equal(claim.Channels, []string{ChannelInbox}) &&
		(m.OperatorTrackingAlways() || (claim.tracking && m.TrackingAvailable()))
	priority := PriorityBulk
	audience := members
	if claim.Recipient != nil {
		audience = []RecipientInfo{*claim.Recipient}
		if !tracked && !isDuyuruPurpose(claim.purpose.Purpose) {
			priority = PrioritySystem
		}
	}

	// Core is asked before the transaction begins.
	var preferences *TrackingPreferences
	var verdicts *PreferenceVerdicts
	var err error
	switch {
	case internalList:
		verdicts, err = m.listVerdicts(ctx, database.CreateMailTaskParams{MailListID: claim.MailListID, Purpose: claim.purpose.Purpose, Category: claim.purpose.Category})
	case claim.Recipient != nil:
		if tracked {
			preferences = m.ResolvePeopleTracking(ctx, audience)
		}
		verdicts, err = m.ResolvePreferences(ctx, claim.purpose, audience)
	case news != nil:
		if tracked && m.TrackingAvailable() {
			preferences = m.ResolveTracking(ctx, Addressed(audience))
		}
	default:
		if tracked && m.TrackingAvailable() {
			preferences = m.ResolveTracking(ctx, Addressed(audience))
		}
		verdicts, err = m.ResolvePreferences(ctx, claim.purpose, audience)
	}
	if err != nil {
		return queueResult{}, err
	}

	var result queueResult
	err = m.db.InTx(ctx, func(db *database.Queries) error {
		q := m.queueOf(db, priority, verdicts)
		var received map[uuid.UUID]bool
		reader := claim.Recipient
		if news != nil {
			var err error
			if audience, received, err = news.Before(ctx, db); err != nil {
				return err
			}
			reader = NewsSample()
		}
		task, err := db.LockFiringSchedule(ctx, database.LockFiringScheduleParams{ID: claim.ID, ClaimedBy: m.claimant, ClaimedAt: claim.at})
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrScheduleLost
		}
		if err != nil {
			return err
		}
		switch {
		case task.ContentCleared:
			return &ScheduleFailure{Code: FireContentGone, Final: true}
		case task.TemplateArchived:
			return &ScheduleFailure{Code: FireTemplateUnavailable, Final: true}
		}
		itemType := InboxTypeOperator
		if news != nil {
			itemType = InboxTypeNews
		}
		inbox, kept, err := StoredInbox(itemType, task.Channels, task.Inbox)
		if err != nil {
			return err
		}
		if !kept {
			return &ScheduleFailure{Code: FireContentGone, Final: true}
		}
		if inbox != nil {
			inbox.Received = received
		}
		if internalList {
			list, err := db.ShareLockMailingList(ctx, *task.MailListID)
			if errors.Is(err, pgx.ErrNoRows) || (err == nil && list.ArchivedAt != nil) {
				return &ScheduleFailure{Code: FireAudienceUnavailable, Final: true}
			}
			if err != nil {
				return err
			}
			if audience, err = q.listAudience(ctx, *task.MailListID); err != nil {
				return err
			}
		}
		if len(audience) == 0 {
			return &ScheduleFailure{Code: FireAudienceEmpty, Final: true}
		}
		if !inbox.only() {
			if err := CheckContent(task.Subject, task.PlainTextContent, task.HtmlContent, task.BodyVariables, nil, reader); err != nil {
				return err
			}
		}
		kind := q.tracking.trackingOf(tracked, false)
		if marked, err := db.SetScheduleFired(ctx, database.SetScheduleFiredParams{
			ID: claim.ID, ClaimedBy: m.claimant, ClaimedAt: claim.at, TrackingRequested: kind != trackNone,
		}); err != nil {
			return err
		} else if marked != 1 {
			return ErrScheduleLost
		}
		if result, err = q.queueAudience(ctx, openedSend{
			taskID:            claim.ID,
			variables:         task.BodyVariables,
			subject:           task.Subject,
			html:              task.HtmlContent,
			plainText:         task.PlainTextContent,
			purpose:           task.Purpose,
			sourceRef:         task.SourceRef,
			kind:              kind,
			accountsByAddress: claim.Recipient != nil && kind != trackNone,
			strict:            claim.Recipient != nil,
			inbox:             inbox,
		}, audience, preferences); err != nil {
			return err
		}
		if err := inboxNobody(inbox, result); err != nil {
			return err
		}
		if news != nil {
			if err := news.After(ctx, db); err != nil {
				return err
			}
		}
		return db.RecordMailEngineEvent(ctx, EngineScheduleFired)
	})
	if err != nil {
		return queueResult{}, err
	}
	return result, nil
}

// ScheduleOutcome is what became of a scheduled send that did not fire.
type ScheduleOutcome struct {
	// GivenUp: it will not go out; false when it is tried again at NextAttempt.
	GivenUp     bool
	NextAttempt time.Time
}

// FailSchedule records why a claimed send did not fire: it is put back for
// another attempt, or given up when failure is final or its time is up.
// ErrScheduleLost when the claim was over, or its rows were written after all.
func (m *mailerImpl) FailSchedule(ctx context.Context, claim *ScheduleClaim, failure *ScheduleFailure) (ScheduleOutcome, error) {
	if !failure.Final {
		next, err := m.db.RetrySchedule(ctx, database.RetryScheduleParams{
			ID: claim.ID, ClaimedBy: m.claimant, ClaimedAt: claim.at, FireError: failure.Code,
			DelaySeconds: seconds(scheduleRetryDelay(claim.Attempt)), GiveUpSeconds: seconds(ScheduleGiveUp),
		})
		if err == nil {
			return ScheduleOutcome{NextAttempt: next}, nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return ScheduleOutcome{}, err
		}
	}
	err := m.db.InTx(ctx, func(q *database.Queries) error {
		given, err := q.GiveUpSchedule(ctx, database.GiveUpScheduleParams{ID: claim.ID, ClaimedBy: m.claimant, ClaimedAt: claim.at, FireError: failure.Code})
		if err != nil {
			return err
		}
		if given != 1 {
			return ErrScheduleLost
		}
		if err := q.RecordMailTaskEvent(ctx, database.RecordMailTaskEventParams{TaskID: claim.ID, Kind: TaskEventScheduleFailed, Reason: &failure.Code}); err != nil {
			return err
		}
		return q.RecordMailEngineEvent(ctx, EngineScheduleFireFailed)
	})
	if err != nil {
		return ScheduleOutcome{}, err
	}
	m.metrics.scheduleFailed()
	return ScheduleOutcome{GivenUp: true}, nil
}

func (m *mailerImpl) CountScheduleFailure() { m.metrics.scheduleFailed() }

// ReleaseSchedule gives a claimed send back at once, its attempt not counted:
// this process is shutting down.
func (m *mailerImpl) ReleaseSchedule(ctx context.Context, claim *ScheduleClaim) error {
	released, err := m.db.ReleaseSchedule(ctx, database.ReleaseScheduleParams{ID: claim.ID, ClaimedBy: m.claimant, ClaimedAt: claim.at})
	if err == nil && released != 1 {
		return ErrScheduleLost
	}
	return err
}
