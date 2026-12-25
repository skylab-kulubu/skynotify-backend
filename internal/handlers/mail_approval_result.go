package handlers

import (
	"context"
	"slices"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/rs/zerolog/log"
	"github.com/skylab-kulubu/skynotify-backend/internal/bounce"
	"github.com/skylab-kulubu/skynotify-backend/internal/database"
	"github.com/skylab-kulubu/skynotify-backend/internal/mailer"
	"github.com/skylab-kulubu/skynotify-backend/internal/teams"
	"github.com/skylab-kulubu/skynotify-backend/internal/tracking"
)

// MailApprovalResult is how an approved request's sends went, in totals only:
// its submitter reads it without skynotify:mails:read, which the send's own
// screens take. No person is in it, and a request
// to people, one send each, has one total, never a row per send. Opens and
// clicks are summed over its tracked sends:
// tracking, those opens and clicks, is null when none was
// tracked, when no totals are kept (a year after a send to fewer than 10), or
// when they could not be read in time. A Leader without skynotify:access is
// not told them of fewer than 10 tracked people (withholdFew). tracking has
// no comment of its own, which would become its type's description in the
// OpenAPI document.
type MailApprovalResult struct {
	// Recipients it went out to (one a delivery report later said does not exist included).
	Sent int64 `json:"sent"`
	// Recipients never sent to, by rule: a suppressed or unsubscribed address, a category the person turned off, an account disabled or being erased, an address two accounts hold, a reserved domain, a cancelled send.
	Skipped int64 `json:"skipped"`
	// Recipients the mail was tried for and failed.
	Failed int64 `json:"failed"`
	// Recipients still queued or being sent.
	Pending int64 `json:"pending"`
	// Recipients whose mail was refused for good (a hard bounce), at the relay or later: in sent or in failed too. Null while the bounces of any of its sends are not known (GET /mail_tasks/report, delivered).
	Undelivered *int64 `json:"undelivered" extensions:"x-nullable"`
	// The inbox items its sends wrote, and who got none, by why; null when it does not go to the inbox, or the numbers could not be read in time.
	Inbox    *mailer.InboxCounts   `json:"inbox" extensions:"x-nullable"`
	Tracking *MailApprovalTracking `json:"tracking"`
	// True when tracking is null because fewer than 10 recipients are tracked. Only for a Leader without skynotify:access; false for everyone else.
	TrackingWithheld bool `json:"tracking_withheld"`
}

// MailApprovalTracking is an approved request's opens and clicks, summed over
// its tracked sends, without a person or a link in it.
type MailApprovalTracking struct {
	// Recipients tracked.
	TrackedRecipients int `json:"tracked_recipients"`
	// Recipients with an open or a click not marked automatic (unique_likely_human_opens).
	Opened int `json:"opened"`
	// Recipients who clicked one of the mail's own links (unique_clickers); null when a send's links could not be told from the theme's (unique_clickers null).
	Clicked *int `json:"clicked"`
}

// trackedSend is one of a request's tracked sends and its counts as GET
// /mail_tasks/{id}/tracking reads them; report is nil when none are kept.
type trackedSend struct {
	task   database.TrackingTaskAccessRow
	report *TrackingAggregate
}

// result is how the approved request's sends went (MailApprovalResult), for
// the caller of c. It never fails the read of the request: when the delivery
// totals cannot be read in time it is nil (no result), and when the opens and
// clicks cannot, tracking is null. Each part has
// trackingReadBudget of its own; either failure is logged.
func (h *mailApprovalHandlerImpl) result(c fiber.Ctx, approvalID uuid.UUID, taskIDs []uuid.UUID) *MailApprovalResult {
	ctx, cancel := context.WithTimeout(c.Context(), trackingReadBudget)
	counts, err := h.db.CountMailTasksOutcomes(ctx, taskIDs)
	cancel()
	if err != nil {
		log.Warn().Ctx(c.Context()).Err(err).Str("approval_id", approvalID.String()).Msg("could not count an approved request's sends; read without result")
		return nil
	}
	result := &MailApprovalResult{Sent: counts.Sent, Skipped: counts.Skipped, Failed: counts.Failed, Pending: counts.Pending}
	ctx, cancel = context.WithTimeout(c.Context(), trackingReadBudget)
	reader, err := bounce.ReadReader(ctx, h.db, h.ndrMailboxes)
	cancel()
	if err != nil {
		log.Warn().Ctx(c.Context()).Err(err).Str("approval_id", approvalID.String()).Msg("could not read whether an approved request's bounces are known; result without them")
	}
	result.Undelivered = knownCount(reader.Known(counts.FirstSentAt, counts.LastSentAt, h.now()), counts.Undelivered)
	ctx, cancel = context.WithTimeout(c.Context(), trackingReadBudget)
	result.Inbox, err = approvalInboxCounts(ctx, h.db.Queries, taskIDs)
	cancel()
	if err != nil {
		log.Warn().Ctx(c.Context()).Err(err).Str("approval_id", approvalID.String()).Msg("could not read an approved request's inbox items; result without them")
	}
	sends, err := h.trackedSends(c.Context(), taskIDs)
	if err != nil {
		log.Warn().Ctx(c.Context()).Err(err).Str("approval_id", approvalID.String()).Msg("could not read an approved request's opens and clicks; result without tracking")
		return result
	}
	result.Tracking = approvalTracking(sends)
	return result
}

// readsResult says the caller, who may read the request a, reads its result
// too. With skynotify:access they do. A Leader without it reads only what
// came of Team mail to Teams they lead, each of them, as core says now: one
// whose leadership is over does not, nor does anyone while core does not say.
func (h *mailApprovalHandlerImpl) readsResult(ctx context.Context, caller approvalCaller, a database.MailApproval) bool {
	if !caller.teamSeat {
		return true
	}
	if h.teams == nil || len(a.TeamIds) == 0 {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, trackingReadBudget)
	defer cancel()
	led, err := h.teams.LedNow(ctx, caller.sub)
	if err != nil {
		log.Warn().Ctx(ctx).Err(err).Str("event", "team_mail_leadership_unavailable").Str("approval_id", a.ID.String()).Msg("Team mail: core did not say which Teams the caller leads; request read without result")
		return false
	}
	for _, id := range a.TeamIds {
		if !slices.ContainsFunc(led, func(team teams.Team) bool { return team.ID == id }) {
			return false
		}
	}
	return true
}

// withholdFew leaves out the opens and clicks of fewer than
// tracking.TotalsMinRecipients tracked people, and says so: a Leader knows
// everyone in a small Team. How many the mail went to is always told. Of
// nobody tracked nothing is known, which is not few.
func (r *MailApprovalResult) withholdFew() {
	if r.Tracking == nil || r.Tracking.TrackedRecipients >= tracking.TotalsMinRecipients {
		return
	}
	r.TrackingWithheld = r.Tracking.TrackedRecipients > 0
	r.Tracking = nil
}

// trackedSends is the request's tracked sends and each one's counts as GET
// /mail_tasks/{id}/tracking reads them, within trackingReadBudget: who sent
// them and when in one query, then a report per tracked send.
func (h *mailApprovalHandlerImpl) trackedSends(ctx context.Context, taskIDs []uuid.UUID) ([]trackedSend, error) {
	ctx, cancel := context.WithTimeout(ctx, trackingReadBudget)
	defer cancel()
	tasks, err := h.db.TrackingTasksAccess(ctx, taskIDs)
	if err != nil {
		return nil, err
	}
	var sends []trackedSend
	for _, row := range tasks {
		task := database.TrackingTaskAccessRow(row)
		if !task.TrackingRequested {
			continue
		}
		report, _, err := trackingReportOf(ctx, h.db, task, h.now())
		if err != nil {
			return nil, err
		}
		sends = append(sends, trackedSend{task: task, report: report})
	}
	return sends, nil
}

// approvalTracking sums a request's tracked sends' opens and clicks. A send
// whose totals are gone leaves no sum.
func approvalTracking(sends []trackedSend) *MailApprovalTracking {
	if len(sends) == 0 {
		return nil
	}
	var all TrackingAggregate
	clicked, clicksKnown := 0, true
	for _, send := range sends {
		if send.report == nil {
			return nil
		}
		all.TrackedRecipients += send.report.TrackedRecipients
		all.UniqueLikelyHumanOpens += send.report.UniqueLikelyHumanOpens
		if send.report.UniqueClickers == nil {
			clicksKnown = false
		} else {
			clicked += *send.report.UniqueClickers
		}
	}
	tracking := &MailApprovalTracking{TrackedRecipients: all.TrackedRecipients, Opened: all.UniqueLikelyHumanOpens}
	if clicksKnown {
		tracking.Clicked = &clicked
	}
	return tracking
}
