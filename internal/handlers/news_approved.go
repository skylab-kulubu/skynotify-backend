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
	"github.com/rs/zerolog/log"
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
	errNewsRecordBehind = apperrors.New("news_send.record_behind",
		"The CMS still answers a version older than expected_version. Nothing was queued; retry.", fiber.StatusServiceUnavailable)
)

// SendApproved godoc
//
//	@Summary		Mail a News record that was approved in core
//	@Description	Application permission: only core's service account token (client credentials; client_id = azp = core) with skynotify:news:send. A person's token and another service's are refused with 403 whatever roles they hold (Kişinin token'ı rolü taşısa da 403 alır). The mail of a News record approved in the Panel: it never goes through Mail onayı, and the send keeps where it was approved, by whom and who submitted it (GET /news_sends/{id}). Everything else is POST /news_sends: the record is read from the CMS now, core is asked now who it goes to, each mailbox gets a record once, the mail goes in the bulk lane as a duyuru with each recipient's own one-click List-Unsubscribe; "Devamını oku" opens the record's canonicalUrl. The Idempotency-Key is required and kept as long as the send: the same key answers the same send again (Idempotent-Replayed: true) and queues nothing, also after the record was archived; another request with it is 422 (expected_version is a precondition, not part of the request). A record older than expected_version is read again for a few seconds, then 503 news_send.record_behind with Retry-After; a newer one is mailed as it is (source.version). 503 and 409 news_send.cancel_finishing are worth a retry with the same key; the other refusals are final (on 409 news_send.already_sent params.task_id is the send that already went to this audience). Off unless SKYNOTIFY_NEWS_SEND=on (503 news_send.not_enabled).
//	@Tags			Servisler arası
//	@Accept			json
//	@Produce		json
//	@Param			Idempotency-Key	header		string						true	"core's key for this send: 1 to 255 visible ASCII characters, the same on every retry; it names the record, its version and audience, never a person"
//	@Param			send			body		requests.SendApprovedNews	true	"The record, the audience, the mail and its approval"
//	@Success		201				{object}	handlers.NewsSendResult
//	@Header			201				{string}	Idempotent-Replayed	"true when the answer is the first answer to this Idempotency-Key"
//	@Failure		400				{object}	apperrors.Problem	"validation.error; news_send.idempotency_key_required; attachment.not_allowed; news_send.commercial_statement_required; news_send.teams_invalid; news_send.team_unknown; news_send.slug_too_long"
//	@Failure		403				{object}	apperrors.Problem	"server.forbidden: no skynotify:news:send, or not core's service account; auth.service_account_required: a person's token"
//	@Failure		409				{object}	apperrors.Problem	"news_send.not_published: archived; news_send.already_sent (params.task_id); news_send.cancel_finishing (params.task_id); news_send.private_record; news_send.template_missing; schedule.not_supported"
//	@Failure		422				{object}	apperrors.Problem	"news_send.no_recipients (params: the counts); news_send.idempotency_key_reused"
//	@Failure		503				{object}	apperrors.Problem	"news_send.not_enabled; news_send.record_behind (Retry-After); news_send.cms_unavailable; news_send.audience_unavailable: nothing was queued"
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
	if params.CommercialContentAbsent == nil || !*params.CommercialContentAbsent {
		return key, params, errNewsCommercialStatement
	}
	if (params.Audience.Type == news.AudienceTypeMembers) != (len(params.Audience.Teams) == 0) {
		return key, params, errNewsTeams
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
	audienceKey := news.AudienceKey(params.Audience.Type, params.Audience.Teams)
	result := NewsSendResult{Source: NewsSendSource{Ref: sourceRef, Slug: record.Slug, Version: record.Version, Kind: record.Kind}}

	// core is asked before the transaction: SkyNotify never waits for it
	// holding one.
	audience, err := h.audiences.Resolve(ctx, news.AudienceRequest{
		Type: params.Audience.Type, Teams: params.Audience.Teams, NewsKind: record.Kind, Visibility: record.Audience,
	})
	switch {
	case errors.Is(err, news.ErrTeamUnknown):
		return result, errNewsTeamUnknown
	case errors.Is(err, news.ErrVisibilityNotEnabled):
		return result, errNewsPrivate
	case err != nil:
		log.Error().Ctx(ctx).Err(err).Msg("news send: core did not answer the audience")
		return result, errNewsAudienceUnavailable
	}
	counts := countsOf(audience)
	recipients, category := newsRecipients(audience.People, record.Kind, &counts)

	options := h.options.mail()
	options.OwnPage = true
	variables, err := json.Marshal(news.Variables(record, params.Format, params.Subject, params.Preheader, options))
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
	tracking := operatorTracking(ctx, h.mailer, params.Tracking, template.ID, nil)
	var preferences *mailer.TrackingPreferences
	if tracking && len(recipients) > 0 {
		preferences = h.mailer.ResolveTracking(ctx, template.ID, nil, recipients)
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
			return heldBack(existing)
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		received, err := q.ListNewsSourceAddresses(ctx, sourceRef)
		if err != nil {
			return err
		}
		pending := withoutReceived(recipients, received, &counts)
		if len(pending) == 0 {
			return errNewsNoRecipients.WithParams(map[string]interface{}{"counts": counts})
		}
		taskID, err := h.mailer.Queue(q, mailer.PriorityBulk).EnqueueWithRecipients(ctx, mailer.EnqueueWithRecipientsParams{
			SentBy: key.sentBy, TemplateID: template.ID, BodyVariables: variables, Recipients: pending,
			Tracking: tracking, Preferences: preferences, Purpose: purpose, SourceRef: &sourceRef,
		})
		if err != nil {
			return err
		}
		stored, err := json.Marshal(counts)
		if err != nil {
			return err
		}
		if err := q.SetMailTaskNewsSource(ctx, database.SetMailTaskNewsSourceParams{
			ID: taskID, SourceRef: sourceRef, SourceVersion: record.Version, SourceSnapshot: snapshot,
			SourceAudience: audienceKey, SourceCounts: stored,
		}); err != nil {
			return err
		}
		rows, err := q.CountMailTaskRows(ctx, taskID)
		if err != nil {
			return err
		}
		result.CreatedMailTask = createdMailTask(taskID, tracking, purpose)
		result.Queued, result.Failed, result.Counts = int(rows.Queued), int(rows.Failed), counts
		return key.record(ctx, q, params, result)
	})
	return result, err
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

// approvedNewsSHA256 is the request as it was understood. expected_version
// is left out: a retry may name the version published since, and is the same
// send.
func approvedNewsSHA256(params requests.SendApprovedNews) (string, error) {
	params.ExpectedVersion = 0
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
	Status      SendStatus     `json:"status" enums:"failed,sending,sent,scheduled,fire_failed,cancelled"`
	CancelledAt *time.Time     `json:"cancelled_at" extensions:"x-nullable"`
	Source      NewsSendSource `json:"source"`
	// Who it was for when it was queued.
	Counts          NewsSendCounts `json:"counts"`
	RecipientCounts QueueTotals    `json:"recipient_counts"`
	Failures        FailureCounts  `json:"failures"`
	// Null for a send a person made in SkyNotify (POST /news_sends).
	Approval *NewsSendApproval `json:"approval" extensions:"x-nullable"`
}

// GetNewsSend godoc
//
//	@Summary		A News send's result
//	@Description	The send's status and numbers, the record and version it was made of, and who approved it when it was approved in core. No recipient, address or content. Any News send with skynotify:mails:read; core's service account with skynotify:news:send reads the sends it made and gets 404 for any other.
//	@Tags			Haber gönderimleri
//	@Produce		json
//	@Param			id	path		string	true	"The send's id (POST /news_sends, POST /news_sends/approved)"
//	@Success		200	{object}	handlers.NewsSendReport
//	@Failure		400	{object}	apperrors.Problem	"Bad Request"
//	@Failure		403	{object}	apperrors.Problem	"server.forbidden"
//	@Failure		404	{object}	apperrors.Problem	"Not Found: unknown, not a News send, or another caller's"
//	@ID				getNewsSend
//	@Security		keycloak
//	@Security		keycloakApp[skynotify:news:send]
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
	if caller := contentCallerOf(c); !ReadSends.allows(c) && (caller.sub == "" || caller.sub != source.SentBy) {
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
		Source: NewsSendSource{Ref: source.SourceRef, Slug: strings.TrimPrefix(source.SourceRef, "news:"),
			Version: source.SourceVersion, Kind: source.SourceRecordKind},
		RecipientCounts: items[0].RecipientCounts, Failures: failureCountsOf(classes)}
	if err := json.Unmarshal(source.SourceCounts, &report.Counts); err != nil {
		return err
	}
	if source.ApprovedIn != nil {
		report.Approval = &NewsSendApproval{ApprovedIn: *source.ApprovedIn, ApprovedBy: *source.ApprovedBy, RequestedBy: source.RequestedBy,
			SelfApproved: *source.SelfApproved, ExpectedVersion: *source.ExpectedVersion}
	}
	return c.JSON(report)
}
