package handlers

import (
	"context"
	"strconv"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/skynotify-backend/internal/bounce"
	"github.com/skylab-kulubu/skynotify-backend/internal/database"
	"github.com/skylab-kulubu/skynotify-backend/internal/mailer"
)

// maxSendPage bounds one page of the send list, of its report and of the CSV
// download records.
const maxSendPage = 100

// SendReportItem is one send of the report: what it was and what came of it,
// counts only. A count is null when SkyNotify no longer knows it, never 0.
type SendReportItem struct {
	ID        uuid.UUID `json:"id"`
	CreatedAt time.Time `json:"created_at"`
	Kind      string    `json:"kind" enums:"bulk,single,system"`
	// The send list's status: failed as soon as one recipient failed, also while others are pending, and sent for a send cancelled after some of its mail went out. A rate over the send waits for pending 0 and no cancelled_at.
	Status       SendStatus   `json:"status"`
	Purpose      *string      `json:"purpose" enums:"islem,duyuru"`
	TemplateID   *uuid.UUID   `json:"template_id"`
	TemplateName *string      `json:"template_name"`
	TemplateKey  *string      `json:"template_key"`
	Audience     SendAudience `json:"audience"`
	// Every recipient, skipped ones included.
	Recipients int64 `json:"recipients"`
	// The recipients not sent to on purpose, nothing tried (recipient_counts.skipped of the send list).
	Skipped int64 `json:"skipped"`
	// The recipients whose mail went out.
	Sent int64 `json:"sent"`
	// The recipients whose mail has not gone out yet: waiting in the queue or being sent. 0 once the send is done, and for a scheduled send that has not gone out.
	Pending int64 `json:"pending"`
	// While set, the pending recipients wait until the send is resumed, as the send list says; null otherwise.
	PausedAt *time.Time `json:"paused_at" extensions:"x-nullable"`
	// operator (paused by hand) or failure_rate (it paused itself, too many of its recipients failed); null when not paused.
	PausedReason *string `json:"paused_reason" enums:"operator,failure_rate" extensions:"x-nullable"`
	// When the send was cancelled, as the send list says: its pending recipients were skipped, what had gone out stays counted. Null otherwise.
	CancelledAt *time.Time `json:"cancelled_at" extensions:"x-nullable"`
	// sent without the ones that came back (undelivered). Null when its bounces are not known: the NDR reader had not begun to record bounces when the send's first mail went out (it is off, or first read one of its mailboxes more than 30 days later), one of them has not been read for a day, or the first mail is more than a year old and they are deleted.
	Delivered *int64 `json:"delivered" extensions:"x-nullable"`
	// The recipients the send's mail definitely did not reach: the relay refused the address for good, or a report said later that the delivery failed (no such address, a full mailbox, a refusal, a server not reached). A delay report does not count. Null as delivered is.
	Undelivered *int64 `json:"undelivered" extensions:"x-nullable"`
	// The recipients the relay refused for good while sending (in undelivered too). Known without the NDR reader; null for a send whose first mail is from before 21 October 2026, when SkyNotify began to record refusals, or more than a year old.
	Refused *int64 `json:"refused" extensions:"x-nullable"`
	// Whether the send was queued to be tracked, as GET /mail_tasks/{id}/tracking says: false with tracking null is a send never tracked, true one whose counts are gone.
	TrackingRequested bool `json:"tracking_requested"`
	// Null when the send was not tracked (tracking_requested false), or once its counts are gone (fewer than 10 tracked recipients, a year after the send).
	Tracking *SendReportTracking `json:"tracking" extensions:"x-nullable"`
	// The recipients whose address left the duyuru stream after this mail and before any later duyuru mail: the unsubscribe link names no send. A reversed unsubscribe is not counted. Null for a send outside the duyuru stream, and once the send's content is deleted.
	Unsubscribed *int64 `json:"unsubscribed" extensions:"x-nullable"`
	// How many inbox items the send wrote, as the send list says; 0 without the inbox channel. A send whose every recipient was skipped but that wrote some did go out.
	InboxWritten int `json:"inbox_written"`
}

// SendReportTracking is a send's opening and click totals, as
// GET /mail_tasks/{id}/tracking reads them.
type SendReportTracking struct {
	// True 90 days after the last mail went out: the counts without people, kept after the events are deleted.
	Retained               bool  `json:"retained"`
	TrackedRecipients      int64 `json:"tracked_recipients"`
	UniqueLikelyHumanOpens int64 `json:"unique_likely_human_opens"`
	// Recipients who clicked one of the mail's own links; null for a send with links none of which has a role.
	UniqueClickers *int64 `json:"unique_clickers" extensions:"x-nullable"`
}

// GetSendReport godoc
//
//	@Summary		Compare sends: what came of each
//	@Description	The send list's sends (GET /mail_tasks) with the same filters and order, each with its totals: delivered, not delivered (undelivered, and the ones refused while sending: refused), likely opened, clicked and unsubscribed. pending says how many recipients still wait, paused_at since when they wait for the send to be resumed, and cancelled_at when a send was cancelled: until pending is 0 the totals still grow. Counts only. A count SkyNotify no longer knows is null, never 0: delivered and undelivered while the NDR reader does not record what comes back, or cannot read one of its mailboxes, of a send from more than 30 days before it first read them and of one more than a year old, tracking when the send was not tracked or its counts are gone, unsubscribed outside the duyuru stream or once the send's content is deleted. 90 days after a send's last mail its tracking totals are the ones kept without people (retained). Requires skynotify:mails:read.
//	@Tags			Mail gönderimleri
//	@Produce		json
//	@Param			_start		query		int			false	"Start index"
//	@Param			_end		query		int			false	"End index (at most 100 rows a page)"
//	@Param			status		query		string		false	"Derived send status"	Enums(failed,skipped,sending,sent,scheduled,fire_failed,cancelled)
//	@Param			q			query		string		false	"Text to find (at most 200 characters)"
//	@Param			from		query		string		false	"Sends created on or after this date (YYYY-MM-DD, Europe/Istanbul) or RFC 3339 time"
//	@Param			to			query		string		false	"Sends created on or before this date (YYYY-MM-DD, Europe/Istanbul, the whole day) or RFC 3339 time"
//	@Param			kind		query		[]string	false	"Sends of any of these kinds"							Enums(bulk,single,system)	collectionFormat(csv)
//	@Param			template_id	query		string		false	"Sends of this template"								format(uuid)
//	@Param			list_id		query		string		false	"Sends to this list or Keycloak group (mail_list_id)"	format(uuid)
//	@Param			sent_by		query		string		false	"Sends by this sender"
//	@Param			source		query		string		false	"Sends of this News record: news:<slug>, as source.ref returns it"
//	@Param			_sort		query		string		false	"Order"		Enums(created_at,open_rate)	default(created_at)
//	@Param			_order		query		string		false	"Direction"	Enums(asc,desc)				default(desc)
//	@Success		200			{array}		handlers.SendReportItem
//	@Header			200			{integer}	X-Total-Count		"Number of sends matching the filter"
//	@Failure		400			{object}	apperrors.Problem	"Bad Request"
//	@Failure		403			{object}	apperrors.Problem	"Forbidden"
//	@Failure		500			{object}	apperrors.Problem	"Internal Server Error"
//	@ID				getMailTaskReport
//	@Security		keycloak
//	@Router			/mail_tasks/report [get]
func (h *mailHandlerImpl) GetSendReport(c fiber.Ctx) error {
	query, err := parseSendListQuery(c)
	if err != nil {
		return err
	}
	limit, offset := getPaginationParams(c)
	if limit > maxSendPage {
		limit = maxSendPage
	}
	sends, err := query.read(c.Context(), h.db, limit, offset)
	if err != nil {
		return err
	}
	items, err := h.sendReport(c.Context(), sends, h.keycloakGroupNames(c.Context(), sends))
	if err != nil {
		return err
	}
	count, err := h.db.CountMailTaskSends(c.Context(), query.filter)
	if err != nil {
		return err
	}
	c.Response().Header.Set("X-Total-Count", strconv.FormatInt(count, 10))
	return c.JSON(items)
}

// sendReport is what came of each of sends, in their order.
func (h *mailHandlerImpl) sendReport(ctx context.Context, sends []database.ListMailTaskSendsRow, groupNames map[uuid.UUID]*string) ([]SendReportItem, error) {
	items := make([]SendReportItem, len(sends))
	if len(sends) == 0 {
		return items, nil
	}
	ids := make([]uuid.UUID, len(sends))
	for i, send := range sends {
		ids[i] = send.ID
	}
	rows, err := h.db.ListSendReportTotals(ctx, ids)
	if err != nil {
		return nil, err
	}
	totals := make(map[uuid.UUID]database.ListSendReportTotalsRow, len(rows))
	for _, row := range rows {
		totals[row.ID] = row
	}
	reader, err := bounce.ReadReader(ctx, h.db, h.bounceMailboxes)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	for i, send := range sends {
		total := totals[send.ID]
		bouncesKnown := reader.Known(send.FirstSentAt, send.LastSentAt, now)
		items[i] = SendReportItem{
			ID:                send.ID,
			CreatedAt:         send.CreatedAt,
			Kind:              send.Kind,
			Status:            SendStatus(send.Status),
			Purpose:           send.Purpose,
			TemplateID:        send.TemplateID,
			TemplateName:      send.TemplateName,
			TemplateKey:       send.TemplateKey,
			Audience:          sendAudience(send, groupNames),
			Recipients:        send.Pending + send.Processing + send.Sent + send.Failed,
			Skipped:           send.Skipped,
			Sent:              send.Sent,
			Pending:           send.Pending + send.Processing,
			PausedAt:          send.PausedAt,
			PausedReason:      send.PausedReason,
			CancelledAt:       send.CancelledAt,
			TrackingRequested: send.TrackingRequested,
			Delivered:         knownCount(bouncesKnown, total.Delivered),
			Undelivered:       knownCount(bouncesKnown, total.Undelivered),
			Refused:           knownCount(bounce.RefusalsKnown(send.FirstSentAt, now), send.Refused),
			Unsubscribed:      knownCount(total.UnsubscribesKnown, total.Unsubscribed),
		}
		items[i].InboxWritten = inboxWritten(inboxOf[mailer.InboxCounts](send.InboxCounts))
		if total.TrackingKnown {
			items[i].Tracking = &SendReportTracking{
				Retained:               total.Retained,
				TrackedRecipients:      total.Tracked,
				UniqueLikelyHumanOpens: total.Opened,
				UniqueClickers:         knownCount(total.ClicksKnown, total.Clicked),
			}
		}
	}
	return items, nil
}

// knownCount is count, or null when it is not known.
func knownCount(known bool, count int64) *int64 {
	if !known {
		return nil
	}
	return &count
}
