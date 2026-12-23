package handlers

import (
	"github.com/gofiber/fiber/v3"
	"github.com/skylab-kulubu/skynotify-backend/internal/apperrors"
	"github.com/skylab-kulubu/skynotify-backend/internal/database"
)

// A send's controls (hub ticket duyuru-haber 05, G4; README, "Kısma ve görev
// düzeyinde işlemler"): pause, resume and cancel. Only a bulk send has them:
// its rows wait in the bulk lane, while a single mail is sent at once. A
// direct sender (DirectSender: a person with skynotify:mails:write and
// skynotify:mails:send, ADMIN and YK) controls any send; who may send to a
// list (skynotify:mails:write) controls their own.

var (
	errMailTaskNotBulk = apperrors.New("mail_task.not_bulk",
		"Only a send to a list, a group, people or a News send can be paused, resumed or cancelled: a single mail is sent at once.",
		fiber.StatusConflict)
	errMailTaskCancelled = apperrors.New("mail_task.cancelled",
		"The send was cancelled: it cannot be paused or resumed.",
		fiber.StatusConflict)
	errMailTaskNotStarted = apperrors.New("mail_task.not_started",
		"The send is scheduled and has not gone out yet: it can be edited or cancelled, not paused.",
		fiber.StatusConflict)
	errMailTaskFinished = apperrors.New("mail_task.finished",
		"Every recipient of the send has been handled: nothing is left to pause or cancel.",
		fiber.StatusConflict)
)

type taskControl int

const (
	pauseTask taskControl = iota
	resumeTask
	cancelTask
)

// PauseTask godoc
//
//	@Summary		Pause a send
//	@Description	The bulk lane takes none of the send's rows until it is resumed; rows being sent finish. A paused send stays paused (200). The send's own sender with skynotify:mails:write, or a direct sender (a person with skynotify:mails:write and skynotify:mails:send: ADMIN, YK). A send may also pause itself when its recipients fail past SKYNOTIFY_FAILURE_PAUSE_COUNT and SKYNOTIFY_FAILURE_PAUSE_PERCENT (paused_reason failure_rate).
//	@Tags			Mail gönderimleri
//	@Produce		json
//	@Param			id	path		string	true	"Task ID"
//	@Success		200	{object}	handlers.MailTaskItem
//	@Failure		400	{object}	apperrors.Problem	"request.id_invalid: the id is not a UUID"
//	@Failure		403	{object}	apperrors.Problem	"Forbidden: neither a direct sender (skynotify:mails:write and skynotify:mails:send) nor the send's sender"
//	@Failure		404	{object}	apperrors.Problem	"Not Found"
//	@Failure		409	{object}	apperrors.Problem	"mail_task.not_bulk, mail_task.cancelled, mail_task.finished; for a scheduled send that has not gone out mail_task.not_started, schedule.not_scheduled (it could not go out)"
//	@ID				pauseMailTask
//	@Security		keycloak
//	@Router			/mail_tasks/{id}/pause [post]
func (h *mailHandlerImpl) PauseTask(c fiber.Ctx) error { return h.controlTask(c, pauseTask) }

// ResumeTask godoc
//
//	@Summary		Resume a paused send
//	@Description	The bulk lane takes the send's rows again; its failures so far are accepted and its failure rate counts afresh. A send that is not paused is left as it is (200). Who may pause it may resume it.
//	@Tags			Mail gönderimleri
//	@Produce		json
//	@Param			id	path		string	true	"Task ID"
//	@Success		200	{object}	handlers.MailTaskItem
//	@Failure		400	{object}	apperrors.Problem	"request.id_invalid: the id is not a UUID"
//	@Failure		403	{object}	apperrors.Problem	"Forbidden"
//	@Failure		404	{object}	apperrors.Problem	"Not Found"
//	@Failure		409	{object}	apperrors.Problem	"mail_task.not_bulk, mail_task.cancelled; for a scheduled send that has not gone out mail_task.not_started, schedule.not_scheduled (it could not go out)"
//	@ID				resumeMailTask
//	@Security		keycloak
//	@Router			/mail_tasks/{id}/resume [post]
func (h *mailHandlerImpl) ResumeTask(c fiber.Ctx) error { return h.controlTask(c, resumeTask) }

// CancelTask godoc
//
//	@Summary		Cancel a send
//	@Description	The send's pending recipients are written failed with 'cancelled', nothing tried (counted in recipient_counts.cancelled, never making the send read failed); rows being sent finish. A cancelled send stays cancelled (200). A scheduled send that has not gone out, a single mail too, is cancelled whole: it never goes out, and has no recipient to count. Who may pause it may cancel it. Inbox items the send wrote stay: inbox_written says how many.
//	@Tags			Mail gönderimleri
//	@Produce		json
//	@Param			id	path		string	true	"Task ID"
//	@Success		200	{object}	handlers.MailTaskItem
//	@Failure		400	{object}	apperrors.Problem	"request.id_invalid: the id is not a UUID"
//	@Failure		403	{object}	apperrors.Problem	"Forbidden"
//	@Failure		404	{object}	apperrors.Problem	"Not Found"
//	@Failure		409	{object}	apperrors.Problem	"mail_task.not_bulk, mail_task.finished; schedule.firing: the scheduled send is going out right now, try again in a moment; schedule.not_scheduled: it could not go out"
//	@ID				cancelMailTask
//	@Security		keycloak
//	@Router			/mail_tasks/{id}/cancel [post]
func (h *mailHandlerImpl) CancelTask(c fiber.Ctx) error { return h.controlTask(c, cancelTask) }

func (h *mailHandlerImpl) controlTask(c fiber.Ctx, control taskControl) error {
	id, err := pathID(c, "id")
	if err != nil {
		return err
	}
	caller := contentCallerOf(c)
	if caller.sub == "" {
		return apperrors.ErrForbidden
	}
	callerName := localText(c, "user_name")
	ctx := c.Context()
	err = h.db.InTx(ctx, func(q *database.Queries) error {
		task, err := q.GetMailTaskControl(ctx, id)
		if err != nil {
			return err
		}
		if !DirectSender(c) && task.SentBy != caller.sub {
			return apperrors.ErrForbidden
		}
		if deref(task.ScheduleState) != "" && *task.ScheduleState != scheduleStateFired {
			return controlSchedule(ctx, q, task, control, caller.sub, callerName)
		}
		if !task.Bulk {
			return errMailTaskNotBulk
		}
		// The event is written with the change, by whoever made it
		// (GET /mail_tasks/{id}/events); a call that changed nothing writes
		// none.
		event := database.RecordMailTaskEventParams{TaskID: id, ActorSub: &caller.sub, ActorName: callerName}
		var changed int64
		switch control {
		case pauseTask:
			if task.CancelledAt != nil {
				return errMailTaskCancelled
			}
			if task.PausedAt != nil {
				return nil
			}
			if !task.Unfinished {
				return errMailTaskFinished
			}
			reason := "operator"
			event.Kind, event.Reason = SendEventPaused, &reason
			changed, err = q.PauseMailTask(ctx, database.PauseMailTaskParams{ID: id, PausedBy: caller.sub})
		case resumeTask:
			if task.CancelledAt != nil {
				return errMailTaskCancelled
			}
			event.Kind = SendEventResumed
			changed, err = q.ResumeMailTask(ctx, id)
		case cancelTask:
			if task.CancelledAt != nil {
				return nil
			}
			if !task.Unfinished {
				return errMailTaskFinished
			}
			event.Kind = SendEventCancelled
			if changed, err = q.CancelMailTask(ctx, database.CancelMailTaskParams{ID: id, CancelledBy: caller.sub}); err == nil {
				var skipped int64
				skipped, err = q.CancelPendingRows(ctx, &id)
				n := int(skipped)
				event.Count = &n
			}
		}
		if err != nil || changed == 0 {
			return err
		}
		return q.RecordMailTaskEvent(ctx, event)
	})
	if err != nil {
		return err
	}
	return h.answerSend(c, id)
}
