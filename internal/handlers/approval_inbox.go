package handlers

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/rs/zerolog/log"
	"github.com/skylab-kulubu/skynotify-backend/internal/database"
)

// Mail onayı's two notifications in the people's inboxes, beside their mail
// (docs/inbox.md, "Mail onayı"): each approver hears that a request waits, the
// submitter how it ended. The text is the inbox variant of the notification
// type of the mail's key, which the Template seed writes; without the type
// only the mail goes. SkyNotify writes them itself, in the tables POST
// /v1/notifications writes, under a key of its own: a request's round tells
// each person once however often it is tried. Best effort, as the mail is.

// ApprovalInboxEnv turns the inbox items on: off (the default, also when
// unset) or on.
const ApprovalInboxEnv = "SKYNOTIFY_APPROVAL_INBOX"

// ApprovalInboxFromEnv reads SKYNOTIFY_APPROVAL_INBOX; anything but off or on
// stops startup.
func ApprovalInboxFromEnv(getenv func(string) string) (bool, error) {
	switch raw := strings.ToLower(strings.TrimSpace(getenv(ApprovalInboxEnv))); raw {
	case "", "off":
		return false, nil
	case "on":
		return true, nil
	default:
		return false, fmt.Errorf("%s must be off or on, not %q", ApprovalInboxEnv, raw)
	}
}

// approvalSource is the source kind of these notifications; the ref is the
// request.
const approvalSource = "mail_approval"

// errInboxNotNow ends the write without an item: the request was decided
// meanwhile, or this notification is written already.
var errInboxNotNow = errors.New("nothing to write")

// roundKey is the Idempotency-Key of what a request's round (one submission of
// it) tells: "requested", or how it ended. A round ends one way at a time —
// returned, then perhaps expired — and a resubmission starts another.
func roundKey(a database.MailApproval, what string) string {
	return fmt.Sprintf("mail-approval:%s:%d:%s", a.ID, a.SubmittedAt.UnixMicro(), what)
}

// requestedToInbox tells the approvers, those without an address too, that the
// request waits for them; not its submitter, who knows. The items go when the
// request is decided (endWaitingItems), at its deadline at the latest.
func (h *mailApprovalHandlerImpl) requestedToInbox(ctx context.Context, view database.GetMailApprovalRow, approvers []string) {
	a := view.MailApproval
	approvers = slices.DeleteFunc(slices.Clone(approvers), func(sub string) bool { return sub == a.SubmitterSub })
	h.toInbox(ctx, view, approvalInboxItem{
		kind: approvalRequestedKey, key: roundKey(a, "requested"), to: approvers, expiresAt: &a.DeadlineAt, whileWaiting: true,
		// No name, address or note: the item is what a phone would show too.
		variables: map[string]interface{}{"RequestId": a.ID.String(), "TemplateName": view.TemplateName},
	})
}

// resolvedToInbox tells the submitter how the request ended, with or without
// an address, unless they ended it themselves (an approver's own request).
func (h *mailApprovalHandlerImpl) resolvedToInbox(ctx context.Context, view database.GetMailApprovalRow, notice approvalNotice) {
	a := view.MailApproval
	if notice.by == a.SubmitterSub {
		return
	}
	h.toInbox(ctx, view, approvalInboxItem{
		kind: approvalResolvedKey, key: roundKey(a, string(notice.decision)), to: []string{a.SubmitterSub},
		variables: map[string]interface{}{"RequestId": a.ID.String(), "TemplateName": view.TemplateName, "Decision": string(notice.decision)},
	})
}

// endWaitingItems takes the approvers' items of the request's round back: one
// of them decided it, its submitter withdrew it, or it expired. With the switch off too: items written
// while it was on go the same way.
func (h *mailApprovalHandlerImpl) endWaitingItems(ctx context.Context, view database.GetMailApprovalRow) {
	a := view.MailApproval
	err := h.db.InTx(ctx, func(q *database.Queries) error {
		if err := q.LockMailApprovalInbox(ctx, a.ID); err != nil {
			return err
		}
		_, err := q.EndInboxItems(ctx, database.EndInboxItemsParams{SentBy: skynotifySender, IdempotencyKey: roundKey(a, "requested")})
		return err
	})
	if err != nil {
		log.Warn().Ctx(ctx).Err(err).Str("approval_id", a.ID.String()).Msg("could not take a decided request's inbox items back; they go at its deadline")
	}
}

// approvalInboxItem is one notification about a request, for the inbox.
type approvalInboxItem struct {
	kind, key string
	to        []string
	variables map[string]interface{}
	expiresAt *time.Time
	// Written only while the request still waits for an approver.
	whileWaiting bool
}

func (h *mailApprovalHandlerImpl) toInbox(ctx context.Context, view database.GetMailApprovalRow, item approvalInboxItem) {
	if !h.inbox {
		return
	}
	a := view.MailApproval
	skip := func(reason string, err error) {
		log.Warn().Ctx(ctx).Err(err).Str("event", "mail_approval_inbox_skipped").Str("type", item.kind).Str("approval_id", a.ID.String()).
			Str("reason", reason).Msg("Mail onayı: no inbox item was written; the mail goes as before")
	}
	var people []uuid.UUID
	for _, sub := range item.to {
		// An erased submitter's place holds no one's inbox.
		if id, err := uuid.Parse(sub); err == nil && sub != database.DeletedUserSubject && !slices.Contains(people, id) {
			people = append(people, id)
		}
	}
	if len(people) == 0 {
		return
	}
	kind, text, err := h.approvalInboxText(ctx, item.kind)
	if err != nil {
		skip("type_unavailable", err)
		return
	}
	rendered, failure := text.render(item.variables)
	if failure != "" {
		skip("text_"+failure, nil)
		return
	}
	// Every item opens the request, whatever the type's text left out.
	if rendered.link == nil {
		link := h.requestURL(view)
		if !validLink(link) {
			skip("text_link", nil)
			return
		}
		rendered.link = &link
	}
	digest, err := json.Marshal(item.variables)
	if err != nil {
		skip("failed", err)
		return
	}
	sum := sha256.Sum256(digest)
	source, ref := approvalSource, a.ID.String()
	result := NotificationResult{Type: item.kind, Recipients: len(people)}
	err = h.db.InTx(ctx, func(q *database.Queries) error {
		if item.whileWaiting {
			// Whoever decides the request takes the items back under the
			// same lock once their decision is committed: it is seen here,
			// or they see these items.
			if err := q.LockMailApprovalInbox(ctx, a.ID); err != nil {
				return err
			}
			waits, err := q.MailApprovalWaits(ctx, database.MailApprovalWaitsParams{ID: a.ID, SubmittedAt: a.SubmittedAt})
			if err != nil {
				return err
			}
			if !waits {
				return errInboxNotNow
			}
		}
		id, err := q.InsertNotification(ctx, database.InsertNotificationParams{
			Type: item.kind, SentBy: skynotifySender, IdempotencyKey: item.key, RequestSha256: hex.EncodeToString(sum[:]),
			SourceKind: &source, SourceRef: &ref,
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return errInboxNotNow
		}
		if err != nil {
			return err
		}
		written, err := q.InsertInboxItems(ctx, database.InsertInboxItemsParams{
			NotificationID: id, NotificationType: item.kind, Title: rendered.title, Summary: rendered.summary, Link: rendered.link,
			ExpiresAt: item.expiresAt, UserIds: people,
		})
		if err != nil {
			return err
		}
		result.ID = id
		result.Channels = map[string]ChannelResult{ChannelInbox: {Queued: int(written), Skipped: map[string]int{}}}
		answer, err := json.Marshal(result)
		if err != nil {
			return err
		}
		return q.SetNotificationResult(ctx, database.SetNotificationResultParams{ID: id, Result: answer})
	})
	switch {
	case errors.Is(err, errInboxNotNow):
	case err != nil:
		skip("failed", err)
	default:
		h.inboxMetrics.wrote(inboxFromApproval, result.Channels[ChannelInbox].Queued)
		logNotification(ctx, result, kind.Lane)
	}
}

// approvalInboxText is the notification type of the key and its inbox text;
// an error when it is not seeded, archived, or does not go to the inbox.
func (h *mailApprovalHandlerImpl) approvalInboxText(ctx context.Context, key string) (database.NotificationType, inboxTemplates, error) {
	kind, err := h.db.GetNotificationType(ctx, key)
	if err != nil {
		return kind, inboxTemplates{}, err
	}
	if kind.ArchivedAt != nil || !slices.Contains(kind.DefaultChannels, ChannelInbox) {
		return kind, inboxTemplates{}, errNotificationTypeUnknown
	}
	variant, err := h.db.GetNotificationVariant(ctx, database.GetNotificationVariantParams{Type: key, Channel: ChannelInbox})
	if err != nil {
		return kind, inboxTemplates{}, err
	}
	text, _, err := parseInboxVariant(variant.Title, variant.Summary, variant.Link)
	return kind, text, err
}
