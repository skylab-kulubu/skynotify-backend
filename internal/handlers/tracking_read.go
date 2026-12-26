package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/skylab-kulubu/skynotify-backend/internal/apperrors"
	"github.com/skylab-kulubu/skynotify-backend/internal/database"
	"github.com/skylab-kulubu/skynotify-backend/internal/middlewares"
	"github.com/skylab-kulubu/skynotify-backend/internal/tracking"
	"github.com/skylab-kulubu/skynotify-backend/pkg/validator"
)

const trackingReadBudget = 2 * time.Second

// TrackingSummary has no identities or target URLs. 90 days after the last
// mail went out (tracking.EventRetention) report is the retained aggregate,
// or null when there is none (a send of fewer than 10 tracked recipients a
// year after it was created). Withheld is kept for older clients and is
// always false: no send's counts are withheld from a reader of the send.
// RecipientsReadable says whether the caller may read the
// send's people (GET /mail_tasks/{id}/tracking/recipients), so a screen asks
// for them only then.
type TrackingSummary struct {
	TrackingAvailable bool `json:"tracking_available"`
	TrackingRequested bool `json:"tracking_requested"`
	// Why the send is never tracked, whatever SkyNotify's tracking settings: erase_after_send, it keeps no record of its recipient (a mail about an account's deletion, or a test mail). Null for every other send, tracked or not.
	TrackingSkipReason *string            `json:"tracking_skip_reason" enums:"erase_after_send" extensions:"x-nullable"`
	Retained           bool               `json:"retained"`
	Withheld           bool               `json:"withheld"`
	RecipientsReadable bool               `json:"recipients_readable"`
	Report             *TrackingAggregate `json:"report"`
}

type TrackingRecipientPage struct {
	TrackingAvailable bool                `json:"tracking_available"`
	Page              int                 `json:"page"`
	PageSize          int                 `json:"page_size"`
	Total             int                 `json:"total"`
	Items             []TrackingRecipient `json:"items"`
}

// TrackingAggregate is the public summary, without recipient identity.
type TrackingAggregate struct {
	TrackedRecipients       int            `json:"tracked_recipients"`
	UntrackedByReason       map[string]int `json:"untracked_by_reason"`
	UniqueOpens             int            `json:"unique_opens"`
	UniqueLikelyHumanOpens  int            `json:"unique_likely_human_opens"`
	AutomatedOnlyRecipients *int           `json:"automated_only_recipients,omitempty"`
	// Recipients who clicked one of the mail's own links (role content): a link the theme adds is no button. Null for a send with links none of which has a role (one from before links were named, or whose theme's links could not be told apart).
	UniqueClickers *int `json:"unique_clickers"`
	// Every link of the send, with its role: show only content links.
	ClicksByLink []TrackingLinkCounts `json:"clicks_by_link"`
	Series       *[]TrackingPoint     `json:"series,omitempty"`
	RolledUpAt   *time.Time           `json:"rolled_up_at,omitempty"`
}
type TrackingLinkCounts struct {
	ID             int64 `json:"id"`
	Position       int   `json:"position"`
	Clicks         int   `json:"clicks"`
	UniqueClickers int   `json:"unique_clickers"`
	TrackingLinkTarget
	TrackingLinkName
}

// TrackingLinkName is what a tracked link is called and whose it is: each <a> of a mail is a link of its
// own, two buttons to one address two links.
type TrackingLinkName struct {
	// The link's text in the mail, blanks collapsed (at most 200 characters), or its image's alt text; null when label_source is none or personal, for a send from before links were named, and once the link was emptied (with url).
	Label *string `json:"label"`
	// Where label comes from: text, alt, none (an image without alt text) or personal (the text differed between recipients, not kept: show the target instead); null for a send from before links were named.
	LabelSource *string `json:"label_source" enums:"text,alt,none,personal"`
	// content: a link of the mail itself (a button, a link in its text); system: a link the theme adds and marks so. Null for a send from before links were named, or one whose mail carries the theme without its frame mark (its links cannot be told from the theme's): show neither. Kept when url and label are emptied.
	Role *string `json:"role" enums:"content,system"`
}

// TrackingLinkTarget is where a tracked link goes. url is the full target as sent, one-time links and codes
// included: nothing in it is masked (whoever holds
// skynotify:mails:read sees each mail in full). url is null once the link was
// emptied: url_cleared_reason expired (a year on) or erased (the send masked
// or sensitive since, or Account erasure).
type TrackingLinkTarget struct {
	URL              *string `json:"url"`
	URLClearedReason *string `json:"url_cleared_reason,omitempty"`
}
type TrackingPoint struct {
	At               time.Time `json:"at"`
	Interval         string    `json:"interval"`
	LikelyHumanOpens int       `json:"likely_human_opens"`
	AutomatedOpens   int       `json:"automated_opens"`
	// Clicks on the mail's own links (role content); null as unique_clickers is.
	LikelyHumanClicks *int `json:"likely_human_clicks"`
	AutomatedClicks   *int `json:"automated_clicks"`
}
type TrackingRecipient struct {
	ID                     uuid.UUID  `json:"id"`
	RecipientSub           *uuid.UUID `json:"recipient_sub"`
	RecipientEmail         string     `json:"recipient_email"`
	RecipientFullName      string     `json:"recipient_full_name"`
	Tracked                bool       `json:"tracked"`
	TrackingSkipReason     *string    `json:"tracking_skip_reason"`
	FirstOpenAt            *time.Time `json:"first_open_at"`
	FirstLikelyHumanOpenAt *time.Time `json:"first_likely_human_open_at"`
	LikelyHumanOpenSource  *string    `json:"likely_human_open_source"`
	OpenCount              int        `json:"open_count"`
	// The last click on one of the mail's own links (role content).
	LastClickedAt *time.Time `json:"last_clicked_at"`
	AutomatedOnly bool       `json:"automated_only"`
	SourceClasses []string   `json:"source_classes"`
	// Every link clicked, with its role: show only content links.
	ClickedLinks []TrackingRecipientLink `json:"clicked_links"`
}
type TrackingRecipientLink struct {
	LinkID        int64     `json:"link_id"`
	Position      int       `json:"position"`
	Clicks        int       `json:"clicks"`
	LastClickedAt time.Time `json:"last_clicked_at"`
	TrackingLinkTarget
	TrackingLinkName
}

// trackingLink is one of a send's links as the reports show it.
type trackingLink struct {
	position int
	target   TrackingLinkTarget
	name     TrackingLinkName
}

// trackingLinks are a send's links by id, their targets and names as the
// reports show them (TrackingLinkTarget, TrackingLinkName).
type trackingLinks map[int64]trackingLink

func readTrackingLinks(ctx context.Context, db *database.Store, task uuid.UUID) (trackingLinks, error) {
	rows, err := db.ListTrackingLinks(ctx, task)
	if err != nil {
		return nil, err
	}
	links := make(trackingLinks, len(rows))
	for _, row := range rows {
		target := TrackingLinkTarget{URLClearedReason: row.UrlClearedReason}
		if row.Url != nil {
			url := *row.Url
			target.URL = &url
		}
		links[row.ID] = trackingLink{position: int(row.Position), target: target,
			name: TrackingLinkName{Label: row.Label, LabelSource: row.LabelSource, Role: row.Role}}
	}
	return links, nil
}

// GetTracking godoc
//
//	@Summary		Tracking counts, per-link counts and hour/day series
//	@Description	Requires skynotify:mails:read. No identities or link tokens. Each link of clicks_by_link has its full target, url: as sent, one-time links and codes included (nothing masked); null once the link was emptied (url_cleared_reason expired or erased). After 90 days only retained totals, or null: for good with at least 10 tracked recipients, until a year after the send with fewer. tracking_available follows the current flag. Every send's counts are shown to anyone with skynotify:mails:read, mail the system sends included, whatever its number of tracked recipients; withheld is kept for older clients and is always false. recipients_readable says whether the caller may read the send's people (GET /mail_tasks/{id}/tracking/recipients): with skynotify:mails:read always.
//	@Tags			Mail gönderimleri
//	@Produce		json
//	@Param			id	path		string	true	"Mail task ID"
//	@Success		200	{object}	handlers.TrackingSummary
//	@Failure		400	{object}	apperrors.Problem	"request.malformed: the id is not a UUID"
//	@Failure		403	{object}	apperrors.Problem
//	@Failure		404	{object}	apperrors.Problem
//	@ID				getMailTaskTracking
//	@Security		keycloak
//	@Router			/mail_tasks/{id}/tracking [get]
func (h *mailHandlerImpl) GetTracking(c fiber.Ctx) error {
	c.Set(fiber.HeaderCacheControl, "no-store")
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return fiber.ErrBadRequest
	}
	ctx, cancel := context.WithTimeout(c.Context(), trackingReadBudget)
	defer cancel()
	task, err := h.db.TrackingTaskAccess(ctx, id)
	if err != nil {
		return err
	}
	aggregate, retained, err := trackingReportOf(ctx, h.db, task, h.now())
	if err != nil {
		return err
	}
	if aggregate != nil && len(aggregate.ClicksByLink) > 0 {
		links, err := readTrackingLinks(ctx, h.db, task.ID)
		if err != nil {
			return err
		}
		for i := range aggregate.ClicksByLink {
			link := links[aggregate.ClicksByLink[i].ID]
			aggregate.ClicksByLink[i].TrackingLinkTarget = link.target
			aggregate.ClicksByLink[i].TrackingLinkName = link.name
		}
	}
	return c.JSON(TrackingSummary{TrackingAvailable: h.mailer.TrackingAvailable(), TrackingRequested: task.TrackingRequested, TrackingSkipReason: trackingSkipReason(task.EraseAfterSend), Retained: retained, RecipientsReadable: mayReadTrackingPeople(c, task), Report: aggregate})
}

// trackingReportOf is a send's counts as GET /mail_tasks/{id}/tracking reads
// them, before the rule of who may read them: 90 days after its last mail went
// out (or once tracking closed) the retained totals, nil when none were kept
// (retained true); before, the live report.
func trackingReportOf(ctx context.Context, db *database.Store, task database.TrackingTaskAccessRow, now time.Time) (*TrackingAggregate, bool, error) {
	retained := task.TrackingClosedAt != nil || !task.SentAt.Add(tracking.EventRetention).After(now)
	var report []byte
	var err error
	if retained {
		report, err = db.GetRetainedTrackingReport(ctx, task.ID)
		if errors.Is(err, pgx.ErrNoRows) {
			err = nil
		}
	} else {
		report, err = db.GetTrackingReport(ctx, database.GetTrackingReportParams{TaskID: task.ID, SentAt: task.StartedAt})
	}
	if err != nil || len(report) == 0 {
		return nil, retained, err
	}
	aggregate := &TrackingAggregate{}
	if err := json.Unmarshal(report, aggregate); err != nil {
		return nil, retained, err
	}
	return aggregate, retained, nil
}

// mayReadTrackingPeople is who reads a send's people (trackingPeopleReadable).
func mayReadTrackingPeople(c fiber.Ctx, task database.TrackingTaskAccessRow) bool {
	return trackingPeopleReadable(contentCallerOf(c), middlewares.IsServiceAccount(c), task)
}

// trackingPeopleReadable is the rule (ADR-0074 addendum 2026-11-24): skynotify:mails:read reads any send's people,
// mail the system sends included. A send's own sender without it (a Mail
// onayı requester, a Forms respondents' sender) reads the people of that send
// alone: its counts, queue and content still take the role. The route is
// under /v1, so a Team mail Leader without skynotify:access does not reach
// it. A service is no sender here: the mail it sends
// (SKYNOTIFY_TRACKING_SYSTEM) is read with the role only. Nor is the person a
// system mail names as its sender (a Mail onayı notice's requester or
// decider): mail the system sends has no person sending it, and is read with
// the role.
func trackingPeopleReadable(caller contentCaller, service bool, task database.TrackingTaskAccessRow) bool {
	if caller.has(MailsReadRole) {
		return true
	}
	return caller.sub != "" && caller.sub == task.SentBy && !service && !task.SystemMail
}

var errTrackingExpired = apperrors.New("mail.tracking_expired", "Kişi bazında takip kaydı 90 gün sonra silindi.", fiber.StatusGone)

// trackingPeopleExpired is whether nobody's openings and clicks of the send are kept any more.
func (h *mailHandlerImpl) trackingPeopleExpired(task database.TrackingTaskAccessRow) bool {
	return task.TrackingClosedAt != nil || !task.SentAt.Add(tracking.EventRetention).After(h.now())
}

// parseTrackingFilter is which of a send's recipients are asked for by their openings and clicks; "" for all.
func parseTrackingFilter(raw string) (string, error) {
	switch raw {
	case "", "opened", "not_opened", "clicked", "automated_only":
		return raw, nil
	}
	return "", apperrors.ErrValidation.WithParams(map[string]interface{}{
		"errors": []validator.FieldError{{Field: "filter", Code: "invalid"}},
	})
}

// GetTrackingRecipients godoc
//
//	@Summary		Recipient opening and click observations
//	@Description	Requires skynotify:mails:read, or being the send's own sender (sent_by equals token sub, a person's token: a service's token reads the mail it sent only with the role). Mail the system sends (account and transaction mail in the system lane, SkyNotify's own Mail onayı notices included, though sent_by names the person who acted) is read with the role only. Lists every recipient of the send, tracked or not (tracked, tracking_skip_reason). First likely human opening falls back to a non-automated click, marked click_inferred. Returns 410 90 days after the last mail went out, even if retention has not run. Does not return tracking tokens. Each clicked link has its position and full target url, as sent (nothing masked).
//	@Tags			Mail gönderimleri
//	@Produce		json
//	@Param			id			path		string	true	"Mail task ID"
//	@Param			filter		query		string	false	"opened, not_opened (tracked and not opened), clicked, automated_only"
//	@Param			page		query		int		false	"Page (1–1000000)"
//	@Param			page_size	query		int		false	"Rows per page (1–100, default 25)"
//	@Success		200			{object}	handlers.TrackingRecipientPage
//	@Failure		400			{object}	apperrors.Problem	"request.malformed: the id is not a UUID; validation.error: filter, page or page_size"
//	@Failure		403			{object}	apperrors.Problem
//	@Failure		404			{object}	apperrors.Problem
//	@Failure		410			{object}	apperrors.Problem
//	@ID				listMailTaskTrackingRecipients
//	@Security		keycloak
//	@Router			/mail_tasks/{id}/tracking/recipients [get]
func (h *mailHandlerImpl) GetTrackingRecipients(c fiber.Ctx) error {
	c.Set(fiber.HeaderCacheControl, "no-store")
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return fiber.ErrBadRequest
	}
	ctx, cancel := context.WithTimeout(c.Context(), trackingReadBudget)
	defer cancel()
	task, err := h.db.TrackingTaskAccess(ctx, id)
	if err != nil {
		return err
	}
	if !mayReadTrackingPeople(c, task) {
		return apperrors.ErrForbidden
	}
	if h.trackingPeopleExpired(task) {
		return errTrackingExpired
	}
	filter, err := parseTrackingFilter(c.Query("filter"))
	if err != nil {
		return err
	}
	page, err := boundedQueryInt(c, "page", 1, 1000000)
	if err != nil {
		return err
	}
	size, err := boundedQueryInt(c, "page_size", 25, 100)
	if err != nil {
		return err
	}
	raw, err := h.db.ListTrackingRecipients(ctx, database.ListTrackingRecipientsParams{TaskID: id, Filter: filter, PageLimit: int32(size), PageOffset: int32((page - 1) * size)})
	if err != nil {
		return err
	}
	result := TrackingRecipientPage{TrackingAvailable: h.mailer.TrackingAvailable(), Page: page, PageSize: size}
	if err := json.Unmarshal(raw, &result); err != nil {
		return err
	}
	links, err := readTrackingLinks(ctx, h.db, id)
	if err != nil {
		return err
	}
	for i := range result.Items {
		for j := range result.Items[i].ClickedLinks {
			link := links[result.Items[i].ClickedLinks[j].LinkID]
			result.Items[i].ClickedLinks[j].Position = link.position
			result.Items[i].ClickedLinks[j].TrackingLinkTarget = link.target
			result.Items[i].ClickedLinks[j].TrackingLinkName = link.name
		}
	}
	return c.JSON(result)
}
