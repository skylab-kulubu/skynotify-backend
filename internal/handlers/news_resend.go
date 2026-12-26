package handlers

import (
	"encoding/json"
	"errors"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/rs/zerolog/log"
	"github.com/skylab-kulubu/skynotify-backend/internal/apperrors"
	"github.com/skylab-kulubu/skynotify-backend/internal/database"
	"github.com/skylab-kulubu/skynotify-backend/internal/mailer"
	"github.com/skylab-kulubu/skynotify-backend/internal/news"
)

// Sending a finished News send again to who was missing from it
// (docs/gonderim-kaynaklari.md, "Eksik kalanlara gönder"). The one thing it
// must never do is mail a person the record twice.

var (
	errNewsSendUnknownSource = apperrors.New("news_send.not_a_news_send",
		"The send is not a News send: it has no record to send again.", fiber.StatusConflict)
	errNewsStillSending = apperrors.New("news_send.still_sending",
		"The send still has mails to go out (sending, paused, or finishing after its cancel). Retry when it has finished.", fiber.StatusConflict)
	errNewsResendOpen = apperrors.New("news_send.resend_open",
		"An extra send of this record to this audience is still going out: params.task_id is that send.", fiber.StatusConflict)
	errNewsContentCleared = apperrors.New("news_send.content_cleared",
		"The send's content is no longer kept: the same mail cannot be sent again.", fiber.StatusConflict)
)

// ResendMissing godoc
//
//	@Summary		Send a finished News send to who was missing from it
//	@Description	Asks core again who the send's audience is and mails the send's own content (as it was sent, source.version; not the record's newer version) to who never got the record: someone who became a member since, whose address was not verified then, or whose row was cancelled. Nobody gets the record twice: a mailbox any row of this record went to, may have gone to (uncertain) or failed at is left out, and so is an account it went to at an address changed since, or before the account was opened; all counted already_received. The preferences and unsubscribes are read anew, so who left since is not mailed. The CMS is not asked. The extra send is a send of its own (counts.resend_of names the one it completes), with the same source. Two at once make one send. Only a direct sender sends: a person with both skynotify:mails:write and skynotify:mails:send. Off unless SKYNOTIFY_NEWS_SEND=on. It goes to the channels the first send went to, with its inbox text; who has an item of the record gets no second one. While MANUAL_INBOX_CHANNEL is off it writes no item.
//	@Tags			Haber gönderimleri
//	@Produce		json
//	@Param			id	path		string	true	"The News send (or one of its extra sends), finished or cancelled"	format(uuid)
//	@Success		201	{object}	handlers.NewsSendResult
//	@Failure		400	{object}	apperrors.Problem	"Bad Request; news_send.team_unknown: a team of the audience is no team any more; send.inbox_not_enabled: the send went to the inbox alone and MANUAL_INBOX_CHANNEL is off"
//	@Failure		403	{object}	apperrors.Problem	"server.forbidden: not a person with skynotify:mails:write and skynotify:mails:send"
//	@Failure		404	{object}	apperrors.Problem	"Not Found"
//	@Failure		409	{object}	apperrors.Problem	"news_send.still_sending (params.task_id); news_send.resend_open (params.task_id: the extra send still going out); news_send.not_a_news_send; news_send.content_cleared; news_send.template_missing; news_send.private_record; news_send.year_not_set, news_send.year_changed: the membership year of the audience is over"
//	@Failure		422	{object}	apperrors.Problem	"news_send.no_recipients (params: the counts, and failed, how many missing recipients were held back at queueing): nobody is missing, or none of them can be mailed; no send is made"
//	@Failure		503	{object}	apperrors.Problem	"news_send.not_enabled; news_send.audience_unavailable: nothing was queued"
//	@ID				resendMissingNews
//	@Security		keycloak
//	@Router			/news_sends/{id}/resend-missing [post]
func (h *newsSendHandlerImpl) ResendMissing(c fiber.Ctx) error {
	if !DirectSender(c) {
		return apperrors.ErrForbidden
	}
	id, err := pathID(c, "id")
	if err != nil {
		return err
	}
	if !h.options.Enabled {
		return errNewsSendOff
	}
	sentBy, ok := c.Locals("user_id").(string)
	if !ok || sentBy == "" {
		return apperrors.ErrForbidden
	}
	ctx := c.Context()

	source, err := h.db.GetNewsResendSource(ctx, id)
	if err != nil {
		return err
	}
	if source.SourceRef == nil || source.SourceVersion == nil || source.SourceAudience == nil {
		return errNewsSendUnknownSource
	}
	if err := resendable(source); err != nil {
		return err
	}
	base := news.BaseAudienceKey(*source.SourceAudience)
	if err := noOpenResend(h.db.GetOpenNewsResend(ctx, database.GetOpenNewsResendParams{SourceRef: *source.SourceRef, SourceAudience: base})); err != nil {
		return err
	}
	inbox, err := h.resendInbox(source)
	if err != nil {
		return err
	}
	asked, ok := news.ParseAudienceKey(base)
	if !ok {
		return errNewsSendUnknownSource
	}
	var record news.Record
	if err := json.Unmarshal(source.SourceSnapshot, &record); err != nil {
		return err
	}
	key := news.TemplateKey
	template, err := h.db.GetTemplateByKey(ctx, &key)
	if errors.Is(err, pgx.ErrNoRows) {
		return errNewsTemplateMissing
	}
	if err != nil {
		return err
	}

	// core is asked before the transaction, as for a first send.
	asked.NewsKind, asked.Visibility = record.Kind, record.Audience
	audience, joined, err := h.resolve(ctx, asked, *source.SourceRef)
	if err != nil {
		return err
	}
	counts := countsOf(audience)
	recipients, category := h.newsRecipients(audience.People, record.Kind, inbox != nil, &counts)
	if source.Category != nil {
		category = *source.Category
	}
	// An extra send of an extra send completes the same first one.
	counts.ResendOf = &source.ID
	if first := resendOf(source.SourceCounts); first != nil {
		counts.ResendOf = first
	}
	var purpose mailer.SendPurpose
	if h.mailer.PurposeAvailable() {
		// The first send's statement: the mail is the same one.
		duyuru, statement := mailer.PurposeDuyuru, true
		purpose = mailer.SendPurpose{Purpose: &duyuru, Category: &category, CommercialContentAbsent: &statement}
	}
	tracking := (inbox == nil || !inbox.Only) && operatorTracking(h.mailer, source.TrackingRequested)
	var preferences *mailer.TrackingPreferences
	if tracking && len(recipients) > 0 {
		preferences = h.mailer.ResolveTracking(ctx, mailer.Addressed(recipients))
	}

	result := NewsSendResult{Source: NewsSendSource{Ref: *source.SourceRef, Slug: record.Slug, Version: *source.SourceVersion, Kind: record.Kind}}
	err = h.db.InTx(ctx, func(q *database.Queries) error {
		if err := q.LockNewsSource(ctx, *source.SourceRef); err != nil {
			return err
		}
		// Read again under the lock: a retry of the source's failures or
		// another extra send may have started while core was asked.
		now, err := q.GetNewsResendSource(ctx, id)
		if err != nil {
			return err
		}
		if err := resendable(now); err != nil {
			return err
		}
		if err := noOpenResend(q.GetOpenNewsResend(ctx, database.GetOpenNewsResendParams{SourceRef: *source.SourceRef, SourceAudience: base})); err != nil {
			return err
		}
		last, err := q.LastNewsResendNumber(ctx, database.LastNewsResendNumberParams{SourceRef: *source.SourceRef, SourceAudience: base})
		if err != nil {
			return err
		}
		return h.queueMissing(ctx, q, newsQueueing{
			sentBy: sentBy, templateID: template.ID, variables: source.BodyVariables, snapshot: source.SourceSnapshot,
			sourceRef: *source.SourceRef, version: *source.SourceVersion, audienceKey: news.ResendAudienceKey(base, last+1),
			recipients: recipients, joined: joined, tracking: tracking, preferences: preferences, purpose: purpose, inbox: inbox,
		}, &counts, &result)
	})
	if err != nil {
		return err
	}
	result.Counts = counts
	if result.Queued > 0 {
		h.mailer.Wake()
	}
	h.wroteInbox(result)
	logNewsSend(ctx, result, asked.Type)
	return c.Status(fiber.StatusCreated).JSON(result)
}

// resendInbox is the first send's inbox channel, as the extra send carries it
// on. While the channel is off the extra send goes by mail alone, and one of
// a send that had no mail is refused.
func (h *newsSendHandlerImpl) resendInbox(source database.GetNewsResendSourceRow) (*mailer.InboxSend, error) {
	inbox, kept, err := mailer.StoredInbox(mailer.InboxTypeNews, source.Channels, source.Inbox)
	switch {
	case err != nil:
		return nil, err
	case !kept:
		return nil, errNewsContentCleared
	case inbox == nil || h.options.Inbox:
		return inbox, nil
	case inbox.Only:
		return nil, errInboxNotEnabled
	}
	return nil, nil
}

// resendable says why a News send cannot be sent to who was missing now.
func resendable(source database.GetNewsResendSourceRow) error {
	switch {
	case source.Open:
		return errNewsStillSending.WithParams(map[string]interface{}{"task_id": source.ID})
	case source.ContentGone:
		return errNewsContentCleared
	}
	return nil
}

// noOpenResend is the 409 of an extra send still going out; nil when there
// is none.
func noOpenResend(open uuid.UUID, err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return errNewsResendOpen.WithParams(map[string]interface{}{"task_id": open})
}

// resendOf is the send an extra send completes, from its source_counts; nil
// for any other send.
func resendOf(sourceCounts []byte) *uuid.UUID {
	if len(sourceCounts) == 0 {
		return nil
	}
	var counts struct {
		ResendOf *uuid.UUID `json:"resend_of"`
	}
	if err := json.Unmarshal(sourceCounts, &counts); err != nil {
		log.Error().Err(err).Msg("a News send's source_counts are not readable")
		return nil
	}
	return counts.ResendOf
}
