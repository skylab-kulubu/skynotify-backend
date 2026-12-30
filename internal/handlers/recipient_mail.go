package handlers

import (
	"context"
	"sort"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/skynotify-backend/internal/database"
	"github.com/skylab-kulubu/skynotify-backend/internal/tracking"
)

// One recipient's mail and everything that happened to it (Posta takibi): GET
// /mail_tasks/{id}/queue/{itemId}, and GET /mail_queue/{itemId}, which finds
// the send a Message-ID's row belongs to. Both take skynotify:mails:read, as
// the send's queue and content do (ADR-0074 addendum 2026-11-24). Every read
// of a mail is recorded before it is answered, as a read of a person's mail
// history is (recipient_history_views).

// WithMessageIDDomain sets the domain of SkyNotify's Message-IDs (SMTP_FQDN):
// a mail's message_id is <row id@domain>. Empty, message_id is null.
func WithMessageIDDomain(domain string) MailHandlerOption {
	return func(h *mailHandlerImpl) { h.messageIDDomain = domain }
}

// WithBounceMailboxes sets the mailboxes the NDR reader is set to read: what
// came back is known only while every one of them is read (bounce.ReadReader).
func WithBounceMailboxes(mailboxes []string) MailHandlerOption {
	return func(h *mailHandlerImpl) { h.bounceMailboxes = mailboxes }
}

// heldUntil is the next attempt a held row (a paused send, a bulk lane held)
// is given: no attempt is planned.
var heldUntil = time.Date(2999, 1, 1, 0, 0, 0, 0, time.UTC)

// RecipientMail is one recipient's mail of a send, with its events.
type RecipientMail struct {
	// The queue row.
	ID uuid.UUID `json:"id"`
	// The send (GET /mail_tasks/{id}).
	TaskID uuid.UUID `json:"task_id"`
	// The mail's Message-ID as SkyNotify wrote it, <row id@SMTP_FQDN>; for mail sent through Microsoft Graph, whose Message-ID is Exchange's, its X-SkyNotify-Queue-Id header, which carries the same value. Null when the domain is not set.
	MessageID *string `json:"message_id"`
	// The row's name and address as queued. Account erasure replaces the name with Silinmiş kullanıcı and empties the address; the recipient retention run empties both.
	RecipientFullName string     `json:"recipient_full_name"`
	RecipientEmail    string     `json:"recipient_email"`
	RecipientSub      *uuid.UUID `json:"recipient_sub"`
	// pending, processing, sent or failed.
	Status string `json:"status" enums:"pending,processing,sent,failed"`
	// A failed row's class (docs/delivery-failures.md); null unless status is failed.
	FailureClass *string `json:"failure_class" enums:"transient,permanent,suppressed,preference,same_person,reserved,render,cancelled,uncertain"`
	// Why it failed or was skipped (the relay's reply, suppressed:…, preference: …, reserved_domain:…, cancelled); null otherwise. Account erasure empties it.
	Error *string `json:"error"`
	// The row's error before a retry of its send's failures last put it back to pending; null for a row never put back. Account erasure empties it; the recipient retention run masks any address in it.
	LastFailure *string `json:"last_failure"`
	// Attempts the mailer counted.
	Attempts int `json:"attempts"`
	// When the mailer tries a pending row next; null for any other status, and for a held row (a paused send) that has no attempt planned.
	NextAttemptAt *time.Time `json:"next_attempt_at"`
	// How many times a person put the failed row back to pending (POST /mail_tasks/{id}/retry-failed). A retry is not an event: the row keeps the count only.
	ManualRetries int `json:"manual_retries"`
	// Not sent on purpose (a reserved domain, a suppressed or unsubscribed address, core's no, a cancelled send).
	Skipped bool `json:"skipped"`
	// When the row was queued.
	QueuedAt *time.Time `json:"queued_at"`
	// When the relay (or Graph) took the mail; null when it was not sent, or sent by an image from before sent_at.
	SentAt *time.Time `json:"sent_at"`
	// It definitely did not reach: a report naming the row's own address said the delivery failed, or the relay refused the address for good (status failed then). A delay report does not count.
	Undelivered bool `json:"undelivered"`
	// Why it did not reach an undelivered recipient, as GET /mail_tasks/{id}/queue says it: no_address, mailbox_full, mailbox_disabled, unreachable or refused; null unless undelivered.
	UndeliveredReason *string `json:"undelivered_reason" enums:"no_address,mailbox_full,mailbox_disabled,unreachable,refused"`
	// Account mail sent to a suppressed address anyway.
	SuppressedButSent bool `json:"suppressed_but_sent"`
	// The row had a tracking token: its openings and clicks were recorded.
	Tracked bool `json:"tracked"`
	// Why a row of a send that asked for tracking was not tracked; null otherwise.
	TrackingSkipReason *string `json:"tracking_skip_reason"`
	// A tracked row whose openings and clicks are gone: 90 days after the send's last mail went out, or once its tracking closed (as GET /mail_tasks/{id}/tracking/recipients answers 410), or 90 days after this row's own mail went out. events then holds no open or click.
	TrackingExpired bool `json:"tracking_expired"`
	// Whether the mail's content is kept, as GET /mail_tasks/{id}/queue/{itemId}/content answers access: available, masked (by an older release), expired, not_kept or unavailable.
	Content ContentAccess `json:"content" enums:"available,masked,expired,not_kept,unavailable"`
	// When the content sweep empties the content; null unless content is available or masked.
	ContentExpiresAt *time.Time `json:"content_expires_at"`
	// The mail's attachments, by name, type and size; [] when it had none.
	Attachments []AttachmentInfo `json:"attachments"`
	// What happened to the mail, oldest first.
	Events []RecipientMailEvent `json:"events"`
}

// RecipientMailEvent is one thing that happened to a recipient's mail. kind
// says which, and which of the other fields it carries; a field another kind
// carries is left out.
type RecipientMailEvent struct {
	// queued: the row was queued. sent: the relay (or Graph) took the mail. bounced: a delivery report or the relay's refusal (bounce_kind, status, smtp_code, source, recipient_matched). suppressed: the address was suppressed, this mail's failure being the last one recorded for it (source, reason_code). skipped: the row was not sent on purpose (reason). open, click: an opening, a click (source_class, automated_likely; link for a click). content_viewed: someone opened the mail's sensitive content (actor, masked_by), for skynotify:audit:read alone.
	Kind string `json:"kind" enums:"queued,sent,bounced,suppressed,skipped,open,click,content_viewed"`
	// When it happened. A skipped row other than a cancelled one carries the time it was queued: the row keeps no time of its own for the skip.
	At time.Time `json:"at"`
	// bounced: hard (the address does not exist), soft (any other failed delivery: a full mailbox, a refusal, a server not reached) or delay (not a failure yet).
	BounceKind *string `json:"bounce_kind,omitempty" enums:"hard,soft,delay"`
	// bounced: the enhanced status code (5.1.1).
	Status *string `json:"status,omitempty"`
	// bounced: the SMTP reply code (550).
	SMTPCode *int `json:"smtp_code,omitempty"`
	// bounced and suppressed: dsn (a delivery report) or smtp (the relay's refusal).
	Source *string `json:"source,omitempty" enums:"dsn,smtp"`
	// bounced: whether the report named the row's own address; one that named another (a forwarding, an alias) never suppresses.
	RecipientMatched *bool `json:"recipient_matched,omitempty"`
	// suppressed: the codes of the failure (5.1.1, RCPT TO 550 5.1.1), never the text.
	ReasonCode *string `json:"reason_code,omitempty"`
	// skipped: the row's failure class (suppressed, preference, same_person, reserved or cancelled).
	Reason *string `json:"reason,omitempty"`
	// open and click: the client class the request looked like.
	SourceClass *string `json:"source_class,omitempty" enums:"apple_proxy_likely,google_proxy,yahoo_proxy,microsoft,scanner_likely,mail_client,browser,unknown"`
	// open and click: likely a machine (a privacy proxy's prefetch, a security scan).
	AutomatedLikely *bool `json:"automated_likely,omitempty"`
	// click: the link clicked.
	Link *RecipientMailLink `json:"link,omitempty"`
	// content_viewed: who opened the content.
	Actor *ContentViewer `json:"actor,omitempty"`
	// content_viewed: none (opened as sent), variables or patterns (masked by an older release).
	MaskedBy *string `json:"masked_by,omitempty" enums:"none,variables,patterns"`
}

// RecipientMailLink is the link a click was on: its position among the
// send's links, its target and its name as GET /mail_tasks/{id}/tracking
// gives them.
type RecipientMailLink struct {
	ID       int64 `json:"id"`
	Position int   `json:"position"`
	TrackingLinkTarget
	TrackingLinkName
}

// eventOrder breaks a tie of two events at the same instant: the order they
// happen in.
var eventOrder = map[string]int{
	"queued": 0, "skipped": 1, "sent": 2, "bounced": 3, "suppressed": 4, "open": 5, "click": 6, "content_viewed": 7,
}

// GetQueueItem godoc
//
//	@Summary		Get one recipient's mail and its events
//	@Description	One recipient's mail of the send (Posta takibi): its delivery (status, failure_class, error, last_failure, attempts, next_attempt_at, manual_retries, sent_at, undelivered, suppressed_but_sent), its tracking and its content's state, and events, oldest first: queued, sent, bounced (delivery reports and the relay's refusals, codes only), suppressed, skipped, open and click (each with its client class; a click with its link), and content_viewed (who opened its sensitive content) for skynotify:audit:read alone. A manual retry is not an event: manual_retries counts them. Openings and clicks are gone 90 days after the send's last mail went out (tracking_expired). message_id is <row id@SMTP_FQDN>. Requires skynotify:mails:read, as the send's queue and content do. Each read, whose (the row's address as its SHA-256) and by whom, is recorded before it is answered, as a read of GET /recipients/history is. Never cached.
//	@Tags			Mail gönderimleri
//	@Produce		json
//	@Param			id		path		string	true	"Task ID"
//	@Param			itemId	path		string	true	"Queue row ID"
//	@Success		200		{object}	handlers.RecipientMail
//	@Failure		400		{object}	apperrors.Problem	"request.malformed: an id is not a UUID"
//	@Failure		403		{object}	apperrors.Problem	"Forbidden"
//	@Failure		404		{object}	apperrors.Problem	"Not Found: no such row in this send"
//	@Failure		500		{object}	apperrors.Problem	"Internal Server Error"
//	@ID				getQueueItem
//	@Security		keycloak
//	@Router			/mail_tasks/{id}/queue/{itemId} [get]
func (h *mailHandlerImpl) GetQueueItem(c fiber.Ctx) error {
	c.Set(fiber.HeaderCacheControl, "no-store")
	taskID, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return fiber.ErrBadRequest
	}
	rowID, err := uuid.Parse(c.Params("itemId"))
	if err != nil {
		return fiber.ErrBadRequest
	}
	ctx, cancel := context.WithTimeout(c.Context(), trackingReadBudget)
	defer cancel()

	row, err := h.db.GetMailQueueItemDetail(ctx, database.GetMailQueueItemDetailParams{TaskID: taskID, ID: rowID})
	if err != nil {
		return err
	}
	task, err := h.db.TrackingTaskAccess(ctx, taskID)
	if err != nil {
		return err
	}
	now := h.now()
	mail := h.recipientMailOf(row)
	// The send's rule (GET /mail_tasks/{id}/tracking/recipients answers 410),
	// and the row's own: retention deletes a recipient's events 90 days after
	// their mail went out, while the send's later mail keeps it open.
	mail.TrackingExpired = row.Tracked && (task.TrackingClosedAt != nil || !task.SentAt.Add(tracking.EventRetention).After(now) ||
		(row.SentAt != nil && !row.SentAt.Add(tracking.EventRetention).After(now)))

	if mail.Attachments, err = h.attachmentsOf(ctx, row.ID); err != nil {
		return err
	}
	events, err := h.recipientMailEvents(ctx, c, row, mail.TrackingExpired)
	if err != nil {
		return err
	}
	mail.Events = events

	// No mail leaves without the record of who read it.
	actor := versionAuthor(c, database.TemplateAuthorKindOperator)
	if err := h.db.RecordRecipientHistoryView(ctx, database.RecordRecipientHistoryViewParams{
		Email:     row.RecipientEmail,
		ActorSub:  actor.Sub,
		ActorName: actor.Name,
		Results:   1,
	}); err != nil {
		return err
	}
	return c.JSON(mail)
}

// recipientMailOf is the row's facts, without its attachments and events.
func (h *mailHandlerImpl) recipientMailOf(row database.GetMailQueueItemDetailRow) RecipientMail {
	mail := RecipientMail{
		ID:                 row.ID,
		TaskID:             row.TaskID,
		RecipientFullName:  row.RecipientFullName,
		RecipientEmail:     row.RecipientEmail,
		RecipientSub:       row.RecipientSub,
		Status:             string(row.Status.MailQueueStatus),
		Error:              row.Error,
		LastFailure:        row.LastFailure,
		Attempts:           row.Attempts,
		ManualRetries:      int(row.ManualRetries),
		Skipped:            row.Skipped,
		QueuedAt:           row.CreatedAt,
		SentAt:             row.SentAt,
		Undelivered:        row.Undelivered,
		UndeliveredReason:  undeliveredReason(row.UndeliveredReason),
		SuppressedButSent:  row.SuppressedButSent,
		Tracked:            row.Tracked,
		TrackingSkipReason: row.TrackingSkipReason,
	}
	if mail.Status == "" {
		mail.Status = string(database.MailQueueStatusPending)
	}
	if h.messageIDDomain != "" {
		id := "<" + row.ID.String() + "@" + h.messageIDDomain + ">"
		mail.MessageID = &id
	}
	if row.FailureClass != "" {
		class := row.FailureClass
		mail.FailureClass = &class
	}
	if mail.Status == string(database.MailQueueStatusPending) && row.NextAttemptAt.Before(heldUntil) {
		next := row.NextAttemptAt
		mail.NextAttemptAt = &next
	}
	mail.Content, mail.ContentExpiresAt = h.contentAccess(sendContent{
		sensitive: row.ContentSensitive,
		since:     row.TaskContentSince,
		clearedAt: row.ContentClearedAt,
		maskedAt:  row.ContentMaskedAt,
	})
	if (mail.Content == ContentAvailable || mail.Content == ContentMasked) && row.BodyGone {
		mail.Content, mail.ContentExpiresAt = ContentUnavailable, nil
	}
	return mail
}

// attachmentsOf is one row's attachments, [] for none.
func (h *mailHandlerImpl) attachmentsOf(ctx context.Context, row uuid.UUID) ([]AttachmentInfo, error) {
	files, err := h.db.ListMailAttachmentInfo(ctx, []uuid.UUID{row})
	if err != nil {
		return nil, err
	}
	out := make([]AttachmentInfo, 0, len(files))
	for _, f := range files {
		out = append(out, AttachmentInfo{Filename: f.Filename, ContentType: f.ContentType, Size: f.SizeBytes})
	}
	return out, nil
}

// recipientMailEvents is what happened to the row, oldest first: its own
// times, its bounces and suppression, its openings and clicks unless they are
// gone, and who opened its content for an auditor.
func (h *mailHandlerImpl) recipientMailEvents(ctx context.Context, c fiber.Ctx, row database.GetMailQueueItemDetailRow, trackingExpired bool) ([]RecipientMailEvent, error) {
	events := []RecipientMailEvent{}
	if row.CreatedAt != nil {
		events = append(events, RecipientMailEvent{Kind: "queued", At: *row.CreatedAt})
	}
	if row.Skipped && row.FailureClass != "" {
		at := row.CreatedAt
		if row.FailureClass == "cancelled" && row.CancelledAt != nil {
			at = row.CancelledAt
		}
		if at != nil {
			reason := row.FailureClass
			events = append(events, RecipientMailEvent{Kind: "skipped", At: *at, Reason: &reason})
		}
	}
	if row.SentAt != nil {
		events = append(events, RecipientMailEvent{Kind: "sent", At: *row.SentAt})
	}

	bounces, err := h.db.ListMailQueueItemBounces(ctx, row.ID)
	if err != nil {
		return nil, err
	}
	for _, b := range bounces {
		event := RecipientMailEvent{Kind: "bounced", At: b.ReceivedAt, BounceKind: pointerTo(b.Kind), Status: b.Status,
			Source: pointerTo(b.Source), RecipientMatched: pointerTo(b.RecipientMatched)}
		if b.SmtpCode.Valid {
			event.SMTPCode = pointerTo(int(b.SmtpCode.Int16))
		}
		events = append(events, event)
	}
	suppressions, err := h.db.ListMailQueueItemSuppressions(ctx, &row.ID)
	if err != nil {
		return nil, err
	}
	for _, s := range suppressions {
		events = append(events, RecipientMailEvent{Kind: "suppressed", At: s.LastSeen, Source: pointerTo(s.Source), ReasonCode: pointerTo(s.ReasonCode)})
	}

	if row.Tracked && !trackingExpired {
		opens, err := h.db.ListMailQueueItemTrackingEvents(ctx, row.ID)
		if err != nil {
			return nil, err
		}
		var links trackingLinks
		for _, e := range opens {
			event := RecipientMailEvent{Kind: e.Kind, At: e.OccurredAt, SourceClass: pointerTo(e.SourceClass), AutomatedLikely: pointerTo(e.AutomatedLikely)}
			if e.Kind == "click" && e.LinkID != nil {
				if links == nil {
					if links, err = readTrackingLinks(ctx, h.db, row.TaskID); err != nil {
						return nil, err
					}
				}
				link := links[*e.LinkID]
				event.Link = &RecipientMailLink{ID: *e.LinkID, Position: link.position, TrackingLinkTarget: link.target, TrackingLinkName: link.name}
			}
			events = append(events, event)
		}
	}

	if contentCallerOf(c).has(AuditReadRole) {
		views, err := h.db.ListQueueItemContentViews(ctx, database.ListQueueItemContentViewsParams{TaskID: row.TaskID, QueueItemID: row.ID})
		if err != nil {
			return nil, err
		}
		for _, v := range views {
			events = append(events, RecipientMailEvent{Kind: "content_viewed", At: v.CreatedAt,
				Actor: &ContentViewer{Sub: v.ActorSub, Name: v.ActorName}, MaskedBy: pointerTo(v.MaskedBy)})
		}
	}

	sort.SliceStable(events, func(i, j int) bool {
		if !events[i].At.Equal(events[j].At) {
			return events[i].At.Before(events[j].At)
		}
		return eventOrder[events[i].Kind] < eventOrder[events[j].Kind]
	})
	return events, nil
}

func pointerTo[T any](v T) *T { return &v }

// QueueItemRef is the send a queue row belongs to.
type QueueItemRef struct {
	// The queue row: the part of a Message-ID <row id@SMTP_FQDN> before the @.
	ID uuid.UUID `json:"id"`
	// Its send (GET /mail_tasks/{task_id}/queue/{id}).
	TaskID uuid.UUID `json:"task_id"`
}

// FindQueueItem godoc
//
//	@Summary		Find the send of a queue row
//	@Description	The send a queue row belongs to, so a mail found by its Message-ID (<row id@SMTP_FQDN>; the caller takes the row id out of it) opens on its page, GET /mail_tasks/{task_id}/queue/{id}. Names no recipient; the page's read is the one recorded. Requires skynotify:mails:read. Never cached.
//	@Tags			Mail gönderimleri
//	@Produce		json
//	@Param			itemId	path		string	true	"Queue row ID (a UUID)"
//	@Success		200		{object}	handlers.QueueItemRef
//	@Failure		400		{object}	apperrors.Problem	"request.malformed: not a UUID"
//	@Failure		403		{object}	apperrors.Problem	"Forbidden"
//	@Failure		404		{object}	apperrors.Problem	"Not Found"
//	@Failure		500		{object}	apperrors.Problem	"Internal Server Error"
//	@ID				findQueueItem
//	@Security		keycloak
//	@Router			/mail_queue/{itemId} [get]
func (h *mailHandlerImpl) FindQueueItem(c fiber.Ctx) error {
	c.Set(fiber.HeaderCacheControl, "no-store")
	rowID, err := uuid.Parse(c.Params("itemId"))
	if err != nil {
		return fiber.ErrBadRequest
	}
	row, err := h.db.FindMailQueueItem(c.Context(), rowID)
	if err != nil {
		return err
	}
	return c.JSON(QueueItemRef{ID: row.ID, TaskID: row.TaskID})
}
