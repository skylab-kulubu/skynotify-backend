package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/rs/zerolog/log"
	"github.com/skylab-kulubu/skynotify-backend/internal/apperrors"
	"github.com/skylab-kulubu/skynotify-backend/internal/consent"
	"github.com/skylab-kulubu/skynotify-backend/internal/database"
	"github.com/skylab-kulubu/skynotify-backend/internal/mailer"
	"github.com/skylab-kulubu/skynotify-backend/internal/middlewares"
	"github.com/skylab-kulubu/skynotify-backend/internal/news"
	"github.com/skylab-kulubu/skynotify-backend/internal/requests"
	"github.com/skylab-kulubu/skynotify-backend/internal/unsubscribe"
)

// MailsSendRole sends mail without Mail onayı. A person holding it with
// skynotify:mails:write is a direct sender (DirectSender).
const MailsSendRole = "skynotify:mails:send"

// DirectSender says the caller mails a News record to an audience directly
// and controls (pauses, resumes, cancels, retries) every send: a person who
// holds both skynotify:mails:write and skynotify:mails:send. Keycloak maps the
// two together to ADMIN and YK only (e-skylab-keycloak
// config/reconcile-account-center.sh SKYNOTIFY_PRIVILEGED_ROLE_DEFINITIONS;
// e-skylab ADR-0067: YK sends directly). skynotify:announcements:send, which
// this used to read, left Keycloak's seed (YK sends
// directly with mails:write and mails:send) and the reset window removes it.
// A service account never is one: core, the Keycloak mailer and Forms hold
// mails:send for their single mails, and must not mail everyone or control
// someone else's send.
func DirectSender(c fiber.Ctx) bool {
	caller := contentCallerOf(c)
	return caller.sub != "" && caller.has("skynotify:mails:write") && caller.has(MailsSendRole) && !middlewares.IsServiceAccount(c)
}

// NewsSendEnv turns POST /v1/news_sends on: off (the default, also when
// unset) or on. On needs SKYNOTIFY_NEWS_CMS_URL and CORE_URL.
const NewsSendEnv = "SKYNOTIFY_NEWS_SEND"

// NewsReadMoreEnv says where the mail's "Devamını oku" opens: home (the
// default: the site's home page, until the site has its News pages, bilet
// 11) or pages (/haberler/<slug>, /duyurular/<slug>).
const NewsReadMoreEnv = "SKYNOTIFY_NEWS_READ_MORE"

// maxNewsSlug is the longest slug a send keeps (mail_tasks.source_ref is
// news:<slug> of at most 200; requests.SendNews asks the same).
const maxNewsSlug = 200

// Why a person core answered is not queued, beside core's own skips.
const skipNoUnsubscribeURL = "no_unsubscribe_url"

var (
	errNewsSendOff = apperrors.New("news_send.not_enabled",
		"Sending a News record is off on this Notify (SKYNOTIFY_NEWS_SEND).", fiber.StatusServiceUnavailable)
	errNewsCommercialStatement = apperrors.New("news_send.commercial_statement_required",
		"A News send needs commercial_content_absent true: the mail's main purpose is not promotion (a short thanks to a sponsor or its logo is allowed).", fiber.StatusBadRequest)
	errNewsTeams = apperrors.New("news_send.teams_invalid",
		"audience teams names 1 to 32 teams; the other audiences name none.", fiber.StatusBadRequest)
	errNewsNotFound = apperrors.New("news_send.not_found",
		"There is no published News record of this slug: it is unknown or archived.", fiber.StatusNotFound)
	errNewsCMSUnavailable = apperrors.New("news_send.cms_unavailable",
		"The CMS did not answer the record. Nothing was queued; retry.", fiber.StatusServiceUnavailable)
	errNewsPrivate = apperrors.New("news_send.private_record",
		"The record is not public. Only public records are mailed yet (ADR 0067, Faz 1).", fiber.StatusConflict)
	errNewsTemplateMissing = apperrors.New("news_send.template_missing",
		"The club.news template is not in use: the Template seed has not written it.", fiber.StatusConflict)
	errNewsAlreadySent = apperrors.New("news_send.already_sent",
		"This record was already sent to this audience: params.task_id is that send.", fiber.StatusConflict)
	errNewsAlreadyScheduled = apperrors.New("news_send.already_scheduled",
		"This record is already scheduled to this audience: params.task_id is that send. Edit or cancel it.", fiber.StatusConflict)
	errNewsCancelFinishing = apperrors.New("news_send.cancel_finishing",
		"The cancelled send of this record to this audience (params.task_id) is still finishing the mails it had begun. Retry in a few minutes: then it goes only to who did not get it.", fiber.StatusConflict)
	errNewsTeamUnknown = apperrors.New("news_send.team_unknown",
		"A named team is no team (core: an area, a leaders' or Privileged group, or an unknown one).", fiber.StatusBadRequest)
	errNewsAudienceUnavailable = apperrors.New("news_send.audience_unavailable",
		"core did not answer who the record goes to. Nothing was queued; retry.", fiber.StatusServiceUnavailable)
	errNewsSlugTooLong = apperrors.New("news_send.slug_too_long",
		"The record's slug is longer than 200 characters: Notify keeps a News send's source as news:<slug> of at most 200.", fiber.StatusBadRequest)
	errNewsNoRecipients = apperrors.New("news_send.no_recipients",
		"Nobody is left to send the record to: params says who was left out and why.", fiber.StatusUnprocessableEntity)
)

// NewsSources reads a published News record (news.CMS).
type NewsSources interface {
	Get(ctx context.Context, slug string) (news.Record, error)
}

// newsOwnersTimeout bounds all the questions of one News send about whose the
// addresses of earlier mail are now.
const newsOwnersTimeout = 30 * time.Second

// NewsAudiences asks core who a record goes to (news.Core).
type NewsAudiences interface {
	Resolve(ctx context.Context, asked news.AudienceRequest) (news.Audience, error)
	// Count is core's numbers only (countOnly): no address is read.
	Count(ctx context.Context, asked news.AudienceRequest) (news.Audience, error)
}

// AddressOwners says whose addresses are now, as core has them
// (consent.Client).
type AddressOwners interface {
	Resolve(ctx context.Context, category string, recipients []consent.Recipient) ([]consent.Result, error)
}

// NewsSendOptions configure NewsSendHandler.
type NewsSendOptions struct {
	// Enabled is SKYNOTIFY_NEWS_SEND=on.
	Enabled bool
	// ReadMore is SKYNOTIFY_NEWS_READ_MORE: news.ReadMoreHome or ReadMorePages.
	ReadMore string
	// ImageHosts are SKYNOTIFY_NEWS_IMAGE_HOSTS: the hosts a record's cover
	// may come from; a cover from anywhere else is left out.
	ImageHosts []string
	// Inbox is MANUAL_INBOX_CHANNEL=on: a send may name the inbox channel.
	Inbox bool
	// Schedule is SKYNOTIFY_NEWS_APPROVAL_SCHEDULE=on: a send may be scheduled.
	Schedule bool
	// InboxMetrics counts the inbox items the sends write; nil counts none.
	InboxMetrics *InboxMetrics
	// RecordWaits are the waits before a record older than an approved send
	// expects is read again (POST /v1/news_sends/approved).
	RecordWaits []time.Duration
	// AddressLink is SkyNotify's own unsubscribe link of an address
	// (unsubscribe.Config.Link): the way out of a mail to a member who has no
	// account. Without it, or without its link, none of them is mailed.
	AddressLink func(address string) (string, bool)
	// Owners says whose the addresses of earlier mail to members without an
	// account, and those closed to the announcements, are now.
	Owners AddressOwners
}

func (o NewsSendOptions) mail() news.MailOptions {
	return news.MailOptions{ReadMore: o.ReadMore, ImageHosts: o.ImageHosts}
}

type NewsSendHandler interface {
	Send(c fiber.Ctx) error
	Schedule(c fiber.Ctx) error
	Availability(c fiber.Ctx) error
	Preview(c fiber.Ctx) error
	Test(c fiber.Ctx) error
	Count(c fiber.Ctx) error
	SendApproved(c fiber.Ctx) error
	ResendMissing(c fiber.Ctx) error
	NewsSchedules
}

type newsSendHandlerImpl struct {
	db        *database.Store
	mailer    mailer.Transactional
	sources   NewsSources
	audiences NewsAudiences
	options   NewsSendOptions
}

func NewNewsSendHandler(db *database.Store, m mailer.Transactional, sources NewsSources, audiences NewsAudiences, options NewsSendOptions) NewsSendHandler {
	return &newsSendHandlerImpl{db: db, mailer: m, sources: sources, audiences: audiences, options: options}
}

// NewsSendSkipped are who of the audience got no row, by why: core's skips
// (core docs/news-audience.md, "Filters"), and no_unsubscribe_url, a person
// core answered without a link (never mailed without one).
type NewsSendSkipped struct {
	NotMember        int `json:"not_member"`
	NotVisible       int `json:"not_visible"`
	Disabled         int `json:"disabled"`
	NoEmail          int `json:"no_email"`
	Unverified       int `json:"unverified"`
	OptedOut         int `json:"opted_out"`
	DuplicateEmail   int `json:"duplicate_email"`
	NoUnsubscribeURL int `json:"no_unsubscribe_url"`
	// Members of the year without an account whom core left out, on year_members alone: 0 with a core that answers counts.without_account.
	NoAccount int `json:"no_account"`
}

// NewsSendCounts are a News send's numbers, as mail_tasks.source_counts keeps
// them.
type NewsSendCounts struct {
	// core's: the audience's members (with an account) and followers.
	Members   int `json:"members"`
	Followers int `json:"followers"`
	// Members of the current membership year who have no account yet, not among members: they get the mail at the address they gave, and no inbox item. 0 for teams.
	WithoutAccount int `json:"without_account"`
	// members, followers and without_account together.
	Total int `json:"total"`
	// Recipients left out because a row of this record already went to their mailbox, or to them at an address they have since changed (from an earlier send of it).
	AlreadyReceived int             `json:"already_received"`
	Skipped         NewsSendSkipped `json:"skipped"`
	// On year_members, the year whose members they are; absent on any other.
	Year *NewsSendYear `json:"year,omitempty"`
	// On an extra send (POST /news_sends/{id}/resend-missing), the send it completes; absent on any other.
	ResendOf *uuid.UUID `json:"resend_of,omitempty"`
}

// NewsSendSource is the record a send was made of.
type NewsSendSource struct {
	// news:<slug>, the record's canonical slug.
	Ref     string `json:"ref" example:"news:bahar-donemi-kayitlari"`
	Slug    string `json:"slug"`
	Version int    `json:"version"`
	Kind    string `json:"kind" enums:"haber,duyuru"`
}

// NewsSendResult answers POST /v1/news_sends.
type NewsSendResult struct {
	CreatedMailTask
	Source NewsSendSource `json:"source"`
	// The format the mail went in, on POST /news_sends/approved only: full, whatever was asked, while SKYNOTIFY_NEWS_READ_MORE is home.
	Format string `json:"format,omitempty" enums:"full,summary"`
	// Rows queued to go, and rows written failed at queueing (a suppressed or unsubscribed address, a mail that did not render).
	Queued int            `json:"queued"`
	Failed int            `json:"failed"`
	Counts NewsSendCounts `json:"counts"`
	// The send's inbox items: how many it wrote, and who of its people got none, by why. Left out without the inbox channel.
	InboxCounts *mailer.InboxCounts `json:"inbox_counts,omitempty"`
}

// Send godoc
//
//	@Summary		Mail a published News record to an audience
//	@Description	Reads the record of slug from the CMS (inscribed, anonymously: only public records in Faz 1), asks core who it goes to (members: everyone registered, and the current membership year's members who have no account yet; year_members: who paid the fee of the membership year season_id names, with an account or without; or some teams with their sub-teams and followers; core leaves out who turned the category off, a disabled, unverified or address-less account, and answers why each gets it and each account's own unsubscribe link; who has no account gets the mail at the address they gave, with SkyNotify's link), and queues the club.news template to each in the bulk lane, as a duyuru of core's category with List-Unsubscribe from that link. The send keeps the record as it was (source.version; a later edit changes the web, never the mail). A record's mail goes to a mailbox once: an address a row of this record already went to (an earlier send to another audience) is left out and counted already_received, and so is an account opened since at such an address; the same record to the same audience again is 409 news_send.already_sent with that send's id. The year is the one POST /news_sends/count answered (counts.year): once it is not the current one nothing is sent, never to another year's members or to everyone. A cancelled send holds nothing back: its recipients who never got the mail get it when the record is sent again (409 news_send.cancel_finishing while its rows being sent finish). Only a direct sender sends: a person with both skynotify:mails:write and skynotify:mails:send (ADMIN, YK; a service account never); Mail onayı for the others comes with a later version. Off unless SKYNOTIFY_NEWS_SEND=on (503 news_send.not_enabled). With inbox among the channels each person core names with an account also gets one inbox item (type news.sent), or only that: the title, summary and link are the record's unless inbox says otherwise. A person gets one item of a record, whichever send wrote it.
//	@Tags			Haber gönderimleri
//	@Accept			json
//	@Produce		json
//	@Param			send	body		requests.SendNews	true	"The record, the audience and the mail"
//	@Success		201		{object}	handlers.NewsSendResult
//	@Failure		400		{object}	apperrors.Problem	"validation.error; attachment.not_allowed: a News send takes no attachments; news_send.commercial_statement_required; news_send.teams_invalid; news_send.team_unknown; news_send.year_invalid; news_send.slug_too_long; while MANUAL_INBOX_CHANNEL is off send.inbox_not_enabled, while it is on send.channels_invalid, send.inbox_unused, send.inbox_invalid (params.part, params.reason)"
//	@Failure		403		{object}	apperrors.Problem	"server.forbidden: not a person with skynotify:mails:write and skynotify:mails:send"
//	@Failure		404		{object}	apperrors.Problem	"news_send.not_found: unknown or archived"
//	@Failure		409		{object}	apperrors.Problem	"news_send.already_sent (params.task_id); news_send.already_scheduled (params.task_id); news_send.cancel_finishing (params.task_id); news_send.private_record; news_send.template_missing; news_send.year_not_set; news_send.year_changed"
//	@Failure		422		{object}	apperrors.Problem	"news_send.no_recipients (params: the counts); schedule.wrong_endpoint: the body names scheduled_at, and nothing was sent (params.endpoint: POST /news_sends/scheduled)"
//	@Failure		503		{object}	apperrors.Problem	"news_send.not_enabled; news_send.cms_unavailable; news_send.audience_unavailable: nothing was queued"
//	@ID				sendNews
//	@Security		keycloak
//	@Router			/news_sends [post]
func (h *newsSendHandlerImpl) Send(c fiber.Ctx) error {
	// Before anything else, as the route's role check was.
	if !DirectSender(c) {
		return apperrors.ErrForbidden
	}
	if !h.options.Enabled {
		return errNewsSendOff
	}
	var params requests.SendNews
	if err := c.Bind().Body(&params); err != nil {
		return err
	}
	if err := sendsAtOnce(params.ScheduledAt, scheduleNewsEndpoint); err != nil {
		return err
	}
	send, err := h.prepare(c, params)
	if err != nil {
		return err
	}
	ctx, counts := c.Context(), send.counts
	if send.tracking && len(send.recipients) > 0 {
		send.preferences = h.mailer.ResolveTracking(ctx, mailer.Addressed(send.recipients))
	}

	result := NewsSendResult{Source: send.source()}
	err = h.db.InTx(ctx, func(q *database.Queries) error {
		if err := q.LockNewsSource(ctx, send.sourceRef); err != nil {
			return err
		}
		if err := freeAudience(ctx, q, send.newsQueueing); err != nil {
			return err
		}
		return h.queueMissing(ctx, q, send.newsQueueing, &counts, &result)
	})
	if err != nil {
		return err
	}
	result.Counts = counts
	if result.Queued > 0 {
		h.mailer.Wake()
	}
	h.wroteInbox(result)
	logNewsSend(c.Context(), result, params.Audience.Type)
	return c.Status(fiber.StatusCreated).JSON(result)
}

// preparedNews is a News send checked and ready to queue or to schedule.
type preparedNews struct {
	newsQueueing
	record news.Record
	counts NewsSendCounts
}

func (p preparedNews) source() NewsSendSource {
	return NewsSendSource{Ref: p.sourceRef, Slug: p.record.Slug, Version: p.record.Version, Kind: p.record.Kind}
}

// prepare checks a News send, reads its record and asks core who it goes to,
// before any transaction: SkyNotify never waits for core holding one.
func (h *newsSendHandlerImpl) prepare(c fiber.Ctx, params requests.SendNews) (preparedNews, error) {
	if params.HasAttachments() {
		return preparedNews{}, errAttachmentsNotAllowed
	}
	if params.CommercialContentAbsent == nil || !*params.CommercialContentAbsent {
		return preparedNews{}, errNewsCommercialStatement
	}
	asked, err := newsAudience(params.Audience, true)
	if err != nil {
		return preparedNews{}, err
	}
	sentBy, ok := c.Locals("user_id").(string)
	if !ok || sentBy == "" {
		return preparedNews{}, apperrors.ErrForbidden
	}
	ctx := c.Context()

	record, template, err := h.load(ctx, params.Slug)
	if err != nil {
		return preparedNews{}, err
	}
	inbox, err := newsInbox(h.options.Inbox, params.SendChannels, record, h.options.ReadMore)
	if err != nil {
		return preparedNews{}, err
	}
	send := preparedNews{record: record, newsQueueing: newsQueueing{
		sentBy: sentBy, templateID: template.ID, inbox: inbox,
		sourceRef: newsSourcePrefix + record.Slug, version: record.Version, audienceKey: news.AudienceKey(asked),
		tracking: (inbox == nil || !inbox.Only) && operatorTracking(h.mailer, params.Tracking),
	}}
	if err := freeAudience(ctx, h.db.Queries, send.newsQueueing); err != nil {
		return preparedNews{}, err
	}
	asked.NewsKind, asked.Visibility = record.Kind, record.Audience
	audience, joined, err := h.resolve(ctx, asked, send.sourceRef)
	if err != nil {
		return preparedNews{}, err
	}
	send.counts, send.joined = countsOf(audience), joined
	var category string
	send.recipients, category = h.newsRecipients(audience.People, record.Kind, inbox != nil, &send.counts)
	if h.mailer.PurposeAvailable() {
		duyuru, statement := mailer.PurposeDuyuru, true
		send.purpose = mailer.SendPurpose{Purpose: &duyuru, Category: &category, CommercialContentAbsent: &statement}
	}
	if send.variables, err = json.Marshal(news.Variables(record, params.Format, params.Subject, params.Preheader, h.options.mail())); err != nil {
		return preparedNews{}, err
	}
	send.snapshot, err = json.Marshal(record)
	return send, err
}

// freeAudience refuses a send of a record to an audience another holds.
func freeAudience(ctx context.Context, q *database.Queries, send newsQueueing) error {
	existing, err := q.GetNewsSendByAudience(ctx, database.GetNewsSendByAudienceParams{SourceRef: send.sourceRef, SourceAudience: send.audienceKey})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return heldBack(existing)
}

// wroteInbox counts the send's inbox items, once its transaction committed.
func (h *newsSendHandlerImpl) wroteInbox(result NewsSendResult) {
	if result.InboxCounts != nil {
		h.options.InboxMetrics.WroteSend(result.InboxCounts.Written)
	}
}

// resolve asks core who the record of sourceRef goes to, less who turned
// News mail off while they had no account and did not turn this category on
// themselves since; and whose accounts the addresses it
// went to without one are now.
func (h *newsSendHandlerImpl) resolve(ctx context.Context, asked news.AudienceRequest, sourceRef string) (news.Audience, joinedSince, error) {
	audience, err := h.audiences.Resolve(ctx, asked)
	if err != nil {
		return news.Audience{}, joinedSince{}, newsAudienceError(ctx, err)
	}
	joined, off, err := h.sinceJoined(ctx, sourceRef, asked.NewsKind)
	if err != nil {
		return news.Audience{}, joinedSince{}, err
	}
	all := len(audience.People)
	audience.People = slices.DeleteFunc(audience.People, func(p news.Person) bool { return off.Closed(p.UserID, p.TurnedOnAt) })
	audience.Skipped.OptedOut += all - len(audience.People)
	return audience, joined, nil
}

// joinedSince are the accounts opened since the record went to their address:
// subs[i] is addresses[i]'s. Whether that row counts as received is read in the
// transaction that queues, by the rule of every other row (missingNews).
type joinedSince struct {
	addresses []string
	subs      []uuid.UUID
}

// sinceJoined asks core whose two kinds of address are now: those a row of the
// record of sourceRef went to while they were nobody's (joined are the accounts
// opened at them since), and those closed to the announcements (off is who closed
// them, unsubscribe.PeopleWhoClosed). The account's own address may be another
// one, so neither shows at it. Asked before the transaction, as the audience is,
// consent.ResolveBatch addresses a call, all within newsOwnersTimeout; core not
// answering is no audience.
func (h *newsSendHandlerImpl) sinceJoined(ctx context.Context, sourceRef, kind string) (joined joinedSince, off unsubscribe.People, err error) {
	earlier, err := h.db.ListNewsAddressesWithoutAccount(ctx, sourceRef)
	if err != nil {
		return joinedSince{}, unsubscribe.People{}, err
	}
	closed, err := h.db.ListClosedAddresses(ctx)
	if err != nil {
		return joinedSince{}, unsubscribe.People{}, err
	}
	addresses := slices.Clone(earlier)
	for _, closure := range closed {
		addresses = append(addresses, closure.Address)
	}
	slices.Sort(addresses)
	addresses = slices.Compact(addresses)
	if len(addresses) == 0 {
		return joinedSince{}, unsubscribe.People{}, nil
	}
	if h.options.Owners == nil {
		return joinedSince{}, unsubscribe.People{}, newsAudienceError(ctx, errors.New("news send: there is no core to ask whose an address is"))
	}
	asking, cancel := context.WithTimeout(ctx, newsOwnersTimeout)
	defer cancel()
	// owners: address → its account; empty for nobody's, or two accounts'.
	owners := make(map[string]string, len(addresses))
	for batch := range slices.Chunk(addresses, consent.ResolveBatch) {
		asked := make([]consent.Recipient, len(batch))
		for i, address := range batch {
			asked[i] = consent.Recipient{Email: address}
		}
		results, err := h.options.Owners.Resolve(asking, "club:"+kind, asked)
		if err != nil {
			return joinedSince{}, unsubscribe.People{}, newsAudienceError(ctx, err)
		}
		for i, result := range results {
			owners[batch[i]] = result.Sub
		}
	}
	for _, address := range earlier {
		if sub, err := uuid.Parse(owners[address]); err == nil {
			joined.addresses, joined.subs = append(joined.addresses, address), append(joined.subs, sub)
		}
	}
	return joined, unsubscribe.PeopleWhoClosed(closed, func(address string) (string, bool) { return owners[address], true }), nil
}

// newsQueueing is a News send about to be queued.
type newsQueueing struct {
	sentBy      string
	templateID  uuid.UUID
	variables   []byte
	snapshot    []byte
	sourceRef   string
	version     int
	audienceKey string
	recipients  []mailer.RecipientInfo
	joined      joinedSince
	tracking    bool
	preferences *mailer.TrackingPreferences
	purpose     mailer.SendPurpose
	inbox       *mailer.InboxSend
}

// queueMissing queues the send to the recipients whom no row of the record
// went to, and writes what it was made of. The caller holds LockNewsSource:
// no other send of the record reads or writes its rows meanwhile
// (idx_mail_queue_news_once is the net).
func (h *newsSendHandlerImpl) queueMissing(ctx context.Context, q *database.Queries, send newsQueueing, counts *NewsSendCounts, result *NewsSendResult) error {
	if err := missingNews(ctx, q, &send, counts); err != nil {
		return err
	}
	taskID, err := h.mailer.Queue(q, mailer.PriorityBulk).EnqueueWithRecipients(ctx, mailer.EnqueueWithRecipientsParams{
		SentBy: send.sentBy, TemplateID: send.templateID, BodyVariables: send.variables, Recipients: send.recipients,
		Tracking: send.tracking, Preferences: send.preferences, Purpose: send.purpose, SourceRef: &send.sourceRef,
		Inbox: send.inbox,
	})
	if err != nil {
		return err
	}
	stored, err := json.Marshal(*counts)
	if err != nil {
		return err
	}
	if err := q.SetMailTaskNewsSource(ctx, database.SetMailTaskNewsSourceParams{
		ID: taskID, SourceRef: send.sourceRef, SourceVersion: send.version, SourceSnapshot: send.snapshot,
		SourceAudience: send.audienceKey, SourceCounts: stored,
	}); err != nil {
		return err
	}
	rows, err := q.CountMailTaskRows(ctx, taskID)
	if err != nil {
		return err
	}
	if send.inbox != nil {
		stored, err := q.GetMailTaskInboxCounts(ctx, taskID)
		if err != nil {
			return err
		}
		result.InboxCounts = inboxOf[mailer.InboxCounts](stored)
	}
	nothing := rows.Queued == 0 && (result.InboxCounts == nil || result.InboxCounts.Written == 0)
	if nothing && (counts.ResendOf != nil || (send.inbox != nil && send.inbox.Only)) {
		// Everyone missing was held back: the extra send, or the send to the
		// inbox alone, is not made, or each try would leave an empty one
		// behind.
		return errNewsNoRecipients.WithParams(map[string]interface{}{"counts": *counts, "failed": rows.Failed})
	}
	result.CreatedMailTask = createdMailTask(taskID, send.tracking, send.purpose)
	result.Queued, result.Failed = int(rows.Queued), int(rows.Failed)
	return nil
}

// missingNews leaves in send only the recipients whom no row of the record went
// to, counting the others; errNewsNoRecipients when nobody is left. The caller
// holds LockNewsSource.
func missingNews(ctx context.Context, q *database.Queries, send *newsQueueing, counts *NewsSendCounts) error {
	if _, err := q.ReleaseNewsFailedRows(ctx, database.ReleaseNewsFailedRowsParams{SourceRef: send.sourceRef, RetryWindowDays: retryWindowDays, MaybeSentPrefix: mailer.SendFailedPrefix}); err != nil {
		return err
	}
	received, err := q.ListNewsSourceAddresses(ctx, database.ListNewsSourceAddressesParams{SourceRef: send.sourceRef, RetryWindowDays: retryWindowDays, MaybeSentPrefix: mailer.SendFailedPrefix})
	if err != nil {
		return err
	}
	people, err := q.ListNewsSourcePeople(ctx, database.ListNewsSourcePeopleParams{SourceRef: send.sourceRef, Addresses: send.joined.addresses, Owners: send.joined.subs})
	if err != nil {
		return err
	}
	if send.inbox != nil {
		items, err := q.ListNewsInboxPeople(ctx, send.sourceRef)
		if err != nil {
			return err
		}
		if send.inbox.Only {
			// Nothing but an item goes to them: who has the record's is done.
			people = append(people, items...)
		}
		inbox := *send.inbox
		inbox.Received = make(map[uuid.UUID]bool, len(items))
		for _, sub := range items {
			inbox.Received[sub] = true
		}
		send.inbox = &inbox
	}
	send.recipients = withoutReceived(send.recipients, received, people, counts)
	if len(send.recipients) == 0 {
		return errNewsNoRecipients.WithParams(map[string]interface{}{"counts": *counts})
	}
	return nil
}

// heldBack is the 409 of the send that holds the record to the audience
// back: done or open, or cancelled with rows still being sent.
func heldBack(existing database.GetNewsSendByAudienceRow) error {
	if existing.Cancelled {
		return errNewsCancelFinishing.WithParams(map[string]interface{}{"task_id": existing.ID})
	}
	if existing.Waiting {
		return errNewsAlreadyScheduled.WithParams(map[string]interface{}{"task_id": existing.ID})
	}
	return errNewsAlreadySent.WithParams(map[string]interface{}{"task_id": existing.ID})
}

// load reads the published record of slug and the club.news template: what
// every News route starts from.
func (h *newsSendHandlerImpl) load(ctx context.Context, slug string) (news.Record, database.Template, error) {
	record, err := h.sources.Get(ctx, strings.TrimSpace(slug))
	if errors.Is(err, news.ErrNotFound) {
		return news.Record{}, database.Template{}, errNewsNotFound
	}
	if err != nil {
		log.Error().Ctx(ctx).Err(err).Msg("news send: the CMS did not answer the record")
		return news.Record{}, database.Template{}, errNewsCMSUnavailable
	}
	if len(record.Slug) > maxNewsSlug {
		return news.Record{}, database.Template{}, errNewsSlugTooLong
	}
	if record.Audience != news.AudiencePublic {
		return news.Record{}, database.Template{}, errNewsPrivate
	}
	key := news.TemplateKey
	template, err := h.db.GetTemplateByKey(ctx, &key)
	if errors.Is(err, pgx.ErrNoRows) {
		return news.Record{}, database.Template{}, errNewsTemplateMissing
	}
	if err != nil {
		return news.Record{}, database.Template{}, err
	}
	return record, template, nil
}

// countsOf are core's numbers for an audience, as a send keeps them.
func countsOf(audience news.Audience) NewsSendCounts {
	counts := NewsSendCounts{Members: audience.Counts.Members, Followers: audience.Counts.Followers,
		WithoutAccount: audience.Counts.WithoutAccount, Total: audience.Counts.Total,
		Skipped: NewsSendSkipped{NotMember: audience.Skipped.NotMember, NotVisible: audience.Skipped.NotVisible,
			Disabled: audience.Skipped.Disabled, NoEmail: audience.Skipped.NoEmail, Unverified: audience.Skipped.Unverified,
			OptedOut: audience.Skipped.OptedOut, DuplicateEmail: audience.Skipped.DuplicateEmail, NoAccount: audience.Skipped.NoAccount}}
	if audience.Year != nil {
		counts.Year = &NewsSendYear{SeasonID: audience.Year.SeasonID, Label: audience.Year.Label}
	}
	return counts
}

// newsRecipients are core's people as the queue takes them, each mailbox
// once, each with their own unsubscribe link and core's words for why they
// get the mail; and the send's category: core's for everyone and for a
// year's members (club:<kind>), or the first team category core answered. A
// person without a valid link is never queued
// (counts.skipped.no_unsubscribe_url); one without an account gets SkyNotify's
// own. With inbox, the people no mail can go to stay, for their inbox item
// alone.
func (h *newsSendHandlerImpl) newsRecipients(people []news.Person, kind string, inbox bool, counts *NewsSendCounts) ([]mailer.RecipientInfo, string) {
	category := "club:" + kind
	teamCategory := ""
	recipients := make([]mailer.RecipientInfo, 0, len(people))
	seen := make(map[string]bool, len(people))
	for _, p := range people {
		address := strings.ToLower(strings.TrimSpace(p.Email))
		guest := p.UserID == ""
		if guest && address != "" && h.options.AddressLink != nil {
			p.UnsubscribeURL, _ = h.options.AddressLink(address)
		}
		noMail := true
		switch {
		case address == "":
			counts.Skipped.NoEmail++
		case seen[address]:
			// core leaves a shared address to the lower user id within one
			// snapshot; pages read across two snapshots may not.
			counts.Skipped.DuplicateEmail++
		case !mailer.ValidUnsubscribeURL(p.UnsubscribeURL):
			counts.Skipped.NoUnsubscribeURL++
		default:
			noMail = false
			seen[address] = true
		}
		if noMail && (guest || !inbox) {
			continue
		}
		info := mailer.RecipientInfo{FullName: strings.TrimSpace(p.Name), Email: strings.TrimSpace(p.Email), UnsubscribeURL: p.UnsubscribeURL, InboxOnly: noMail, TurnedOnAt: p.TurnedOnAt,
			Variables: map[string]string{"AudienceReason": p.Reason, "CategoryLabel": p.CategoryLabel}}
		if sub, err := uuid.Parse(p.UserID); err == nil {
			info.Sub = &sub
		}
		recipients = append(recipients, info)
		for _, c := range p.Categories {
			if canonical, ok := canonicalCategory(c); ok && teamCategory == "" && strings.HasPrefix(canonical, "team:") {
				teamCategory = canonical
			}
		}
	}
	if teamCategory != "" {
		category = teamCategory
	}
	return recipients, category
}

// withoutReceived leaves out the recipients a row of the record already went
// to, counting them: at the same mailbox (received), or at the address the
// account (people) had then.
func withoutReceived(recipients []mailer.RecipientInfo, received []string, people []uuid.UUID, counts *NewsSendCounts) []mailer.RecipientInfo {
	if len(received) == 0 && len(people) == 0 {
		return recipients
	}
	got := make(map[string]bool, len(received))
	for _, address := range received {
		got[address] = true
	}
	person := make(map[uuid.UUID]bool, len(people))
	for _, sub := range people {
		person[sub] = true
	}
	pending := make([]mailer.RecipientInfo, 0, len(recipients))
	for _, r := range recipients {
		if got[strings.ToLower(r.Email)] || (r.Sub != nil && person[*r.Sub]) {
			counts.AlreadyReceived++
			continue
		}
		pending = append(pending, r)
	}
	return pending
}

// logNewsSend writes the send's numbers: no person, address, link or text
// of the record.
func logNewsSend(ctx context.Context, result NewsSendResult, audienceType string) {
	log.Info().Ctx(ctx).
		Str("event", "news_send_queued").
		Str("task_id", result.ID.String()).
		Str("source", result.Source.Ref).
		Int("version", result.Source.Version).
		Str("audience", audienceType).
		Int("queued", result.Queued).
		Int("failed", result.Failed).
		Int("inbox_written", inboxWritten(result.InboxCounts)).
		Int("already_received", result.Counts.AlreadyReceived).
		Int("without_account", result.Counts.WithoutAccount).
		Int("opted_out", result.Counts.Skipped.OptedOut).
		Int("no_unsubscribe_url", result.Counts.Skipped.NoUnsubscribeURL).
		Bool("resend", result.Counts.ResendOf != nil).
		Msg("news send queued")
}
