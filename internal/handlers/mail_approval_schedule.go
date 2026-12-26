package handlers

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"runtime/debug"
	"slices"
	"time"

	"github.com/Nerzal/gocloak/v13"
	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/rs/zerolog/log"
	"github.com/skylab-kulubu/skynotify-backend/internal/apperrors"
	"github.com/skylab-kulubu/skynotify-backend/internal/database"
	"github.com/skylab-kulubu/skynotify-backend/internal/mailer"
	"github.com/skylab-kulubu/skynotify-backend/internal/requests"
	"github.com/skylab-kulubu/skynotify-backend/internal/teams"
	"github.com/skylab-kulubu/skynotify-backend/pkg/validator"
)

// A Mail onayı request that goes out at a time (docs/zamanlanmis-gonderim.md,
// "Mail onayı"). The request itself waits: at its time its sends are made as
// an approval makes them, in one transaction under the request's lock, so
// every process may try and one sends. What is sent is what was approved:
// approved_hash is of it, and a request that differs waits for an approval
// again.

// What a request's schedule is (mail_approvals.schedule_state).
const (
	scheduleWaiting   = "scheduled"
	scheduleFired     = "fired"
	scheduleFailed    = "fire_failed"
	scheduleCancelled = "cancelled"
	// Read only: an undecided request asks for a time.
	scheduleProposed = "proposed"
)

var errSchedulePassed = apperrors.New("mail_approval.schedule_passed",
	"The time the request asks for has passed (params.scheduled_at). Approve it with another scheduled_at, or with send_now.", fiber.StatusConflict)

// MailApprovalSchedule is when a request goes out.
type MailApprovalSchedule struct {
	// When it is to go out: as the submitter asked, or as an approver set it.
	ScheduledAt time.Time `json:"scheduled_at"`
	// proposed: asked for, not approved; scheduled: approved, waiting for its time; fired: it went out; cancelled; fire_failed: it did not go out (error). An undecided request reads fire_failed, error approval_missing, once its time has passed: it can still be approved, with another time or to go out at once.
	State string `json:"state" enums:"proposed,scheduled,fired,fire_failed,cancelled"`
	// When it went out.
	FiredAt *time.Time `json:"fired_at" extensions:"x-nullable"`
	// How many attempts at sending it failed.
	Attempts int `json:"attempts"`
	// Why the last attempt failed, or why it did not go out: approval_missing, sender_not_allowed (the submitter's account is gone or disabled), leadership_lost, audience_unavailable, audience_empty, template_unavailable, template_republished, content_gone, category_unknown, not_enabled, too_late, account_erased, restored; leadership_unavailable, keycloak_unavailable, preference_unavailable and internal_error are tried again for two hours.
	Error *string `json:"error" extensions:"x-nullable" enums:"approval_missing,sender_not_allowed,leadership_lost,audience_unavailable,audience_empty,template_unavailable,template_republished,content_gone,category_unknown,not_enabled,too_late,account_erased,restored,leadership_unavailable,keycloak_unavailable,preference_unavailable,internal_error"`
	// When it is tried next, while it waits.
	NextAttemptAt *time.Time `json:"next_attempt_at" extensions:"x-nullable"`
}

func approvalSchedule(a database.MailApproval) *MailApprovalSchedule {
	if a.ScheduledAt == nil {
		return nil
	}
	state := scheduleProposed
	if a.ScheduleState != nil {
		state = *a.ScheduleState
	}
	return &MailApprovalSchedule{ScheduledAt: *a.ScheduledAt, State: state, FiredAt: a.FiredAt,
		Attempts: a.FireAttempts, Error: a.FireError, NextAttemptAt: a.ScheduleDueAt}
}

// waits says a request is approved and has yet to go out.
func waits(a database.MailApproval) bool { return deref(a.ScheduleState) == scheduleWaiting }

// sent says an approved request went out, at its approval or at its time.
func sent(a database.MailApproval) bool {
	return a.ScheduleState == nil || *a.ScheduleState == scheduleFired
}

// approvedFor says an approved request goes out, or went, as edit asks: the
// approval is the same one again.
func approvedFor(a database.MailApproval, edit approvalEdit) bool {
	at, asks := edit.time()
	switch {
	case !sent(a) && !waits(a):
		return false
	case !asks:
		return true
	case at == nil:
		return sent(a)
	}
	return sameInstant(a.ScheduledAt, at)
}

func sameInstant(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == b
	}
	// Postgres keeps microseconds.
	return a.Truncate(time.Microsecond).Equal(b.Truncate(time.Microsecond))
}

func scheduleChange(before, after *time.Time) MailApprovalChange {
	change := MailApprovalChange{Field: "schedule"}
	if before != nil {
		change.Before, _ = json.Marshal(before.UTC())
	}
	if after != nil {
		change.After, _ = json.Marshal(after.UTC())
	}
	return change
}

// submitted is the send a submission names, its time checked.
func (h *mailApprovalHandlerImpl) submitted(params requests.SubmitMailApproval) (approvalSend, error) {
	send, err := approvalSendOf(params)
	if err == nil && send.scheduledAt != nil {
		if !h.schedule {
			return send, errScheduleNotSupported
		}
		err = mailer.CheckScheduleTime(h.now(), *send.scheduledAt)
	}
	return send, err
}

// checkTime refuses an edit's time that is none, or two.
func (h *mailApprovalHandlerImpl) checkTime(edit approvalEdit) error {
	switch {
	case edit.at == nil:
		return nil
	case edit.now:
		return apperrors.ErrValidation.WithParams(map[string]interface{}{"errors": []validator.FieldError{{
			Field: "scheduled_at", Code: "exactly_one_of", Params: map[string]interface{}{"fields": []string{"scheduled_at", "send_now"}}}}})
	case !h.schedule:
		return errScheduleNotSupported
	}
	return mailer.CheckScheduleTime(h.now(), *edit.at)
}

// approve lets a request, locked, go: at once, or at the time it asks for.
// step is the approval's event.
func (h *mailApprovalHandlerImpl) approve(ctx context.Context, q *database.Queries, a database.MailApproval, caller approvalCaller, prepared approvalPrepared, step approvalStep) error {
	step.state = database.MailApprovalStateApproved
	if a.ScheduledAt == nil {
		taskIDs, err := h.send(ctx, q, a, prepared)
		if err != nil {
			return err
		}
		step.taskID = &taskIDs[0]
		return h.decide(ctx, q, a, caller, step)
	}
	if !a.ScheduledAt.After(h.now()) {
		return errSchedulePassed.WithParams(map[string]interface{}{"scheduled_at": a.ScheduledAt})
	}
	if err := h.holdSend(ctx, q, a, prepared); err != nil {
		return err
	}
	hash, err := approvedHash(ctx, q, a)
	if err != nil {
		return err
	}
	if _, err := q.ScheduleMailApproval(ctx, database.ScheduleMailApprovalParams{ScheduledAt: *a.ScheduledAt, ApprovedHash: hash, At: h.now(), ID: a.ID}); err != nil {
		return err
	}
	return h.decide(ctx, q, a, caller, step)
}

// holdSend refuses a request, locked, that could not go out now: whoever
// approves it for later hears it then, not nobody at its time. An audience
// that is empty now may have people by then.
func (h *mailApprovalHandlerImpl) holdSend(ctx context.Context, q *database.Queries, a database.MailApproval, prepared approvalPrepared) error {
	if a.FormSourceID != nil {
		return errScheduleNotSupported
	}
	inbox, err := h.inboxToSend(a, prepared.toAccounts, requests.ChannelsEdit{})
	if err != nil {
		return err
	}
	if !sameInboxChannel(inbox, prepared.inbox) {
		return errApprovalChanged
	}
	if err := holdTemplate(ctx, q, a); err != nil {
		return err
	}
	if a.MailListID == nil || len(a.TeamIds) > 0 {
		return nil
	}
	list, err := q.ShareLockMailingList(ctx, *a.MailListID)
	switch {
	case err == nil && list.ArchivedAt != nil:
		return atSend(errApprovalAudienceUnavailable)
	case err == nil:
		return nil
	case !isNotFound(err):
		return err
	case prepared.groupID == nil || *prepared.groupID != *a.MailListID:
		return errApprovalChanged
	case prepared.groupMembers == nil:
		return atSend(errApprovalAudienceUnavailable)
	}
	return nil
}

// approvedHash is of everything a request, locked, would send and to whom it
// is addressed. A list's and a group's people are read as it goes out, as an
// approval reads them.
func approvedHash(ctx context.Context, q *database.Queries, a database.MailApproval) ([]byte, error) {
	send, err := lockedSend(ctx, q, a)
	if err != nil {
		return nil, err
	}
	// Decoded, so that how the text is written does not count.
	var variables, inbox any
	if err := json.Unmarshal(a.BodyVariables, &variables); err != nil {
		return nil, err
	}
	if len(a.Inbox) > 0 {
		if err := json.Unmarshal(a.Inbox, &inbox); err != nil {
			return nil, err
		}
	}
	content, err := json.Marshal(map[string]any{
		"template": a.TemplateID, "version": a.TemplateVersionID, "audience": audienceJSON(send),
		"variables": variables, "channels": a.Channels, "inbox": inbox, "tracking": a.TrackingRequested,
		"purpose": []any{a.Purpose, a.Category, a.TransactionalStatement, a.CommercialContentAbsent, a.OwnEventStatement},
	})
	if err != nil {
		return nil, err
	}
	hash := sha256.Sum256(content)
	return hash[:], nil
}

// recordDropped says in a request's history that its approval no longer holds.
func (h *mailApprovalHandlerImpl) recordDropped(ctx context.Context, q *database.Queries, a database.MailApproval, caller approvalCaller, note string) error {
	_, err := q.RecordMailApprovalEvent(ctx, database.RecordMailApprovalEventParams{
		ApprovalID: a.ID, Kind: database.MailApprovalEventKindDropped, ActorSub: caller.actor(), ActorName: caller.name, Note: &note, At: h.now(),
	})
	return err
}

// EditSchedule godoc
//
//	@Summary		Change when an approved request goes out
//	@Description	An approver gives an approved request that waits for its time another one, or sends it now (send_now: it goes out within half a minute). One of the two. Recorded as an edited event (field schedule) and told to the submitter. The submitter changes the time, like anything else of it, by resubmitting it, which needs an approval again.
//	@Tags			Mail onayı
//	@Accept			json
//	@Produce		json
//	@Param			id			path		string							true	"Request ID"
//	@Param			schedule	body		requests.ScheduleMailApproval	true	"The new time, or send_now"
//	@Success		200			{object}	handlers.MailApproval			"The request, with notification"
//	@Failure		400			{object}	apperrors.Problem				"validation.error; schedule.too_soon (params.earliest), schedule.too_far (params.latest)"
//	@Failure		403			{object}	apperrors.Problem				"Not an approver"
//	@Failure		404			{object}	apperrors.Problem				"No such request"
//	@Failure		409			{object}	apperrors.Problem				"mail_approval.state_conflict: it does not wait for its time; mail_approval.busy; schedule.not_supported: another time is off on this SkyNotify (SKYNOTIFY_NEWS_APPROVAL_SCHEDULE); send_now is not"
//	@Failure		500			{object}	apperrors.Problem				"Internal Server Error"
//	@ID				editMailApprovalSchedule
//	@Security		keycloak
//	@Router			/mail_approvals/{id}/schedule [patch]
func (h *mailApprovalHandlerImpl) EditSchedule(c fiber.Ctx) error {
	var params requests.ScheduleMailApproval
	if err := bindBody(c, &params); err != nil {
		return err
	}
	if params.ScheduledAt == nil && !params.SendNow {
		return blankField("scheduled_at")
	}
	if err := h.checkTime(approvalEdit{at: params.ScheduledAt, now: params.SendNow}); err != nil {
		return err
	}
	return h.act(c, approvalAction{
		by:     byApprover,
		from:   []database.MailApprovalState{database.MailApprovalStateApproved},
		allows: waits,
		do: func(ctx context.Context, q *database.Queries, a database.MailApproval, caller approvalCaller, _ approvalPrepared) (approvalNotice, error) {
			at := h.now()
			if params.ScheduledAt != nil {
				at = *params.ScheduledAt
			}
			if sameInstant(a.ScheduledAt, &at) {
				return approvalNotice{}, nil
			}
			changes := []MailApprovalChange{scheduleChange(a.ScheduledAt, &at)}
			recorded, err := json.Marshal(changes)
			if err != nil {
				return approvalNotice{}, err
			}
			if _, err := q.ScheduleMailApproval(ctx, database.ScheduleMailApprovalParams{ScheduledAt: at, ApprovedHash: a.ApprovedHash, At: h.now(), ID: a.ID}); err != nil {
				return approvalNotice{}, err
			}
			_, err = q.RecordMailApprovalEvent(ctx, database.RecordMailApprovalEventParams{
				ApprovalID: a.ID, Kind: database.MailApprovalEventKindEdited, ActorSub: caller.actor(), ActorName: caller.name, Changes: recorded, At: h.now(),
			})
			return resolvedNotice(decisionApproved, caller, changes, ""), err
		},
	})
}

// Cancel godoc
//
//	@Summary		Cancel an approved request before its time
//	@Description	The submitter, or an approver, cancels an approved request that waits for its time: it never goes out. Cancelling again changes nothing. The submitter is told when an approver did it, and may edit and resubmit the request.
//	@Tags			Mail onayı
//	@Produce		json
//	@Param			id	path		string					true	"Request ID"
//	@Success		200	{object}	handlers.MailApproval	"The request, its schedule cancelled"
//	@Failure		403	{object}	apperrors.Problem		"Neither its submitter nor an approver"
//	@Failure		404	{object}	apperrors.Problem		"No such request, or not the caller's to see"
//	@Failure		409	{object}	apperrors.Problem		"mail_approval.state_conflict: it does not wait for its time; mail_approval.busy: it may be going out right now"
//	@Failure		500	{object}	apperrors.Problem		"Internal Server Error"
//	@ID				cancelMailApproval
//	@Security		keycloak
//	@Router			/mail_approvals/{id}/cancel [post]
func (h *mailApprovalHandlerImpl) Cancel(c fiber.Ctx) error {
	return h.act(c, approvalAction{
		by:     byApproverOrSubmitter,
		from:   []database.MailApprovalState{database.MailApprovalStateApproved},
		allows: waits,
		repeat: func(a database.MailApproval) bool { return deref(a.ScheduleState) == scheduleCancelled },
		do: func(ctx context.Context, q *database.Queries, a database.MailApproval, caller approvalCaller, _ approvalPrepared) (approvalNotice, error) {
			if _, err := q.EndMailApprovalSchedule(ctx, database.EndMailApprovalScheduleParams{ScheduleState: scheduleCancelled, At: h.now(), ID: a.ID}); err != nil {
				return approvalNotice{}, err
			}
			if _, err := q.RecordMailApprovalEvent(ctx, database.RecordMailApprovalEventParams{
				ApprovalID: a.ID, Kind: database.MailApprovalEventKindCancelled, ActorSub: caller.actor(), ActorName: caller.name, At: h.now(),
			}); err != nil {
				return approvalNotice{}, err
			}
			if caller.sub == a.SubmitterSub {
				return approvalNotice{}, nil
			}
			return resolvedNotice(decisionCancelled, caller, nil, ""), nil
		},
	})
}

// scheduleBatch is how many due requests one round tries.
const scheduleBatch = 100

func (h *mailApprovalHandlerImpl) FireScheduled(ctx context.Context) (int, error) {
	// Telling who asked too late keeps nothing approved from going out.
	missErr := h.missApprovals(ctx)
	due, err := h.db.ListDueMailApprovals(ctx, database.ListDueMailApprovalsParams{AsOf: h.now(), BatchSize: scheduleBatch})
	if err != nil {
		return 0, errors.Join(missErr, err)
	}
	fired := 0
	for _, id := range due {
		if ctx.Err() != nil {
			break
		}
		if h.fire(ctx, id) {
			fired++
		}
	}
	return fired, missErr
}

// missApprovals gives up the time of each undecided request it came for, and
// tells its submitter. The request still waits for an approval.
func (h *mailApprovalHandlerImpl) missApprovals(ctx context.Context) error {
	for range scheduleBatch {
		var missed database.MailApproval
		err := h.db.InTx(ctx, func(q *database.Queries) error {
			var err error
			if missed, err = q.LockMissedMailApproval(ctx, h.now()); err != nil {
				return err
			}
			return h.giveUp(ctx, q, missed, mailer.FireApprovalMissing)
		})
		if isNotFound(err) {
			return nil
		}
		if err != nil {
			return err
		}
		h.gaveUp(ctx, missed.ID, mailer.FireApprovalMissing)
	}
	return nil
}

// fire makes one attempt at a due request and records what became of it. An
// attempt another process or a person got ahead of is no attempt.
func (h *mailApprovalHandlerImpl) fire(ctx context.Context, id uuid.UUID) bool {
	logger := log.With().Str("component", "scheduled sends").Str("approval_id", id.String()).Logger()
	view, err := h.db.GetMailApproval(ctx, id)
	if err != nil {
		logger.Err(err).Msg("a scheduled request could not be read")
		return false
	}
	a := view.MailApproval
	attempt, cancel := context.WithTimeout(ctx, mailer.ScheduleAttemptTimeout)
	dropped, sent, err := h.attempt(attempt, view)
	cancel()
	switch {
	case err == nil && dropped:
		logger.Warn().Msg("a scheduled request was not what was approved: it waits for an approval again")
		if view, err := h.db.GetMailApproval(ctx, id); err == nil {
			h.deliver(ctx, view, approvalNotice{kind: noticeRequested, by: skynotifySender})
		}
		return false
	case err == nil:
		h.mailer.Wake()
		h.inboxMetrics.WroteSend(*sent.wrote)
		logger.Info().Msg("a scheduled request went out")
		if sent.teams != nil && sent.teams.dropped() {
			h.tellDroppedTeams(ctx, id, sent.teams)
		}
		return true
	case errors.Is(err, errNotDue), ctx.Err() != nil:
		// Decided meanwhile, or this process is shutting down.
		return false
	}

	failure := approvalFailure(err)
	record, cancel := context.WithTimeout(context.WithoutCancel(ctx), scheduleRecordTimeout)
	defer cancel()
	if !failure.Final {
		if next, again := mailer.ScheduleRetryAt(h.now(), *a.ScheduledAt, a.FireAttempts+1); again {
			if _, err := h.db.RetryMailApprovalSchedule(record, database.RetryMailApprovalScheduleParams{
				NextAt: next, FireError: failure.Code, ID: id, ScheduledAt: *a.ScheduledAt, Attempts: a.FireAttempts}); err != nil {
				logger.Err(err).Msg("a scheduled request's failed attempt could not be recorded: it is tried again in the next round")
			}
			logger.Warn().Err(failure.Err).Str("reason", failure.Code).Time("next_attempt_at", next).Msg("a scheduled request did not go out: it is tried again")
			return false
		}
	}
	err = h.db.InTx(record, func(q *database.Queries) error {
		locked, err := h.lockDue(record, q, a)
		if err != nil {
			return err
		}
		return h.giveUp(record, q, locked, failure.Code)
	})
	if errors.Is(err, errNotDue) {
		return false
	}
	if err != nil {
		logger.Err(err).Str("reason", failure.Code).Msg("a scheduled request could not be given up: it is tried again in the next round")
		return false
	}
	logger.Error().Err(failure.Err).Str("reason", failure.Code).Msg("a scheduled request was given up: nothing went out")
	h.gaveUp(record, id, failure.Code)
	return false
}

// errNotDue: the request, locked, is not the one that was due: it went out,
// was decided or rescheduled, or someone is deciding it now.
var errNotDue = errors.New("mail approval: the request is not due any more")

// lockDue locks a request that was read as due, if it still is that one.
func (h *mailApprovalHandlerImpl) lockDue(ctx context.Context, q *database.Queries, read database.MailApproval) (database.MailApproval, error) {
	a, err := q.LockMailApproval(ctx, read.ID)
	if err != nil {
		if errors.Is(lockError(err), errApprovalBusy) {
			return a, errNotDue
		}
		return a, err
	}
	if !waits(a) || !sameInstant(a.ScheduledAt, read.ScheduledAt) || a.FireAttempts != read.FireAttempts || a.ScheduleDueAt.After(h.now()) {
		return a, errNotDue
	}
	return a, nil
}

// attempt sends a due request, or drops its approval when it is not what was
// approved. sent is what it was sent with.
func (h *mailApprovalHandlerImpl) attempt(ctx context.Context, view database.GetMailApprovalRow) (dropped bool, sent approvalPrepared, err error) {
	defer func() {
		if p := recover(); p != nil {
			log.Error().Str("component", "scheduled sends").Str("approval_id", view.MailApproval.ID.String()).Bytes("stack", debug.Stack()).
				Msg("sending a scheduled request panicked")
			err = &mailer.ScheduleFailure{Code: mailer.FireInternalError, Err: fmt.Errorf("panic: %v", p)}
		}
	}()
	read := view.MailApproval
	if !waits(read) || read.ScheduleDueAt.After(h.now()) {
		return false, sent, errNotDue
	}
	if h.now().After(read.ScheduledAt.Add(mailer.ScheduleTooLate)) {
		return false, sent, &mailer.ScheduleFailure{Code: mailer.FireTooLate, Final: true}
	}
	submitter, err := h.kc.GetUser(ctx, read.SubmitterSub)
	if err != nil {
		return false, sent, &mailer.ScheduleFailure{Code: mailer.FireKeycloakUnavailable, Err: err}
	}
	if submitter == nil || !gocloak.PBool(submitter.Enabled) {
		return false, sent, &mailer.ScheduleFailure{Code: mailer.FireSenderNotAllowed, Final: true}
	}
	prepared, err := h.prepareSend(ctx, view, requests.ChannelsEdit{})
	if err != nil {
		var known *apperrors.AppError
		var pg *pgconn.PgError
		if !errors.As(err, &known) && !errors.As(err, &pg) {
			err = &mailer.ScheduleFailure{Code: mailer.FireKeycloakUnavailable, Err: err}
		}
		return false, sent, err
	}
	if plan := prepared.teams; plan != nil && len(plan.sends) == 0 && len(plan.lost) > 0 {
		return false, sent, &mailer.ScheduleFailure{Code: mailer.FireLeadershipLost, Final: true}
	}
	err = h.db.InTx(ctx, func(q *database.Queries) error {
		a, err := h.lockDue(ctx, q, read)
		if err != nil {
			return err
		}
		hash, err := approvedHash(ctx, q, a)
		if err != nil {
			return err
		}
		if string(hash) != string(a.ApprovedHash) {
			dropped = true
			if _, err := q.DropMailApproval(ctx, database.DropMailApprovalParams{At: h.now(), DeadlineAt: h.now().Add(mailApprovalDeadline), ID: a.ID}); err != nil {
				return err
			}
			return h.recordDropped(ctx, q, a, approvalCaller{}, "İçerik onaylanandan farklı; yeniden onay bekliyor.")
		}
		if prepared.teams != nil {
			if a, _, _, err = h.applyTeamPlan(ctx, q, a, approvalCaller{}, prepared.teams, nil); err != nil {
				return err
			}
		}
		taskIDs, err := h.send(ctx, q, a, prepared)
		if err != nil {
			return err
		}
		now := h.now()
		if err := q.SetMailApprovalFired(ctx, database.SetMailApprovalFiredParams{At: &now, ID: a.ID}); err != nil {
			return err
		}
		if _, err := q.RecordMailApprovalEvent(ctx, database.RecordMailApprovalEventParams{
			ApprovalID: a.ID, Kind: database.MailApprovalEventKindSent, TaskID: &taskIDs[0], At: now}); err != nil {
			return err
		}
		return q.RecordMailEngineEvent(ctx, mailer.EngineScheduleFired)
	})
	if err != nil {
		return false, sent, err
	}
	return dropped, prepared, nil
}

// tellDroppedTeams tells a request's submitter that it went out without some of
// its Teams, as an approval that drops them does: by mail.approval-resolved,
// with the note its history has.
func (h *mailApprovalHandlerImpl) tellDroppedTeams(ctx context.Context, id uuid.UUID, plan *teamPlan) {
	view, err := h.db.GetMailApproval(ctx, id)
	if err != nil {
		log.Err(err).Str("component", "scheduled sends").Str("approval_id", id.String()).
			Msg("a scheduled request's submitter is not told which of its Teams were left out: it could not be read")
		return
	}
	h.deliver(ctx, view, approvalNotice{kind: noticeResolved, by: skynotifySender, decision: decisionApproved, decidedBy: h.approvedBy(ctx, id), note: droppedTeamsNote(plan)})
}

// approvedBy names the approver of a request's last round, as its history
// does: whoever approved it, or returned it as its submitter then accepted it.
// "Notify" when it does not say.
func (h *mailApprovalHandlerImpl) approvedBy(ctx context.Context, id uuid.UUID) string {
	events, err := h.db.ListMailApprovalEvents(ctx, id)
	if err != nil {
		log.Err(err).Str("component", "scheduled sends").Str("approval_id", id.String()).Msg("who approved a request could not be read")
	}
	for _, event := range slices.Backward(events) {
		if event.Kind != database.MailApprovalEventKindApproved && event.Kind != database.MailApprovalEventKindReturned {
			continue
		}
		if deref(event.ActorName) == "" {
			break
		}
		return *event.ActorName
	}
	return "Notify"
}

// approvalFailure is why a due request did not go out, as its schedule says it.
func approvalFailure(err error) *mailer.ScheduleFailure {
	var failure *mailer.ScheduleFailure
	if errors.As(err, &failure) {
		return failure
	}
	var refused *apperrors.AppError
	if !errors.As(err, &refused) {
		return &mailer.ScheduleFailure{Code: mailer.FireInternalError, Err: err}
	}
	switch refused.Code {
	case mailer.ErrPreferenceUnavailable.Code:
		return &mailer.ScheduleFailure{Code: mailer.FirePreferenceUnavailable, Err: err}
	case teams.ErrLeadershipUnavailable.Code:
		return &mailer.ScheduleFailure{Code: mailer.FireLeadershipUnavailable, Err: err}
	}
	if code, final := finalApprovalFailures[refused.Code]; final {
		return &mailer.ScheduleFailure{Code: code, Final: true, Err: err}
	}
	return &mailer.ScheduleFailure{Code: mailer.FireInternalError, Err: err}
}

// finalApprovalFailures are the refusals of a send that trying again does not
// mend.
var finalApprovalFailures = map[string]string{
	errApprovalTemplateUnavailable.Code: mailer.FireTemplateUnavailable,
	errApprovalTemplateRepublished.Code: mailer.FireTemplateRepublished,
	errApprovalAudienceUnavailable.Code: mailer.FireAudienceUnavailable,
	errApprovalAudienceEmpty.Code:       mailer.FireAudienceEmpty,
	mailer.ErrInboxNobody.Code:          mailer.FireAudienceEmpty,
	errTeamMailOffAtApproval.Code:       mailer.FireNotEnabled,
	errInboxNotEnabled.Code:             mailer.FireNotEnabled,
	// Its inbox text was erased.
	errInboxMessageInvalid.Code:              mailer.FireContentGone,
	mailer.ErrPreferenceCategoryUnknown.Code: mailer.FireCategoryUnknown,
}

// giveUp writes that a request, locked, does not go out at its time.
func (h *mailApprovalHandlerImpl) giveUp(ctx context.Context, q *database.Queries, a database.MailApproval, reason string) error {
	if _, err := q.EndMailApprovalSchedule(ctx, database.EndMailApprovalScheduleParams{ScheduleState: scheduleFailed, FireError: &reason, At: h.now(), ID: a.ID}); err != nil {
		return err
	}
	if _, err := q.RecordMailApprovalEvent(ctx, database.RecordMailApprovalEventParams{
		ApprovalID: a.ID, Kind: database.MailApprovalEventKindScheduleFailed, Note: optionalText(scheduleFailureTexts[reason]), At: h.now()}); err != nil {
		return err
	}
	return q.RecordMailEngineEvent(ctx, mailer.EngineScheduleFireFailed)
}

// gaveUp tells a request's submitter that it did not go out. Best effort: its
// page says so whatever happens here.
func (h *mailApprovalHandlerImpl) gaveUp(ctx context.Context, id uuid.UUID, reason string) {
	h.mailer.CountScheduleFailure()
	logger := log.With().Str("component", "scheduled sends").Str("approval_id", id.String()).Str("reason", reason).Logger()
	view, err := h.db.GetMailApproval(ctx, id)
	if err != nil {
		logger.Err(err).Msg("a scheduled request's submitter is not told that it did not go out: it could not be read")
		return
	}
	submitter, err := h.kc.GetUser(ctx, view.MailApproval.SubmitterSub)
	if err != nil || !mailable(submitter) {
		logger.Warn().Err(err).Msg("a scheduled request's submitter is not told that it did not go out: no account or address to mail")
		return
	}
	tellScheduleFailed(ctx, h.db, h.mailer, submitter, scheduleFailedNotice{
		template: view.TemplateName, audience: h.audienceName(ctx, view), at: *view.MailApproval.ScheduledAt, reason: reason, url: h.requestURL(view)})
}
