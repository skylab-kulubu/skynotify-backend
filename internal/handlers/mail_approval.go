package handlers

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/skynotify-backend/internal/apperrors"
	"github.com/skylab-kulubu/skynotify-backend/internal/database"
	"github.com/skylab-kulubu/skynotify-backend/internal/keycloak"
	"github.com/skylab-kulubu/skynotify-backend/internal/mailer"
	"github.com/skylab-kulubu/skynotify-backend/internal/requests"
	"github.com/skylab-kulubu/skynotify-backend/internal/teams"
)

// Mail onayı (ADR-0031, CONTEXT.md): a send a User without send permission
// submits, held in SkyNotify until an approver decides it. The rules are
// Yusuf's (ticket 18):
//
//   - an approver holds MailApproverRole, a client role apart from sending;
//   - a request undecided seven days after it was last submitted expires, its
//     submitter is told, and it never goes out;
//   - a rejection carries a reason; the submitter may edit and resubmit, and
//     the rejection stays in the record;
//   - an approver may edit the variables, then send the edit at once or
//     return it to the submitter, who accepts it — and it goes out — or
//     declines it and may resubmit. Every edit is recorded and told to the
//     submitter; an approval without one sends the request as submitted.
//
// A request goes to a mailing list or to 1..100 people (Yusuf, 2026-09-24);
// the approver decides it once, and each person gets a send of their own.
//
// Submitting takes reading what is submitted (Yusuf, 2026-09-24): the
// template, and the list when it goes to one. No role of its own is needed:
// the one thing that makes a send need approval is that its author lacks send
// permission, which is exactly who the ADR is for.
const (
	// MailApproverRole is the client role of an approver (ticket 18, decision 1).
	MailApproverRole = "skynotify:mails:approve"
	// What submitting a request takes, besides skynotify:access (ticket 21 /
	// Yusuf's decision, 2026-09-24: submitting needs reading what is submitted).
	templatesReadRole = "skynotify:templates:read"
	listsReadRole     = "skynotify:lists:read"
	// How long a submission waits for a decision (ticket 18, decision 2).
	mailApprovalDeadline = 7 * 24 * time.Hour
	// All the time a notification gives Keycloak to name the approvers, or a
	// group's name and size, however many calls that takes.
	approvalKeycloakBudget = 5 * time.Second
	// The System templates the notifications are sent with, seeded from
	// skynotify-frontend's emails/.
	approvalRequestedKey = "mail.approval-requested"
	approvalResolvedKey  = "mail.approval-resolved"
	// Where the SkyNotify UI is when SKYNOTIFY_UI_URL does not say.
	DefaultSkyNotifyUIURL = "https://notify.yildizskylab.com"
	// Who sends the mail SkyNotify sends of its own accord: an expiry's notice.
	skynotifySender = "skynotify"
)

var (
	errApprovalTemplateUnavailable = apperrors.New(
		"mail_approval.template_unavailable",
		"The template is unknown or archived, or has no published version to send.",
		fiber.StatusUnprocessableEntity,
	)
	errApprovalAudienceUnavailable = apperrors.New(
		"mail_approval.audience_unavailable",
		"The mailing list is unknown or archived, or the Keycloak group is gone.",
		fiber.StatusUnprocessableEntity,
	)
	errApprovalAudienceEmpty = apperrors.New(
		"mail_approval.audience_empty",
		"The mailing list has no one to send to.",
		fiber.StatusConflict,
	)
	errApprovalVariablesMissing = apperrors.New(
		"mail_approval.required_variables_missing",
		"A Required variable of the template has no value. params.missing names each, with why it is required.",
		fiber.StatusUnprocessableEntity,
	)
	errApprovalUnrenderable = apperrors.New(
		"mail_approval.unrenderable",
		"The template does not render with these variables. params.error is the renderer's message.",
		fiber.StatusUnprocessableEntity,
	)
	errApprovalBusy = apperrors.New(
		"mail_approval.busy",
		"Someone else is acting on this request right now. Reload it and try again.",
		fiber.StatusConflict,
	)
	errApprovalChanged = apperrors.New(
		"mail_approval.changed",
		"The request changed while this action was being prepared. Reload it and try again.",
		fiber.StatusConflict,
	)
	errApprovalExpired = apperrors.New(
		"mail_approval.expired",
		"The request was undecided for seven days and has expired. It will never be sent.",
		fiber.StatusConflict,
	)
	errApprovalState = apperrors.New(
		"mail_approval.state_conflict",
		"The request is not in a state this action applies to. params.state is its state, params.allowed the states the action applies to.",
		fiber.StatusConflict,
	)
	errApprovalTemplateRepublished = apperrors.New(
		"mail_approval.template_republished",
		"The template has published another version since the request was submitted, so sending it would not send what was submitted. Reject it; the submitter can resubmit it on the version published now.",
		fiber.StatusConflict,
	)
	errApprovalNotSubmitter = apperrors.New(
		"mail_approval.not_submitter",
		"Only the request's submitter can do this.",
		fiber.StatusForbidden,
	)
	errApprovalNoEdit = apperrors.New(
		"mail_approval.no_edit",
		"The variables are the request's own. An approver returns a request to its submitter only with an edit.",
		fiber.StatusUnprocessableEntity,
	)
)

// atSend is err as a check at send time refuses: the world changed since the
// values were accepted, which is a conflict, not a bad request.
func atSend(err *apperrors.AppError) *apperrors.AppError {
	conflict := *err
	conflict.Status = fiber.StatusConflict
	return &conflict
}

// MailApprovalPerson is someone as their token named them when they acted.
type MailApprovalPerson struct {
	Sub  string  `json:"sub"`
	Name *string `json:"name"`
}

// MailApprovalSubmitter is who submitted a request, and the address their
// token carried, where the decision is mailed.
type MailApprovalSubmitter struct {
	Sub   string  `json:"sub"`
	Name  *string `json:"name"`
	Email *string `json:"email"`
}

// MailApprovalTemplate is the template a request sends and the version of it
// that was published when the request was last submitted: the one previewed,
// and the only one it is sent as.
type MailApprovalTemplate struct {
	ID        uuid.UUID `json:"id"`
	VersionID uuid.UUID `json:"version_id"`
	Name      string    `json:"name"`
	Key       *string   `json:"key"`
	// The template has published another version since: approving or accepting is refused (mail_approval.template_republished) until the submitter resubmits.
	Republished bool `json:"republished"`
}

// MailApprovalChange is one thing an edit or a resubmission changed.
type MailApprovalChange struct {
	// variable: a variable's value; template: the template or its version ({id, version_id}); audience: who it goes to ({mail_list_id} or {recipients: [{email, full_name}]}; changes recorded before a request could go to several people hold {recipient_email, recipient_full_name}).
	Field string `json:"field" enums:"variable,template,audience"`
	// The variable's name; null for the template and the audience.
	Name *string `json:"name"`
	// The value before; null when there was none.
	Before json.RawMessage `json:"before" swaggertype:"object"`
	// The value after; null when there is none.
	After json.RawMessage `json:"after" swaggertype:"object"`
}

// MailApprovalEvent is one thing that happened to a request.
type MailApprovalEvent struct {
	// 1, 2, 3… in the order they happened.
	Seq int `json:"seq"`
	// submitted, resubmitted and accepted, declined are the submitter's; edited, returned, approved, rejected an approver's; expired SkyNotify's.
	Kind string `json:"kind" enums:"submitted,resubmitted,edited,returned,accepted,declined,approved,rejected,expired"`
	// Who did it; null when SkyNotify expired the request.
	Actor *MailApprovalPerson `json:"actor"`
	// A rejection's reason, or the note an approver or the submitter left.
	Note *string `json:"note"`
	// What an edit or a resubmission changed; empty for every other event.
	Changes []MailApprovalChange `json:"changes"`
	// The send an approval or an acceptance queued; the first, when it queued one per person — the request's task_ids has them all.
	TaskID *uuid.UUID `json:"task_id"`
	At     time.Time  `json:"at"`
}

// MailApprovalItem is a request as the list shows it. Its audience reads as a
// send's does.
type MailApprovalItem struct {
	ID uuid.UUID `json:"id"`
	// pending: awaiting an approver; returned: an approver's edit awaits the submitter; approved: sent; rejected: refused with a reason, the submitter may resubmit; declined: the submitter refused an approver's edit and may resubmit; expired: undecided seven days after it was submitted, never sent.
	State     string                `json:"state" enums:"pending,returned,approved,rejected,declined,expired"`
	Submitter MailApprovalSubmitter `json:"submitter"`
	Template  MailApprovalTemplate  `json:"template"`
	Audience  SendAudience          `json:"audience"`
	// The people it goes to, in the order submitted; empty when it goes to a mailing list. audience reads as a send's: single for one person, whom recipient_email and recipient_full_name name too; people for several.
	Recipients []MailApprovalRecipient `json:"recipients"`
	// The variables it is sent with: as submitted, or as an approver edited them.
	BodyVariables json.RawMessage `json:"body_variables" swaggertype:"object"`
	CreatedAt     time.Time       `json:"created_at"`
	// When it was last submitted; its deadline is seven days on.
	SubmittedAt time.Time `json:"submitted_at"`
	// Pending or returned past this, it expires.
	DeadlineAt time.Time `json:"deadline_at"`
	UpdatedAt  time.Time `json:"updated_at"`
	// The sends, once approved, in order: a list's one, or one per person, task_ids[i] to recipients[i]; for Team mail one per Team that had anyone to send to, in path order. Empty until then.
	TaskIDs []uuid.UUID `json:"task_ids"`
	// Team mail: the Teams it goes to, in path order, each its own send with category team:<id>:duyuru; audience then names the first as a Keycloak group, and category is the first's. Empty when it is not Team mail.
	TeamIDs []uuid.UUID `json:"team_ids"`
	// What happened to it last.
	LastEvent *MailApprovalEvent `json:"last_event"`
	// The submitter asked for open and click tracking, with SkyNotify's tracking on then and a template that may be tracked (not System, not sensitive), or it was submitted while SkyNotify tracked every person's send; the approved send gets it if that still holds. Approved while SkyNotify tracks every person's send, it is tracked whatever this says, islem too.
	Tracking bool `json:"tracking"`
	// The purpose of the send once approved, as submitted. Null for a request submitted while SkyNotify's purposes were off: approved while they are on, it goes as duyuru, club:duyuru.
	SendPurposeFields
}

// MailApprovalRecipient is someone a request goes to, or a preview is
// rendered for.
type MailApprovalRecipient struct {
	// Empty when the submitter knows only the address.
	FullName string `json:"full_name"`
	Email    string `json:"email"`
}

// MailApprovalPreview is the mail the request would queue, rendered by the
// mailer from the template version it is pinned to: its first person's, or —
// for a list, whose members each get their own — the submitter's, as if they
// were on it.
type MailApprovalPreview struct {
	Subject string `json:"subject"`
	// The whole mail as HTML: operators' template markup with the submitted values. Show it only in a sandboxed iframe (sandbox with no allow-scripts or allow-same-origin), never in the page itself.
	HTML        string                `json:"html"`
	PlainText   string                `json:"plain_text"`
	RenderedFor MailApprovalRecipient `json:"rendered_for"`
}

// MailApprovalNotification is the mail an action sent about itself: to every
// approver when a request is submitted, to the submitter when it is decided.
type MailApprovalNotification struct {
	// The System template it was sent with.
	TemplateKey string `json:"template_key" enums:"mail.approval-requested,mail.approval-resolved"`
	// How many people it was queued to.
	Notified int `json:"notified"`
	// Why it reached no one or fewer than it was for: no_approvers (no one holding skynotify:mails:approve has an address), approver_lookup_failed (Keycloak did not say in time), no_address (the submitter's token carried no e-mail), unverified_address (it carried one Keycloak had not verified, which is not used), template_unavailable (the System template is not seeded), enqueue_failed. Null when it reached everyone.
	Problem *string `json:"problem" enums:"no_approvers,approver_lookup_failed,no_address,unverified_address,template_unavailable,enqueue_failed"`
}

// MailApproval is a request whole: as the list shows it, with how many it
// would reach, its preview and whose mail that is (preview_recipient: the
// first person, or for a list the submitter), and everything that happened to
// it. A struct-typed field's comment would become its type's description in
// the OpenAPI document, so preview_recipient is described on Get instead.
type MailApproval struct {
	MailApprovalItem
	// How many it would reach now: its people, a list's members, a Keycloak group's members with an address. Null when Keycloak did not say in time.
	RecipientCount   *int64                `json:"recipient_count"`
	PreviewRecipient MailApprovalRecipient `json:"preview_recipient"`
	// Null when it does not render; preview_error says why.
	Preview      *MailApprovalPreview `json:"preview"`
	PreviewError *string              `json:"preview_error"`
	History      []MailApprovalEvent  `json:"history"`
	// On the answer to an action: the mail it sent about itself. Absent when it sent none.
	Notification *MailApprovalNotification `json:"notification,omitempty"`
	Result       *MailApprovalResult       `json:"result,omitempty"`
}

// MailApprovalHandler serves Mail onayı.
type MailApprovalHandler interface {
	Submit(c fiber.Ctx) error
	List(c fiber.Ctx) error
	Get(c fiber.Ctx) error
	Approve(c fiber.Ctx) error
	Return(c fiber.Ctx) error
	Reject(c fiber.Ctx) error
	Accept(c fiber.Ctx) error
	Decline(c fiber.Ctx) error
	Resubmit(c fiber.Ctx) error
	// ExpireDue expires every undecided request past its deadline that no one
	// is acting on, telling each submitter, and returns how many it expired.
	ExpireDue(ctx context.Context) (int, error)
}

// MailApprovalOptions are what the handler needs besides its stores.
type MailApprovalOptions struct {
	// The Keycloak client whose MailApproverRole makes an approver: skynotify.
	ClientID string
	// The SkyNotify UI the notifications link to; DefaultSkyNotifyUIURL when empty.
	UIURL string
	// The clock; time.Now when nil.
	Now func() time.Time
	// Teams says which Teams a person leads (core); nil while Team mail is
	// off (SKYNOTIFY_TEAM_SEND).
	Teams teams.Reader
}

type mailApprovalHandlerImpl struct {
	db       *database.Store
	mailer   mailer.Transactional
	kc       keycloak.Client
	clientID string
	uiURL    string
	now      func() time.Time
	teams    teams.Reader
}

// NewMailApprovalHandler serves Mail onayı. An approved send is queued with
// mail's Queue, in the approval's own transaction; the notifications go
// through mail's pool methods once the action has committed.
func NewMailApprovalHandler(db *database.Store, mail mailer.Transactional, kc keycloak.Client, opts MailApprovalOptions) MailApprovalHandler {
	h := &mailApprovalHandlerImpl{
		db:       db,
		mailer:   mail,
		kc:       kc,
		clientID: opts.ClientID,
		uiURL:    strings.TrimRight(strings.TrimSpace(opts.UIURL), "/"),
		now:      opts.Now,
		teams:    opts.Teams,
	}
	if h.uiURL == "" {
		h.uiURL = DefaultSkyNotifyUIURL
	}
	if h.now == nil {
		h.now = time.Now
	}
	return h
}

// Submit godoc
//
//	@Summary		Gönderimi onaya sun
//	@Description	Doldurulmuş bir gönderimi onaya sunar; skynotify:mails:approve rolünü taşıyan biri onaylayana kadar hiçbir e-posta gitmez. Gövde bir şablon ve tek bir alıcı kitlesi taşır: mail_list_id (liste ya da Keycloak grubu), recipients (1–100 kişi, her adres bir kez; her kişiye ayrı gönderim), form_source_id (çağıranın hazırladığı Forms kaynağı) ya da team_ids (Ekip e-postası). İstek şablonun yayımlanmış sürümüne bağlanır; şablonun her zorunlu değişkeninin değeri olmalı ve şablon bu değerlerle işlenebilmeli.
//	@Description	İstek yedi gün bekler; o sürede karar verilmezse süresi dolar ve gönderilmez. Gönderim amacı islem yalnız kişilere ya da Forms kaynağına gönderilebilir; amacı yazılmayan istek duyurudur (club:duyuru). Aynı Forms kaynağıyla birebir aynı istek tekrar gelirse, kaynağın süresi dolduktan sonra da, 200 ve aynı istek döner. Onaylayanlara bildirim e-postası gider; gidip gitmediği yanıttaki notification alanındadır, istek her durumda kaydedilir.
//	@Description
//	@Description	Yetki: skynotify:templates:read rolü; listeye gönderimde ayrıca skynotify:lists:read rolü (Forms kaynağı ve Ekip e-postası için gerekmez). Serbest duyuru şablonuyla (free.basic) gönderilen Ekip e-postası skynotify:templates:read rolünü de istemez. skynotify:access rolü olmayan ekip lideri yalnız kendi ekiplerine, serbest duyuru şablonuyla Ekip e-postası sunabilir.
//	@Tags			Gönderim onayı
//	@Accept			json
//	@Produce		json
//	@Param			send	body		requests.SubmitMailApproval	true	"Gönderim"
//	@Success		201		{object}	handlers.MailApproval		"Bekleyen istek; onaylayanlara bildirimin sonucu notification alanında"
//	@Success		200		{object}	handlers.MailApproval		"Aynı Forms kaynağıyla birebir aynı tekrar istek: ilk istek"
//	@Failure		400		{object}	apperrors.Problem			"Gövde geçersiz (validation.error; params.errors alan ve kodları verir), istek ek dosya almaz (attachment.not_allowed) ya da amaç ve kategori geçersiz (mail_task.purpose_required, mail_task.commercial_content_not_allowed, mail_task.purpose_invalid, mail_task.purpose_not_allowed, mail_task.category_not_allowed, mail_task.transactional_statement_required, mail_task.category_required, mail_task.category_invalid)"
//	@Failure		403		{object}	apperrors.Problem			"Gerekli rol yok (server.forbidden; params.missing_roles eksik rolleri verir)"
//	@Failure		404		{object}	apperrors.Problem			"Forms kaynağı yok ya da çağıranın değil"
//	@Failure		409		{object}	apperrors.Problem			"Forms kaynağı geçersiz kılınmış, başka bir istekte kullanılmış ya da meşgul"
//	@Failure		410		{object}	apperrors.Problem			"Kullanılmamış kaynağın süresi dolmuş (form_source.expired); alıcı kitlesi yeniden hazırlanmalı"
//	@Failure		422		{object}	apperrors.Problem			"Şablon kullanılamıyor (mail_approval.template_unavailable), alıcı kitlesi kullanılamıyor (mail_approval.audience_unavailable), zorunlu değişken eksik (mail_approval.required_variables_missing; params.missing) ya da şablon işlenemiyor (mail_approval.unrenderable; params.error)"
//	@Failure		500		{object}	apperrors.Problem			"Sunucu hatası"
//	@ID				submitMailApproval
//	@Security		keycloak
//	@Router			/mail_approvals [post]
func (h *mailApprovalHandlerImpl) Submit(c fiber.Ctx) error {
	caller, err := approvalCallerOf(c)
	if err != nil {
		return err
	}
	// A Leader without skynotify:access submits Team mail only.
	if caller.teamSeat && !teamsNamedIn(c.Body()) {
		return errAccessRequired()
	}
	// Reading the template is needed whatever the body holds, so its lack is
	// told before the body is checked — with the list's too, when the body
	// names one. Team mail's free announcement needs no template read role,
	// whoever sends it (teamSend, mayRead).
	if !caller.has(templatesReadRole) && !teamsNamedIn(c.Body()) {
		return caller.mayRead(listNamedIn(c.Body()))
	}
	var params requests.SubmitMailApproval
	if err := bindBody(c, &params); err != nil {
		return err
	}
	if params.HasAttachments() {
		return errAttachmentsNotAllowed
	}
	send, err := approvalSendOf(params)
	if err != nil {
		return err
	}
	if len(send.teamIDs) > 0 {
		if send, err = h.teamSend(c.Context(), caller, send); err != nil {
			return err
		}
	}
	if err := caller.mayRead(send); err != nil {
		return err
	}
	if len(send.teamIDs) == 0 {
		if send.purpose, err = h.approvalPurpose(c.Context(), send); err != nil {
			return err
		}
	}
	if send.formSourceID != nil {
		if err := bindFormSourceBody(c, &params); err != nil {
			return err
		}
		return h.submitFormSource(c, caller, params, send)
	}
	checked, err := h.checkSend(c.Context(), send, caller.recipient())
	if err != nil {
		return err
	}

	now := h.now()
	var id uuid.UUID
	err = h.db.InTx(c.Context(), func(q *database.Queries) error {
		created, err := q.CreateMailApproval(c.Context(), database.CreateMailApprovalParams{
			SubmitterSub:             caller.sub,
			SubmitterName:            caller.name,
			SubmitterEmail:           caller.email,
			SubmitterEmailUnverified: caller.emailUnverified,
			TemplateID:               checked.template.ID,
			TemplateVersionID:        checked.versionID,
			MailListID:               send.mailListID,
			BodyVariables:            send.variables,
			At:                       now,
			DeadlineAt:               now.Add(mailApprovalDeadline),
			TrackingRequested:        operatorTracking(c.Context(), h.mailer, send.tracking, checked.template.ID, send.mailListID),
			Purpose:                  send.purpose.Purpose,
			Category:                 send.purpose.Category,
			TransactionalStatement:   send.purpose.TransactionalStatement,
			CommercialContentAbsent:  send.purpose.CommercialContentAbsent,
			OwnEventStatement:        send.purpose.OwnEventStatement,
			TeamIds:                  send.teamIDs,
		})
		if err != nil {
			return err
		}
		id = created.ID
		if err := setRecipients(c.Context(), q, id, send.recipients); err != nil {
			return err
		}
		_, err = q.RecordMailApprovalEvent(c.Context(), database.RecordMailApprovalEventParams{
			ApprovalID: id,
			Kind:       database.MailApprovalEventKindSubmitted,
			ActorSub:   &caller.sub,
			ActorName:  caller.name,
			At:         now,
		})
		return err
	})
	if err != nil {
		return err
	}

	view, err := h.db.GetMailApproval(c.Context(), id)
	if err != nil {
		return err
	}
	notification := h.deliver(c.Context(), view, approvalNotice{kind: noticeRequested, by: caller.sub})
	answer, err := h.approval(c.Context(), view)
	if err != nil {
		return err
	}
	answer.Notification = notification
	return c.Status(fiber.StatusCreated).JSON(answer)
}

// List godoc
//
//	@Summary		Onay isteklerini listele
//	@Description	Onay isteklerini en yeni sunulan başta listeler; X-Total-Count süzgece uyan istek sayısını verir. Onaylayan ya da skynotify:mails:read rolünü taşıyan kişi herkesin isteklerini görür, mine=true ile yalnız kendininkileri; öteki kişiler yalnız kendi isteklerini görür. Süresi geçmiş ama henüz kapatılmamış istek expired olarak listelenir ve süzülür.
//	@Description
//	@Description	Yetki: skynotify:access rolü ya da ekip liderliği; herkesin isteklerini görmek için skynotify:mails:approve ya da skynotify:mails:read rolü (yalnız okur).
//	@Tags			Gönderim onayı
//	@Produce		json
//	@Param			state	query		string	false	"Yalnız bu durumdaki istekler"	Enums(pending,returned,approved,rejected,declined,expired)
//	@Param			mine	query		bool	false	"true ise yalnız çağıranın istekleri"
//	@Param			q		query		string	false	"Şablon adında, anahtarında ya da konusunda, liste adında, Forms formunun başlığında ya da isteyenin adında geçen metin, en çok 200 karakter"
//	@Param			_start	query		int		false	"Başlangıç sırası"
//	@Param			_end	query		int		false	"Bitiş sırası"
//	@Success		200		{array}		handlers.MailApprovalItem
//	@Header			200		{integer}	X-Total-Count		"Süzgece uyan istek sayısı"
//	@Failure		400		{object}	apperrors.Problem	"Bilinmeyen durum (validation.error)"
//	@Failure		403		{object}	apperrors.Problem	"Yetki yok"
//	@Failure		500		{object}	apperrors.Problem	"Sunucu hatası"
//	@ID				listMailApprovals
//	@Security		keycloak
//	@Router			/mail_approvals [get]
func (h *mailApprovalHandlerImpl) List(c fiber.Ctx) error {
	caller, err := approvalCallerOf(c)
	if err != nil {
		return err
	}
	state, err := parseApprovalState(c.Query("state"))
	if err != nil {
		return err
	}
	var submitter *string
	if !caller.seesEveryRequest() || c.Query("mine") == "true" {
		submitter = &caller.sub
	}
	search, ok := searchParam(c.Query("q"))
	if !ok {
		return errSearchTooLong
	}

	now := h.now()
	limit, offset := getPaginationParams(c)
	rows, err := h.db.ListMailApprovals(c.Context(), database.ListMailApprovalsParams{
		Limit: limit, Offset: offset, SubmitterSub: submitter, State: state, AsOf: now, Search: search,
	})
	if err != nil {
		return err
	}
	count, err := h.db.CountMailApprovals(c.Context(), database.CountMailApprovalsParams{SubmitterSub: submitter, State: state, AsOf: now, Search: search})
	if err != nil {
		return err
	}

	views := make([]database.GetMailApprovalRow, len(rows))
	ids := make([]uuid.UUID, len(rows))
	for i, row := range rows {
		views[i] = database.GetMailApprovalRow(row)
		ids[i] = row.MailApproval.ID
	}
	lastEvents, err := h.db.ListLastMailApprovalEvents(c.Context(), ids)
	if err != nil {
		return err
	}
	last := make(map[uuid.UUID]MailApprovalEvent, len(lastEvents))
	for _, event := range lastEvents {
		last[event.ApprovalID] = approvalEventOf(event)
	}
	names := h.approvalGroupNames(c.Context(), views)

	items := make([]MailApprovalItem, len(views))
	for i, view := range views {
		var lastEvent *MailApprovalEvent
		if event, ok := last[view.MailApproval.ID]; ok {
			lastEvent = &event
		}
		items[i] = approvalItem(view, names, lastEvent, now)
	}
	c.Response().Header.Set("X-Total-Count", strconv.FormatInt(count, 10))
	return c.JSON(items)
}

// Get godoc
//
//	@Summary		Onay isteğini getir
//	@Description	İsteği bütünüyle döndürür: kaç kişiye ulaşacağı, bağlı olduğu şablon sürümüyle işlenmiş önizlemesi ve geçmişi. preview.html şablonu yazanın HTML'idir; yalnız korumalı (sandbox) bir iframe içinde gösterilmelidir. preview_recipient önizlemenin kimin adına işlendiğidir: kişilere gönderimde ilk kişi, listede isteyen kişi.
//	@Description	Onaylanmış istekte result alanı gönderimlerin toplamlarını verir (gönderilen, atlanan, başarısız, bekleyen; takip edilen gönderimlerin açılma ve tıklama toplamları); kişi adı taşımaz. Toplamlar zamanında okunamazsa result, açılma ve tıklamalar okunamazsa tracking boş döner. Süresi geçmiş istek expired olarak okunur.
//	@Description
//	@Description	Yetki: skynotify:mails:approve ya da skynotify:mails:read rolü (yalnız okur) ya da isteği sunan kişi. Öteki kişilere 404 döner.
//	@Tags			Gönderim onayı
//	@Produce		json
//	@Param			id	path		string	true	"İstek kimliği"
//	@Success		200	{object}	handlers.MailApproval
//	@Failure		403	{object}	apperrors.Problem	"Yetki yok"
//	@Failure		404	{object}	apperrors.Problem	"İstek yok ya da çağıran göremez"
//	@Failure		500	{object}	apperrors.Problem	"Sunucu hatası"
//	@ID				getMailApproval
//	@Security		keycloak
//	@Router			/mail_approvals/{id} [get]
func (h *mailApprovalHandlerImpl) Get(c fiber.Ctx) error {
	caller, err := approvalCallerOf(c)
	if err != nil {
		return err
	}
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return apperrors.ErrStatusNotFound
	}
	view, err := h.db.GetMailApproval(c.Context(), id)
	if err != nil {
		return err
	}
	if !caller.seesEveryRequest() && view.MailApproval.SubmitterSub != caller.sub {
		return apperrors.ErrStatusNotFound
	}
	answer, err := h.approval(c.Context(), view)
	if err != nil {
		return err
	}
	if answer.State == string(database.MailApprovalStateApproved) && len(answer.TaskIDs) > 0 {
		answer.Result = h.result(c, id, answer.TaskIDs)
	}
	return c.JSON(answer)
}

// Approve godoc
//
//	@Summary		İsteği onayla ve gönder
//	@Description	Bekleyen isteği onaylar ve hemen gönderim kuyruğuna alır; gönderen, isteği sunan kişi olarak görünür. body_variables verilirse onaylayanın düzenlemesi gider; her değişen değişken önceki ve yeni değeriyle geçmişe yazılır ve isteyene bildirilir. Listeye tek gönderim, kişilere kişi başına bir gönderim kuyruğa girer; hepsi birlikte girer ya da hiçbiri girmez.
//	@Description	Aynı istek aynı anda başka biri tarafından işleniyorsa 409 mail_approval.busy döner. Onaylanmış isteği düzenlemesiz yeniden onaylamak bir şey göndermez, isteği olduğu gibi döndürür. İsteyene karar e-postası gider. Ekip e-postasında artık liderlik edilmeyen ya da Keycloak'ta olmayan ekip düşülür ve geçmişe yazılır; kalanlar gider.
//	@Description
//	@Description	Yetki: skynotify:mails:approve rolü. Onaylayan kendi isteğini de onaylayabilir.
//	@Tags			Gönderim onayı
//	@Accept			json
//	@Produce		json
//	@Param			id			path		string							true	"İstek kimliği"
//	@Param			approval	body		requests.ApproveMailApproval	false	"Düzenleme ve not; ikisi de isteğe bağlı"
//	@Success		200			{object}	handlers.MailApproval			"Onaylanmış istek; task_ids gönderimleri, notification bildirimin sonucunu verir"
//	@Failure		400			{object}	apperrors.Problem				"Gövde geçersiz (validation.error) ya da ekip kategorisinin ekibi yok (mail_task.category_unknown)"
//	@Failure		403			{object}	apperrors.Problem				"Onaylayan değil"
//	@Failure		404			{object}	apperrors.Problem				"İstek yok"
//	@Failure		409			{object}	apperrors.Problem				"İsteğin durumu uygun değil (mail_approval.state_conflict; params.state, params.allowed), süresi dolmuş (mail_approval.expired), meşgul (mail_approval.busy), değişmiş (mail_approval.changed), şablonun yeni sürümü yayımlanmış (mail_approval.template_republished; params.submitted_version_id, params.published_version_id), şablon ya da alıcı kitlesi kullanılamıyor (mail_approval.template_unavailable, mail_approval.audience_unavailable), kitle boş (mail_approval.audience_empty); Ekip e-postasında isteyen artık hiçbir ekibin lideri değil (mail_approval.team_leadership_lost; istek bu nedenle reddedilir) ya da özellik kapalı (mail_approval.team_mail_off)"
//	@Failure		422			{object}	apperrors.Problem				"Düzenleme zorunlu bir değişkeni boş bırakıyor (mail_approval.required_variables_missing) ya da şablon işlenemiyor (mail_approval.unrenderable)"
//	@Failure		500			{object}	apperrors.Problem				"Sunucu hatası"
//	@Failure		503			{object}	apperrors.Problem				"Alıcıların tercihleri okunamadı (mail_task.preference_unavailable) ya da isteyenin liderlik ettiği ekipler okunamadı (team_mail.leadership_unavailable); Retry-After başlığı döner, hiçbir şey kuyruğa girmez ve istek olduğu gibi kalır"
//	@ID				approveMailApproval
//	@Security		keycloak
//	@Router			/mail_approvals/{id}/approve [post]
func (h *mailApprovalHandlerImpl) Approve(c fiber.Ctx) error {
	var params requests.ApproveMailApproval
	if len(c.Body()) > 0 {
		if err := bindBody(c, &params); err != nil {
			return err
		}
	}
	return h.act(c, approvalAction{
		by:    byApprover,
		from:  []database.MailApprovalState{database.MailApprovalStatePending},
		sends: true,
		repeat: func(a database.MailApproval) bool {
			return a.State == database.MailApprovalStateApproved && params.BodyVariables == nil
		},
		do: func(ctx context.Context, q *database.Queries, a database.MailApproval, caller approvalCaller, prepared approvalPrepared) (approvalNotice, error) {
			a, changes, err := h.edit(ctx, q, a, params.BodyVariables, caller)
			if err != nil {
				return approvalNotice{}, err
			}
			taskIDs, err := h.send(ctx, q, a, prepared)
			if err != nil {
				return approvalNotice{}, err
			}
			if err := h.decide(ctx, q, a, caller, approvalStep{
				state: database.MailApprovalStateApproved, kind: database.MailApprovalEventKindApproved, note: params.Note, taskID: &taskIDs[0],
			}); err != nil {
				return approvalNotice{}, err
			}
			return resolvedNotice(decisionApproved, caller, changes, params.Note), nil
		},
	})
}

// Return godoc
//
//	@Summary		İsteği düzenleyip isteyene geri gönder
//	@Description	Onaylayan bekleyen isteği düzenler ve isteyene geri verir; hiçbir şey gönderilmez. Düzenleme geçmişe yazılır, istek yeni yedi günlük süreyle returned durumuna geçer ve isteyene karar e-postası gider. İsteyen düzenlemeyi kabul ederse gönderim düzenlenmiş haliyle gider; reddederse gitmez. body_variables düzenlemenin tamamıdır ve isteğinkinden farklı olmalıdır.
//	@Description
//	@Description	Yetki: skynotify:mails:approve rolü.
//	@Tags			Gönderim onayı
//	@Accept			json
//	@Produce		json
//	@Param			id		path		string						true	"İstek kimliği"
//	@Param			edit	body		requests.ReturnMailApproval	true	"Düzenleme ve not"
//	@Success		200		{object}	handlers.MailApproval		"Geri gönderilmiş istek; bildirimin sonucu notification alanında"
//	@Failure		400		{object}	apperrors.Problem			"Gövde geçersiz (validation.error)"
//	@Failure		403		{object}	apperrors.Problem			"Onaylayan değil"
//	@Failure		404		{object}	apperrors.Problem			"İstek yok"
//	@Failure		409		{object}	apperrors.Problem			"İsteğin durumu uygun değil (mail_approval.state_conflict), süresi dolmuş (mail_approval.expired) ya da meşgul (mail_approval.busy)"
//	@Failure		422		{object}	apperrors.Problem			"Düzenleme yok (mail_approval.no_edit), zorunlu değişken eksik (mail_approval.required_variables_missing) ya da şablon işlenemiyor (mail_approval.unrenderable)"
//	@Failure		500		{object}	apperrors.Problem			"Sunucu hatası"
//	@ID				returnMailApproval
//	@Security		keycloak
//	@Router			/mail_approvals/{id}/return [post]
func (h *mailApprovalHandlerImpl) Return(c fiber.Ctx) error {
	var params requests.ReturnMailApproval
	if err := bindBody(c, &params); err != nil {
		return err
	}
	return h.act(c, approvalAction{
		by:   byApprover,
		from: []database.MailApprovalState{database.MailApprovalStatePending},
		do: func(ctx context.Context, q *database.Queries, a database.MailApproval, caller approvalCaller, _ approvalPrepared) (approvalNotice, error) {
			a, changes, err := h.edit(ctx, q, a, params.BodyVariables, caller)
			if err != nil {
				return approvalNotice{}, err
			}
			if len(changes) == 0 {
				return approvalNotice{}, errApprovalNoEdit
			}
			// Returning hands the decision to the submitter, who gets seven
			// days of their own to make it.
			deadline := h.now().Add(mailApprovalDeadline)
			if err := h.decide(ctx, q, a, caller, approvalStep{
				state: database.MailApprovalStateReturned, kind: database.MailApprovalEventKindReturned, note: params.Note, deadline: &deadline,
			}); err != nil {
				return approvalNotice{}, err
			}
			return resolvedNotice(decisionReturned, caller, changes, params.Note), nil
		},
	})
}

// Reject godoc
//
//	@Summary		İsteği reddet
//	@Description	Onaylayan bekleyen isteği bir gerekçeyle reddeder; hiçbir şey gönderilmez. İsteyene gerekçeyle birlikte karar e-postası gider; isteyen isteği düzenleyip yeniden sunabilir. Ret istek geçmişinde kalır.
//	@Description
//	@Description	Yetki: skynotify:mails:approve rolü.
//	@Tags			Gönderim onayı
//	@Accept			json
//	@Produce		json
//	@Param			id			path		string						true	"İstek kimliği"
//	@Param			rejection	body		requests.RejectMailApproval	true	"Ret gerekçesi"
//	@Success		200			{object}	handlers.MailApproval		"Reddedilmiş istek; bildirimin sonucu notification alanında"
//	@Failure		400			{object}	apperrors.Problem			"Gerekçe yok ya da boş (validation.error)"
//	@Failure		403			{object}	apperrors.Problem			"Onaylayan değil"
//	@Failure		404			{object}	apperrors.Problem			"İstek yok"
//	@Failure		409			{object}	apperrors.Problem			"İsteğin durumu uygun değil (mail_approval.state_conflict), süresi dolmuş (mail_approval.expired) ya da meşgul (mail_approval.busy)"
//	@Failure		500			{object}	apperrors.Problem			"Sunucu hatası"
//	@ID				rejectMailApproval
//	@Security		keycloak
//	@Router			/mail_approvals/{id}/reject [post]
func (h *mailApprovalHandlerImpl) Reject(c fiber.Ctx) error {
	var params requests.RejectMailApproval
	if err := bindBody(c, &params); err != nil {
		return err
	}
	reason := strings.TrimSpace(params.Reason)
	if reason == "" {
		return blankField("reason")
	}
	return h.act(c, approvalAction{
		by:   byApprover,
		from: []database.MailApprovalState{database.MailApprovalStatePending},
		do: func(ctx context.Context, q *database.Queries, a database.MailApproval, caller approvalCaller, _ approvalPrepared) (approvalNotice, error) {
			if err := h.decide(ctx, q, a, caller, approvalStep{
				state: database.MailApprovalStateRejected, kind: database.MailApprovalEventKindRejected, note: reason,
			}); err != nil {
				return approvalNotice{}, err
			}
			return resolvedNotice(decisionRejected, caller, nil, reason), nil
		},
	})
}

// Accept godoc
//
//	@Summary		Onaylayanın düzenlemesini kabul et ve gönder
//	@Description	İsteyen, onaylayanın geri gönderdiği düzenlemeyi kabul eder; gönderim düzenlenmiş haliyle, onaydaki gibi tek sefer ve bağlı şablon sürümüyle kuyruğa girer. Kişilere giden istekte kişi başına bir gönderim oluşur.
//	@Description
//	@Description	Yetki: isteği sunan kişi. Ekip e-postası olmayan istekte skynotify:access rolü de gerekir.
//	@Tags			Gönderim onayı
//	@Produce		json
//	@Param			id	path		string					true	"İstek kimliği"
//	@Success		200	{object}	handlers.MailApproval	"Onaylanmış istek; task_ids gönderimleri verir"
//	@Failure		403	{object}	apperrors.Problem		"İsteyen değil (mail_approval.not_submitter) ya da skynotify:access rolü yok (server.forbidden; params.missing_roles)"
//	@Failure		404	{object}	apperrors.Problem		"İstek yok ya da çağıran göremez"
//	@Failure		409	{object}	apperrors.Problem		"İsteğin durumu uygun değil (mail_approval.state_conflict), süresi dolmuş (mail_approval.expired), meşgul (mail_approval.busy), değişmiş (mail_approval.changed), şablonun yeni sürümü yayımlanmış (mail_approval.template_republished), şablon ya da alıcı kitlesi kullanılamıyor (mail_approval.template_unavailable, mail_approval.audience_unavailable) ya da kitle boş (mail_approval.audience_empty); Ekip e-postasında onaydaki nedenler"
//	@Failure		500	{object}	apperrors.Problem		"Sunucu hatası"
//	@ID				acceptMailApproval
//	@Security		keycloak
//	@Router			/mail_approvals/{id}/accept [post]
func (h *mailApprovalHandlerImpl) Accept(c fiber.Ctx) error {
	return h.act(c, approvalAction{
		by:    bySubmitter,
		from:  []database.MailApprovalState{database.MailApprovalStateReturned},
		sends: true,
		do: func(ctx context.Context, q *database.Queries, a database.MailApproval, caller approvalCaller, prepared approvalPrepared) (approvalNotice, error) {
			taskIDs, err := h.send(ctx, q, a, prepared)
			if err != nil {
				return approvalNotice{}, err
			}
			return approvalNotice{}, h.decide(ctx, q, a, caller, approvalStep{
				state: database.MailApprovalStateApproved, kind: database.MailApprovalEventKindAccepted, taskID: &taskIDs[0],
			})
		},
	})
}

// Decline godoc
//
//	@Summary		Onaylayanın düzenlemesini reddet
//	@Description	İsteyen, onaylayanın geri gönderdiği düzenlemeyi reddeder; hiçbir şey gönderilmez. İsteyen isteği düzenleyip yeniden sunabilir.
//	@Description
//	@Description	Yetki: isteği sunan kişi.
//	@Tags			Gönderim onayı
//	@Accept			json
//	@Produce		json
//	@Param			id		path		string							true	"İstek kimliği"
//	@Param			decline	body		requests.DeclineMailApproval	false	"Not"
//	@Success		200		{object}	handlers.MailApproval			"Reddedilmiş düzenlemesiyle istek"
//	@Failure		400		{object}	apperrors.Problem				"Gövde geçersiz (validation.error)"
//	@Failure		403		{object}	apperrors.Problem				"İsteyen değil (mail_approval.not_submitter)"
//	@Failure		404		{object}	apperrors.Problem				"İstek yok ya da çağıran göremez"
//	@Failure		409		{object}	apperrors.Problem				"İsteğin durumu uygun değil (mail_approval.state_conflict), süresi dolmuş (mail_approval.expired) ya da meşgul (mail_approval.busy)"
//	@Failure		500		{object}	apperrors.Problem				"Sunucu hatası"
//	@ID				declineMailApproval
//	@Security		keycloak
//	@Router			/mail_approvals/{id}/decline [post]
func (h *mailApprovalHandlerImpl) Decline(c fiber.Ctx) error {
	var params requests.DeclineMailApproval
	if len(c.Body()) > 0 {
		if err := bindBody(c, &params); err != nil {
			return err
		}
	}
	return h.act(c, approvalAction{
		by:   bySubmitter,
		from: []database.MailApprovalState{database.MailApprovalStateReturned},
		do: func(ctx context.Context, q *database.Queries, a database.MailApproval, caller approvalCaller, _ approvalPrepared) (approvalNotice, error) {
			return approvalNotice{}, h.decide(ctx, q, a, caller, approvalStep{
				state: database.MailApprovalStateDeclined, kind: database.MailApprovalEventKindDeclined, note: params.Note,
			})
		},
	})
}

// Resubmit godoc
//
//	@Summary		Reddedilen isteği yeniden sun
//	@Description	Reddedilmiş ya da geri gönderilen düzenlemesi reddedilmiş isteği baştan doldurup yeniden sunar; gövde ilk sunuştaki gibi bütündür. İstek yeni yedi günlük süreyle yeniden bekler ve şablonun o an yayımlanmış sürümüne bağlanır; aynı istek kalır, geçmişi korunur. Onaylayanlara yeniden bildirim e-postası gider.
//	@Description	Forms kaynaklı istekte form_source_id ve alıcılar değişmez; yalnız içerik ya da şablon değişebilir. Kaynağın süresinin dolması var olan isteği bitirmez. Kaynağı değiştirmek ya da listeye veya elle yazılan alıcılara geçmek 409 döner.
//	@Description
//	@Description	Yetki: isteği sunan kişi; roller ilk sunuştaki gibi denetlenir.
//	@Tags			Gönderim onayı
//	@Accept			json
//	@Produce		json
//	@Param			id		path		string						true	"İstek kimliği"
//	@Param			send	body		requests.SubmitMailApproval	true	"Gönderim"
//	@Success		200		{object}	handlers.MailApproval		"Yeniden bekleyen istek; bildirimin sonucu notification alanında"
//	@Failure		400		{object}	apperrors.Problem			"Gövde geçersiz (validation.error), istek ek dosya almaz (attachment.not_allowed) ya da amaç ve kategori geçersiz (mail_task.purpose_required, mail_task.commercial_content_not_allowed, mail_task.purpose_invalid, mail_task.purpose_not_allowed, mail_task.category_not_allowed, mail_task.transactional_statement_required, mail_task.category_required, mail_task.category_invalid)"
//	@Failure		403		{object}	apperrors.Problem			"İsteyen değil (mail_approval.not_submitter) ya da gerekli rol yok (server.forbidden; params.missing_roles)"
//	@Failure		404		{object}	apperrors.Problem			"İstek yok ya da çağıran göremez"
//	@Failure		409		{object}	apperrors.Problem			"İsteğin durumu uygun değil (mail_approval.state_conflict) ya da meşgul (mail_approval.busy)"
//	@Failure		422		{object}	apperrors.Problem			"Şablon kullanılamıyor (mail_approval.template_unavailable), alıcı kitlesi kullanılamıyor (mail_approval.audience_unavailable), zorunlu değişken eksik (mail_approval.required_variables_missing) ya da şablon işlenemiyor (mail_approval.unrenderable)"
//	@Failure		500		{object}	apperrors.Problem			"Sunucu hatası"
//	@ID				resubmitMailApproval
//	@Security		keycloak
//	@Router			/mail_approvals/{id}/resubmit [post]
func (h *mailApprovalHandlerImpl) Resubmit(c fiber.Ctx) error {
	caller, err := approvalCallerOf(c)
	if err != nil {
		return err
	}
	if caller.teamSeat && !teamsNamedIn(c.Body()) {
		return errAccessRequired()
	}
	var params requests.SubmitMailApproval
	if err := bindBody(c, &params); err != nil {
		return err
	}
	if params.HasAttachments() {
		return errAttachmentsNotAllowed
	}
	send, err := approvalSendOf(params)
	if err != nil {
		return err
	}
	if len(send.teamIDs) > 0 {
		// Core is asked before the lock: whether the submitter leads the
		// Teams now. Only the submitter resubmits (act checks it before
		// anything is written).
		if send, err = h.teamSend(c.Context(), caller, send); err != nil {
			return err
		}
	} else if send.purpose, err = h.approvalPurpose(c.Context(), send); err != nil {
		return err
	}
	return h.act(c, approvalAction{
		by:   bySubmitter,
		from: []database.MailApprovalState{database.MailApprovalStateRejected, database.MailApprovalStateDeclined},
		check: func(ctx context.Context, view database.GetMailApprovalRow, caller approvalCaller) (checkedSend, error) {
			if view.MailApproval.FormSourceID != nil || send.formSourceID != nil {
				if view.MailApproval.FormSourceID == nil || send.formSourceID == nil || *view.MailApproval.FormSourceID != *send.formSourceID {
					return checkedSend{}, errFormSourceChanged
				}
				if err := bindFormSourceBody(c, &params); err != nil {
					return checkedSend{}, err
				}
				hydrated := sendOfView(view)
				hydrated.templateID, hydrated.variables, hydrated.tracking = send.templateID, send.variables, false
				hydrated.askedPurpose, hydrated.purpose = send.askedPurpose, send.purpose
				send = hydrated
			}
			if err := caller.mayRead(send); err != nil {
				return checkedSend{}, err
			}
			return h.checkSend(ctx, send, caller.recipient())
		},
		do: func(ctx context.Context, q *database.Queries, a database.MailApproval, caller approvalCaller, prepared approvalPrepared) (approvalNotice, error) {
			return h.resubmit(ctx, q, a, caller, send, prepared.checked)
		},
	})
}
