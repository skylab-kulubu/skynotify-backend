package handlers

import (
	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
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
//	@Summary		Gönderimi duraklat
//	@Description	Gönderim sürdürülene kadar satırlarından hiçbiri gönderilmez; o an gönderilenler tamamlanır. Duraklatılmış gönderime tekrar istek 200 döner. Başarısız alıcılar belirli bir sayıyı ve oranı aşınca gönderim kendiliğinden de duraklayabilir (paused_reason failure_rate).
//	@Description
//	@Description	Yetki: skynotify:mails:write rolüyle gönderimin sahibi, ya da skynotify:mails:write ve skynotify:mails:send rollerinin ikisini taşıyan kişi.
//	@Tags			Gönderimler
//	@Produce		json
//	@Param			id	path		string	true	"Gönderim kimliği"
//	@Success		200	{object}	handlers.MailTaskItem
//	@Failure		403	{object}	apperrors.Problem	"skynotify:mails:write rolü yok ya da gönderim başkasının ve skynotify:mails:send rolü yok"
//	@Failure		404	{object}	apperrors.Problem	"Gönderim yok"
//	@Failure		409	{object}	apperrors.Problem	"Gönderim toplu değil (mail_task.not_bulk), iptal edilmiş (mail_task.cancelled) ya da bitmiş (mail_task.finished)"
//	@ID				pauseMailTask
//	@Security		keycloak
//	@Router			/mail_tasks/{id}/pause [post]
func (h *mailHandlerImpl) PauseTask(c fiber.Ctx) error { return h.controlTask(c, pauseTask) }

// ResumeTask godoc
//
//	@Summary		Duraklatılmış gönderimi sürdür
//	@Description	Gönderimin satırları yeniden gönderilir; o ana kadarki başarısızlıklar kabul edilir ve başarısızlık oranı sıfırdan sayılır. Duraklatılmamış gönderim olduğu gibi kalır (200).
//	@Description
//	@Description	Yetki: skynotify:mails:write rolüyle gönderimin sahibi, ya da skynotify:mails:write ve skynotify:mails:send rollerinin ikisini taşıyan kişi.
//	@Tags			Gönderimler
//	@Produce		json
//	@Param			id	path		string	true	"Gönderim kimliği"
//	@Success		200	{object}	handlers.MailTaskItem
//	@Failure		403	{object}	apperrors.Problem	"skynotify:mails:write rolü yok ya da gönderim başkasının ve skynotify:mails:send rolü yok"
//	@Failure		404	{object}	apperrors.Problem	"Gönderim yok"
//	@Failure		409	{object}	apperrors.Problem	"Gönderim toplu değil (mail_task.not_bulk) ya da iptal edilmiş (mail_task.cancelled)"
//	@ID				resumeMailTask
//	@Security		keycloak
//	@Router			/mail_tasks/{id}/resume [post]
func (h *mailHandlerImpl) ResumeTask(c fiber.Ctx) error { return h.controlTask(c, resumeTask) }

// CancelTask godoc
//
//	@Summary		Gönderimi iptal et
//	@Description	Gönderimin bekleyen alıcıları denenmeden cancelled nedeniyle başarısız yazılır; recipient_counts.cancelled içinde sayılır ve gönderimi başarısız göstermez. O an gönderilenler tamamlanır. İptal edilmiş gönderime tekrar istek 200 döner.
//	@Description
//	@Description	Yetki: skynotify:mails:write rolüyle gönderimin sahibi, ya da skynotify:mails:write ve skynotify:mails:send rollerinin ikisini taşıyan kişi.
//	@Tags			Gönderimler
//	@Produce		json
//	@Param			id	path		string	true	"Gönderim kimliği"
//	@Success		200	{object}	handlers.MailTaskItem
//	@Failure		403	{object}	apperrors.Problem	"skynotify:mails:write rolü yok ya da gönderim başkasının ve skynotify:mails:send rolü yok"
//	@Failure		404	{object}	apperrors.Problem	"Gönderim yok"
//	@Failure		409	{object}	apperrors.Problem	"Gönderim toplu değil (mail_task.not_bulk) ya da bitmiş (mail_task.finished)"
//	@ID				cancelMailTask
//	@Security		keycloak
//	@Router			/mail_tasks/{id}/cancel [post]
func (h *mailHandlerImpl) CancelTask(c fiber.Ctx) error { return h.controlTask(c, cancelTask) }

func (h *mailHandlerImpl) controlTask(c fiber.Ctx, control taskControl) error {
	id, err := uuid.Parse(c.Params("id"))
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
	sends, err := h.db.ListMailTaskSends(ctx, database.ListMailTaskSendsParams{TaskID: &id, Limit: 1})
	if err != nil {
		return err
	}
	if len(sends) == 0 {
		return pgx.ErrNoRows
	}
	return c.JSON(h.mailTaskItems(ctx, sends)[0])
}
