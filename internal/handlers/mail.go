package handlers

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strconv"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/skylab-kulubu/skynotify-backend/internal/apperrors"
	"github.com/skylab-kulubu/skynotify-backend/internal/database"
	"github.com/skylab-kulubu/skynotify-backend/internal/keycloak"
	"github.com/skylab-kulubu/skynotify-backend/internal/mailer"
	"github.com/skylab-kulubu/skynotify-backend/internal/middlewares"
	"github.com/skylab-kulubu/skynotify-backend/internal/requests"
)

type MailHandler interface {
	CreateFormSource(c fiber.Ctx) error
	GetFormSource(c fiber.Ctx) error
	SendFormSource(c fiber.Ctx) error
	CreateTask(c fiber.Ctx) error
	SendSingle(c fiber.Ctx) error
	GetTasks(c fiber.Ctx) error
	GetTask(c fiber.Ctx) error
	GetTaskQueueItems(c fiber.Ctx) error
	GetQueueItemContent(c fiber.Ctx) error
	GetQueueItem(c fiber.Ctx) error
	FindQueueItem(c fiber.Ctx) error
	ListContentViews(c fiber.Ctx) error
	GetRecipientHistory(c fiber.Ctx) error
	ListTaskEvents(c fiber.Ctx) error
	GetSummary(c fiber.Ctx) error
	GetTrackingMode(c fiber.Ctx) error
	GetTracking(c fiber.Ctx) error
	GetTrackingRecipients(c fiber.Ctx) error
	PauseTask(c fiber.Ctx) error
	ResumeTask(c fiber.Ctx) error
	CancelTask(c fiber.Ctx) error
	RetryFailed(c fiber.Ctx) error
	CountSkips(c fiber.Ctx) error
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
	// Whether the send is tracked. A person's send: it asked for open and click tracking and got it — false when it did not ask, when SkyNotify's tracking is off (GET /mail_tasks/summary tracking_available), or when its template is a System template or sensitive — or SkyNotify tracks every person's send (tracking-mode tracking_always): then true whatever it asked and whatever its template. A service's single mail does not ask: true only when SkyNotify tracks system mail and its recipient is tracked (has an account core lets be tracked).
	Tracking bool `json:"tracking"`
	// The send's purpose: islem or duyuru, as written on the send; null while SkyNotify's purposes are off (GET /mail_tasks/tracking-mode purpose_available false).
	Purpose *string `json:"purpose" enums:"islem,duyuru"`
	// core's category of a duyuru send; null for any other.
	Category *string `json:"category"`
	// true on a send that keeps no record of its recipient (POST /mail_tasks/single erase_after_send): its row is erased when its outcome is written. Left out on every other send.
	EraseAfterSend bool `json:"erase_after_send,omitempty"`
	// How many of the request's Mail attachments go with the mail: left out when none, and when its recipient's row was written failed at queueing (a reserved or suppressed address), which goes nowhere.
	Attachments int `json:"attachments,omitempty"`
}

// createdMailTask is the answer to a send just queued.
func createdMailTask(id uuid.UUID, tracking bool, purpose mailer.SendPurpose) CreatedMailTask {
	return CreatedMailTask{ID: id, Tracking: tracking, Purpose: purpose.Purpose, Category: purpose.Category}
}

// errEraseAfterSendNotAllowed refuses a person's send that asks to keep no
// record: what a person sends from the panel stays on the send list.
var errEraseAfterSendNotAllowed = apperrors.New("mail_task.erase_after_send_not_allowed",
	"Only a service's mail may keep no record of its recipient (erase_after_send).", fiber.StatusBadRequest)

// operatorTracking is whether a person's send (an operator's mail) of
// templateID to mailListID (nil: to people) is tracked: every one while
// SkyNotify tracks every person's send (SKYNOTIFY_TRACKING_OPERATOR, Yusuf
// 2026-10-21: no box, no opting out per send), whatever it asked and
// whatever its template; otherwise only one that asked, when its template
// may be tracked.
func operatorTracking(ctx context.Context, m mailer.Mailer, asked bool, templateID uuid.UUID, mailListID *uuid.UUID) bool {
	if m.OperatorTrackingAlways() {
		return true
	}
	return asked && m.TrackingApplies(ctx, templateID, mailListID)
}

// CreateTask godoc
//
//	@Summary		Listeye ya da gruba gönderim oluştur
//	@Description	Bir SkyNotify listesine ya da Keycloak grubuna gönderim oluşturur ve her alıcı için e-postayı kuyruğa alır. Listeye ve gruba gönderim her zaman duyurudur ve core'un verdiği kategoriyle yazılır (varsayılan club:duyuru); islem amacı reddedilir. Ek dosya alınmaz.
//	@Description	tracking true ise takibine izin verilen her grup üyesine açılma pikseli ve izlenen bağlantılar eklenir. Takip bu ortamda kapalıysa ya da şablon sistem veya hassas şablonsa alan yok sayılır ve yanıt tracking false döner. Her kişi gönderimi takip ediliyorsa (GET /mail_tasks/tracking-mode yanıtında tracking_always true) alan yine yok sayılır ve gönderim takip edilir: hassas şablonda yalnız piksel, ötekilerde yalnız her alıcıya aynı giden bağlantılar izlenir.
//	@Description
//	@Description	Yetki: skynotify:mails:write rolü.
//	@Tags			Gönderimler
//	@Accept			json
//	@Produce		json
//	@Param			task	body		requests.CreateMailTask	true	"Gönderim"
//	@Success		201		{object}	handlers.CreatedMailTask
//	@Failure		400		{object}	apperrors.Problem	"Gövde geçersiz (validation.error), listeye ve gruba ek dosya gönderilemez (attachment.not_allowed), amaç ve kategori geçersiz (mail_task.purpose_required, mail_task.commercial_content_not_allowed, mail_task.purpose_invalid, mail_task.purpose_not_allowed, mail_task.category_required, mail_task.category_invalid, mail_task.commercial_statement_required) ya da ekip kategorisinin ekibi yok (mail_task.category_unknown)"
//	@Failure		422		{object}	apperrors.Problem	"Keycloak grubu yok (mail.audience_unavailable)"
//	@Failure		500		{object}	apperrors.Problem	"Sunucu hatası"
//	@Failure		503		{object}	apperrors.Problem	"Alıcıların duyuru tercihleri okunamadı (mail_task.preference_unavailable); Retry-After başlığı döner, hiçbir şey kuyruğa girmez"
//	@ID				createMailTask
//	@Security		keycloak
//	@Router			/mail_tasks [post]
func (h *mailHandlerImpl) CreateTask(c fiber.Ctx) error {
	var params requests.CreateMailTask
	if err := c.Bind().Body(&params); err != nil {
		return err
	}
	if params.HasAttachments() {
		return errAttachmentsNotAllowed
	}
	// A list or a Keycloak group is always duyuru.
	purposesOn := h.mailer.PurposeAvailable()
	purpose, err := choosePurpose(purposesOn, h.mailer.PromotionalAvailable(), h.mailer.ListConsentAvailable(), h.mailer.PreferenceAvailable(), params.SendPurpose, targetAudience)
	if err != nil {
		return err
	}
	if err := refuseAccountPromotional(c.Context(), h.db, params.TemplateID, purpose); err != nil {
		return err
	}
	purpose = purposeOrDefault(purposesOn, purpose, duyuruByDefault)
	tracking := operatorTracking(c.Context(), h.mailer, params.Tracking, params.TemplateID, &params.MailListID)
	if _, err := h.db.GetTemplateById(c.Context(), params.TemplateID); err != nil {
		return err
	}

	bodyVarsJson, err := json.Marshal(params.BodyVariables)
	if err != nil {
		return err
	}

	sentBy, ok := c.Locals("user_id").(string)
	if !ok || sentBy == "" {
		return apperrors.ErrForbidden
	}

	_, err = h.db.GetMailingListById(c.Context(), params.MailListID)
	if err != nil {
		if !errors.Is(err, pgx.ErrNoRows) && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if err := rejectArchivedInternalList(c.Context(), h.db, params.MailListID); err != nil {
			return err
		}

		members, err := h.kc.GetGroupMembers(c.Context(), params.MailListID.String())
		if errors.Is(err, keycloak.ErrGroupNotFound) {
			return errMailAudienceUnavailable
		}
		if err != nil {
			return err
		}
		if len(members) == 0 {
			return fiber.ErrNotFound
		}

		recipients := groupRecipients(members)

		mailListID := params.MailListID
		taskID, err := h.mailer.EnqueueWithRecipients(c.Context(), mailer.EnqueueWithRecipientsParams{
			SentBy:        sentBy,
			TemplateID:    params.TemplateID,
			MailListID:    &mailListID,
			BodyVariables: bodyVarsJson,
			Recipients:    recipients,
			Tracking:      tracking,
			Purpose:       purpose,
		})
		if err != nil {
			return err
		}
		return c.Status(fiber.StatusCreated).JSON(createdMailTask(taskID, tracking, purpose))
	}

	taskID, err := h.mailer.Enqueue(c.Context(), database.CreateMailTaskParams{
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
		return err
	}

	return c.Status(fiber.StatusCreated).JSON(createdMailTask(taskID, tracking, purpose))
}

// SendSingle godoc
//
//	@Summary		Tek e-posta gönder
//	@Description	Bir şablonla tek bir alıcıya e-posta gönderir. Kişi gönderiminde amaç islem (transactional_statement true ile) ya da kategoriyle duyuru olabilir; amaç yazılmazsa club:duyuru kategorisinde duyurudur. Servis hesabının gönderimi her zaman islem'dir ve amaç alanları yok sayılır. Kişi gönderimi tracking ile açılma ve tıklama takibi isteyebilir; alıcının hesabı Keycloak'ta adresle aranır (birincil, doğrulanmış e-posta, etkin hesap) ve takibe core'un kaydı karar verir. Yanıt takibin uygulanıp uygulanmadığını söyler.
//	@Description	Yalnız servis hesabı için: erase_after_send true ise alıcının kaydı tutulmaz, gönderim takip edilmez ve sonuç yazılınca satır silinir (alıcı Silinmiş kullanıcı olarak görünür). Idempotency-Key ile aynı servisten aynı anahtarla gelen tekrar istek 72 saat boyunca ilk yanıtı döndürür (Idempotent-Replayed: true) ve hiçbir şey kuyruğa almaz; aynı anahtarla farklı istek 422 döner. Anahtarsız tekrar istek e-postayı yeniden kuyruğa alır. En çok 2 ek dosya gönderilebilir: application/pdf ya da image/png, toplam 2 MB, standart base64; dosya adı [A-Za-z0-9._-] karakterlerine indirgenir. Ekler sonuç yazılana kadar saklanır; yanıttaki attachments kaç ekin gittiğini verir.
//	@Description
//	@Description	Yetki: skynotify:access rolüyle birlikte skynotify:mails:send ya da skynotify:mails:write rolü; bu rolleri taşıyan servis hesabı da çağırabilir.
//	@Tags			Gönderimler
//	@Accept			json
//	@Produce		json
//	@Param			Idempotency-Key	header		string					false	"Servisin bu e-posta için kendi anahtarı: 1–255 görünür ASCII karakter, her tekrar denemede aynı; kaydı (bilet, yanıt) adlandırır, adres, ad ya da kişi kimliği taşımaz. Kişi token'ıyla gönderilemez"
//	@Param			mail			body		requests.SendSingleMail	true	"E-posta"
//	@Success		201				{object}	handlers.CreatedMailTask
//	@Header			201				{string}	Idempotent-Replayed	"Yanıt bu Idempotency-Key'in ilk yanıtıysa true"
//	@Failure		400				{object}	apperrors.Problem	"Gövde geçersiz (validation.error); amaç ve kategori geçersiz (mail_task.purpose_required, mail_task.commercial_content_not_allowed, mail_task.purpose_invalid, mail_task.category_not_allowed, mail_task.transactional_statement_required, mail_task.category_required, mail_task.category_invalid, mail_task.commercial_statement_required); ekip kategorisinin ekibi yok (mail_task.category_unknown); kişi token'ı erase_after_send, Idempotency-Key ya da ek gönderdi (mail_task.erase_after_send_not_allowed, mail_task.idempotency_key_not_allowed, attachment.service_only); anahtar geçersiz (mail_task.idempotency_key_invalid); ek geçersiz (attachment.too_many, attachment.type_not_allowed, attachment.content_invalid, attachment.content_type_mismatch, attachment.too_large; params.index hangi dosya olduğunu verir)"
//	@Failure		422				{object}	apperrors.Problem	"Anahtar farklı bir e-posta için kullanılmış (mail_task.idempotency_key_reused)"
//	@Failure		500				{object}	apperrors.Problem	"Sunucu hatası"
//	@Failure		503				{object}	apperrors.Problem	"Kişinin duyurusunda alıcının tercihleri okunamadı (mail_task.preference_unavailable); Retry-After başlığı döner, hiçbir şey kuyruğa girmez"
//	@ID				sendSingleMail
//	@Security		keycloak
//	@Router			/mail_tasks/single [post]
func (h *mailHandlerImpl) SendSingle(c fiber.Ctx) error {
	var params requests.SendSingleMail
	if err := c.Bind().Body(&params); err != nil {
		return err
	}

	sentBy, ok := c.Locals("user_id").(string)
	if !ok || sentBy == "" {
		return apperrors.ErrForbidden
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
	if !service {
		if purpose, err = choosePurpose(purposesOn, h.mailer.PromotionalAvailable(), h.mailer.ListConsentAvailable(), h.mailer.PreferenceAvailable(), params.SendPurpose, targetPeople); err != nil {
			return err
		}
		if err := refuseAccountPromotional(c.Context(), h.db, templateID, purpose); err != nil {
			return err
		}
	}
	tracking := !service && operatorTracking(c.Context(), h.mailer, params.Tracking, templateID, nil)
	// A person's send that names no purpose is duyuru (ADR 0072 decision 2:
	// "Seçmezse posta duyurudur"), tracked or not.
	if service {
		purpose = purposeOrDefault(purposesOn, mailer.SendPurpose{}, islemByDefault)
	} else {
		purpose = purposeOrDefault(purposesOn, purpose, duyuruByDefault)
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
	logAttachmentsQueued(taskID, attachments, stored)

	return c.Status(fiber.StatusCreated).JSON(answer(taskID, tracking))
}

// MailTaskItem is a send as the send list, a send's own page and the home
// screen's recent sends all return it, so a send reads the same on every
// screen. The fields up to mail_list_name are the ones the list and the detail
// have always returned; the rest were added beside them. body_variables is
// null unless content_access is available and the send is not sensitive: the
// values of a sensitive send (a code or a link for Keycloak's mails) are read
// one recipient's mail at a time, each opening recorded.
type MailTaskItem struct {
	ID              uuid.UUID    `json:"id"`
	SentBy          string       `json:"sent_by"`
	TemplateID      *uuid.UUID   `json:"template_id"`
	MailListID      *uuid.UUID   `json:"mail_list_id"`
	BodyVariables   []byte       `json:"body_variables"`
	CreatedAt       time.Time    `json:"created_at"`
	TemplateName    *string      `json:"template_name"`
	MailListName    *string      `json:"mail_list_name"`
	TemplateKey     *string      `json:"template_key"`
	Status          SendStatus   `json:"status"`
	RecipientCounts QueueTotals  `json:"recipient_counts"`
	Audience        SendAudience `json:"audience"`
	// bulk (a list, a group, a Forms source, an approved send, a News send), system (mail a service or SkyNotify sent: a core notification, a service's single mail such as a login code, a ticket or a Forms confirmation, a Gönderim onayı notice) or single (a person's single mail); the kind filter of GET /mail_tasks.
	Kind string `json:"kind" enums:"bulk,single,system"`
	// Whether the send's content is kept (GET /mail_tasks/{id}/queue/{itemId}/content), and if not why: whoever reads the send (skynotify:mails:read) reads it, nothing masked. available: as sent; masked: a sensitive send whose content was masked, kept so; expired: past retention; not_kept: a sensitive send whose content was emptied.
	ContentAccess ContentAccess `json:"content_access" enums:"available,masked,expired,not_kept"`
	// Whether the send is sensitive (its template carries a code or a one-time link, is locked so by its key, said so when the send was queued, or says nothing for a single mail). Its content is shown as sent all the same; each opening of a recipient's mail is recorded (GET /mail_tasks/{id}/content-views), its links are not counted and its variables are not listed (body_variables null).
	ContentSensitive bool `json:"content_sensitive"`
	// When the send's content is emptied at the end of its retention period; null unless content_access is available or masked.
	ContentExpiresAt *time.Time `json:"content_expires_at"`
	// Whether the send is tracked: it asked for open and click tracking, SkyNotify's tracking was on when it was queued and its template may be tracked (not System, not sensitive); or it is a person's send queued while SkyNotify tracked every person's send; or it is a service's mail queued while SkyNotify tracked system mail.
	Tracking bool `json:"tracking"`
	SendPurposeFields
	// While set, the bulk lane takes none of the send's rows (POST /mail_tasks/{id}/pause, or its failure rate); null otherwise.
	PausedAt *time.Time `json:"paused_at"`
	// operator (paused by hand) or failure_rate (too many of its recipients failed); null when not paused.
	PausedReason *string `json:"paused_reason" enums:"operator,failure_rate"`
	// When the send was cancelled (POST /mail_tasks/{id}/cancel): its pending recipients were skipped; null otherwise.
	CancelledAt *time.Time `json:"cancelled_at"`
}

// SendPurposeFields is a send's purpose as it was written (ADR 0072 decision
// 2), the same on a send and on a Mail onayı request.
type SendPurposeFields struct {
	// islem or duyuru. Null for a send queued while purposes were off: then a list, a group, a Forms source, an approved or a tracked send is duyuru, any other islem.
	Purpose *string `json:"purpose" enums:"islem,duyuru"`
	// core's category of a duyuru send (club:duyuru, club:haber, team:<group id>:duyuru|haber); null for any other.
	Category *string `json:"category"`
	// true on an islem send whose sender stated that the mail is about the recipient's own application or transaction; null otherwise (a service's mail, a send without the statement, every duyuru send).
	TransactionalStatement *bool `json:"transactional_statement"`
	// On a duyuru send, the sender's statement that its main purpose is not promotion (a short sponsor thanks or logo is allowed), as given; null when none was given, and on every islem send.
	CommercialContentAbsent *bool `json:"commercial_content_absent"`
	// On a duyuru send to a list or a group, the sender's statement that the mail is about the list's own event or work, kept with the send's sender and time; null otherwise.
	OwnEventStatement *bool `json:"own_event_statement"`
}

// GetTasks godoc
//
//	@Summary		Gönderimleri listele
//	@Description	Gönderimleri en yeni başta, sayfa sayfa döndürür; her biri durumu, duruma göre alıcı sayıları ve alıcı kitlesiyle gelir. Verilen her süzgeç uygulanır; X-Total-Count süzgece uyan gönderim sayısını verir. q şablonun adında, anahtarında ya da konusunda, liste adında, Forms formunun başlığında, onaylı gönderimin isteyeninde ya da kişilere gönderimde alıcının adresinde veya adında aranır; büyük-küçük harf ve Türkçe I, ı, İ, i farkı gözetilmez.
//	@Description	_sort=open_rate gönderimleri takip edilen alıcıların açma oranına göre sıralar; oranı olmayanlar sona gelir. Sayfadaki Keycloak grup adları 2 saniye içinde okunamazsa null döner.
//	@Description
//	@Description	Yetki: skynotify:mails:read rolü.
//	@Tags			Gönderimler
//	@Produce		json
//	@Param			_start		query		int			false	"Başlangıç sırası"
//	@Param			_end		query		int			false	"Bitiş sırası"
//	@Param			status		query		string		false	"Gönderim durumu: failed (bilerek atlananlar dışında başarısız alıcı var, bütün alıcılar atlanmış ya da bir dakika içinde hiçbiri kuyruğa girmemiş), sending (başarısız yok, bekleyen ya da işlenen var), sent (başarısız ve bekleyen yok, gönderilen var)"	Enums(failed,sending,sent)
//	@Param			q			query		string		false	"Aranan metin, en çok 200 karakter"
//	@Param			from		query		string		false	"Bu tarihte ya da sonra oluşturulan gönderimler: YYYY-MM-DD (Europe/Istanbul) ya da RFC 3339 zaman (+ işareti %2B olarak kodlanır)"
//	@Param			to			query		string		false	"Bu tarihte ya da önce oluşturulan gönderimler: YYYY-MM-DD (Europe/Istanbul, bütün gün) ya da RFC 3339 zaman (+ işareti %2B olarak kodlanır)"
//	@Param			kind		query		[]string	false	"Gönderim türleri, virgülle (kind=bulk,single) ya da tekrarla (kind=bulk&kind=single): bulk (liste, grup, Forms kaynağı, onaylı gönderim, haber), system (bir servisin ya da SkyNotify'ın gönderdiği), single (kişinin tek e-postası). Kişilerin gönderdikleri kind=bulk,single ile süzülür"	Enums(bulk,single,system)	collectionFormat(csv)
//	@Param			template_id	query		string		false	"Bu şablonun gönderimleri"																																																																		format(uuid)
//	@Param			list_id		query		string		false	"Bu listeye ya da Keycloak grubuna gönderimler"																																																													format(uuid)
//	@Param			sent_by		query		string		false	"Bu kişinin gönderimleri (sent_by alanındaki kişi kimliği)"
//	@Param			_sort		query		string		false	"Sıralama"	Enums(created_at,open_rate)	default(created_at)
//	@Param			_order		query		string		false	"Yön"		Enums(asc,desc)				default(desc)
//	@Success		200			{array}		handlers.MailTaskItem
//	@Header			200			{integer}	X-Total-Count		"Süzgece uyan gönderim sayısı"
//	@Failure		400			{object}	apperrors.Problem	"Parametre geçersiz"
//	@Failure		403			{object}	apperrors.Problem	"Yetki yok"
//	@Failure		500			{object}	apperrors.Problem	"Sunucu hatası"
//	@ID				listMailTasks
//	@Security		keycloak
//	@Router			/mail_tasks [get]
func (h *mailHandlerImpl) GetTasks(c fiber.Ctx) error {
	query, err := parseSendListQuery(c)
	if err != nil {
		return err
	}

	limit, offset := getPaginationParams(c)

	sends, err := query.read(c.Context(), h.db, limit, offset)
	if err != nil {
		return err
	}

	count, err := h.db.CountMailTaskSends(c.Context(), query.filter)
	if err != nil {
		return err
	}

	c.Response().Header.Set("X-Total-Count", strconv.FormatInt(count, 10))
	return c.JSON(h.mailTaskItems(c.Context(), sends))
}

// GetTask godoc
//
//	@Summary		Gönderimi getir
//	@Description	Gönderimi listedeki gibi durumu, alıcı sayıları ve alıcı kitlesiyle, ayrıca başarısız alıcıların sınıflarına göre sayılarıyla (failures) döndürür. retryable başarısızları yeniden denemenin şimdi geri koyacağı alıcı sayısı, retryable_uncertain include_uncertain ile eklenecek belirsiz alıcı sayısıdır. uncertain, e-postası gitmiş olabilecek alıcıları sayar: gönderim başlamış ama sonucu yazılmadan süreç durmuştur; bu alıcılara kendiliğinden yeniden gönderilmez. Yalnız sayılar döner.
//	@Description
//	@Description	Yetki: skynotify:mails:read rolü.
//	@Tags			Gönderimler
//	@Produce		json
//	@Param			id	path		string	true	"Gönderim kimliği"
//	@Success		200	{object}	handlers.MailTaskDetail
//	@Failure		400	{object}	apperrors.Problem	"Kimlik geçersiz"
//	@Failure		403	{object}	apperrors.Problem	"Yetki yok"
//	@Failure		404	{object}	apperrors.Problem	"Gönderim yok"
//	@Failure		500	{object}	apperrors.Problem	"Sunucu hatası"
//	@ID				getMailTask
//	@Security		keycloak
//	@Router			/mail_tasks/{id} [get]
func (h *mailHandlerImpl) GetTask(c fiber.Ctx) error {
	id, err := uuid.Parse(c.Params("id"))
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

	return c.JSON(MailTaskDetail{
		MailTaskItem:       h.mailTaskItems(c.Context(), sends)[0],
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
	// The send's failed recipients by class; each class always present. Their sum is the failed recipients, the skipped ones included.
	Failures FailureCounts `json:"failures"`
	// Recipients whose mail may have gone out: a bulk send began and its process went away before writing the outcome. Never sent again on their own (failures.uncertain).
	Uncertain int64 `json:"uncertain"`
	// The recipients a retry of the send's failures (POST /mail_tasks/{id}/retry-failed) would put back now, the uncertain ones not counted: transient failures of a bulk send not put back 3 times, whose mail is kept, without a Mail attachment, to an address not suppressed. 0 when the send cannot be retried (a single mail, cancelled, its content gone, queued more than 7 days ago).
	Retryable int64 `json:"retryable"`
	// The uncertain recipients a retry with include_uncertain would add now (skynotify:mails:approve; they may get the mail twice): by the same rules as retryable. 0 when the send cannot be retried.
	RetryableUncertain int64 `json:"retryable_uncertain"`
	// How many times the send's failures were retried.
	RetryRounds int `json:"retry_rounds"`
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
//	@Summary		Gönderimin alıcılarını listele
//	@Description	Gönderimin alıcılarını, her biri bir kuyruk satırı olarak, en yeni başta döndürür; eşitlikte satır kimliğine göre sıralandığından sayfalar alıcı tekrarlamaz ya da atlamaz. status=skipped bilerek gönderilmeyen başarısız satırları (ayrılmış alan adı, gönderilmeyen ya da abonelikten çıkmış adres, tercih, iptal edilen gönderim) verir; failed bütün başarısız satırları verir. q adreste ya da adda aranır; büyük-küçük harf ve Türkçe I, ı, İ, i farkı gözetilmez. X-Total-Count süzgece uyan alıcı sayısını verir.
//	@Description
//	@Description	Yetki: skynotify:mails:read rolü.
//	@Tags			Gönderimler
//	@Produce		json
//	@Param			id		path		string	true	"Gönderim kimliği"
//	@Param			_start	query		int		false	"Başlangıç sırası"
//	@Param			_end	query		int		false	"Bitiş sırası"
//	@Param			status	query		string	false	"Kuyruk durumu ya da skipped"	Enums(pending,processing,sent,failed,skipped)
//	@Param			q		query		string	false	"Adres ya da ad parçası, en çok 200 karakter"
//	@Success		200		{array}		handlers.QueueItem
//	@Header			200		{integer}	X-Total-Count		"Süzgece uyan alıcı sayısı"
//	@Failure		400		{object}	apperrors.Problem	"Parametre geçersiz"
//	@Failure		403		{object}	apperrors.Problem	"Yetki yok"
//	@Failure		500		{object}	apperrors.Problem	"Sunucu hatası"
//	@ID				listMailTaskQueueItems
//	@Security		keycloak
//	@Router			/mail_tasks/{id}/queue [get]
func (h *mailHandlerImpl) GetTaskQueueItems(c fiber.Ctx) error {
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return err
	}

	status, skipped, err := parseRecipientListFilter(c.Query("status"))
	if err != nil {
		return err
	}
	search, ok := searchParam(c.Query("q"))
	if !ok {
		return errSearchTooLong
	}

	limit, offset := getPaginationParams(c)

	items, err := h.db.GetMailQueueItemsByTaskId(c.Context(), database.GetMailQueueItemsByTaskIdParams{
		TaskID:  id,
		Limit:   limit,
		Offset:  offset,
		Status:  status,
		Skipped: skipped,
		Search:  search,
	})
	if err != nil {
		return err
	}

	count, err := h.db.CountMailQueueItemsByTaskId(c.Context(), database.CountMailQueueItemsByTaskIdParams{
		TaskID:  id,
		Status:  status,
		Skipped: skipped,
		Search:  search,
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
	// A failed recipient's class: transient, permanent, suppressed, preference, reserved, render, cancelled or uncertain (the mail may have gone out; never sent again on its own). Null unless status is failed.
	FailureClass *string `json:"failure_class" enums:"transient,permanent,suppressed,preference,reserved,render,cancelled,uncertain"`
	// The mail's attachments, by name, type and size; [] when it had none.
	Attachments []AttachmentInfo `json:"attachments"`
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
