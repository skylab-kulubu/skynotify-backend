package handlers

import (
	"github.com/gofiber/fiber/v3"
	"github.com/skylab-kulubu/skynotify-backend/internal/apperrors"
	"github.com/skylab-kulubu/skynotify-backend/internal/database"
	"github.com/skylab-kulubu/skynotify-backend/internal/mailer"
)

// Retrying a send's failures (docs/delivery-failures.md): a bulk send's transient failures go back to
// pending, and with the role that oversees every send its uncertain
// rows too. A failure that would fail again — refused for good, suppressed,
// said no to, a reserved domain, a mail that did not render, a cancel — never
// does, whatever is asked.

const (
	// maxManualRetries is how many times one row may be put back by hand.
	maxManualRetries = mailer.MaxManualRetries
	// retryWindowDays is how long after it was queued a send's failures may
	// be retried.
	retryWindowDays = mailer.RetryWindowDays
	// SendEventRetryRequested is a retry of a send's failures, by whoever
	// asked (mail_task_events).
	SendEventRetryRequested = "retry_requested"
	// retryWithUncertain is a retry_requested event's reason when the
	// uncertain rows were asked for too.
	retryWithUncertain = "with_uncertain"
)

var (
	errMailTaskContentCleared = apperrors.New("mail_task.content_cleared",
		"The send's content is no longer kept: its failures cannot be sent again.",
		fiber.StatusConflict)
	errMailTaskRetryWindowPassed = apperrors.New("mail_task.retry_window_passed",
		"The send was queued more than 7 days ago: its failures can no longer be retried.",
		fiber.StatusConflict)
	errMailTaskNothingToRetry = apperrors.New("mail_task.nothing_to_retry",
		"None of the send's failures can be retried: params.left says why each was left.",
		fiber.StatusConflict)
	errMailTaskRetryUncertainForbidden = apperrors.New("mail_task.retry_uncertain_forbidden",
		"Only who oversees every send (skynotify:mails:approve) may send the uncertain recipients again: their mail may have gone out.",
		fiber.StatusForbidden)
)

// RetryFailedRequest asks to retry a send's failures.
type RetryFailedRequest struct {
	// Put the uncertain recipients back too: their send began and its outcome was never written, so they may get the mail twice. skynotify:mails:approve only.
	IncludeUncertain bool `json:"include_uncertain"`
}

// RetryFailedResult is what a retry of a send's failures did.
type RetryFailedResult struct {
	// The recipients put back to pending.
	Requeued int64 `json:"requeued"`
	// The failed recipients left, each counted once.
	Left RetryLeft `json:"left"`
	// The send's retries so far, this one included.
	Round int `json:"round"`
	// The send is paused: the recipients put back wait until it is resumed.
	Paused bool `json:"paused"`
}

// RetryLeft counts the failed recipients a retry left, each once: by class
// (docs/delivery-failures.md), except the retried ones it could not put back,
// counted by why.
type RetryLeft struct {
	// Refused for good (the relay's or Graph's refusal of the address, an address that cannot be parsed), or a reason no rule knows.
	Permanent int64 `json:"permanent"`
	// The address is suppressed, also one suppressed since it failed (a hard bounce, a refusal for good): never sent.
	Suppressed int64 `json:"suppressed"`
	// The person said no (a category turned off, an inactive account, the duyuru stream left, no contact consent).
	Preference int64 `json:"preference"`
	// The send mails the same person at another of their addresses.
	SamePerson int64 `json:"same_person"`
	// An address in a domain reserved for examples and tests.
	Reserved int64 `json:"reserved"`
	// The recipient's mail did not render.
	Render int64 `json:"render"`
	// Skipped by a cancel.
	Cancelled int64 `json:"cancelled"`
	// The mail may have gone out; not asked for (include_uncertain).
	Uncertain int64 `json:"uncertain"`
	// Its mail is no longer kept: Account erasure emptied the recipient's address or the mail's body.
	ContentGone int64 `json:"content_gone"`
	// It carried a Mail attachment, whose file is not kept once the recipient fails: it would go without it.
	AttachmentGone int64 `json:"attachment_gone"`
	// Put back by hand 3 times already.
	Exhausted int64 `json:"exhausted"`
}

// RetryFailed godoc
//
//	@Summary		Retry a send's failures
//	@Description	Puts a bulk send's failed recipients worth another try back to pending: those whose five automatic attempts ran out on a failure worth trying again (failures.transient). Each starts its automatic attempts afresh and goes through the send's checks again as it is taken (preference, contact consent, unsubscribe). One whose address was suppressed since is not sent: counted in left.suppressed, and written suppressed when the retry put others back (an uncertain one stays uncertain). A retry that puts nothing back writes nothing. A recipient refused for good, suppressed, said no to, in a reserved domain, whose mail did not render or skipped by a cancel is never put back, whatever is asked. Nor one put back 3 times already, one whose mail Account erasure emptied, or one that carried a Mail attachment (its file is not kept once it fails). include_uncertain puts back the uncertain recipients too (their mail may have gone out, so they may get it twice): skynotify:mails:approve only. The send's failure rate counts afresh (as a resume). A paused send's recipients wait until it is resumed (paused true). Two retries at once put the rows back once: the second finds nothing to retry. Each retry is written to the send's events (retry_requested), by whoever asked. The send's own sender with skynotify:mails:write, or anyone with skynotify:mails:approve (or a direct sender: a person with skynotify:mails:write and skynotify:mails:send).
//	@Tags			Mail gönderimleri
//	@Accept			json
//	@Produce		json
//	@Param			id		path		string						true	"Task ID"
//	@Param			request	body		handlers.RetryFailedRequest	false	"Optional; an empty body retries the transient failures only"
//	@Success		200		{object}	handlers.RetryFailedResult
//	@Failure		400		{object}	apperrors.Problem	"Bad Request"
//	@Failure		403		{object}	apperrors.Problem	"Forbidden: neither the send's sender nor skynotify:mails:approve; or mail_task.retry_uncertain_forbidden"
//	@Failure		404		{object}	apperrors.Problem	"Not Found"
//	@Failure		409		{object}	apperrors.Problem	"mail_task.not_bulk, mail_task.cancelled, mail_task.content_cleared, mail_task.retry_window_passed (queued more than 7 days ago) or mail_task.nothing_to_retry (params.left: what was left, as RetryLeft)"
//	@ID				retryFailedSends
//	@Security		keycloak
//	@Router			/mail_tasks/{id}/retry-failed [post]
func (h *mailHandlerImpl) RetryFailed(c fiber.Ctx) error {
	id, err := pathID(c, "id")
	if err != nil {
		return err
	}
	var params RetryFailedRequest
	if len(c.Body()) > 0 {
		if err := c.Bind().Body(&params); err != nil {
			return err
		}
	}
	caller := contentCallerOf(c)
	if caller.sub == "" {
		return apperrors.ErrForbidden
	}
	everySend := retriesEverySend(c)
	callerName := localText(c, "user_name")
	ctx := c.Context()

	var result RetryFailedResult
	err = h.db.InTx(ctx, func(q *database.Queries) error {
		// The send's row stays locked to the end: a second retry waits and
		// then finds the rows this one put back pending.
		task, err := q.GetMailTaskRetryControl(ctx, database.GetMailTaskRetryControlParams{ID: id, WindowDays: retryWindowDays})
		if err != nil {
			return err
		}
		if !everySend && task.SentBy != caller.sub {
			return apperrors.ErrForbidden
		}
		if params.IncludeUncertain && !DecideApprovals.Allows(caller.roles) {
			return errMailTaskRetryUncertainForbidden
		}
		switch {
		case !task.Bulk:
			return errMailTaskNotBulk
		case task.CancelledAt != nil:
			return errMailTaskCancelled
		case task.ContentGone:
			return errMailTaskContentCleared
		case task.WindowPassed:
			return errMailTaskRetryWindowPassed
		}
		result.Paused = task.PausedAt != nil

		if result.Requeued, err = q.RequeueFailedRows(ctx, database.RequeueFailedRowsParams{
			Paused: result.Paused, TaskID: id, IncludeUncertain: params.IncludeUncertain, MaxManualRetries: maxManualRetries,
		}); err != nil {
			return err
		}
		// A retry that put nothing back writes nothing: a transient row to
		// an address suppressed since is counted suppressed, and written so
		// only by a retry that did put something back.
		if result.Requeued > 0 {
			if _, err := q.SuppressRetryRows(ctx, database.SuppressRetryRowsParams{
				TaskID: id, MaxManualRetries: maxManualRetries,
			}); err != nil {
				return err
			}
		}
		left, err := q.CountRetryLeft(ctx, database.CountRetryLeftParams{
			MaxManualRetries: maxManualRetries, TaskID: id, IncludeUncertain: params.IncludeUncertain,
		})
		if err != nil {
			return err
		}
		result.Left = RetryLeft(left)
		// Nothing put back: no round, no event, nothing written.
		if result.Requeued == 0 {
			return nil
		}
		round, err := q.StartMailTaskRetryRound(ctx, id)
		if err != nil {
			return err
		}
		result.Round = int(round)
		n := int(result.Requeued)
		event := database.RecordMailTaskEventParams{
			TaskID: id, Kind: SendEventRetryRequested, ActorSub: &caller.sub, ActorName: callerName, Count: &n,
		}
		if params.IncludeUncertain {
			reason := retryWithUncertain
			event.Reason = &reason
		}
		if err := q.RecordMailTaskEvent(ctx, event); err != nil {
			return err
		}
		return q.RecordMailEngineEvent(ctx, mailer.EngineRetryRequested)
	})
	if err != nil {
		return err
	}
	if result.Requeued == 0 {
		return errMailTaskNothingToRetry.WithParams(map[string]interface{}{"left": result.Left})
	}
	// The dispatcher's tick finds the rows anyway, only later.
	if m, ok := h.mailer.(mailer.Transactional); ok && !result.Paused {
		m.Wake()
	}
	return c.JSON(result)
}
