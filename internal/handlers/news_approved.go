package handlers

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/skylab-kulubu/skynotify-backend/internal/apperrors"
	"github.com/skylab-kulubu/skynotify-backend/internal/database"
	"github.com/skylab-kulubu/skynotify-backend/internal/mailer"
	"github.com/skylab-kulubu/skynotify-backend/internal/news"
	"github.com/skylab-kulubu/skynotify-backend/internal/requests"
)

// ApprovedNewsSendRole mails News records that were approved in core. An
// application permission of core's service account alone: skynotify:mails:write
// is people's too, and core does not hold it.
const ApprovedNewsSendRole = "skynotify:news:send"

// CoreClientID is core's Keycloak client: the only caller of POST
// /v1/news_sends/approved, whose sends say they were approved in core.
const CoreClientID = "core"

// newsRecordBehindRetryAfter is the Retry-After, in seconds, of a record
// inscribed still answers in an older version than core published.
const newsRecordBehindRetryAfter = 30

var (
	errNewsKeyRequired = apperrors.New("news_send.idempotency_key_required",
		"POST /v1/news_sends/approved needs an Idempotency-Key header: 1 to 255 visible ASCII characters, the same for every retry of one send.", fiber.StatusBadRequest)
	errNewsKeyReused = apperrors.New("news_send.idempotency_key_reused",
		"This Idempotency-Key was already used for a different News send. Use a new key for a new send.", fiber.StatusUnprocessableEntity)
	errNewsNotPublished = apperrors.New("news_send.not_published",
		"The approved record is not published any more: it is archived (or its slug is unknown). Nothing was queued.", fiber.StatusConflict)
	errNewsScheduleFiring = apperrors.New("news_send.schedule_firing",
		"The scheduled send of this record to this audience (params.task_id) is going out right now. Nothing was changed; retry in a moment: then it has gone (409 news_send.already_sent), or waits for another attempt and takes the approved version.", fiber.StatusServiceUnavailable)
	errNewsRecordBehind = apperrors.New("news_send.record_behind",
		"The CMS still answers a version older than expected_version. Nothing was queued; retry.", fiber.StatusServiceUnavailable)
)

// SendApproved godoc
//
//	@Summary		Mail a News record that was approved in core
//	@Description	Application permission: only core's service account token (client credentials; client_id = azp = core) with skynotify:news:send. A person's token and another service's are refused with 403 whatever roles they hold (Kişinin token'ı rolü taşısa da 403 alır). The mail of a News record approved in the Panel: it never goes through Mail onayı, and the send keeps where it was approved, by whom and who submitted it (GET /news_sends/{id}). Everything else is POST /news_sends: the record is read from the CMS now, core is asked now who it goes to, each mailbox gets a record once, the mail goes in the bulk lane as a duyuru with each recipient's own one-click List-Unsubscribe; "Devamını oku" opens the record's canonicalUrl with SKYNOTIFY_NEWS_READ_MORE=pages. With home the site has no News pages yet, so a summary goes as full; format in the answer is the one that went. The Idempotency-Key is required and kept as long as the send: the same key answers the same send again (Idempotent-Replayed: true) and queues nothing, also after the record was archived; another request with it is 422 (expected_version, approved_by and requested_by are not compared). A record older than expected_version is read again for a few seconds, then 503 news_send.record_behind with Retry-After; a newer one is mailed as it is (source.version). It goes by mail alone: asking for the inbox (channels, inbox) is 400 send.inbox_not_supported. A send of the record scheduled to this audience in SkyNotify that has not gone out yet takes the approved version, its subject, preheader and format included, and goes by e-mail too when it was for the inbox alone: it keeps its time and its id, what it was scheduled with never goes, from then on only its time can be changed, and the answer is that send (status scheduled, scheduled_at, queued 0); the same version again changes nothing. Once it has begun it is 503 news_send.schedule_firing, then 409 news_send.already_sent. 503 and 409 news_send.cancel_finishing are worth a retry with the same key; the other refusals are final (on 409 news_send.already_sent params.task_id is the send that already went to this audience). Off unless SKYNOTIFY_NEWS_SEND=on (503 news_send.not_enabled).
//	@Tags			Servisler arası
//	@Accept			json
//	@Produce		json
//	@Param			Idempotency-Key	header		string						true	"core's key for this send: 1 to 255 visible ASCII characters, the same on every retry; it names the record, its version and audience, never a person"
//	@Param			send			body		requests.SendApprovedNews	true	"The record, the audience, the mail and its approval"
//	@Success		201				{object}	handlers.NewsSendResult
//	@Header			201				{string}	Idempotent-Replayed	"true when the answer is the first answer to this Idempotency-Key"
//	@Failure		400				{object}	apperrors.Problem	"validation.error; news_send.idempotency_key_required; attachment.not_allowed; send.inbox_not_supported; news_send.commercial_statement_required; news_send.teams_invalid; news_send.team_unknown; news_send.year_invalid; news_send.slug_too_long; schedule.variables_missing (params.missing): as schedule.content_invalid"
//	@Failure		403				{object}	apperrors.Problem	"server.forbidden: no skynotify:news:send, or not core's service account; auth.service_account_required: a person's token"
//	@Failure		409				{object}	apperrors.Problem	"news_send.not_published: archived; news_send.already_sent (params.task_id); news_send.cancel_finishing (params.task_id); news_send.private_record; news_send.template_missing; news_send.year_not_set; news_send.year_changed; schedule.not_supported"
//	@Failure		422				{object}	apperrors.Problem	"news_send.no_recipients (params: the counts); news_send.idempotency_key_reused; schedule.content_invalid (params.error): the approved version does not render with the template version of the send scheduled to this audience, which stays as it was"
//	@Failure		503				{object}	apperrors.Problem	"news_send.not_enabled; news_send.record_behind (Retry-After); news_send.cms_unavailable; news_send.audience_unavailable: nothing was queued; news_send.schedule_firing (params.task_id, Retry-After): the send scheduled to this audience is going out right now"
//	@Security		keycloakApp[skynotify:news:send]
//	@ID				sendApprovedNews
//	@x-badges		[{"name":"Uygulama izni (yalnız servis hesabı)"}]
//	@Router			/news_sends/approved [post]
func (h *newsSendHandlerImpl) SendApproved(c fiber.Ctx) error {
	if !h.options.Enabled {
		return errNewsSendOff
	}
	key, params, err := approvedNewsRequest(c)
	if err != nil {
		return err
	}
	ctx := c.Context()
	// A retry answers before the record is read: it may be archived by now.
	if done, err := key.replay(c, h.db); done || err != nil {
		return err
	}

	record, template, err := h.loadVersion(ctx, params.Slug, params.ExpectedVersion)
	if err != nil {
		return err
	}
	result, err := h.queueApproved(ctx, key, params, record, template)
	if errors.Is(err, errIdempotentReplay) {
		if done, err := key.replay(c, h.db); done || err != nil {
			return err
		}
	}
	if err != nil {
		return err
	}
	if result.Queued > 0 {
		h.mailer.Wake()
	}
	logNewsSend(ctx, result, params.Audience.Type)
	return c.Status(fiber.StatusCreated).JSON(result)
}

// approvedNewsRequest is the request's Idempotency-Key and body, checked.
func approvedNewsRequest(c fiber.Ctx) (newsKey, requests.SendApprovedNews, error) {
	var params requests.SendApprovedNews
	key := newsKey{key: c.Get(IdempotencyKeyHeader)}
	if !validIdempotencyKey(key.key) {
		return key, params, errNewsKeyRequired
	}
	if err := c.Bind().Body(&params); err != nil {
		return key, params, err
	}
	if params.HasAttachments() {
		return key, params, errAttachmentsNotAllowed
	}
	if params.ScheduledAt != nil {
		return key, params, errScheduleNotSupported
	}
	// Refused, not ignored: a send for the inbox alone would mail everyone.
	if params.AsksInbox() {
		return key, params, errInboxNotSupported
	}
	if params.CommercialContentAbsent == nil || !*params.CommercialContentAbsent {
		return key, params, errNewsCommercialStatement
	}
	if _, err := newsAudience(params.Audience, true); err != nil {
		return key, params, err
	}
	var ok bool
	if key.sentBy, ok = c.Locals("user_id").(string); !ok || key.sentBy == "" {
		return key, params, apperrors.ErrForbidden
	}
	var err error
	key.hash, err = approvedNewsSHA256(params)
	return key, params, err
}

// loadVersion is load for a record core published in version expected: one
// inscribed still answers older, or not at all, is read again after each of
// options.RecordWaits.
func (h *newsSendHandlerImpl) loadVersion(ctx context.Context, slug string, expected int) (news.Record, database.Template, error) {
	for attempt := 0; ; attempt++ {
		record, template, err := h.load(ctx, slug)
		switch {
		case errors.Is(err, errNewsNotFound):
			err = errNewsNotPublished
		case err != nil:
			return record, template, err
		case record.Version < expected:
			err = errNewsRecordBehind.WithRetryAfter(newsRecordBehindRetryAfter).
				WithParams(map[string]interface{}{"version": record.Version, "expected_version": expected})
		default:
			return record, template, nil
		}
		if attempt >= len(h.options.RecordWaits) {
			return news.Record{}, database.Template{}, err
		}
		select {
		case <-ctx.Done():
			return news.Record{}, database.Template{}, err
		case <-time.After(h.options.RecordWaits[attempt]):
		}
	}
}

// queueApproved resolves the audience and queues the send with its approval
// and key, all in one transaction; errIdempotentReplay when another request
// took the key first.
func (h *newsSendHandlerImpl) queueApproved(ctx context.Context, key newsKey, params requests.SendApprovedNews, record news.Record, template database.Template) (NewsSendResult, error) {
	sourceRef := "news:" + record.Slug
	result := NewsSendResult{Source: NewsSendSource{Ref: sourceRef, Slug: record.Slug, Version: record.Version, Kind: record.Kind}}
	asked, err := newsAudience(params.Audience, true)
	if err != nil {
		return result, err
	}
	audienceKey := news.AudienceKey(asked)

	// core is asked before the transaction: SkyNotify never waits for it
	// holding one.
	asked.NewsKind, asked.Visibility = record.Kind, record.Audience
	audience, joined, err := h.resolve(ctx, asked, sourceRef)
	if err != nil {
		return result, err
	}
	counts := countsOf(audience)
	recipients, category := h.newsRecipients(audience.People, record.Kind, false, &counts)

	options := h.options.mail()
	options.OwnPage = true
	result.Format = params.Format
	if options.ReadMore != news.ReadMorePages && strings.TrimSpace(record.Body) != "" {
		// The site has no page to read on: a summary would leave its reader
		// at the home page.
		result.Format = news.FormatFull
	}
	variables, err := json.Marshal(news.Variables(record, result.Format, params.Subject, params.Preheader, options))
	if err != nil {
		return result, err
	}
	snapshot, err := json.Marshal(record)
	if err != nil {
		return result, err
	}
	var purpose mailer.SendPurpose
	if h.mailer.PurposeAvailable() {
		duyuru, statement := mailer.PurposeDuyuru, true
		purpose = mailer.SendPurpose{Purpose: &duyuru, Category: &category, CommercialContentAbsent: &statement}
	}
	tracking := operatorTracking(h.mailer, params.Tracking)
	var preferences *mailer.TrackingPreferences
	if tracking && len(recipients) > 0 {
		preferences = h.mailer.ResolveTracking(ctx, recipients)
	}

	err = h.db.InTx(ctx, func(q *database.Queries) error {
		if err := q.LockNewsSource(ctx, sourceRef); err != nil {
			return err
		}
		// The key before the audience: a retry that waited for the first
		// request's lock gets its answer, not 409 already_sent.
		if _, err := q.GetNewsSendApprovalByKey(ctx, key.params()); err == nil {
			return errIdempotentReplay
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if existing, err := q.GetNewsSendByAudience(ctx, database.GetNewsSendByAudienceParams{SourceRef: sourceRef, SourceAudience: audienceKey}); err == nil {
			if existing.Cancelled || !existing.Waiting {
				return heldBack(existing)
			}
			result.Counts = counts
			return h.replaceScheduled(ctx, q, existing.ID, key, params, approvedVersion{
				record: record, variables: variables, snapshot: snapshot, category: category}, &result)
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if err := h.queueMissing(ctx, q, newsQueueing{
			sentBy: key.sentBy, templateID: template.ID, variables: variables, snapshot: snapshot,
			sourceRef: sourceRef, version: record.Version, audienceKey: audienceKey,
			recipients: recipients, joined: joined, tracking: tracking, preferences: preferences, purpose: purpose,
		}, &counts, &result); err != nil {
			return err
		}
		result.Counts = counts
		return key.record(ctx, q, params, result)
	})
	return result, err
}

// approvedVersion is the version of a record core approved, as it is mailed.
type approvedVersion struct {
	record    news.Record
	variables []byte
	snapshot  []byte
	category  string
}

// replaceScheduled gives the send of the record that waits for its time, id,
// the version core approved for the same audience, with the subject, the preview
// text and the format it was approved with, by e-mail too when it was for the
// inbox alone: the send keeps its time, its sender, its tracking and the inbox
// text its sender wrote, and what it was scheduled with never goes. An older
// approval than the send's, or the same one again, changes nothing: what was
// approved is not edited (EditSchedule). The caller holds LockNewsSource, as
// whoever fires it does.
func (h *newsSendHandlerImpl) replaceScheduled(ctx context.Context, q *database.Queries, id uuid.UUID, key newsKey, params requests.SendApprovedNews, approved approvedVersion, result *NewsSendResult) error {
	send, err := q.LockMailTaskSchedule(ctx, id)
	if err != nil {
		return err
	}
	if deref(send.ScheduleState) != scheduleStateScheduled {
		// Being fired, or decided since it was read.
		return errNewsScheduleFiring.WithRetryAfter(newsRecordBehindRetryAfter).WithParams(map[string]interface{}{"task_id": id})
	}
	purpose := mailer.SendPurpose{Purpose: send.Purpose, Category: send.Category}
	if purpose.Category != nil {
		purpose.Category = &approved.category
	}
	result.CreatedMailTask = scheduledMailTask(id, mailer.ScheduleParams{At: *send.ScheduledAt, Tracking: send.TrackingRequested, Purpose: purpose})

	before, err := q.GetNewsSendApprovalByTask(ctx, id)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if err == nil && (before.ExpectedVersion > params.ExpectedVersion ||
		before.RequestSha256 == key.hash && *send.SourceVersion >= approved.record.Version) {
		result.Source.Version = *send.SourceVersion
		return nil
	}
	if err := h.retake(ctx, q, send, params.ApprovedBy.String(), approved); err != nil {
		return err
	}
	stored, err := json.Marshal(*result)
	if err != nil {
		return err
	}
	var requestedBy *string
	if params.RequestedBy != nil {
		sub := params.RequestedBy.String()
		requestedBy = &sub
	}
	return q.ReplaceNewsSendApproval(ctx, database.ReplaceNewsSendApprovalParams{
		TaskID: id, SentBy: key.sentBy, IdempotencyKey: key.key, RequestSha256: key.hash,
		ApprovedIn: params.ApprovedIn, ApprovedBy: params.ApprovedBy.String(), RequestedBy: requestedBy,
		SelfApproved: params.SelfApproved, ExpectedVersion: params.ExpectedVersion, Result: stored,
	})
}

// retake writes the approved version on a scheduled send, locked, and in its
// history: what its inbox items say follows, but for the parts its sender wrote.
func (h *newsSendHandlerImpl) retake(ctx context.Context, q *database.Queries, send database.LockMailTaskScheduleRow, approvedBy string, approved approvedVersion) error {
	// With the template version it is held to: what does not render is told
	// now, not at its time.
	if err := checkScheduledContent(ctx, q, send, approved.variables); err != nil {
		return err
	}
	inbox := send.Inbox
	if text := inboxOf[mailer.InboxMessage](send.Inbox); text != nil {
		var was news.Record
		err := json.Unmarshal(send.SourceSnapshot, &was)
		if err != nil {
			return err
		}
		if inbox, err = json.Marshal(refreshedInbox(*text, newsInboxDefaults(was, h.options.ReadMore), newsInboxDefaults(approved.record, h.options.ReadMore))); err != nil {
			return err
		}
	}
	if err := q.ReplaceScheduledNews(ctx, database.ReplaceScheduledNewsParams{
		ID: send.ID, SourceVersion: approved.record.Version, SourceSnapshot: approved.snapshot, Category: approved.category, Inbox: inbox,
	}); err != nil {
		return err
	}
	if changed, err := q.SetMailTaskSchedule(ctx, database.SetMailTaskScheduleParams{
		ID: send.ID, At: *send.ScheduledAt, BodyVariables: approved.variables, TrackingRequested: send.TrackingRequested,
	}); err != nil {
		return err
	} else if changed != 1 {
		return errScheduleNotScheduled
	}
	return q.RecordMailTaskEvent(ctx, database.RecordMailTaskEventParams{
		TaskID: send.ID, Kind: mailer.TaskEventRescheduled, ActorSub: &approvedBy, ScheduledAt: send.ScheduledAt,
	})
}

// newsKey is core's Idempotency-Key on one approved News send.
type newsKey struct {
	sentBy string
	key    string
	hash   string
}

func (k newsKey) params() database.GetNewsSendApprovalByKeyParams {
	return database.GetNewsSendApprovalByKeyParams{SentBy: k.sentBy, IdempotencyKey: k.key}
}

// approvedNewsSHA256 is the request as it was understood, without what a
// retry of the same send may say otherwise: expected_version (published
// again since), approved_by and requested_by (an account erased since).
func approvedNewsSHA256(params requests.SendApprovedNews) (string, error) {
	params.ExpectedVersion, params.ApprovedBy, params.RequestedBy = 0, uuid.Nil, nil
	canonical, err := json.Marshal(params)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(canonical)
	return hex.EncodeToString(sum[:]), nil
}

// replay answers a request whose key was already used: the first answer
// again for the same request, 422 for another. done is false when the key is
// new.
func (k newsKey) replay(c fiber.Ctx, db *database.Store) (done bool, err error) {
	earlier, err := db.GetNewsSendApprovalByKey(c.Context(), k.params())
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return true, err
	}
	if earlier.RequestSha256 != k.hash {
		return true, errNewsKeyReused
	}
	var answer NewsSendResult
	if err := json.Unmarshal(earlier.Result, &answer); err != nil {
		return true, err
	}
	c.Set("Idempotent-Replayed", "true")
	return true, c.Status(fiber.StatusCreated).JSON(answer)
}

// record writes the send's approval with the key and the answer, in the
// send's transaction; errIdempotentReplay when another request took the key
// first.
func (k newsKey) record(ctx context.Context, q *database.Queries, params requests.SendApprovedNews, answer NewsSendResult) error {
	result, err := json.Marshal(answer)
	if err != nil {
		return err
	}
	var requestedBy *string
	if params.RequestedBy != nil {
		sub := params.RequestedBy.String()
		requestedBy = &sub
	}
	written, err := q.InsertNewsSendApproval(ctx, database.InsertNewsSendApprovalParams{
		TaskID: answer.ID, SentBy: k.sentBy, IdempotencyKey: k.key, RequestSha256: k.hash,
		ApprovedIn: params.ApprovedIn, ApprovedBy: params.ApprovedBy.String(), RequestedBy: requestedBy,
		SelfApproved: params.SelfApproved, ExpectedVersion: params.ExpectedVersion, Result: result,
	})
	if err != nil {
		return err
	}
	if written == 0 {
		return errIdempotentReplay
	}
	return nil
}

// NewsSendApproval is who approved a News send, and where.
type NewsSendApproval struct {
	ApprovedIn string `json:"approved_in" enums:"core"`
	// Keycloak subjects; Silinmiş kullanıcı's (00000000-0000-4000-8000-000000000000) once their account is erased.
	ApprovedBy string `json:"approved_by" format:"uuid"`
	// Null when core did not know who submitted it.
	RequestedBy *string `json:"requested_by" format:"uuid" extensions:"x-nullable"`
	// The approver approved their own submission.
	SelfApproved bool `json:"self_approved"`
	// The record version core published; source.version is the one mailed.
	ExpectedVersion int `json:"expected_version"`
}

// NewsSendReport answers GET /v1/news_sends/{id}: a News send's result in
// numbers.
type NewsSendReport struct {
	ID        uuid.UUID `json:"id"`
	CreatedAt time.Time `json:"created_at"`
	// The send's derived status, as on GET /mail_tasks/{id}.
	Status      SendStatus `json:"status" enums:"failed,sending,sent,scheduled,fire_failed,cancelled"`
	CancelledAt *time.Time `json:"cancelled_at" extensions:"x-nullable"`
	// When the send goes out, while it waits for its time (status scheduled); null otherwise.
	ScheduledAt *time.Time `json:"scheduled_at" extensions:"x-nullable"`
	// Why the send could not go out (status fire_failed), as schedule.error of GET /mail_tasks/{id} says it; null otherwise, also while a failed attempt is tried again.
	FireError *string `json:"fire_error" enums:"sender_not_allowed,audience_unavailable,audience_empty,template_unavailable,content_invalid,content_gone,category_unknown,account_erased,restored,too_late,record_archived,membership_year_over,not_enabled,keycloak_unavailable,preference_unavailable,record_unavailable,internal_error" extensions:"x-nullable"`
	// Whether someone stopped the send: paused (it waits until it is resumed in SkyNotify), cancelled_partway (cancelled once it had begun), cancelled_before_time (a scheduled send that never began). Null when nobody did, and for a paused send with nobody left to send to. Read it before status, which does not tell: a paused send reads sending, or failed when a recipient failed (one paused by its failure rate always does).
	Stopped *string `json:"stopped" enums:"paused,cancelled_partway,cancelled_before_time" extensions:"x-nullable"`
	// How many people the mail has not gone to because the send is stopped: on paused those still waiting, one being sent included; on cancelled_partway those the cancel skipped, 0 when nobody was still waiting, final once recipient_counts.processing is 0. An extra send to them (resend-missing) does not lower it. Null when stopped is, and on cancelled_before_time: its recipients were never read.
	Remaining *int64         `json:"remaining" extensions:"x-nullable"`
	Source    NewsSendSource `json:"source"`
	// Who it was for when it was queued.
	Counts          NewsSendCounts `json:"counts"`
	RecipientCounts QueueTotals    `json:"recipient_counts"`
	Failures        FailureCounts  `json:"failures"`
	// Null for a send a person made in SkyNotify (POST /news_sends).
	Approval *NewsSendApproval `json:"approval" extensions:"x-nullable"`
}

// What stopped a News send (NewsSendReport.Stopped).
const (
	newsPaused              = "paused"
	newsCancelledPartway    = "cancelled_partway"
	newsCancelledBeforeTime = "cancelled_before_time"
)

// stoppedNews is what stopped a send and how many people it has not gone to for
// that. A cancel comes before a pause; a paused send whose people are all done
// waits for nothing.
func stoppedNews(send MailTaskItem) (*string, *int64) {
	counts := send.RecipientCounts
	stopped, remaining := newsPaused, counts.Pending+counts.Processing
	switch {
	case send.Schedule != nil && send.Schedule.State == scheduleStateCancelled:
		stopped = newsCancelledBeforeTime
		return &stopped, nil
	case send.CancelledAt != nil:
		stopped, remaining = newsCancelledPartway, counts.Cancelled
	case send.PausedAt == nil || remaining == 0:
		return nil, nil
	}
	return &stopped, &remaining
}

// GetNewsSend godoc
//
//	@Summary		A News send's result
//	@Description	The send's status and numbers, when a scheduled one goes out or why it could not, whether it was paused or cancelled and how many people that left out, the record and version it was made of, and who approved it when it was approved in core. No recipient, address or content. Any News send with skynotify:mails:read; core's service account with skynotify:news:send reads the sends it made, and the scheduled ones that go out with a version it approved, and gets 404 for any other.
//	@Tags			Haber gönderimleri
//	@Produce		json
//	@Param			id	path		string	true	"The send's id (POST /news_sends, POST /news_sends/approved)"
//	@Success		200	{object}	handlers.NewsSendReport
//	@Failure		400	{object}	apperrors.Problem	"Bad Request"
//	@Failure		403	{object}	apperrors.Problem	"server.forbidden"
//	@Failure		404	{object}	apperrors.Problem	"Not Found: unknown, not a News send, or another caller's"
//	@ID				getNewsSend
//	@Security		keycloak
//	@Router			/news_sends/{id} [get]
func (h *mailHandlerImpl) GetNewsSend(c fiber.Ctx) error {
	id, err := pathID(c, "id")
	if err != nil {
		return err
	}
	ctx := c.Context()
	source, err := h.db.GetNewsSendSource(ctx, id)
	if err != nil {
		return err
	}
	if caller := contentCallerOf(c); !ReadSends.allows(c) && (caller.sub == "" || caller.sub != source.SentBy && caller.sub != deref(source.ApprovalSentBy)) {
		return pgx.ErrNoRows
	}
	sends, err := h.db.ListMailTaskSends(ctx, database.ListMailTaskSendsParams{TaskID: &id, Limit: 1})
	if err != nil {
		return err
	}
	if len(sends) == 0 {
		return pgx.ErrNoRows
	}
	items, err := h.mailTaskItems(ctx, sends)
	if err != nil {
		return err
	}
	classes, err := h.db.CountMailTaskFailureClasses(ctx, id)
	if err != nil {
		return err
	}
	report := NewsSendReport{ID: id, CreatedAt: items[0].CreatedAt, Status: items[0].Status, CancelledAt: items[0].CancelledAt,
		Source: NewsSendSource{Ref: source.SourceRef, Slug: strings.TrimPrefix(source.SourceRef, newsSourcePrefix),
			Version: source.SourceVersion, Kind: source.SourceRecordKind},
		RecipientCounts: items[0].RecipientCounts, Failures: failureCountsOf(classes)}
	if schedule := items[0].Schedule; schedule != nil {
		switch report.Status {
		case SendStatusScheduled:
			report.ScheduledAt = &schedule.ScheduledAt
		case SendStatusFireFailed:
			report.FireError = schedule.Error
		}
	}
	report.Stopped, report.Remaining = stoppedNews(items[0])
	// A scheduled send has no numbers until it goes out.
	if len(source.SourceCounts) > 0 {
		if err := json.Unmarshal(source.SourceCounts, &report.Counts); err != nil {
			return err
		}
	}
	if source.ApprovedIn != nil {
		report.Approval = &NewsSendApproval{ApprovedIn: *source.ApprovedIn, ApprovedBy: *source.ApprovedBy, RequestedBy: source.RequestedBy,
			SelfApproved: *source.SelfApproved, ExpectedVersion: *source.ExpectedVersion}
	}
	return c.JSON(report)
}
