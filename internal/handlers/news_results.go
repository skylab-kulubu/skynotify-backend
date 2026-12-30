package handlers

import (
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/skylab-kulubu/skynotify-backend/internal/bounce"
	"github.com/skylab-kulubu/skynotify-backend/internal/database"
	"github.com/skylab-kulubu/skynotify-backend/internal/middlewares"
	"github.com/skylab-kulubu/skynotify-backend/internal/tracking"
)

// NewsResults answers GET /v1/news_sends: what came of every send of a News
// record together, whoever made it. Counts only. A count is null when it is
// not known, never 0.
type NewsResults struct {
	// The e-mail sends that queued the record to anyone. Not a send to the inbox alone, one cancelled before any of its mail went, or a scheduled one before its time.
	Sends int64 `json:"sends"`
	// The addresses the record was queued to, each once. Not one that gave the record up so that a later send reaches it (cancelled, or failed for a while with no retry left), nor one a send skipped.
	Recipients int64 `json:"recipients"`
	// The recipients whose mail went out.
	Sent int64 `json:"sent"`
	// The recipients the mail definitely did not reach, refused by the relay or reported so later (GET /mail_tasks/report, undelivered). Null while the bounces of any of the sends are not known (GET /mail_tasks/report, delivered).
	Undelivered *int64 `json:"undelivered" extensions:"x-nullable"`
	// The recipients whose mail went out and is still tracked: who deleted their account is not in it, nor in openers and clickers. Null when no mail of the record went out tracked, when tracking was off as one went out or was deleted for everyone since, and once the first tracked mail is 90 days old: its events are deleted from then on.
	Tracked *int64 `json:"tracked" extensions:"x-nullable"`
	// The tracked recipients who likely opened the mail: an opening or a click that does not look automated. Null as tracked is.
	Openers *int64 `json:"openers" extensions:"x-nullable"`
	// The tracked recipients with at least one click that does not look automated on one of the mail's own links. Null as tracked is, and for a tracked send with links none of which has a role.
	Clickers *int64 `json:"clickers" extensions:"x-nullable"`
	// No mail of the record is waiting or being sent, and no send of it waits for its time. A paused send is not settled.
	Settled bool `json:"settled"`
	// When tracked, openers and clickers become null: 90 days after the first tracked mail went out. Null when they already are.
	TrackingOpenUntil *time.Time `json:"tracking_open_until" extensions:"x-nullable"`
}

// NewsResultsHandler serves GET /v1/news_sends.
type NewsResultsHandler struct {
	db *database.Store
	// The mailboxes the NDR reader is set to read; none while it is off.
	bounceMailboxes []string
}

// NewNewsResultsHandler reads the results from db; bounceMailboxes as
// WithBounceMailboxes.
func NewNewsResultsHandler(db *database.Store, bounceMailboxes []string) *NewsResultsHandler {
	return &NewsResultsHandler{db: db, bounceMailboxes: bounceMailboxes}
}

// ReadNewsResults is who reads a record's results: who reads the sends, and
// core's service account, whose role alone does not do for another caller.
var ReadNewsResults = append(Rule{ApprovedNewsSendRole}, ReadSends...)

// OnlyCoreUnlessReader holds a caller without ReadSends to core's service
// account: ApprovedNewsSendRole is core's.
func (h *NewsResultsHandler) OnlyCoreUnlessReader(c fiber.Ctx) error {
	if ReadSends.allows(c) {
		return c.Next()
	}
	return middlewares.RequireServiceAccountOf(CoreClientID)(c)
}

// Get godoc
//
//	@Summary		Read what came of a News record's sends together
//	@Description	One total of every send of the record: the ones core made, the ones made by hand and the extras to who was missing. A record goes to an address once, so nobody is counted twice. Counts only: no person, address, content or link. An unknown slug, or a record never sent, answers zeros. A count that is not known is null, never 0. Clicks that look automated (security scanners) are in no count here. Read by who reads the sends (skynotify:mails:read) and by core's service account (skynotify:news:send), which reads the sends of others here too.
//	@Tags			Haber gönderimleri
//	@Produce		json
//	@Param			slug	query		string	true	"The record's slug (at most 200 bytes)"
//	@Success		200		{object}	handlers.NewsResults
//	@Header			200		{string}	Cache-Control		"no-store"
//	@Failure		400		{object}	apperrors.Problem	"validation.error (params.errors: slug, required or invalid)"
//	@Failure		403		{object}	apperrors.Problem	"server.forbidden: neither role, or skynotify:news:send of a service other than core; auth.service_account_required: skynotify:news:send of a person"
//	@Failure		500		{object}	apperrors.Problem	"Internal Server Error"
//	@ID				getNewsResults
//	@Security		keycloak
//	@Router			/news_sends [get]
func (h *NewsResultsHandler) Get(c fiber.Ctx) error {
	slug := c.Query("slug")
	if slug == "" {
		return formSourceValidation("slug", "required")
	}
	sourceRef := newsSourcePrefix + slug
	if !validSourceRef(sourceRef) {
		return formSourceValidation("slug", "invalid")
	}
	row, err := h.db.GetNewsResults(c.Context(), sourceRef)
	if err != nil {
		return err
	}
	reader, err := bounce.ReadReader(c.Context(), h.db, h.bounceMailboxes)
	if err != nil {
		return err
	}
	c.Set(fiber.HeaderCacheControl, "no-store")
	return c.JSON(newsResults(row, reader, time.Now()))
}

// newsResults is row as it is known at now: the bounces as reader has them,
// the tracked counts while every tracked mail's events are still kept.
func newsResults(row database.GetNewsResultsRow, reader bounce.Reader, now time.Time) NewsResults {
	results := NewsResults{
		Sends:       row.Sends,
		Recipients:  row.Recipients,
		Sent:        row.Sent,
		Undelivered: knownCount(row.Recipients == 0 || reader.Known(row.FirstSentAt, row.LastSentAt, now), row.Undelivered),
		Settled:     !row.Waiting,
	}
	until := row.FirstTrackedAt.Add(tracking.EventRetention).UTC()
	known := row.TrackedMails > 0 && !row.TrackingClosed && until.After(now)
	if known {
		results.TrackingOpenUntil = &until
	}
	results.Tracked = knownCount(known, row.Tracked)
	results.Openers = knownCount(known, row.Openers)
	results.Clickers = knownCount(known && row.ClicksKnown, row.Clickers)
	return results
}
