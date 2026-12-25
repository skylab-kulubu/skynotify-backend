package handlers

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/rs/zerolog/log"
	"github.com/skylab-kulubu/skynotify-backend/internal/apperrors"
	"github.com/skylab-kulubu/skynotify-backend/internal/database"
	"github.com/skylab-kulubu/skynotify-backend/internal/mailer"
	"github.com/skylab-kulubu/skynotify-backend/internal/news"
	"github.com/skylab-kulubu/skynotify-backend/internal/requests"
)

// A News record scheduled to an audience (docs/zamanlanmis-gonderim.md). The
// record is read and kept now, and that is what goes out; core is asked who
// gets it when it fires, and the record must still be published then.

// scheduleNewsEndpoint schedules a News send. An image from before answers it
// 404; it would send at once a body with a time it does not know.
const scheduleNewsEndpoint = "/v1/news_sends/scheduled"

var errScheduleField = apperrors.New("schedule.field_not_allowed",
	"This send does not take params.field: subject, preheader, format and refresh_source are a News send's, body_variables any other's.",
	fiber.StatusBadRequest)

var errNewsKindChanged = apperrors.New("news_send.kind_changed",
	"The record changed between haber and duyuru, which go out in different categories: cancel the send and schedule it again.",
	fiber.StatusConflict)

// NewsSchedules fires and edits the scheduled News sends.
type NewsSchedules interface {
	// Fire queues a claimed News send. The error is a *mailer.ScheduleFailure
	// or mailer.ErrScheduleLost.
	Fire(ctx context.Context, claim *mailer.ScheduleClaim) error
	// Refreshed reads the record of a scheduled send again, for an edit that
	// asks for its version now.
	Refreshed(ctx context.Context, sourceRef string) (news.Record, error)
	// Edited is a scheduled send, locked, with an edit applied; refreshed is
	// the record's version now, nil to keep the send's.
	Edited(send database.LockMailTaskScheduleRow, edit requests.EditSchedule, refreshed *news.Record) (EditedNews, error)
}

// NewsScheduleResult answers POST /v1/news_sends/scheduled.
type NewsScheduleResult struct {
	CreatedMailTask
	Source NewsSendSource `json:"source"`
	// Who it would go to if it went out now. Its recipients are read when it goes out, and whoever got the record by then is left out.
	Counts NewsSendCounts `json:"counts"`
}

// Schedule godoc
//
//	@Summary		Schedule a published News record to an audience
//	@Description	POST /news_sends with a time, by the same rules; nothing is queued now. The record goes out as it is now: a later edit of it does not change the mail, and the send's page says so (source.changed; PATCH /mail_tasks/{id}/schedule with refresh_source takes the new version). The send holds the record to the audience from now on: a second one, scheduled or not, is 409. At its time the record must still be published, the sender still a direct sender, and News sends on; core then says who gets it, and whoever already got the record is left out; one to a membership year's members goes to nobody once that year is not the current one (membership_year_over). Edited and cancelled as any scheduled send: docs/zamanlanmis-gonderim.md.
//	@Tags			Haber gönderimleri
//	@Accept			json
//	@Produce		json
//	@Param			send	body		requests.ScheduleNews	true	"The record, the audience, the mail and its time"
//	@Success		201		{object}	handlers.NewsScheduleResult
//	@Failure		400		{object}	apperrors.Problem	"schedule.too_soon (params.earliest), schedule.too_far (params.latest); otherwise as POST /news_sends"
//	@Failure		403		{object}	apperrors.Problem	"server.forbidden: not a person with skynotify:mails:write and skynotify:mails:send"
//	@Failure		404		{object}	apperrors.Problem	"news_send.not_found: unknown or archived"
//	@Failure		409		{object}	apperrors.Problem	"news_send.already_scheduled, news_send.already_sent, news_send.cancel_finishing (params.task_id); news_send.private_record; news_send.template_missing; news_send.year_not_set; news_send.year_changed; schedule.not_supported: off on this SkyNotify (SKYNOTIFY_NEWS_APPROVAL_SCHEDULE)"
//	@Failure		422		{object}	apperrors.Problem	"news_send.no_recipients (params: the counts): core names nobody of this audience now; schedule.content_invalid (params.error)"
//	@Failure		503		{object}	apperrors.Problem	"news_send.not_enabled; news_send.cms_unavailable; news_send.audience_unavailable: nothing was scheduled"
//	@ID				scheduleNews
//	@Security		keycloak
//	@Router			/news_sends/scheduled [post]
func (h *newsSendHandlerImpl) Schedule(c fiber.Ctx) error {
	if !DirectSender(c) {
		return apperrors.ErrForbidden
	}
	if !h.options.Enabled {
		return errNewsSendOff
	}
	var params requests.ScheduleNews
	if err := c.Bind().Body(&params); err != nil {
		return err
	}
	if !h.options.Schedule {
		return errScheduleNotSupported
	}
	send, err := h.prepare(c, params.SendNews)
	if err != nil {
		return err
	}
	if len(send.recipients) == 0 {
		// Without a person core does not say the send's category either.
		return errNewsNoRecipients.WithParams(map[string]interface{}{"counts": send.counts})
	}
	ctx := c.Context()
	schedule := mailer.ScheduleParams{
		At: *params.ScheduledAt, SentBy: send.sentBy, SentByName: localText(c, "user_name"), TemplateID: send.templateID,
		BodyVariables: send.variables, Tracking: send.tracking, Purpose: send.purpose, Inbox: send.inbox,
		News: &mailer.NewsSource{Ref: send.sourceRef, Version: send.version, Snapshot: send.snapshot, Audience: send.audienceKey},
	}
	var scheduled mailer.Scheduled
	if err := h.db.InTx(ctx, func(q *database.Queries) error {
		if err := q.LockNewsSource(ctx, send.sourceRef); err != nil {
			return err
		}
		if err := freeAudience(ctx, q, send.newsQueueing); err != nil {
			return err
		}
		var err error
		if scheduled, err = h.mailer.Queue(q, mailer.PriorityBulk).Schedule(ctx, schedule); err != nil || send.counts.Year == nil {
			return err
		}
		// Its page names the year from now on; the numbers come when it goes out.
		stored, err := json.Marshal(NewsSendCounts{Year: send.counts.Year})
		if err != nil {
			return err
		}
		return q.SetMailTaskNewsCounts(ctx, database.SetMailTaskNewsCountsParams{ID: scheduled.ID, SourceCounts: stored})
	}); err != nil {
		return err
	}
	schedule.At = scheduled.At
	return c.Status(fiber.StatusCreated).JSON(NewsScheduleResult{
		CreatedMailTask: scheduledMailTask(scheduled.ID, schedule), Source: send.source(), Counts: send.counts,
	})
}

func (h *newsSendHandlerImpl) Fire(ctx context.Context, claim *mailer.ScheduleClaim) error {
	if !h.options.Enabled {
		return &mailer.ScheduleFailure{Code: mailer.FireNotEnabled, Final: true}
	}
	record, err := h.published(ctx, claim.SourceRef)
	switch {
	case errors.Is(err, errNewsNotFound), errors.Is(err, errNewsPrivate):
		return &mailer.ScheduleFailure{Code: mailer.FireRecordArchived, Final: true, Err: err}
	case err != nil:
		return &mailer.ScheduleFailure{Code: mailer.FireRecordUnavailable, Err: err}
	}
	asked, ok := news.ParseAudienceKey(claim.SourceAudience)
	if !ok {
		return &mailer.ScheduleFailure{Code: mailer.FireAudienceUnavailable, Final: true}
	}
	asked.NewsKind, asked.Visibility = claim.RecordKind, record.Audience
	audience, joined, err := h.resolve(ctx, asked, claim.SourceRef)
	switch {
	case errors.Is(err, errNewsPrivate):
		return &mailer.ScheduleFailure{Code: mailer.FireRecordArchived, Final: true, Err: err}
	case errors.Is(err, errNewsTeamUnknown):
		return &mailer.ScheduleFailure{Code: mailer.FireAudienceUnavailable, Final: true, Err: err}
	case errors.Is(err, errNewsYearNotSet), errors.Is(err, errNewsYearChanged):
		// Its members were the audience; the year does not come back.
		return &mailer.ScheduleFailure{Code: mailer.FireMembershipYearOver, Final: true, Err: err}
	case err != nil:
		return &mailer.ScheduleFailure{Code: mailer.FirePreferenceUnavailable, Err: err}
	}
	counts := countsOf(audience)
	toInbox := claim.ToInbox()
	send := newsQueueing{sourceRef: claim.SourceRef, joined: joined}
	if toInbox {
		send.inbox = &mailer.InboxSend{Only: !claim.ToEmail()}
	}
	// The category is the send's own, as it was scheduled.
	send.recipients, _ = h.newsRecipients(audience.People, claim.RecordKind, toInbox, &counts)
	return h.mailer.FireNewsSchedule(ctx, claim, mailer.FiringNews{
		People: send.recipients,
		Before: func(ctx context.Context, q *database.Queries) ([]mailer.RecipientInfo, map[uuid.UUID]bool, error) {
			if err := q.LockNewsSource(ctx, claim.SourceRef); err != nil {
				return nil, nil, err
			}
			err := missingNews(ctx, q, &send, &counts)
			var refused *apperrors.AppError
			if errors.As(err, &refused) && refused.Code == errNewsNoRecipients.Code {
				return nil, nil, &mailer.ScheduleFailure{Code: mailer.FireAudienceEmpty, Final: true, Err: err}
			}
			if err != nil {
				return nil, nil, err
			}
			var received map[uuid.UUID]bool
			if send.inbox != nil {
				received = send.inbox.Received
			}
			return send.recipients, received, nil
		},
		After: func(ctx context.Context, q *database.Queries) error {
			stored, err := json.Marshal(counts)
			if err != nil {
				return err
			}
			return q.SetMailTaskNewsCounts(ctx, database.SetMailTaskNewsCountsParams{ID: claim.ID, SourceCounts: stored})
		},
	})
}

// published is the public record a send was made of, as it is now.
func (h *newsSendHandlerImpl) published(ctx context.Context, sourceRef string) (news.Record, error) {
	record, err := h.sources.Get(ctx, sourceRef[len(newsSourcePrefix):])
	switch {
	case errors.Is(err, news.ErrNotFound):
		return news.Record{}, errNewsNotFound
	case err != nil:
		log.Error().Ctx(ctx).Err(err).Msg("scheduled news send: the CMS did not answer the record")
		return news.Record{}, errNewsCMSUnavailable
	case record.Audience != news.AudiencePublic:
		return news.Record{}, errNewsPrivate
	}
	return record, nil
}

func (h *newsSendHandlerImpl) Refreshed(ctx context.Context, sourceRef string) (news.Record, error) {
	if !h.options.Enabled {
		return news.Record{}, errNewsSendOff
	}
	return h.published(ctx, sourceRef)
}

// EditedNews is a scheduled News send after an edit.
type EditedNews struct {
	Variables []byte
	Version   int
	Snapshot  []byte
	Inbox     []byte
}

func (h *newsSendHandlerImpl) Edited(send database.LockMailTaskScheduleRow, edit requests.EditSchedule, refreshed *news.Record) (EditedNews, error) {
	var was news.Record
	if err := json.Unmarshal(send.SourceSnapshot, &was); err != nil {
		return EditedNews{}, err
	}
	var variables struct {
		Subject   string
		Preheader string
		FullBody  bool
	}
	if err := json.Unmarshal(send.BodyVariables, &variables); err != nil {
		return EditedNews{}, err
	}
	record, options := was, h.options.mail()
	if refreshed != nil {
		// The send stays the one record's, whatever its slug is now.
		if refreshed.Kind != was.Kind {
			return EditedNews{}, errNewsKindChanged
		}
		record = *refreshed
		record.Slug = was.Slug
	}
	format := news.FormatSummary
	if variables.FullBody {
		format = news.FormatFull
	}
	if edit.Format != nil {
		format = *edit.Format
	}
	// A subject or a preview text its sender did not write is the record's,
	// so a refreshed record brings its own.
	defaults := news.Variables(was, format, "", "", options)
	own := func(asked *string, name, stored string) string {
		switch {
		case asked != nil:
			return *asked
		case defaults[name] == stored:
			return ""
		}
		return stored
	}
	edited := EditedNews{Version: *send.SourceVersion, Snapshot: send.SourceSnapshot, Inbox: send.Inbox}
	var err error
	if edited.Variables, err = json.Marshal(news.Variables(record, format,
		own(edit.Subject, "Subject", variables.Subject), own(edit.Preheader, "Preheader", variables.Preheader), options)); err != nil {
		return EditedNews{}, err
	}
	if refreshed == nil {
		return edited, nil
	}
	edited.Version = record.Version
	if edited.Snapshot, err = json.Marshal(record); err != nil {
		return EditedNews{}, err
	}
	if text := inboxOf[mailer.InboxMessage](send.Inbox); text != nil {
		edited.Inbox, err = json.Marshal(refreshedInbox(*text, newsInboxDefaults(was, h.options.ReadMore), newsInboxDefaults(record, h.options.ReadMore)))
	}
	return edited, err
}

// refreshedInbox is an inbox text with the parts that were the old record's
// taken from the new one.
func refreshedInbox(text, was, now mailer.InboxMessage) mailer.InboxMessage {
	if text.Title == was.Title && now.Title != "" {
		text.Title = now.Title
	}
	if text.Summary == was.Summary {
		text.Summary = now.Summary
	}
	if deref(text.Link) == deref(was.Link) {
		text.Link = now.Link
	}
	return text
}
