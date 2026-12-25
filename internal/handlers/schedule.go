package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/skylab-kulubu/skynotify-backend/internal/apperrors"
	"github.com/skylab-kulubu/skynotify-backend/internal/database"
	"github.com/skylab-kulubu/skynotify-backend/internal/mailer"
	"github.com/skylab-kulubu/skynotify-backend/internal/middlewares"
	"github.com/skylab-kulubu/skynotify-backend/internal/news"
	"github.com/skylab-kulubu/skynotify-backend/internal/requests"
)

// Scheduled sends as the API tells and changes them
// (docs/zamanlanmis-gonderim.md). ScheduleRunner fires them.

// scheduleEditMargin is how long before its time a scheduled send stops being
// edited: an edit of a send about to go would leave its author not knowing
// which version went.
const scheduleEditMargin = 2 * time.Minute

// The routes that schedule a send, as errScheduleWrongEndpoint names them. An
// image from before scheduling answers both 404: it has no route like them.
const (
	scheduleListEndpoint   = "/v1/mail_tasks/scheduled/list"
	scheduleSingleEndpoint = "/v1/mail_tasks/scheduled/single"
)

// NewsApprovalScheduleEnv lets a News send and a Mail onayı request go out at
// a time: off (the default, also when unset) or on. Off, one that asks for a
// time is refused as before it (409 schedule.not_supported); what already waits
// goes out at its time all the same, and is cancelled as ever.
const NewsApprovalScheduleEnv = "SKYNOTIFY_NEWS_APPROVAL_SCHEDULE"

// NewsApprovalScheduleFromEnv reads SKYNOTIFY_NEWS_APPROVAL_SCHEDULE; anything
// but off or on stops startup.
func NewsApprovalScheduleFromEnv(getenv func(string) string) (bool, error) {
	switch raw := strings.ToLower(strings.TrimSpace(getenv(NewsApprovalScheduleEnv))); raw {
	case "", "off":
		return false, nil
	case "on":
		return true, nil
	default:
		return false, fmt.Errorf("%s must be off or on, not %q", NewsApprovalScheduleEnv, raw)
	}
}

// WithNewsApprovalSchedule has the send form told that a request may ask for a
// time (SKYNOTIFY_NEWS_APPROVAL_SCHEDULE).
func WithNewsApprovalSchedule(on bool) MailHandlerOption {
	return func(h *mailHandlerImpl) { h.approvalSchedule = on }
}

var (
	errScheduleNotSupported = apperrors.New("schedule.not_supported",
		"This send cannot be scheduled, or cannot yet on this Notify (SKYNOTIFY_NEWS_APPROVAL_SCHEDULE): nothing was sent. Send it now, without scheduled_at.",
		fiber.StatusConflict)
	errScheduleWrongEndpoint = apperrors.New("schedule.wrong_endpoint",
		"This endpoint sends at once, so nothing was sent: a send with scheduled_at goes to params.endpoint.",
		fiber.StatusUnprocessableEntity)
	errScheduleNotScheduled = apperrors.New("schedule.not_scheduled",
		"The send is not waiting for its time: it was never scheduled, has gone out, was cancelled, or could not go out.",
		fiber.StatusConflict)
	errScheduleFiringSoon = apperrors.New("schedule.firing_soon",
		"The send goes out in less than 2 minutes: it can be cancelled, not edited.",
		fiber.StatusConflict)
	errScheduleNotAllowed = apperrors.New("schedule.not_allowed",
		"Scheduling a mail takes skynotify:mails:write: whoever schedules it must be able to change and cancel it.",
		fiber.StatusForbidden)
	errScheduleFiring = apperrors.New("schedule.firing",
		"The send is going out right now. Try again in a moment.",
		fiber.StatusConflict)
	errScheduleApproved = apperrors.New("schedule.approved",
		"What this News send mails was approved in core: only its time can be changed. To mail something else, approve it in core, or cancel the send and schedule another.",
		fiber.StatusConflict)
	errScheduleChanged = apperrors.New("schedule.changed",
		"The send was edited since the revision you sent: nothing was changed. Read it again (params.revision is the current one).",
		fiber.StatusConflict)
)

// The states of a scheduled send (mail_tasks.schedule_state).
const (
	scheduleStateScheduled = "scheduled"
	scheduleStateFiring    = "firing"
	scheduleStateFired     = "fired"
	scheduleStateCancelled = "cancelled"
)

// SendSchedule is a scheduled send's schedule.
type SendSchedule struct {
	// When it goes out, or was to.
	ScheduledAt time.Time `json:"scheduled_at"`
	// scheduled (waiting for its time, or for another attempt), firing (its recipients are being queued now), fired (they were queued, at fired_at), fire_failed (it could not go out and will not: error says why) or cancelled.
	State string `json:"state" enums:"scheduled,firing,fired,fire_failed,cancelled"`
	// When its recipients were queued; null until then.
	FiredAt *time.Time `json:"fired_at"`
	// How many times it was tried.
	Attempts int `json:"attempts"`
	// Why the last attempt failed, or why it was given up: record_archived (a News record no longer published), membership_year_over (a News send to the members of a year that is not the current one any more), not_enabled (News sends are off), sender_not_allowed (the sender's account is disabled or gone, or lost the role), audience_unavailable, audience_empty, template_unavailable (archived), content_invalid (does not render), content_gone, category_unknown, account_erased (it was for an erased person, or named one), restored (held by a restored backup), too_late; keycloak_unavailable, preference_unavailable, record_unavailable (the CMS did not answer) and internal_error are tried again for 2 hours. Null when no attempt failed, and once it fired.
	Error *string `json:"error" enums:"sender_not_allowed,audience_unavailable,audience_empty,template_unavailable,content_invalid,content_gone,category_unknown,account_erased,restored,too_late,record_archived,membership_year_over,not_enabled,keycloak_unavailable,preference_unavailable,record_unavailable,internal_error"`
	// When it is tried again after a failed attempt; null otherwise.
	NextAttemptAt *time.Time `json:"next_attempt_at"`
	// The template version it goes out with: the one published when it was scheduled.
	TemplateVersionID *uuid.UUID `json:"template_version_id"`
	// Counts its edits, from 1. Send it back with an edit (PATCH /mail_tasks/{id}/schedule), which is then refused if someone else edited the send meanwhile.
	Revision int `json:"revision"`
}

func sendSchedule(send database.ListMailTaskSendsRow) *SendSchedule {
	if send.ScheduleState == nil || send.ScheduledAt == nil {
		return nil
	}
	schedule := &SendSchedule{
		ScheduledAt: *send.ScheduledAt, State: *send.ScheduleState, FiredAt: send.FiredAt,
		Attempts: send.FireAttempts, Error: send.FireError, TemplateVersionID: send.TemplateVersionID,
		Revision: send.ScheduleRevision,
	}
	if schedule.State == scheduleStateScheduled && send.FireError != nil {
		schedule.NextAttemptAt = send.ScheduleDueAt
	}
	return schedule
}

// sendsAtOnce refuses a send that names a time on a route that sends at once,
// before anything else is looked at. endpoint is the one that schedules it.
func sendsAtOnce(at *time.Time, endpoint string) error {
	if at == nil {
		return nil
	}
	return errScheduleWrongEndpoint.WithParams(map[string]interface{}{"endpoint": endpoint})
}

// ScheduleTask godoc
//
//	@Summary		Schedule a send to a list or a group
//	@Description	Writes a send to a mailing list or a Keycloak group that goes out at scheduled_at: POST /mail_tasks with a time, by the same rules (purpose, category, tracking, who may send). Nothing is queued now. At its time the sender's account and role are checked again, and the audience, its preferences, unsubscribes and suppressions are read: docs/zamanlanmis-gonderim.md. Until 2 minutes before it the send can be edited (PATCH /mail_tasks/{id}/schedule), until it goes out cancelled (POST /mail_tasks/{id}/cancel). A person with skynotify:mails:write only. A send to the inbox (channels) writes its items at that time, not now; the edit does not change their text.
//	@Tags			Mail gönderimleri
//	@Accept			json
//	@Produce		json
//	@Param			task	body		requests.ScheduleMailTask	true	"The send and its time"
//	@Success		201		{object}	handlers.CreatedMailTask
//	@Failure		400		{object}	apperrors.Problem	"schedule.too_soon (params.earliest), schedule.too_far (params.latest); schedule.variables_missing (params.missing, the variables' names): body_variables lacks one the template uses, or a Required one is empty; otherwise as POST /mail_tasks"
//	@Failure		404		{object}	apperrors.Problem	"Not Found: no such template, or the template or the list is archived"
//	@Failure		409		{object}	apperrors.Problem	"schedule.not_supported: a service's token does not schedule"
//	@Failure		422		{object}	apperrors.Problem	"schedule.content_invalid (params.error): the template does not render with these variables; mail.audience_unavailable: neither a list nor a Keycloak group"
//	@Failure		500		{object}	apperrors.Problem	"Internal Server Error"
//	@ID				scheduleMailTask
//	@Security		keycloak
//	@Router			/mail_tasks/scheduled/list [post]
func (h *mailHandlerImpl) ScheduleTask(c fiber.Ctx) error {
	var params requests.ScheduleMailTask
	if err := c.Bind().Body(&params); err != nil {
		return err
	}
	if err := scheduleAsker(c); err != nil {
		return err
	}
	created, err := h.createTask(c, params.CreateMailTask, params.ScheduledAt, nil)
	if err != nil {
		return err
	}
	return c.Status(fiber.StatusCreated).JSON(created)
}

// ScheduleSingle godoc
//
//	@Summary		Schedule a mail to one person
//	@Description	Writes a mail to one person that goes out at scheduled_at: POST /mail_tasks/single with a time, by the same rules for a person's mail (purpose, category, tracking). Nothing is queued now. At its time the sender's account and role are checked again, and the person's preference, unsubscribes and suppressions are read: docs/zamanlanmis-gonderim.md. Until 2 minutes before it the mail can be edited (PATCH /mail_tasks/{id}/schedule), until it goes out cancelled (POST /mail_tasks/{id}/cancel). A person who may do both only (skynotify:mails:write); a service's mail, an Idempotency-Key, attachments and erase_after_send are refused.
//	@Tags			Mail gönderimleri
//	@Accept			json
//	@Produce		json
//	@Param			mail	body		requests.ScheduleSingleMail	true	"The mail and its time"
//	@Success		201		{object}	handlers.CreatedMailTask
//	@Failure		400		{object}	apperrors.Problem	"schedule.too_soon (params.earliest), schedule.too_far (params.latest); schedule.variables_missing (params.missing, the variables' names): body_variables lacks one the template uses, or a Required one is empty; mail_task.idempotency_key_not_allowed; attachment.service_only; mail_task.erase_after_send_not_allowed; otherwise as a person's POST /mail_tasks/single"
//	@Failure		403		{object}	apperrors.Problem	"schedule.not_allowed: the caller may send this mail, but could not change or cancel it once scheduled (skynotify:mails:write)"
//	@Failure		404		{object}	apperrors.Problem	"Not Found: no such template, or it is archived"
//	@Failure		409		{object}	apperrors.Problem	"schedule.not_supported: a service's token does not schedule"
//	@Failure		422		{object}	apperrors.Problem	"schedule.content_invalid (params.error): the template does not render with these variables"
//	@Failure		500		{object}	apperrors.Problem	"Internal Server Error"
//	@ID				scheduleSingleMail
//	@Security		keycloak
//	@Router			/mail_tasks/scheduled/single [post]
func (h *mailHandlerImpl) ScheduleSingle(c fiber.Ctx) error {
	var params requests.ScheduleSingleMail
	if err := c.Bind().Body(&params); err != nil {
		return err
	}
	if err := scheduleAsker(c); err != nil {
		return err
	}
	return h.sendSingle(c, params.SendSingleMail, params.ScheduledAt)
}

// scheduleTask schedules a send to a list or a Keycloak group. Its audience
// is only checked to be there; who is in it is read when it fires.
func (h *mailHandlerImpl) scheduleTask(c fiber.Ctx, params mailer.ScheduleParams, done createdHook) (CreatedMailTask, error) {
	switch _, err := h.db.GetMailingListById(c.Context(), *params.MailListID); {
	case err == nil && params.Inbox != nil:
		return CreatedMailTask{}, errInboxNeedsAccounts
	case err == nil:
		params.InternalList = true
	case !isNotFound(err):
		return CreatedMailTask{}, err
	default:
		if err := rejectArchivedInternalList(c.Context(), h.db, *params.MailListID); err != nil {
			return CreatedMailTask{}, err
		}
		if err := h.scheduleGroupExists(c.Context(), *params.MailListID); err != nil {
			return CreatedMailTask{}, err
		}
	}
	return h.scheduleSend(c, params, done)
}

// scheduleSend writes a send that goes out later and returns its answer.
func (h *mailHandlerImpl) scheduleSend(c fiber.Ctx, params mailer.ScheduleParams, done createdHook) (CreatedMailTask, error) {
	params.SentByName = localText(c, "user_name")
	ctx := c.Context()
	if done != nil {
		ctx = mailer.WithSendHook(ctx, func(ctx context.Context, q *database.Queries, sent mailer.Sent) error {
			return done(ctx, q, []CreatedMailTask{scheduledMailTask(sent.TaskID, params)})
		})
	}
	scheduled, err := h.mailer.Schedule(ctx, params)
	if err != nil {
		return CreatedMailTask{}, err
	}
	params.At = scheduled.At
	return scheduledMailTask(scheduled.ID, params), nil
}

// scheduledMailTask is the answer to a send just scheduled.
func scheduledMailTask(id uuid.UUID, params mailer.ScheduleParams) CreatedMailTask {
	created := createdMailTask(id, params.Tracking, params.Purpose)
	created.Status, created.ScheduledAt = SendStatusScheduled, &params.At
	return created
}

// scheduleAsker refuses a scheduled send whose caller could not answer for it
// later: a service (its mail is about something that just happened, and nobody
// would hear of its failure), or a person who may send one mail but not
// control it once it is written.
func scheduleAsker(c fiber.Ctx) error {
	if middlewares.IsServiceAccount(c) {
		return errScheduleNotSupported
	}
	if !ControlOwnSends.allows(c) {
		return errScheduleNotAllowed
	}
	return nil
}

// EditSchedule godoc
//
//	@Summary		Edit a scheduled send
//	@Description	Changes the time, the variables or the tracking of a send that is still waiting for its time, up to 2 minutes before it. A field left out stays as it is. The recipients and the template version do not change: cancel the send and make another. Whoever changes it, the send stays its sender's. revision, the schedule.revision you read, refuses the edit when someone else edited the send since; left out, the last edit stands. body_variables replaces them all, so it must have every variable the template's subject and HTML use; a send to the inbox alone uses none. A News send takes subject, preheader, format and refresh_source instead (its variables are the record's); refresh_source takes the record's version now, and nothing else does. Once core approved what a News send mails, only its time changes (409 schedule.approved); a field sent as it is changes nothing. The send's own sender with skynotify:mails:write, or a direct sender (a person with skynotify:mails:write and skynotify:mails:send: ADMIN, YK).
//	@Tags			Mail gönderimleri
//	@Accept			json
//	@Produce		json
//	@Param			id			path		string					true	"Task ID"
//	@Param			schedule	body		requests.EditSchedule	true	"What to change"
//	@Success		200			{object}	handlers.MailTaskItem
//	@Failure		400			{object}	apperrors.Problem	"request.id_invalid: the id is not a UUID; schedule.field_not_allowed (params.field): body_variables of a News send, or a News field of another; schedule.too_soon (params.earliest), schedule.too_far (params.latest); schedule.variables_missing (params.missing, the variables' names): body_variables lacks one the template uses, or a Required one is empty"
//	@Failure		403			{object}	apperrors.Problem	"Forbidden: neither a direct sender (skynotify:mails:write and skynotify:mails:send) nor the send's sender"
//	@Failure		404			{object}	apperrors.Problem	"Not Found; with refresh_source news_send.not_found: the record is no longer published"
//	@Failure		409			{object}	apperrors.Problem	"schedule.not_scheduled: it is not waiting for its time; schedule.firing_soon: less than 2 minutes are left; schedule.firing: it is going out now; schedule.changed: it was edited since revision (params.revision, the current one); schedule.approved: another text, record version or tracking of a News send approved in core; with refresh_source news_send.kind_changed, news_send.private_record"
//	@Failure		422			{object}	apperrors.Problem	"schedule.content_invalid (params.error): the template does not render with these variables"
//	@ID				editMailTaskSchedule
//	@Security		keycloak
//	@Router			/mail_tasks/{id}/schedule [patch]
func (h *mailHandlerImpl) EditSchedule(c fiber.Ctx) error {
	id, err := pathID(c, "id")
	if err != nil {
		return err
	}
	var params requests.EditSchedule
	if err := c.Bind().Body(&params); err != nil {
		return err
	}
	caller := contentCallerOf(c)
	if caller.sub == "" {
		return apperrors.ErrForbidden
	}
	ctx := c.Context()
	task, err := h.db.GetMailTaskById(ctx, id)
	if err != nil {
		return err
	}
	isNews := task.SourceRef != nil
	switch {
	case isNews && params.BodyVariables != nil:
		return errScheduleField.WithParams(map[string]interface{}{"field": "body_variables"})
	case params.EditScheduledNews.Asked() && !isNews:
		return errScheduleField.WithParams(map[string]interface{}{"field": "refresh_source"})
	case params.EditScheduledNews.Asked() && h.newsSchedules == nil:
		return errNewsSendOff
	}
	var refreshed *news.Record
	if params.RefreshSource {
		// Read before the row is locked, and told only to who may edit it.
		if !DirectSender(c) && task.SentBy != caller.sub {
			return apperrors.ErrForbidden
		}
		record, err := h.newsSchedules.Refreshed(ctx, *task.SourceRef)
		if err != nil {
			return err
		}
		refreshed = &record
	}
	tracking := params.Tracking != nil && operatorTracking(h.mailer, *params.Tracking)
	name := localText(c, "user_name")
	if err := h.db.InTx(ctx, func(q *database.Queries) error {
		send, err := q.LockMailTaskSchedule(ctx, id)
		if err != nil {
			return err
		}
		if !DirectSender(c) && send.SentBy != caller.sub {
			return apperrors.ErrForbidden
		}
		switch deref(send.ScheduleState) {
		case scheduleStateScheduled:
		case scheduleStateFiring:
			return errScheduleFiring
		default:
			return errScheduleNotScheduled
		}
		if send.SecondsLeft <= scheduleEditMargin.Seconds() {
			return errScheduleFiringSoon
		}
		if params.Revision != nil && *params.Revision != send.ScheduleRevision {
			return errScheduleChanged.WithParams(map[string]interface{}{"revision": send.ScheduleRevision})
		}
		edit := database.SetMailTaskScheduleParams{ID: id, At: *send.ScheduledAt, BodyVariables: send.BodyVariables, TrackingRequested: send.TrackingRequested}
		// What was approved is what goes: only its time is anyone's to change.
		approved := false
		if isNews && (params.Tracking != nil || params.EditScheduledNews.Asked()) {
			switch _, err := q.GetNewsSendApprovalByTask(ctx, id); {
			case err == nil:
				approved = true
			case !errors.Is(err, pgx.ErrNoRows):
				return err
			}
		}
		if params.Tracking != nil {
			if approved && *params.Tracking != send.TrackingRequested {
				return errScheduleApproved
			}
			edit.TrackingRequested = tracking
		}
		if params.ScheduledAt != nil {
			now, err := q.DatabaseNow(ctx)
			if err != nil {
				return err
			}
			if err := mailer.CheckScheduleTime(now, *params.ScheduledAt); err != nil {
				return err
			}
			edit.At = *params.ScheduledAt
		}
		if params.BodyVariables != nil {
			if edit.BodyVariables, err = json.Marshal(params.BodyVariables); err != nil {
				return err
			}
			// To the inbox alone no template is rendered, as when it was scheduled.
			if !slices.Equal(task.Channels, []string{ChannelInbox}) {
				if err := checkScheduledContent(ctx, q, send, edit.BodyVariables); err != nil {
					return err
				}
			}
		}
		if params.EditScheduledNews.Asked() {
			edited, err := h.newsSchedules.Edited(send, params, refreshed)
			if err != nil {
				return err
			}
			if approved {
				// The fields may come back as they were read, with a new time.
				if same, err := h.newsSchedules.Edited(send, requests.EditSchedule{}, nil); err != nil {
					return err
				} else if edited.Version != same.Version || !bytes.Equal(edited.Variables, same.Variables) {
					return errScheduleApproved
				}
			}
			if !slices.Equal(send.Channels, []string{ChannelInbox}) {
				if err := checkScheduledContent(ctx, q, send, edited.Variables); err != nil {
					return err
				}
			}
			if approved {
				edited = EditedNews{Variables: send.BodyVariables, Version: *send.SourceVersion, Snapshot: send.SourceSnapshot, Inbox: send.Inbox}
			}
			edit.BodyVariables = edited.Variables
			if err := q.SetScheduledNewsRecord(ctx, database.SetScheduledNewsRecordParams{
				ID: id, SourceVersion: edited.Version, SourceSnapshot: edited.Snapshot, Inbox: edited.Inbox,
			}); err != nil {
				return err
			}
		}
		if params.ScheduledAt == nil && params.BodyVariables == nil && params.Tracking == nil && !params.EditScheduledNews.Asked() {
			return nil
		}
		if changed, err := q.SetMailTaskSchedule(ctx, edit); err != nil {
			return err
		} else if changed != 1 {
			return errScheduleNotScheduled
		}
		return q.RecordMailTaskEvent(ctx, database.RecordMailTaskEventParams{
			TaskID: id, Kind: mailer.TaskEventRescheduled, ActorSub: &caller.sub, ActorName: name, ScheduledAt: &edit.At,
		})
	}); err != nil {
		return err
	}
	return h.answerSend(c, id)
}

// checkScheduledContent holds a scheduled send's pinned template version with
// new variables to what it was held to when it was scheduled.
func checkScheduledContent(ctx context.Context, q *database.Queries, send database.LockMailTaskScheduleRow, variables []byte) error {
	if send.TemplateID == nil || send.TemplateVersionID == nil {
		return errScheduleNotScheduled
	}
	version, err := q.GetTemplateVersion(ctx, database.GetTemplateVersionParams{TemplateID: *send.TemplateID, ID: *send.TemplateVersionID})
	if err != nil {
		return err
	}
	template, err := q.GetTemplateByIdIncludingArchived(ctx, *send.TemplateID)
	if err != nil {
		return err
	}
	var recipient *mailer.RecipientInfo
	switch {
	case send.SourceRef != nil:
		recipient = mailer.NewsSample()
	case send.MailListID == nil:
		recipient = &mailer.RecipientInfo{FullName: deref(send.ScheduleRecipientName), Email: deref(send.ScheduleRecipientEmail)}
	}
	return mailer.CheckContent(version.TemplateVersionSummary.Subject, version.PlainTextContent, version.HtmlContent, variables, mailer.RequiredNames(template), recipient)
}

// answerSend answers with a send as the send list shows it.
func (h *mailHandlerImpl) answerSend(c fiber.Ctx, id uuid.UUID) error {
	sends, err := h.db.ListMailTaskSends(c.Context(), database.ListMailTaskSendsParams{TaskID: &id, Limit: 1})
	if err != nil {
		return err
	}
	if len(sends) == 0 {
		return pgx.ErrNoRows
	}
	items, err := h.mailTaskItems(c.Context(), sends)
	if err != nil {
		return err
	}
	return c.JSON(items[0])
}

// scheduleGroupExists refuses to schedule a send to a group Keycloak does not
// have. Who is in it is read when the send fires.
func (h *mailHandlerImpl) scheduleGroupExists(ctx context.Context, id uuid.UUID) error {
	group, err := h.kc.GetGroup(ctx, id.String())
	if err != nil {
		return err
	}
	if group == nil {
		return errMailAudienceUnavailable
	}
	return nil
}

// controlSchedule pauses, resumes or cancels a scheduled send that has no
// recipient yet: it can only be cancelled, a single mail too, and whole. The
// caller holds the send's row, so a process taking it to fire waits or was
// first.
func controlSchedule(ctx context.Context, q *database.Queries, task database.GetMailTaskControlRow, control taskControl, by string, name *string) error {
	state := deref(task.ScheduleState)
	switch {
	case state == scheduleStateCancelled && control == cancelTask:
		return nil
	case state == scheduleStateCancelled:
		return errMailTaskCancelled
	case state != scheduleStateScheduled && state != scheduleStateFiring:
		return errScheduleNotScheduled
	case control != cancelTask:
		return errMailTaskNotStarted
	case state == scheduleStateFiring:
		return errScheduleFiring
	}
	changed, err := q.CancelMailTaskSchedule(ctx, database.CancelMailTaskScheduleParams{ID: task.ID, CancelledBy: by})
	if err != nil {
		return err
	}
	if changed != 1 {
		return errors.New("a scheduled send whose row is held was not cancelled")
	}
	return q.RecordMailTaskEvent(ctx, database.RecordMailTaskEventParams{TaskID: task.ID, Kind: SendEventCancelled, ActorSub: &by, ActorName: name})
}
