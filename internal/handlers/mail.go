package handlers

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/skylab-kulubu/skynotify-backend/internal/apperrors"
	"github.com/skylab-kulubu/skynotify-backend/internal/database"
	"github.com/skylab-kulubu/skynotify-backend/internal/dsn"
	"github.com/skylab-kulubu/skynotify-backend/internal/keycloak"
	"github.com/skylab-kulubu/skynotify-backend/internal/mailer"
	"github.com/skylab-kulubu/skynotify-backend/internal/middlewares"
	"github.com/skylab-kulubu/skynotify-backend/internal/requests"
	"github.com/skylab-kulubu/skynotify-backend/internal/tracking"
)

type MailHandler interface {
	CreateFormSource(c fiber.Ctx) error
	GetFormSource(c fiber.Ctx) error
	SendFormSource(c fiber.Ctx) error
	CreateTask(c fiber.Ctx) error
	SendSingle(c fiber.Ctx) error
	SendTest(c fiber.Ctx) error
	ScheduleTask(c fiber.Ctx) error
	ScheduleSingle(c fiber.Ctx) error
	GetTasks(c fiber.Ctx) error
	GetTask(c fiber.Ctx) error
	GetNewsSend(c fiber.Ctx) error
	GetTaskQueueItems(c fiber.Ctx) error
	GetQueueItemContent(c fiber.Ctx) error
	GetQueueItem(c fiber.Ctx) error
	FindQueueItem(c fiber.Ctx) error
	ListContentViews(c fiber.Ctx) error
	ListCSVDownloads(c fiber.Ctx) error
	ListTestMails(c fiber.Ctx) error
	GetRecipientHistory(c fiber.Ctx) error
	ListTaskEvents(c fiber.Ctx) error
	GetSummary(c fiber.Ctx) error
	GetSendReport(c fiber.Ctx) error
	DownloadSends(c fiber.Ctx) error
	DownloadRecipients(c fiber.Ctx) error
	GetTrackingMode(c fiber.Ctx) error
	GetTracking(c fiber.Ctx) error
	GetTrackingRecipients(c fiber.Ctx) error
	PauseTask(c fiber.Ctx) error
	ResumeTask(c fiber.Ctx) error
	CancelTask(c fiber.Ctx) error
	RetryFailed(c fiber.Ctx) error
	EditSchedule(c fiber.Ctx) error
	CountSkips(c fiber.Ctx) error
	ListDrafts(c fiber.Ctx) error
	GetDraft(c fiber.Ctx) error
	SaveDraft(c fiber.Ctx) error
	DeleteDraft(c fiber.Ctx) error
	SendDraft(c fiber.Ctx) error
}

type mailHandlerImpl struct {
	db     *database.Store
	mailer mailer.Mailer
	kc     keycloak.Client
	now    func() time.Time
	// How many days a send's content is shown; 0 is DefaultContentRetentionDays.
	contentRetentionDays int
	formSourceLimit      int
	// The domain of SkyNotify's Message-IDs (SMTP_FQDN); "" leaves message_id null.
	messageIDDomain string
	// The mailboxes the NDR reader is set to read (SKYNOTIFY_BOUNCE_MAILBOXES); none while it is off.
	bounceMailboxes []string
	// Where a News send's record is read for source.current_version; nil reads none.
	newsSources NewsSources
	// Edits the scheduled News sends; nil edits none.
	newsSchedules NewsSchedules
	// Whether a send may name the inbox channel (MANUAL_INBOX_CHANNEL).
	manualInbox  bool
	inboxMetrics *InboxMetrics
	// Whether a Mail onayı request may ask for a time
	// (SKYNOTIFY_NEWS_APPROVAL_SCHEDULE).
	approvalSchedule bool
}

func NewMailHandler(db *database.Store, mailer mailer.Mailer, kc keycloak.Client, opts ...MailHandlerOption) MailHandler {
	h := &mailHandlerImpl{db: db, mailer: mailer, kc: kc, now: time.Now}
	for _, opt := range opts {
		opt(h)
	}
	return h
}

// errMailAudienceUnavailable: the send names neither an internal list nor a
// Keycloak group Keycloak has. Refused, never queued to nobody.
var errMailAudienceUnavailable = apperrors.New(
	"mail.audience_unavailable",
	"The mailing list is neither an internal list nor a Keycloak group: the group is unknown or gone.",
	fiber.StatusUnprocessableEntity,
)

var errTemplateTargetMissing = apperrors.New(
	"mail.template_target_missing",
	"Either template_id or template_key is required.",
	fiber.StatusBadRequest,
)

// resolveTemplate turns whichever handle the caller used into a template id.
// core passes the uuid it holds in SKYNOTIFY_WELCOME_TEMPLATE_ID; the Keycloak
// mail provider passes a key so a reseed cannot strand it (ADR-0045).
func (h *mailHandlerImpl) resolveTemplate(c fiber.Ctx, params requests.SendSingleMail) (uuid.UUID, error) {
	if params.TemplateID != uuid.Nil {
		return params.TemplateID, nil
	}

	if params.TemplateKey == "" {
		return uuid.Nil, errTemplateTargetMissing
	}

	key := params.TemplateKey
	template, err := h.db.GetTemplateByKey(c.Context(), &key)
	if err != nil {
		return uuid.Nil, err
	}

	return template.ID, nil
}

// CreatedMailTask is a send just queued.
type CreatedMailTask struct {
	ID uuid.UUID `json:"id"`
	// Whether the send is tracked. A person's send: it asked for open and click tracking and got it — false when it did not ask, or when SkyNotify's tracking is off (GET /mail_tasks/summary tracking_available) — or SkyNotify tracks every person's send (SKYNOTIFY_TRACKING_OPERATOR; summary tracking_always): then true whatever it asked. Its template does not matter: a System or sensitive one gets the pixel, its links not counted. A service's single mail does not ask: true only when SkyNotify tracks system mail (SKYNOTIFY_TRACKING_SYSTEM) and its recipient is tracked (has an account core lets be tracked).
	Tracking bool `json:"tracking"`
	// The send's purpose (ADR 0072 decision 2): islem or duyuru, as written on the send; null while SkyNotify's purposes are off (GET /mail_tasks/tracking-mode purpose_available false).
	Purpose *string `json:"purpose" enums:"islem,duyuru"`
	// core's category of a duyuru send; null for any other.
	Category *string `json:"category"`
	// true on a send that keeps no record of its recipient (POST /mail_tasks/single erase_after_send): its row is erased when its outcome is written. Left out on every other send, and by an image from before it.
	EraseAfterSend bool `json:"erase_after_send,omitempty"`
	// Why a send is never tracked, whatever SkyNotify's tracking settings: erase_after_send, its recipient's row is erased once sent, so there is nothing to record an opening on. Left out on every other send.
	TrackingSkipReason *string `json:"tracking_skip_reason,omitempty" enums:"erase_after_send"`
	// How many of the request's Mail attachments go with the mail (ADR 0082): left out when none, and when its recipient's row was written failed at queueing (a reserved or suppressed address), which goes nowhere.
	Attachments int `json:"attachments,omitempty"`
	// scheduled on a send scheduled for later (POST /mail_tasks/scheduled/list, /mail_tasks/scheduled/single); left out on one queued now.
	Status SendStatus `json:"status,omitempty" enums:"scheduled"`
	// When a scheduled send goes out; left out on one queued now.
	ScheduledAt  *time.Time    `json:"scheduled_at,omitempty"`
	GroupSkipped *GroupSkipped `json:"group_skipped,omitempty"`
}

// createdMailTask is the answer to a send just queued.
func createdMailTask(id uuid.UUID, tracking bool, purpose mailer.SendPurpose) CreatedMailTask {
	return CreatedMailTask{ID: id, Tracking: tracking, Purpose: purpose.Purpose, Category: purpose.Category}
}

// errEraseAfterSendNotAllowed refuses a person's send that asks to keep no
// record: what a person sends from the panel stays on the send list.
var errEraseAfterSendNotAllowed = apperrors.New("mail_task.erase_after_send_not_allowed",
	"Only a service's mail may keep no record of its recipient (erase_after_send).", fiber.StatusBadRequest)

// operatorTracking is whether a person's send (an operator's mail) is
// tracked, whatever its template: every one while SkyNotify tracks every
// person's send (SKYNOTIFY_TRACKING_OPERATOR: no box, no opting out per
// send), otherwise one that asked, while tracking is on.
func operatorTracking(m mailer.Mailer, asked bool) bool {
	return m.OperatorTrackingAlways() || (asked && m.TrackingAvailable())
}

// trackingSkipReason is why a send is never tracked; nil for one that may be.
func trackingSkipReason(eraseAfterSend bool) *string {
	if !eraseAfterSend {
		return nil
	}
	reason := tracking.SkipEraseAfterSend
	return &reason
}

// CreateTask godoc
//
//	@Summary		Create a new mail task
//	@Description	Create a new mail task and queue emails for all recipients. Supports both internal mailing lists and Keycloak groups. A Keycloak group's members with a disabled account or an unverified address are left out of every channel, one without an address of the mail alone; the answer's group_skipped says how many, by why (left out for an internal list). With tracking, each member of a Keycloak group whom core lets be tracked gets a pixel and tracked links; while SkyNotify's tracking is off the field is ignored and the answer says tracking false; a System or sensitive template is tracked with the pixel only, none of its links rewritten. While SkyNotify tracks every person's send (SKYNOTIFY_TRACKING_OPERATOR; summary tracking_always) the field is ignored too and every send is tracked, of any template: a sensitive one with the pixel only, any other with a click address on the links every recipient gets alike (written in the template or in the send's own variables, such as a free body), never on one made from the recipient (.Email, .FullName). Purposes (SKYNOTIFY_MAIL_PURPOSE; tracking-mode purpose_available): while they are on the send is written with purpose and category (README, "Gönderim amacı ve kategori"); a list or a Keycloak group is always duyuru with core's category (club:duyuru by default), islem is refused with 400 mail_task.purpose_not_allowed. channels (docs/inbox.md; tracking-mode inbox_available) says where the send goes: email (the default), inbox or both. With inbox each member of a Keycloak group gets one item in the in-app inbox, inbox.title, summary and link as written: also who has no address or a suppressed one, not who turned the category off, left the duyuru stream or has no active account. Of inbox alone no mail is queued.
//	@Tags			Mail gönderimleri
//	@Accept			json
//	@Produce		json
//	@Param			task	body		requests.CreateMailTask	true	"Mail task details"
//	@Success		201		{object}	handlers.CreatedMailTask
//	@Failure		400		{object}	apperrors.Problem	"Bad Request. attachment.not_allowed: a send to a list or a group takes no attachments. Purpose, checked in this order, while purposes are on (SKYNOTIFY_MAIL_PURPOSE): mail_task.purpose_required, mail_task.commercial_content_not_allowed, mail_task.purpose_invalid, then the purpose's own: mail_task.purpose_not_allowed (islem to a list or a group), mail_task.category_required, mail_task.category_invalid, mail_task.commercial_statement_required (SKYNOTIFY_BULK_PREFERENCE); mail_task.category_unknown: core calls the team category no team; while MANUAL_INBOX_CHANNEL is off send.inbox_not_enabled, while it is on send.channels_invalid, send.inbox_unused, send.inbox_invalid (params.part, params.reason), send.inbox_needs_accounts (an internal list), send.inbox_promotional"
//	@Failure		404		{object}	apperrors.Problem	"The template or the list does not exist, or the Keycloak group has no member a send may go to"
//	@Failure		422		{object}	apperrors.Problem	"mail.audience_unavailable: the Keycloak group is unknown or gone; schedule.wrong_endpoint: the body names scheduled_at, and nothing was sent (params.endpoint: POST /mail_tasks/scheduled/list); send.inbox_no_recipients (params.counts): of a send to the inbox alone nobody would get an item, and nothing was sent"
//	@Failure		500		{object}	apperrors.Problem	"Internal Server Error"
//	@Failure		503		{object}	apperrors.Problem	"mail_task.preference_unavailable (Retry-After): while every duyuru send obeys the recipients' preferences (SKYNOTIFY_BULK_PREFERENCE; README, \"Toplu	postada	tercih\"), core did not say whom the send may go to; nothing is queued"
//	@ID				createMailTask
//	@Security		keycloak
//	@Router			/mail_tasks [post]
func (h *mailHandlerImpl) CreateTask(c fiber.Ctx) error {
	var params requests.CreateMailTask
	if err := c.Bind().Body(&params); err != nil {
		return err
	}
	if err := sendsAtOnce(params.ScheduledAt, scheduleListEndpoint); err != nil {
		return err
	}
	created, err := h.createTask(c, params, nil, nil)
	if err != nil {
		return err
	}
	return c.Status(fiber.StatusCreated).JSON(created)
}

// createdHook writes what belongs with sends just made in the transaction that
// makes them, given the answer to each: an error makes none of them.
type createdHook func(ctx context.Context, q *database.Queries, created []CreatedMailTask) error

// createTask sends to a list or a Keycloak group: at once, or, with at, then.
// With done, a send that would reach nobody is not made (mailer.ErrNobody).
func (h *mailHandlerImpl) createTask(c fiber.Ctx, params requests.CreateMailTask, at *time.Time, done createdHook) (CreatedMailTask, error) {
	if params.HasAttachments() {
		return CreatedMailTask{}, errAttachmentsNotAllowed
	}
	// A list or a Keycloak group is always duyuru.
	purposesOn := h.mailer.PurposeAvailable()
	purpose, err := choosePurpose(purposesOn, h.mailer.PromotionalAvailable(), h.mailer.ListConsentAvailable(), h.mailer.PreferenceAvailable(), params.SendPurpose, targetAudience)
	if err != nil {
		return CreatedMailTask{}, err
	}
	if err := refuseAccountPromotional(c.Context(), h.db, params.TemplateID, purpose); err != nil {
		return CreatedMailTask{}, err
	}
	inbox, err := operatorInbox(h.manualInbox, params.SendChannels, purpose)
	if err != nil {
		return CreatedMailTask{}, err
	}
	purpose = purposeOrDefault(purposesOn, purpose, duyuruByDefault)
	tracking := (inbox == nil || !inbox.Only) && operatorTracking(h.mailer, params.Tracking)
	if _, err := h.db.GetTemplateById(c.Context(), params.TemplateID); err != nil {
		return CreatedMailTask{}, err
	}

	bodyVarsJson, err := json.Marshal(params.BodyVariables)
	if err != nil {
		return CreatedMailTask{}, err
	}

	sentBy, ok := c.Locals("user_id").(string)
	if !ok || sentBy == "" {
		return CreatedMailTask{}, apperrors.ErrForbidden
	}

	if at != nil {
		return h.scheduleTask(c, mailer.ScheduleParams{
			At: *at, SentBy: sentBy, TemplateID: params.TemplateID, MailListID: &params.MailListID,
			BodyVariables: bodyVarsJson, Tracking: tracking, Purpose: purpose, Inbox: inbox,
		}, done)
	}

	// Of a Keycloak group, whom the send leaves out.
	var skipped *GroupSkipped
	answer := func(id uuid.UUID) CreatedMailTask {
		created := createdMailTask(id, tracking, purpose)
		created.GroupSkipped = skipped
		return created
	}
	ctx := c.Context()
	if done != nil {
		ctx = mailer.WithSendHook(ctx, func(ctx context.Context, q *database.Queries, sent mailer.Sent) error {
			return done(ctx, q, []CreatedMailTask{answer(sent.TaskID)})
		})
	}

	_, err = h.db.GetMailingListById(c.Context(), params.MailListID)
	if err != nil {
		if !errors.Is(err, pgx.ErrNoRows) && !errors.Is(err, sql.ErrNoRows) {
			return CreatedMailTask{}, err
		}
		if err := rejectArchivedInternalList(c.Context(), h.db, params.MailListID); err != nil {
			return CreatedMailTask{}, err
		}

		members, err := h.kc.GetGroupMembers(c.Context(), params.MailListID.String())
		if errors.Is(err, keycloak.ErrGroupNotFound) {
			return CreatedMailTask{}, errMailAudienceUnavailable
		}
		if err != nil {
			return CreatedMailTask{}, err
		}
		// A group with no one the send may go to is refused as an empty one is.
		recipients, left := groupAudience(members, inbox != nil)
		if len(recipients) == 0 {
			return CreatedMailTask{}, fiber.ErrNotFound
		}
		skipped = left

		mailListID := params.MailListID
		taskID, err := h.mailer.EnqueueWithRecipients(ctx, mailer.EnqueueWithRecipientsParams{
			SentBy:        sentBy,
			TemplateID:    params.TemplateID,
			MailListID:    &mailListID,
			BodyVariables: bodyVarsJson,
			Recipients:    recipients,
			Tracking:      tracking,
			Purpose:       purpose,
			Inbox:         inbox,
		})
		if err != nil {
			return CreatedMailTask{}, err
		}
		return answer(taskID), nil
	}
	if inbox != nil {
		return CreatedMailTask{}, errInboxNeedsAccounts
	}

	taskID, err := h.mailer.Enqueue(ctx, database.CreateMailTaskParams{
		SentBy:                  sentBy,
		TemplateID:              &params.TemplateID,
		MailListID:              &params.MailListID,
		BodyVariables:           bodyVarsJson,
		TrackingRequested:       tracking,
		Purpose:                 purpose.Purpose,
		Category:                purpose.Category,
		TransactionalStatement:  purpose.TransactionalStatement,
		CommercialContentAbsent: purpose.CommercialContentAbsent,
		OwnEventStatement:       purpose.OwnEventStatement,
	})
	if err != nil {
		return CreatedMailTask{}, err
	}

	return createdMailTask(taskID, tracking, purpose), nil
}

// SendSingle godoc
//
//	@Summary		Send a single email
//	@Description	Send a single email to a specific recipient using a template. A person's send may ask for open and click tracking: it then goes in the bulk lane, and the answer says whether it got it (never while SkyNotify's tracking is off; a System or sensitive template is tracked with the pixel only, none of its links rewritten). While SkyNotify tracks every person's send (SKYNOTIFY_TRACKING_OPERATOR; summary tracking_always) the field is ignored: every person's send is tracked, in the bulk lane, of any template, with the pixel and a click address on the links every recipient would get alike — written in the template or in the send's variables, never made from the recipient (.Email, .FullName), though it goes to one person (none at all in a sensitive mail). The recipient's account is found in Keycloak by address before the send is queued (exact primary e-mail, enabled, verified; none is tracked without an account), and core decides for it. A service's token (account and transaction mail) does not ask: its mail stays in the system lane, and while SkyNotify tracks system mail (SKYNOTIFY_TRACKING_SYSTEM) it is tracked the same way, with the pixel and a click address only on the links the template writes out as they are (never on a link a variable fills, such as a reset or verification link; none at all in a sensitive mail); the answer says tracking true when its recipient is tracked. Purposes (SKYNOTIFY_MAIL_PURPOSE; tracking-mode purpose_available): while they are on the send is written with purpose and category (README, "Gönderim amacı ve kategori"): a person's send may be islem (with transactional_statement true; bilgi@; tracked as any person's send, in the bulk lane then, else the system lane) or duyuru with a category (the bulk lane, duyuru@); without a purpose, duyuru, club:duyuru, tracked or not. A service's token is always islem; its fields are ignored. A service's mail with erase_after_send keeps no record of its recipient: never tracked, in the system lane, its row erased when its outcome is written (recipient Silinmiş kullanıcı, no address, no content, no variables); the answer says erase_after_send true. A service may send an Idempotency-Key (optional; a person's token may not): the same key from the same service answers the first answer again (Idempotent-Replayed: true) and queues nothing, for 72 hours; a different request with it is 422. Without it a retry queues the mail again. A service's mail may carry Mail attachments (ADR 0082; README "Posta eki"): at most 2, application/pdf or image/png, 2 MB decoded in all, standard base64; the file name is reduced to [A-Za-z0-9._-], at most 100 characters, with the type's extension. The files go with the e-mail (SMTP multipart/mixed; Graph fileAttachment) and are kept only until the row's outcome is written; the queue then shows their name, type and size. They are not part of the Idempotency-Key's digest: a retry with a file drawn again answers the first answer and writes no file. The answer's attachments says how many went with the mail.
//	@Tags			Mail gönderimleri
//	@Accept			json
//	@Produce		json
//	@Param			Idempotency-Key	header		string					false	"A service's own key for this mail: 1 to 255 visible ASCII characters, the same on every retry; it names the record (a ticket, a response), never an address, a name or a person's subject"
//	@Param			mail			body		requests.SendSingleMail	true	"Mail details"
//	@Success		201				{object}	handlers.CreatedMailTask
//	@Header			201				{string}	Idempotent-Replayed	"true when the answer is the first answer to this Idempotency-Key"
//	@Failure		400				{object}	apperrors.Problem	"Bad Request. A person's purpose, checked in this order, while purposes are on (SKYNOTIFY_MAIL_PURPOSE): mail_task.purpose_required, mail_task.commercial_content_not_allowed, mail_task.purpose_invalid, then the purpose's own: mail_task.category_not_allowed, mail_task.transactional_statement_required (islem); mail_task.category_required, mail_task.category_invalid, mail_task.commercial_statement_required (duyuru, SKYNOTIFY_BULK_PREFERENCE); mail_task.category_unknown: core calls the team category no team; mail_task.erase_after_send_not_allowed: a person's token asked for erase_after_send; mail_task.idempotency_key_invalid; mail_task.idempotency_key_not_allowed: a person's token sent an Idempotency-Key; attachment.service_only: a person's token sent attachments; attachment.too_many, attachment.type_not_allowed, attachment.content_invalid, attachment.content_type_mismatch, attachment.too_large (params.index: which file)"
//	@Failure		422				{object}	apperrors.Problem	"mail_task.idempotency_key_reused: the key was used for a different mail; schedule.wrong_endpoint: the body names scheduled_at, and nothing was sent (params.endpoint: POST /mail_tasks/scheduled/single)"
//	@Failure		500				{object}	apperrors.Problem	"Internal Server Error"
//	@Failure		503				{object}	apperrors.Problem	"mail_task.preference_unavailable (Retry-After): a person's duyuru mail while every duyuru send obeys the recipient's preferences (SKYNOTIFY_BULK_PREFERENCE), and core did not answer; nothing is queued"
//	@ID				sendSingleMail
//	@Security		keycloak
//	@Router			/mail_tasks/single [post]
func (h *mailHandlerImpl) SendSingle(c fiber.Ctx) error {
	var params requests.SendSingleMail
	if err := c.Bind().Body(&params); err != nil {
		return err
	}
	if err := sendsAtOnce(params.ScheduledAt, scheduleSingleEndpoint); err != nil {
		return err
	}
	return h.sendSingle(c, params, nil)
}

// sendSingle sends to one person: at once, or, with at, then (a person's mail
// only).
func (h *mailHandlerImpl) sendSingle(c fiber.Ctx, params requests.SendSingleMail, at *time.Time) error {
	sentBy, ok := c.Locals("user_id").(string)
	if !ok || sentBy == "" {
		return apperrors.ErrForbidden
	}
	if err := refuseInbox(h.manualInbox, params.InboxUnsupported, errInboxNeedsAccounts); err != nil {
		return err
	}

	// Account and transaction mail, which services send here, never asks for
	// tracking: only a person's own send may (every one, with
	// SKYNOTIFY_TRACKING_OPERATOR on), and it then goes in the bulk lane, an
	// operator's mail. A service's mail stays in the system lane and is
	// tracked only while SKYNOTIFY_TRACKING_SYSTEM says so.
	service := middlewares.IsServiceAccount(c)

	// A service's retry under its Idempotency-Key answers before anything
	// is looked up again.
	idem, err := singleIdempotency(c, service, sentBy, params)
	if err != nil {
		return err
	}
	if idem != nil {
		if done, err := idem.replay(c, h.db); done || err != nil {
			return err
		}
	}

	templateID, err := h.resolveTemplate(c, params)
	if err != nil {
		return err
	}

	bodyVarsJson, err := json.Marshal(params.BodyVariables)
	if err != nil {
		return err
	}

	if params.EraseAfterSend && !service {
		return errEraseAfterSendNotAllowed
	}
	// Mail attachments: a service's only (ADR 0082 decision 6).
	if len(params.Attachments) > 0 && !service {
		return errAttachmentsServiceOnly
	}
	attachments, err := parseAttachments(params.Attachments)
	if err != nil {
		return err
	}
	// A service's mail (account mail, a Forms confirmation, a notice) is
	// always islem: what its body says about a purpose is ignored. A
	// person's may be either, tracked as any person's send.
	purposesOn := h.mailer.PurposeAvailable()
	var purpose mailer.SendPurpose
	var tracking bool
	if service {
		purpose = purposeOrDefault(purposesOn, mailer.SendPurpose{}, islemByDefault)
	} else if purpose, tracking, err = h.personsMail(c.Context(), templateID, params.SendPurpose, params.Tracking); err != nil {
		return err
	}
	if at != nil {
		created, err := h.scheduleSend(c, mailer.ScheduleParams{
			At: *at, SentBy: sentBy, TemplateID: templateID,
			Recipient:     &mailer.RecipientInfo{FullName: params.RecipientFullName, Email: params.RecipientEmail},
			BodyVariables: bodyVarsJson, Tracking: tracking, Purpose: purpose,
		}, nil)
		if err != nil {
			return err
		}
		return c.Status(fiber.StatusCreated).JSON(created)
	}
	arg := database.CreateSingleMailTaskParams{
		SentBy:                  sentBy,
		TemplateID:              &templateID,
		BodyVariables:           bodyVarsJson,
		RecipientFullName:       params.RecipientFullName,
		RecipientEmail:          params.RecipientEmail,
		TrackingRequested:       tracking,
		Purpose:                 purpose.Purpose,
		Category:                purpose.Category,
		TransactionalStatement:  purpose.TransactionalStatement,
		CommercialContentAbsent: purpose.CommercialContentAbsent,
		EraseAfterSend:          params.EraseAfterSend,
		SentByService:           &service,
	}
	// The answer to the send: tracked is what the mailer says of a service's
	// mail while SKYNOTIFY_TRACKING_SYSTEM is on, else what was decided above.
	// stored is how many attachments went with the row, once written.
	stored := 0
	answer := func(taskID uuid.UUID, tracked bool) CreatedMailTask {
		created := createdMailTask(taskID, tracked, purpose)
		if params.EraseAfterSend {
			created = createdMailTask(taskID, false, purpose)
			created.EraseAfterSend = true
			created.TrackingSkipReason = trackingSkipReason(true)
		}
		created.Attachments = stored
		return created
	}
	ctx := c.Context()
	systemTracked := service && !params.EraseAfterSend && h.mailer.SystemTrackingAvailable()
	if idem != nil || len(attachments) > 0 {
		// The attachments, then the key, are written in the transaction that
		// queues the send, the key with the answer this request gets: a
		// retry under it writes no file again.
		ctx = mailer.WithSendHook(ctx, func(ctx context.Context, q *database.Queries, sent mailer.Sent) error {
			if len(attachments) > 0 {
				rows, err := mailer.StoreAttachments(ctx, q, sent.TaskID, attachments)
				if err != nil {
					return err
				}
				if rows > 0 {
					stored = len(attachments)
				}
			}
			if idem == nil {
				return nil
			}
			tracked := tracking
			if systemTracked {
				tracked = sent.Tracked
			}
			return idem.record(ctx, q, sent.TaskID, answer(sent.TaskID, tracked))
		})
	}
	var taskID uuid.UUID
	switch {
	case params.EraseAfterSend:
		// A mail that keeps no record is never tracked, whatever
		// SKYNOTIFY_TRACKING_SYSTEM says: its row is erased once sent, and an
		// opening recorded after that would name no one or bring the row
		// back. The system lane, as any service's mail.
		taskID, err = h.mailer.EnqueueSingle(ctx, arg)
	case systemTracked:
		taskID, tracking, err = h.mailer.EnqueueSystemSingle(ctx, arg, nil)
	case tracking, isDuyuru(purpose):
		// The bulk lane, where tracking is planned: an operator's tracked
		// mail (islem too, which goes out from bilgi@ all the same), or a
		// duyuru single the person did not ask tracking for.
		taskID, err = h.mailer.EnqueueTrackedSingle(ctx, arg, nil)
	default:
		taskID, err = h.mailer.EnqueueSingle(ctx, arg)
	}
	if errors.Is(err, errIdempotentReplay) {
		// Another request with this key queued its send first, while this
		// one was on its way: this one queued nothing.
		if done, err := idem.replay(c, h.db); done || err != nil {
			return err
		}
		return apperrors.ErrConflict
	}
	if err != nil {
		return err
	}
	logAttachmentsQueued(c.Context(), taskID, attachments, stored)

	return c.Status(fiber.StatusCreated).JSON(answer(taskID, tracking))
}

// personsMail is the purpose of a mail a person sends to people one by one, and
// whether it is tracked. One that names no purpose is duyuru, tracked or not.
func (h *mailHandlerImpl) personsMail(ctx context.Context, templateID uuid.UUID, asked requests.SendPurpose, tracking bool) (mailer.SendPurpose, bool, error) {
	purposesOn := h.mailer.PurposeAvailable()
	purpose, err := choosePurpose(purposesOn, h.mailer.PromotionalAvailable(), h.mailer.ListConsentAvailable(), h.mailer.PreferenceAvailable(), asked, targetPeople)
	if err != nil {
		return mailer.SendPurpose{}, false, err
	}
	if err := refuseAccountPromotional(ctx, h.db, templateID, purpose); err != nil {
		return mailer.SendPurpose{}, false, err
	}
	return purposeOrDefault(purposesOn, purpose, duyuruByDefault), operatorTracking(h.mailer, tracking), nil
}

// MailTaskItem is a send as the send list, a send's own page and the home
// screen's recent sends all return it, so a send reads the same on every
// screen. The fields up to mail_list_name are the ones the list and the detail
// have always returned; the rest were added beside them. body_variables is
// null unless content_access is available and the send is not sensitive: the
// values of a sensitive send (a code or a link for Keycloak's mails) are read
// one recipient's mail at a time, each opening recorded.
type MailTaskItem struct {
	ID         uuid.UUID  `json:"id"`
	SentBy     string     `json:"sent_by"`
	TemplateID *uuid.UUID `json:"template_id"`
	MailListID *uuid.UUID `json:"mail_list_id"`
	// The send's variables, an object; null when they are not listed: the send is sensitive, or its content is gone.
	BodyVariables   json.RawMessage `json:"body_variables" swaggertype:"object" extensions:"x-nullable"`
	CreatedAt       time.Time       `json:"created_at"`
	TemplateName    *string         `json:"template_name"`
	MailListName    *string         `json:"mail_list_name"`
	TemplateKey     *string         `json:"template_key"`
	Status          SendStatus      `json:"status"`
	RecipientCounts QueueTotals     `json:"recipient_counts"`
	Audience        SendAudience    `json:"audience"`
	// bulk (a list, a group, a Forms source, an approved send, a News send), system (mail a service or SkyNotify sent: a core notification, a service's single mail such as a login code, a ticket or a Forms confirmation, a Mail onayı notice; a single send from before 2026-11-24 by its lane) or single (a person's single mail); the kind filter of GET /mail_tasks.
	Kind string `json:"kind" enums:"bulk,single,system"`
	// Whether the send's content is kept (GET /mail_tasks/{id}/queue/{itemId}/content), and if not why: whoever reads the send (skynotify:mails:read) reads it, nothing masked. available: as sent; masked: a sensitive send masked by an older release, kept so; expired: past retention; not_kept: a sensitive send emptied (before sensitive content was kept, or not masked for certain). pending and restricted are no longer answered.
	ContentAccess ContentAccess `json:"content_access" enums:"available,masked,expired,not_kept"`
	// Whether the send is sensitive (mail_task_content_sensitive(): its template carries a code or a one-time link, is locked so by its key, said so when the send was queued, or says nothing for a single mail). Its content is shown as sent all the same; each opening of a recipient's mail is recorded (GET /mail_tasks/{id}/content-views), its links are not counted and its variables are not listed (body_variables null).
	ContentSensitive bool `json:"content_sensitive"`
	// When the content sweep empties the send's content; null unless content_access is available or masked.
	ContentExpiresAt *time.Time `json:"content_expires_at"`
	// Whether the send is tracked: it asked for open and click tracking, and SkyNotify's tracking was on when it was queued; or it is a person's send queued while SkyNotify tracked every person's send (SKYNOTIFY_TRACKING_OPERATOR); or it is a service's mail queued while SkyNotify tracked system mail (SKYNOTIFY_TRACKING_SYSTEM).
	Tracking bool `json:"tracking"`
	// Why the send is never tracked, whatever SkyNotify's tracking settings: erase_after_send, it keeps no record of its recipient (a mail about an account's deletion, or a test mail), so there is nothing to record an opening on. Null for every other send, tracked or not.
	TrackingSkipReason *string `json:"tracking_skip_reason" enums:"erase_after_send" extensions:"x-nullable"`
	SendPurposeFields
	// Whether it is Team mail: an approved request to the Teams its Leader picked (team_ids), one send per Team; mail_list_id is then the Team's Keycloak group. false for every other send, one to the same group too.
	TeamMail bool `json:"team_mail"`
	// While set, the bulk lane takes none of the send's rows (POST /mail_tasks/{id}/pause, or its failure rate); null otherwise.
	PausedAt *time.Time `json:"paused_at"`
	// operator (paused by hand) or failure_rate (its recipients failed past SKYNOTIFY_FAILURE_PAUSE_COUNT and SKYNOTIFY_FAILURE_PAUSE_PERCENT); null when not paused.
	PausedReason *string `json:"paused_reason" enums:"operator,failure_rate"`
	// When the send was cancelled (POST /mail_tasks/{id}/cancel): its pending recipients were skipped; null otherwise.
	CancelledAt *time.Time `json:"cancelled_at"`
	// A scheduled send's schedule, also after it went out; null for a send that went out at once.
	Schedule *SendSchedule `json:"schedule" extensions:"x-nullable"`
	// The News record the send was made of (POST /news_sends and its resend-missing); null for any other send.
	Source *SendSource `json:"source" extensions:"x-nullable"`
	// Where the send goes: email, inbox (the people's in-app inbox), or both.
	Channels []string `json:"channels" enums:"email,inbox"`
	// How many inbox items the send wrote; 0 without the inbox channel, and until a scheduled send goes out. They stay when the send is cancelled.
	InboxWritten int `json:"inbox_written"`
}

// SendPurposeFields is a send's purpose as it was written (ADR 0072 decision
// 2), the same on a send and on a Mail onayı request.
type SendPurposeFields struct {
	// islem or duyuru. Null for a send queued while SkyNotify's purposes were off, or before them: its stream was read by the rule of before (a list, a group, a Forms source, an approved or a tracked send duyuru; any other islem).
	Purpose *string `json:"purpose" enums:"islem,duyuru"`
	// core's category of a duyuru send (club:duyuru, club:haber, team:<group id>:duyuru|haber); null for any other.
	Category *string `json:"category"`
	// true on an islem send whose sender stated that the mail is about the recipient's own application or transaction; null otherwise (a service's mail, a send from an older client, every duyuru send).
	TransactionalStatement *bool `json:"transactional_statement"`
	// On a duyuru send, the sender's statement that its main purpose is not promotion (a short sponsor thanks or logo is allowed), as given; null when none was given, and on every islem send.
	CommercialContentAbsent *bool `json:"commercial_content_absent"`
	// On a duyuru send to a list or a group, the sender's statement that the mail is about the list's own event or work, kept with the send's sender and time; null otherwise.
	OwnEventStatement *bool `json:"own_event_statement"`
}

// GetTasks godoc
//
//	@Summary		List all mail tasks
//	@Description	Get a list of all mail tasks with pagination, newest first, each with its derived status, recipients by status and audience. Every filter given keeps only the sends that match it, and X-Total-Count counts them. q (valid UTF-8, no NUL, at most 200 characters) matches the template's name, key or subject, the list's name, the Forms form's title, a News send's audience as audience.name says it, an approved send's requester or, on a send to people (no list, no Forms source, not a News send), a recipient's address or name; in any case, Turkish capitals included, with I, ı, İ and i read as one letter. kind, one or several (kind=bulk,single, or kind=bulk&kind=single; any case), keeps the sends of any kind named: bulk (a list, a group, a Forms source, an approved send, a News send), system (mail a service or SkyNotify sent: a core notification, a service account's single mail, a Mail onayı notice; a single send queued before 2026-11-24 counts as system when it went in the system lane), single (a person's single mail). _sort=open_rate orders by the share of tracked recipients who likely opened (unique_likely_human_opens / tracked_recipients, as GET /mail_tasks/{id}/tracking reads them), sends with no rate last; like the counts, it is open to anyone with skynotify:mails:read. Keycloak group names are looked up within 2 seconds for the whole page and are null past that.
//	@Tags			Mail gönderimleri
//	@Produce		json
//	@Param			_start		query		int			false	"Start index"
//	@Param			_end		query		int			false	"End index (at most 100 rows a page: a longer range is not refused, it is cut to 100)"
//	@Param			status		query		string		false	"Derived send status: failed (a recipient failed, other than one skipped: a reserved domain (reserved_domain) or a suppressed address (suppressed); or none was queued a minute after the send), skipped (every recipient was skipped, nobody was tried; cancelled instead for one cancelled before any mail went out, sent for one that wrote inbox items; the status field of all three still says failed), sending (none failed and some pending or processing, or none queued yet within that minute), sent (none failed or queued, some sent), scheduled (scheduled for later and not gone out yet), fire_failed (scheduled, could not go out and will not), cancelled (cancelled before any mail went out: a scheduled send before its time, or one whose every recipient was skipped)"	Enums(failed,skipped,sending,sent,scheduled,fire_failed,cancelled)
//	@Param			q			query		string		false	"Text to find (at most 200 characters)"
//	@Param			from		query		string		false	"Sends created on or after this date (YYYY-MM-DD, Europe/Istanbul) or RFC 3339 time (encode + as %2B; a space where + was is read as +)"
//	@Param			to			query		string		false	"Sends created on or before this date (YYYY-MM-DD, Europe/Istanbul, the whole day) or RFC 3339 time (encode + as %2B)"
//	@Param			kind		query		[]string	false	"Sends of any of these kinds, comma separated (kind=bulk,single) or repeated (kind=bulk&kind=single): bulk (a list, a group, a Forms source, an approved send, a News send), system (mail a service or SkyNotify sent), single (a person's single mail). kind=bulk,single is what people sent."	Enums(bulk,single,system)	collectionFormat(csv)
//	@Param			template_id	query		string		false	"Sends of this template"																																																																		format(uuid)
//	@Param			list_id		query		string		false	"Sends to this list or Keycloak group (mail_list_id)"																																																											format(uuid)
//	@Param			sent_by		query		string		false	"Sends by this sender (the sender's sub, as sent_by returns it)"
//	@Param			source		query		string		false	"Sends of this News record, the extra sends to who was missing included: news:<slug>, as source.ref returns it"
//	@Param			_sort		query		string		false	"Order"		Enums(created_at,open_rate)	default(created_at)
//	@Param			_order		query		string		false	"Direction"	Enums(asc,desc)				default(desc)
//	@Success		200			{array}		handlers.MailTaskItem
//	@Header			200			{integer}	X-Total-Count		"Number of sends matching the filter"
//	@Failure		400			{object}	apperrors.Problem	"Bad Request"
//	@Failure		403			{object}	apperrors.Problem	"Forbidden"
//	@Failure		500			{object}	apperrors.Problem	"Internal Server Error"
//	@ID				listMailTasks
//	@Security		keycloak
//	@Router			/mail_tasks [get]
func (h *mailHandlerImpl) GetTasks(c fiber.Ctx) error {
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

	count, err := h.db.CountMailTaskSends(c.Context(), query.filter)
	if err != nil {
		return err
	}

	c.Response().Header.Set("X-Total-Count", strconv.FormatInt(count, 10))
	items, err := h.mailTaskItems(c.Context(), sends)
	if err != nil {
		return err
	}
	return c.JSON(items)
}

// GetTask godoc
//
//	@Summary		Get a mail task by ID
//	@Description	Get details of a specific mail task by its ID, with its derived status, recipients by status and audience, as the send list shows it, and its failed recipients by class (failures; docs/delivery-failures.md), with retryable (the recipients a retry of its failures would put back now), retryable_uncertain (the uncertain ones include_uncertain would add) and retry_rounds. A News send's source also carries current_version, the record's version now, read from the CMS within 2 seconds (null when it cannot be read), and current_state, whether the CMS has it published, no longer has it or did not answer (the list never reads either). uncertain counts the recipients whose mail may have gone out: a bulk send began and its process went away before writing the outcome; they are never sent again on their own. Counts only. channels says where the send went; inbox is the text of its inbox items (null for none, and once the send's content is cleared) and inbox_counts how many were written and why others got none. No one's item, and whether it was read, is shown.
//	@Tags			Mail gönderimleri
//	@Produce		json
//	@Param			id	path		string	true	"Task ID"
//	@Success		200	{object}	handlers.MailTaskDetail
//	@Failure		400	{object}	apperrors.Problem	"Bad Request"
//	@Failure		403	{object}	apperrors.Problem	"Forbidden"
//	@Failure		404	{object}	apperrors.Problem	"Not Found"
//	@Failure		500	{object}	apperrors.Problem	"Internal Server Error"
//	@ID				getMailTask
//	@Security		keycloak
//	@Router			/mail_tasks/{id} [get]
func (h *mailHandlerImpl) GetTask(c fiber.Ctx) error {
	id, err := pathID(c, "id")
	if err != nil {
		return err
	}

	sends, err := h.db.ListMailTaskSends(c.Context(), database.ListMailTaskSendsParams{
		TaskID: &id,
		Limit:  1,
	})
	if err != nil {
		return err
	}
	if len(sends) == 0 {
		return pgx.ErrNoRows
	}
	classes, err := h.db.CountMailTaskFailureClasses(c.Context(), id)
	if err != nil {
		return err
	}
	failures := failureCountsOf(classes)
	retry, err := h.db.GetMailTaskRetryState(c.Context(), database.GetMailTaskRetryStateParams{
		ID: id, WindowDays: retryWindowDays, MaxManualRetries: maxManualRetries,
	})
	if err != nil {
		return err
	}

	items, err := h.mailTaskItems(c.Context(), sends)
	if err != nil {
		return err
	}
	if source := items[0].Source; source != nil {
		h.readCurrent(c.Context(), source)
	}
	return c.JSON(MailTaskDetail{
		Inbox:              inboxOf[mailer.InboxMessage](sends[0].Inbox),
		InboxCounts:        inboxOf[mailer.InboxCounts](sends[0].InboxCounts),
		MailTaskItem:       items[0],
		Failures:           failures,
		Uncertain:          failures.Uncertain,
		Retryable:          retry.Retryable,
		RetryableUncertain: retry.RetryableUncertain,
		RetryRounds:        int(retry.RetryRounds),
	})
}

// MailTaskDetail is a send as GET /mail_tasks/{id} returns it: the send as
// the list shows it, and its failed recipients by class.
type MailTaskDetail struct {
	MailTaskItem
	// The send's failed recipients by class (docs/delivery-failures.md); each class always present. Their sum is the failed recipients, the skipped ones included.
	Failures FailureCounts `json:"failures"`
	// Recipients whose mail may have gone out: a bulk send began and its process went away before writing the outcome. Never sent again on their own (failures.uncertain).
	Uncertain int64 `json:"uncertain"`
	// The recipients a retry of the send's failures (POST /mail_tasks/{id}/retry-failed) would put back now, the uncertain ones not counted: transient failures of a bulk send not put back 3 times, whose mail is kept, without a Mail attachment, to an address not suppressed. 0 when the send cannot be retried (a single mail, cancelled, its content gone, queued more than 7 days ago).
	Retryable int64 `json:"retryable"`
	// The uncertain recipients a retry with include_uncertain would add now (skynotify:mails:approve; they may get the mail twice): by the same rules as retryable. 0 when the send cannot be retried.
	RetryableUncertain int64 `json:"retryable_uncertain"`
	// How many times the send's failures were retried.
	RetryRounds int `json:"retry_rounds"`
	// What the send's inbox items say; null without the inbox channel, and once the send's content is cleared.
	Inbox *mailer.InboxMessage `json:"inbox" extensions:"x-nullable"`
	// How many inbox items the send wrote and who of its audience got none, by why; null without the inbox channel, and until a scheduled send goes out. Whether an item was read is not told.
	InboxCounts *mailer.InboxCounts `json:"inbox_counts" extensions:"x-nullable"`
}

// FailureCounts counts a send's failed recipients by class
// (mail_queue.failure_class, docs/delivery-failures.md).
type FailureCounts struct {
	// The automatic attempts ran out on a failure worth trying again (a relay's 4xx, a dropped connection, throttling, core not answering).
	Transient int64 `json:"transient"`
	// The same mail would be refused again (the relay's or Graph's refusal of the address, an address that cannot be parsed, a mail too large), or a reason no rule knows.
	Permanent int64 `json:"permanent"`
	// The address is suppressed (a hard bounce, a complaint, an operator's entry); never sent.
	Suppressed int64 `json:"suppressed"`
	// The person said no: a category turned off, an inactive or ambiguous account, the address left the duyuru stream, no contact consent; never sent.
	Preference int64 `json:"preference"`
	// The send mails the same person at another of their addresses (a Forms source's respondent); never sent.
	SamePerson int64 `json:"same_person"`
	// An address in a domain reserved for examples and tests; never sent.
	Reserved int64 `json:"reserved"`
	// The recipient's mail did not render; never sent.
	Render int64 `json:"render"`
	// The send was cancelled while the recipient was pending.
	Cancelled int64 `json:"cancelled"`
	// The mail may have gone out (uncertain).
	Uncertain int64 `json:"uncertain"`
}

func failureCountsOf(rows []database.CountMailTaskFailureClassesRow) FailureCounts {
	var counts FailureCounts
	for _, row := range rows {
		switch row.FailureClass {
		case "transient":
			counts.Transient += row.Count
		case "permanent":
			counts.Permanent += row.Count
		case "suppressed":
			counts.Suppressed += row.Count
		case "preference":
			counts.Preference += row.Count
		case "same_person":
			counts.SamePerson += row.Count
		case "reserved":
			counts.Reserved += row.Count
		case "render":
			counts.Render += row.Count
		case "cancelled":
			counts.Cancelled += row.Count
		case "uncertain":
			counts.Uncertain += row.Count
		}
	}
	return counts
}

// GetTaskQueueItems godoc
//
//	@Summary		Get mail queue items for a task
//	@Description	Get a send's recipients, one queue row each, newest first with the row id breaking ties so pages neither repeat nor skip a recipient. The status filter keeps only recipients in that queue status, or with skipped the failed ones that were not sent on purpose (a reserved domain, a suppressed or unsubscribed address, a preference, a cancelled send: the rows that never make the send read failed); with not_reached the mail that was tried and did not reach (every other failed row, and a sent one that came back, undelivered); failed still lists every failed row, skipped ones included. q keeps the recipients whose address or name contains it (any case, Turkish capitals included; I, ı, İ and i alike). X-Total-Count counts the filtered recipients.
//	@Tags			Mail gönderimleri
//	@Produce		json
//	@Param			id		path		string	true	"Task ID"
//	@Param			_start	query		int		false	"Start index"
//	@Param			_end	query		int		false	"End index"
//	@Param			status	query		string	false	"Recipient queue status, skipped or not_reached"	Enums(pending,processing,sent,failed,skipped,not_reached)
//	@Param			q		query		string	false	"Part of an address or a name (at most 200 characters)"
//	@Success		200		{array}		handlers.QueueItem
//	@Header			200		{integer}	X-Total-Count		"Number of recipients matching the filter"
//	@Failure		400		{object}	apperrors.Problem	"Bad Request"
//	@Failure		403		{object}	apperrors.Problem	"Forbidden"
//	@Failure		500		{object}	apperrors.Problem	"Internal Server Error"
//	@ID				listMailTaskQueueItems
//	@Security		keycloak
//	@Router			/mail_tasks/{id}/queue [get]
func (h *mailHandlerImpl) GetTaskQueueItems(c fiber.Ctx) error {
	id, err := pathID(c, "id")
	if err != nil {
		return err
	}

	filter, err := parseRecipientListFilter(c.Query("status"))
	if err != nil {
		return err
	}
	search, ok := searchParam(c.Query("q"))
	if !ok {
		return errSearchTooLong
	}

	limit, offset := getPaginationParams(c)

	items, err := h.db.GetMailQueueItemsByTaskId(c.Context(), database.GetMailQueueItemsByTaskIdParams{
		TaskID:     id,
		Limit:      limit,
		Offset:     offset,
		Status:     filter.status,
		Skipped:    filter.skipped,
		NotReached: filter.notReached,
		Search:     search,
	})
	if err != nil {
		return err
	}

	count, err := h.db.CountMailQueueItemsByTaskId(c.Context(), database.CountMailQueueItemsByTaskIdParams{
		TaskID:     id,
		Status:     filter.status,
		Skipped:    filter.skipped,
		NotReached: filter.notReached,
		Search:     search,
	})
	if err != nil {
		return err
	}

	queued, err := queueItemsOf(c.Context(), h.db, items)
	if err != nil {
		return err
	}

	c.Response().Header.Set("X-Total-Count", strconv.FormatInt(count, 10))
	return c.JSON(queued)
}

// QueueItem is one recipient of a send, with the Mail attachments its mail
// carried (ADR 0082): their name, type and size, never the file, which is
// not kept past the send.
type QueueItem struct {
	database.GetMailQueueItemsByTaskIdRow
	// A failed recipient's class (docs/delivery-failures.md): transient, permanent, suppressed, preference, same_person, reserved, render, cancelled or uncertain (the mail may have gone out; never sent again on its own). Null unless status is failed.
	FailureClass *string `json:"failure_class" enums:"transient,permanent,suppressed,preference,same_person,reserved,render,cancelled,uncertain"`
	// Why the mail did not reach an undelivered recipient, by its report's codes: no_address (the address does not exist), mailbox_full, mailbox_disabled, unreachable (the recipient's server was not reached in time) or refused (any other refusal). Null unless undelivered.
	UndeliveredReason *string `json:"undelivered_reason" enums:"no_address,mailbox_full,mailbox_disabled,unreachable,refused"`
	// The mail's attachments, by name, type and size; [] when it had none.
	Attachments []AttachmentInfo `json:"attachments"`
}

// undeliveredReason names the report an undelivered row's undelivered_reason
// column holds (GetMailQueueItemsByTaskId): its kind and code.
func undeliveredReason(report string) *string {
	if report == "" {
		return nil
	}
	kind, status, _ := strings.Cut(report, " ")
	reason := dsn.FailureReason(dsn.Kind(kind), status)
	return &reason
}

// queueItemsOf is items with their attachments, read for the page at once.
func queueItemsOf(ctx context.Context, db *database.Store, items []database.GetMailQueueItemsByTaskIdRow) ([]QueueItem, error) {
	out := make([]QueueItem, len(items))
	if len(items) == 0 {
		return out, nil
	}
	ids := make([]uuid.UUID, len(items))
	for i, item := range items {
		out[i].GetMailQueueItemsByTaskIdRow = item
		if item.FailureClass != "" {
			class := item.FailureClass
			out[i].FailureClass = &class
		}
		out[i].UndeliveredReason = undeliveredReason(item.UndeliveredReason)
		ids[i] = item.ID
	}
	files, err := db.ListMailAttachmentInfo(ctx, ids)
	if err != nil {
		return nil, err
	}
	byRow := make(map[uuid.UUID][]AttachmentInfo, len(files))
	for _, f := range files {
		byRow[f.QueueID] = append(byRow[f.QueueID], AttachmentInfo{Filename: f.Filename, ContentType: f.ContentType, Size: f.SizeBytes})
	}
	for i := range out {
		if out[i].Attachments = byRow[out[i].ID]; out[i].Attachments == nil {
			out[i].Attachments = []AttachmentInfo{}
		}
	}
	return out, nil
}
