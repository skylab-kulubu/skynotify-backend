package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/skylab-kulubu/skynotify-backend/internal/apperrors"
	"github.com/skylab-kulubu/skynotify-backend/internal/database"
	"github.com/skylab-kulubu/skynotify-backend/internal/mailer"
	"github.com/skylab-kulubu/skynotify-backend/internal/middlewares"
	"github.com/skylab-kulubu/skynotify-backend/internal/requests"
)

// Scheduled sends as the API tells and changes them
// (docs/zamanlanmis-gonderim.md). ScheduleRunner fires them.

// scheduleEditMargin is how long before its time a scheduled send stops being
// edited: an edit of a send about to go would leave its author not knowing
// which version went.
const scheduleEditMargin = 2 * time.Minute

var (
	errScheduleNotSupported = apperrors.New("schedule.not_supported",
		"This send cannot be scheduled: nothing was sent. Leave scheduled_at out to send it now.",
		fiber.StatusConflict)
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
	// Why the last attempt failed, or why it was given up: sender_not_allowed (the sender's account is disabled or gone, or lost the role), audience_unavailable, audience_empty, template_unavailable (archived), content_invalid (does not render), content_gone, category_unknown, account_erased (it was for an erased person, or named one), restored (held by a restored backup), too_late; keycloak_unavailable, preference_unavailable and internal_error are tried again for 2 hours. Null when no attempt failed, and once it fired.
	Error *string `json:"error" enums:"sender_not_allowed,audience_unavailable,audience_empty,template_unavailable,content_invalid,content_gone,category_unknown,account_erased,restored,too_late,keycloak_unavailable,preference_unavailable,internal_error"`
	// When it is tried again after a failed attempt; null otherwise.
	NextAttemptAt *time.Time `json:"next_attempt_at"`
	// The template version it goes out with: the one published when it was scheduled.
	TemplateVersionID *uuid.UUID `json:"template_version_id"`
}

func sendSchedule(send database.ListMailTaskSendsRow) *SendSchedule {
	if send.ScheduleState == nil || send.ScheduledAt == nil {
		return nil
	}
	schedule := &SendSchedule{
		ScheduledAt: *send.ScheduledAt, State: *send.ScheduleState, FiredAt: send.FiredAt,
		Attempts: send.FireAttempts, Error: send.FireError, TemplateVersionID: send.TemplateVersionID,
	}
	if schedule.State == scheduleStateScheduled && send.FireError != nil {
		schedule.NextAttemptAt = send.ScheduleDueAt
	}
	return schedule
}

// scheduleTask schedules a send to a list or a Keycloak group. Its audience
// is only checked to be there; who is in it is read when it fires.
func (h *mailHandlerImpl) scheduleTask(c fiber.Ctx, params mailer.ScheduleParams) error {
	if err := scheduleAsker(c); err != nil {
		return err
	}
	switch _, err := h.db.GetMailingListById(c.Context(), *params.MailListID); {
	case err == nil:
		params.InternalList = true
	case !isNotFound(err):
		return err
	default:
		if err := rejectArchivedInternalList(c.Context(), h.db, *params.MailListID); err != nil {
			return err
		}
		if err := h.scheduleGroupExists(c.Context(), *params.MailListID); err != nil {
			return err
		}
	}
	return h.scheduleSend(c, params)
}

// scheduleSend answers a send route's request that names a time.
func (h *mailHandlerImpl) scheduleSend(c fiber.Ctx, params mailer.ScheduleParams) error {
	params.SentByName = localText(c, "user_name")
	scheduled, err := h.mailer.Schedule(c.Context(), params)
	if err != nil {
		return err
	}
	created := createdMailTask(scheduled.ID, params.Tracking, params.Purpose)
	created.Status, created.ScheduledAt = SendStatusScheduled, &scheduled.At
	return c.Status(fiber.StatusCreated).JSON(created)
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
//	@Description	Changes the time, the variables or the tracking of a send that is still waiting for its time, up to 2 minutes before it. A field left out stays as it is. The recipients and the template version do not change: cancel the send and make another. Whoever changes it, the send stays its sender's. The send's own sender with skynotify:mails:write, or a direct sender (a person with skynotify:mails:write and skynotify:mails:send: ADMIN, YK).
//	@Tags			Mail gönderimleri
//	@Accept			json
//	@Produce		json
//	@Param			id			path		string					true	"Task ID"
//	@Param			schedule	body		requests.EditSchedule	true	"What to change"
//	@Success		200			{object}	handlers.MailTaskItem
//	@Failure		400			{object}	apperrors.Problem	"request.id_invalid: the id is not a UUID; schedule.too_soon (params.earliest), schedule.too_far (params.latest)"
//	@Failure		403			{object}	apperrors.Problem	"Forbidden: neither a direct sender (skynotify:mails:write and skynotify:mails:send) nor the send's sender"
//	@Failure		404			{object}	apperrors.Problem	"Not Found"
//	@Failure		409			{object}	apperrors.Problem	"schedule.not_scheduled: it is not waiting for its time; schedule.firing_soon: less than 2 minutes are left; schedule.firing: it is going out now"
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
	// Before the transaction, which holds the send: what a template says of
	// tracking is read on another connection.
	var tracking bool
	if params.Tracking != nil && task.TemplateID != nil {
		tracking = operatorTracking(ctx, h.mailer, *params.Tracking, *task.TemplateID, task.MailListID)
	}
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
		edit := database.SetMailTaskScheduleParams{ID: id, At: *send.ScheduledAt, BodyVariables: send.BodyVariables, TrackingRequested: send.TrackingRequested}
		if params.Tracking != nil {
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
			if err := checkScheduledContent(ctx, q, send, edit.BodyVariables); err != nil {
				return err
			}
		}
		if params.ScheduledAt == nil && params.BodyVariables == nil && params.Tracking == nil {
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

// checkScheduledContent renders a scheduled send's pinned template version
// with new variables, as it was when it was scheduled.
func checkScheduledContent(ctx context.Context, q *database.Queries, send database.LockMailTaskScheduleRow, variables []byte) error {
	if send.TemplateID == nil || send.TemplateVersionID == nil {
		return errScheduleNotScheduled
	}
	version, err := q.GetTemplateVersion(ctx, database.GetTemplateVersionParams{TemplateID: *send.TemplateID, ID: *send.TemplateVersionID})
	if err != nil {
		return err
	}
	var recipient *mailer.RecipientInfo
	if send.MailListID == nil {
		recipient = &mailer.RecipientInfo{FullName: deref(send.ScheduleRecipientName), Email: deref(send.ScheduleRecipientEmail)}
	}
	return mailer.CheckContent(version.TemplateVersionSummary.Subject, version.PlainTextContent, version.HtmlContent, variables, recipient)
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
