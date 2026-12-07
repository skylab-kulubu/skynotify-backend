package handlers

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/Nerzal/gocloak/v13"
	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/rs/zerolog/log"
	"github.com/skylab-kulubu/skynotify-backend/internal/apperrors"
	"github.com/skylab-kulubu/skynotify-backend/internal/database"
	"github.com/skylab-kulubu/skynotify-backend/internal/mailer"
	"github.com/skylab-kulubu/skynotify-backend/internal/requests"
	"github.com/skylab-kulubu/skynotify-backend/pkg/validator"
)

// NotificationsSendRole lets a service send POST /v1/notifications (hub
// ticket iletisim-servisi 04 gives it to core's service account).
const NotificationsSendRole = "skynotify:notifications:send"

// IdempotencyKeyHeader names the header every POST /v1/notifications carries.
const IdempotencyKeyHeader = "Idempotency-Key"

// The channels a notification type may go by: e-mail and the in-app inbox
// (ChannelInbox, inbox.go). Push and SMS come with their tickets (12, 13).
const (
	ChannelEmail = "email"
)

// Why a recipient got nothing on a channel.
const (
	// An optional type, and the person's allowed_channels do not hold the channel.
	SkipNotAllowed = "not_allowed"
	// Keycloak has no user of that sub.
	SkipUnknownPerson = "unknown_person"
	// The Keycloak account is disabled.
	SkipDisabled = "disabled"
	// No address on the channel: none in the request and none in Keycloak.
	SkipNoAddress = "no_address"
	// The address Keycloak holds is not verified.
	SkipUnverified = "unverified"
)

var (
	errIdempotencyKeyRequired = apperrors.New(
		"notification.idempotency_key_required",
		"POST /v1/notifications needs an Idempotency-Key header: 1 to 255 visible ASCII characters, the same for every retry of one notification.",
		fiber.StatusBadRequest,
	)
	errIdempotencyKeyReused = apperrors.New(
		"notification.idempotency_key_reused",
		"This Idempotency-Key was already used for a different request. Use a new key for a new notification.",
		fiber.StatusUnprocessableEntity,
	)
	errNotificationTypeUnknown = apperrors.New(
		"notification.type_unknown",
		"There is no notification type of this key in use (GET /notification_types).",
		fiber.StatusUnprocessableEntity,
	)
	errAllowedChannelsRequired = apperrors.New(
		"notification.allowed_channels_required",
		"The type is optional: every recipient needs allowed_channels, the channels their preferences allow ([] for none).",
		fiber.StatusBadRequest,
	)
	errEmailVariantMissing = apperrors.New(
		"notification.email_variant_missing",
		"The type goes by e-mail but has no template of its key in use.",
		fiber.StatusConflict,
	)
	errInboxVariantMissing = apperrors.New(
		"notification.inbox_variant_missing",
		"The type goes to the inbox but has no inbox text (PUT /notification_types/{key} with inbox).",
		fiber.StatusConflict,
	)
	errDirectoryUnavailable = apperrors.New(
		"notification.directory_unavailable",
		"Keycloak could not be asked for a recipient's address. Nothing was queued; retry with the same Idempotency-Key.",
		fiber.StatusServiceUnavailable,
	)
	errUnsubscribeURLNotAllowed = apperrors.New(
		"notification.unsubscribe_url_not_allowed",
		"Only an optional notification type of the bulk lane takes an unsubscribe_url: a required or a system-lane type (a login code, a ticket, a confirmation) never carries one.",
		fiber.StatusBadRequest,
	)
	errUnsubscribeURLRequired = apperrors.New(
		"notification.unsubscribe_url_required",
		"While every duyuru mail must carry a one-click way out (SKYNOTIFY_BULK_PREFERENCE), each e-mail recipient of an optional notification type of the bulk lane needs core's unsubscribe_url.",
		fiber.StatusBadRequest,
	)
	errUnsubscribeURLInvalid = apperrors.New(
		"notification.unsubscribe_url_invalid",
		"An unsubscribe_url is an absolute https URL with a host and no user, at most 960 characters of visible ASCII without < > , or \".",
		fiber.StatusBadRequest,
	)
	errNotificationCategory = apperrors.New(
		"notification_type.invalid_category",
		"A category is lower-case letters, digits, dots, dashes and underscores, 2 to 64 characters, starting and ending with a letter or a digit.",
		fiber.StatusBadRequest,
	)
)

var notificationCategory = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,62}[a-z0-9]$`)

// PersonDirectory reads a person by their Keycloak sub; nil, nil when there
// is none.
type PersonDirectory interface {
	GetUser(ctx context.Context, id string) (*gocloak.User, error)
}

type NotificationHandler interface {
	Send(c fiber.Ctx) error
	ListTypes(c fiber.Ctx) error
	GetType(c fiber.Ctx) error
	PutType(c fiber.Ctx) error
}

type notificationHandlerImpl struct {
	db     *database.Store
	mailer mailer.Transactional
	people PersonDirectory
}

func NewNotificationHandler(db *database.Store, m mailer.Transactional, people PersonDirectory) NotificationHandler {
	return &notificationHandlerImpl{db: db, mailer: m, people: people}
}

// NotificationType is a notification type as the API serves it.
type NotificationType struct {
	Key string `json:"key"`
	// The preference category; null when none.
	Category *string `json:"category"`
	// A required type does not look at preferences.
	Required        bool     `json:"required"`
	DefaultChannels []string `json:"default_channels"`
	Lane            string   `json:"lane" enums:"system,bulk"`
	// Set when the type is out of use: POST /notifications refuses it.
	ArchivedAt *time.Time `json:"archived_at"`
	// The type's inbox text; null when the type does not go to the inbox.
	Inbox *InboxVariant `json:"inbox"`
}

func notificationTypeOf(row database.NotificationType, inbox *InboxVariant) NotificationType {
	t := NotificationType{Key: row.Key, Category: row.Category, Required: row.Required, DefaultChannels: row.DefaultChannels, Lane: row.Lane, ArchivedAt: row.ArchivedAt, Inbox: inbox}
	if t.DefaultChannels == nil {
		t.DefaultChannels = []string{}
	}
	return t
}

// ChannelResult is what a notification did on one channel.
type ChannelResult struct {
	// The send its deliveries on this channel belong to (GET /mail_tasks/{id} for e-mail); null when nobody was queued.
	TaskID *uuid.UUID `json:"task_id"`
	// Recipients queued on the channel; for inbox, the items written.
	Queued int `json:"queued"`
	// Recipients whose message did not render: for e-mail written failed on the send, for inbox no item.
	Failed int `json:"failed"`
	// Recipients left out, by reason: not_allowed, unknown_person, disabled, no_address, unverified.
	Skipped map[string]int `json:"skipped"`
	// E-mail only: how many of the request's Mail attachments go with the mail; left out when none.
	Attachments int `json:"attachments,omitempty"`
}

// NotificationResult is the answer to POST /v1/notifications, and the same
// answer again for a retry with its Idempotency-Key.
type NotificationResult struct {
	// The notification.
	ID   uuid.UUID `json:"id"`
	Type string    `json:"type"`
	// The distinct people named.
	Recipients int `json:"recipients"`
	// Recipients named again (the same sub), left out.
	Duplicates int `json:"duplicates"`
	// By channel, each of the type's default channels.
	Channels map[string]ChannelResult `json:"channels"`
}

// person is one recipient as the channels see them: the request's fields,
// and Keycloak's when the request left the address out.
type person struct {
	recipient requests.NotificationRecipient
	looked    bool
	user      *gocloak.User
}

// emailOf is the person's address and name for e-mail, or why there is none:
// the request's address when it has one; else Keycloak's primary e-mail,
// for an enabled account whose address is verified.
func (h *notificationHandlerImpl) emailOf(ctx context.Context, p *person) (mailer.RecipientInfo, string, error) {
	sub := p.recipient.Sub
	info := mailer.RecipientInfo{FullName: strings.TrimSpace(p.recipient.Name), Email: strings.TrimSpace(p.recipient.Email), Sub: &sub,
		UnsubscribeURL: p.recipient.UnsubscribeURL}
	if info.Email == "" && !p.looked {
		user, err := h.people.GetUser(ctx, sub.String())
		if err != nil {
			return info, "", err
		}
		p.looked, p.user = true, user
	}
	if info.Email == "" {
		user := p.user
		switch {
		case user == nil:
			return info, SkipUnknownPerson, nil
		case !gocloak.PBool(user.Enabled):
			return info, SkipDisabled, nil
		case strings.TrimSpace(gocloak.PString(user.Email)) == "":
			return info, SkipNoAddress, nil
		case !gocloak.PBool(user.EmailVerified):
			return info, SkipUnverified, nil
		}
		info.Email = strings.TrimSpace(gocloak.PString(user.Email))
	}
	if info.FullName == "" && p.user != nil {
		info.FullName = strings.TrimSpace(gocloak.PString(p.user.FirstName) + " " + gocloak.PString(p.user.LastName))
		if info.FullName == "" {
			info.FullName = gocloak.PString(p.user.Username)
		}
	}
	return info, "", nil
}

// channelAllowed is the rule (hub ticket iletisim-servisi 03): a required
// type goes on its channels whatever the person allows; an optional one only
// on those core says the person allows. The inbox does not look at
// preferences (ticket 05, S4): it is written for an optional type too.
func channelAllowed(required bool, allowed *[]string, channel string) bool {
	if required || channel == ChannelInbox {
		return true
	}
	return allowed != nil && slices.Contains(*allowed, channel)
}

func validIdempotencyKey(key string) bool {
	if len(key) < 1 || len(key) > 255 {
		return false
	}
	for i := 0; i < len(key); i++ {
		if key[i] < 0x21 || key[i] > 0x7e {
			return false
		}
	}
	return true
}

// requestSHA256 is a SHA-256 of a request as it was understood: the same
// request hashes the same whatever its JSON looked like.
// Its attachments are not part of it, as on POST /mail_tasks/single: a retry
// carries the file drawn again, and the first request's file is the one that
// goes.
func requestSHA256(params requests.SendNotification) (string, error) {
	params.Attachments = nil
	canonical, err := json.Marshal(params)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(canonical)
	return hex.EncodeToString(sum[:]), nil
}

var errNotificationReplay = errors.New("idempotency key already used")

// Send godoc
//
//	@Summary		Kişilere bildirim gönder
//	@Description	Olan şeyi (type) ve kime gittiğini (recipients, Keycloak kişi kimliği) alır; SkyNotify her kişinin kanallarını seçer: türün varsayılan kanalları, isteğe bağlı türde yalnız kişinin allowed_channels içindekiler, yalnız kişinin adresi olan kanallar. E-posta istekteki adrese, yoksa kişinin Keycloak'taki birincil adresine gider; Keycloak'ta olmayan kişi, kapalı hesap ve doğrulanmamış adres atlanır ve sayılır. Gelen kutusu allowed_channels'a bakmaz: her alıcıya türün gelen kutusu metniyle bir öğe yazılır ve 90 gün ya da expires_at'e kadar tutulur.
//	@Description	Toplu şeritteki isteğe bağlı tür, alıcıya unsubscribe_url verebilir; e-posta onu .UnsubscribeUrl olarak işler ve List-Unsubscribe başlıklarında (RFC 8058) taşıyabilir. Idempotency-Key zorunludur: aynı çağırandan aynı anahtarla gelen tekrar istek ilk yanıtı döndürür (Idempotent-Replayed: true) ve hiçbir şey kuyruğa almaz; aynı anahtarla farklı istek 422 döner. Tek alıcılı bildirim POST /mail_tasks/single kurallarıyla ek dosya taşıyabilir; ekler yalnız e-postaya eklenir.
//	@Description
//	@Description	Yetki: skynotify:notifications:send ve skynotify:access rollerini taşıyan servis hesabı. Kişinin token'ı rolü taşısa da 403 alır.
//	@Tags			Bildirimler
//	@Accept			json
//	@Produce		json
//	@Param			Idempotency-Key	header		string						true	"Bildirimin kendi anahtarı: 1–255 görünür ASCII karakter, her tekrar denemede aynı"
//	@Param			notification	body		requests.SendNotification	true	"Bildirim"
//	@Success		201				{object}	handlers.NotificationResult
//	@Header			201				{string}	Idempotent-Replayed	"Yanıt bu Idempotency-Key'in ilk yanıtıysa true"
//	@Failure		400				{object}	apperrors.Problem	"Gövde geçersiz (validation.error); anahtar yok (notification.idempotency_key_required); alıcı alanı geçersiz (notification.allowed_channels_required, notification.unsubscribe_url_not_allowed, notification.unsubscribe_url_invalid, notification.unsubscribe_url_required; params.recipient alıcının sırası); expires_at geçmişte (notification.expires_at_past); ek geçersiz (attachment.single_recipient_only, attachment.too_many, attachment.type_not_allowed, attachment.content_invalid, attachment.content_type_mismatch, attachment.too_large; params.index hangi dosya olduğunu verir)"
//	@Failure		403				{object}	apperrors.Problem	"skynotify:notifications:send rolü yok (server.forbidden) ya da kişi token'ı (auth.service_account_required)"
//	@Failure		409				{object}	apperrors.Problem	"Tür e-postayla gidiyor ama aynı anahtarlı şablonu yok (notification.email_variant_missing) ya da gelen kutusu metni yok (notification.inbox_variant_missing)"
//	@Failure		422				{object}	apperrors.Problem	"Bilinmeyen tür (notification.type_unknown) ya da anahtar farklı bir bildirim için kullanılmış (notification.idempotency_key_reused)"
//	@Failure		503				{object}	apperrors.Problem	"Keycloak cevap vermedi; hiçbir şey kuyruğa girmedi (notification.directory_unavailable)"
//	@ID				sendNotification
//	@Security		keycloak
//	@Router			/notifications [post]
func (h *notificationHandlerImpl) Send(c fiber.Ctx) error {
	key := c.Get(IdempotencyKeyHeader)
	if !validIdempotencyKey(key) {
		return errIdempotencyKeyRequired
	}
	var params requests.SendNotification
	if err := c.Bind().Body(&params); err != nil {
		return err
	}
	sentBy, ok := c.Locals("user_id").(string)
	if !ok || sentBy == "" {
		return apperrors.ErrForbidden
	}
	hash, err := requestSHA256(params)
	if err != nil {
		return err
	}
	ctx := c.Context()

	// A retry answers before anything is looked up again.
	if done, err := h.replay(c, sentBy, key, hash); done || err != nil {
		return err
	}

	if params.ExpiresAt != nil && !params.ExpiresAt.After(time.Now()) {
		return errExpiresAtPast
	}
	// Mail attachments go with one person's e-mail only (ADR 0082).
	if len(params.Attachments) > 0 && len(params.Recipients) != 1 {
		return errAttachmentsSingleRecipient
	}
	attachments, err := parseAttachments(params.Attachments)
	if err != nil {
		return err
	}

	kind, err := h.db.GetNotificationType(ctx, params.Type)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && kind.ArchivedAt != nil) {
		return errNotificationTypeUnknown.WithParams(map[string]interface{}{"type": params.Type})
	}
	if err != nil {
		return err
	}
	if !kind.Required {
		for i, r := range params.Recipients {
			if r.AllowedChannels == nil {
				return errAllowedChannelsRequired.WithParams(map[string]interface{}{"recipient": i})
			}
		}
	}
	// An unsubscribe link only on mail one may unsubscribe from (bounce
	// ticket 11): an optional type in the bulk lane, never account or system
	// mail.
	// While every duyuru mail must carry its way out (abonelik-cikisi 09),
	// a recipient of such a type the e-mail may go to needs its link: the
	// dispatcher would never send its mail.
	if h.mailer.PreferenceAvailable() && !kind.Required && kind.Lane == "bulk" && slices.Contains(kind.DefaultChannels, ChannelEmail) {
		for i, r := range params.Recipients {
			if r.UnsubscribeURL == "" && r.AllowedChannels != nil && slices.Contains(*r.AllowedChannels, ChannelEmail) {
				return errUnsubscribeURLRequired.WithParams(map[string]interface{}{"recipient": i})
			}
		}
	}
	for i, r := range params.Recipients {
		if r.UnsubscribeURL == "" {
			continue
		}
		if kind.Required || kind.Lane != "bulk" {
			return errUnsubscribeURLNotAllowed.WithParams(map[string]interface{}{"recipient": i})
		}
		if !mailer.ValidUnsubscribeURL(r.UnsubscribeURL) {
			return errUnsubscribeURLInvalid.WithParams(map[string]interface{}{"recipient": i})
		}
	}
	var template database.Template
	if slices.Contains(kind.DefaultChannels, ChannelEmail) {
		key := kind.Key
		template, err = h.db.GetTemplateByKey(ctx, &key)
		if errors.Is(err, pgx.ErrNoRows) {
			return errEmailVariantMissing.WithParams(map[string]interface{}{"type": kind.Key})
		}
		if err != nil {
			return err
		}
	}
	var inbox inboxTemplates
	if slices.Contains(kind.DefaultChannels, ChannelInbox) {
		variant, err := h.db.GetNotificationVariant(ctx, database.GetNotificationVariantParams{Type: kind.Key, Channel: ChannelInbox})
		if errors.Is(err, pgx.ErrNoRows) {
			return errInboxVariantMissing.WithParams(map[string]interface{}{"type": kind.Key})
		}
		if err != nil {
			return err
		}
		if inbox, _, err = parseInboxVariant(variant.Title, variant.Summary, variant.Link); err != nil {
			return err
		}
	}

	// Each person once, in the order named.
	people := make([]*person, 0, len(params.Recipients))
	seen := make(map[uuid.UUID]bool, len(params.Recipients))
	result := NotificationResult{Type: kind.Key, Channels: map[string]ChannelResult{}}
	for _, r := range params.Recipients {
		if seen[r.Sub] {
			result.Duplicates++
			continue
		}
		seen[r.Sub] = true
		people = append(people, &person{recipient: r})
	}
	result.Recipients = len(people)

	var emails []mailer.RecipientInfo
	var inboxPeople []uuid.UUID
	var inboxText renderedInbox
	for _, channel := range kind.DefaultChannels {
		outcome := ChannelResult{Skipped: map[string]int{}}
		if channel == ChannelInbox {
			// The inbox needs no address: the sub is the person's inbox. The
			// text is the same for everyone, so it renders once; when it does
			// not, nobody gets an item and every recipient is counted failed.
			for _, p := range people {
				if !channelAllowed(kind.Required, p.recipient.AllowedChannels, channel) {
					outcome.Skipped[SkipNotAllowed]++
					continue
				}
				inboxPeople = append(inboxPeople, p.recipient.Sub)
			}
			var failure string
			if inboxText, failure = inbox.render(params.Variables); failure != "" {
				log.Error().Str("type", kind.Key).Str("part", failure).Msg("notification: the inbox text did not render; no item was written")
				outcome.Failed, inboxPeople = len(inboxPeople), nil
			}
			result.Channels[channel] = outcome
			continue
		}
		for _, p := range people {
			if !channelAllowed(kind.Required, p.recipient.AllowedChannels, channel) {
				outcome.Skipped[SkipNotAllowed]++
				continue
			}
			// E-mail: the CHECK on default_channels lets only email and inbox in.
			info, skip, err := h.emailOf(ctx, p)
			if err != nil {
				log.Error().Err(err).Str("type", kind.Key).Msg("notification: Keycloak did not answer a recipient's lookup")
				return errDirectoryUnavailable
			}
			if skip != "" {
				outcome.Skipped[skip]++
				continue
			}
			emails = append(emails, info)
		}
		result.Channels[channel] = outcome
	}

	priority := mailer.PriorityBulk
	if kind.Lane == "system" {
		priority = mailer.PrioritySystem
	}
	bodyVariables, err := json.Marshal(params.Variables)
	if err != nil {
		return err
	}
	if params.Variables == nil {
		bodyVariables = []byte("{}")
	}
	var sourceKind, sourceRef *string
	if params.Source != nil {
		sourceKind = &params.Source.Kind
		if params.Source.Ref != "" {
			sourceRef = &params.Source.Ref
		}
	}

	// core's notification is a service's mail: with SKYNOTIFY_TRACKING_SYSTEM
	// on it is tracked, Keycloak and core asked before the transaction.
	system := len(emails) > 0 && h.mailer.SystemTrackingAvailable()
	var preferences *mailer.TrackingPreferences
	if system {
		preferences = h.mailer.ResolveSystemTracking(ctx, emails)
	}

	queued := false
	err = h.db.InTx(ctx, func(q *database.Queries) error {
		id, err := q.InsertNotification(ctx, database.InsertNotificationParams{
			Type: kind.Key, SentBy: sentBy, IdempotencyKey: key, RequestSha256: hash,
			SourceKind: sourceKind, SourceRef: sourceRef,
		})
		if errors.Is(err, pgx.ErrNoRows) {
			// Another request with this key committed while this one looked
			// people up.
			return errNotificationReplay
		}
		if err != nil {
			return err
		}
		result.ID = id
		if len(emails) > 0 {
			taskID, err := h.mailer.Queue(q, priority).EnqueueWithRecipients(ctx, mailer.EnqueueWithRecipientsParams{
				SentBy:        sentBy,
				TemplateID:    template.ID,
				BodyVariables: bodyVariables,
				Recipients:    emails,
				System:        system,
				Preferences:   preferences,
			})
			if err != nil {
				return err
			}
			if err := q.SetMailTaskNotification(ctx, database.SetMailTaskNotificationParams{NotificationID: id, ID: taskID}); err != nil {
				return err
			}
			rows, err := q.CountMailTaskRows(ctx, taskID)
			if err != nil {
				return err
			}
			email := result.Channels[ChannelEmail]
			email.TaskID = &taskID
			email.Queued = int(rows.Queued)
			email.Failed = int(rows.Failed)
			if len(attachments) > 0 {
				stored, err := mailer.StoreAttachments(ctx, q, taskID, attachments)
				if err != nil {
					return err
				}
				if stored > 0 {
					email.Attachments = len(attachments)
				}
			}
			result.Channels[ChannelEmail] = email
			queued = rows.Queued > 0
		}
		if len(inboxPeople) > 0 {
			written, err := q.InsertInboxItems(ctx, database.InsertInboxItemsParams{
				NotificationID: id, NotificationType: kind.Key,
				Title: inboxText.title, Summary: inboxText.summary, Link: inboxText.link,
				ExpiresAt: params.ExpiresAt, UserIds: inboxPeople,
			})
			if err != nil {
				return err
			}
			outcome := result.Channels[ChannelInbox]
			outcome.Queued = int(written)
			result.Channels[ChannelInbox] = outcome
		}
		answer, err := json.Marshal(result)
		if err != nil {
			return err
		}
		return q.SetNotificationResult(ctx, database.SetNotificationResultParams{ID: id, Result: answer})
	})
	if errors.Is(err, errNotificationReplay) {
		if done, err := h.replay(c, sentBy, key, hash); done || err != nil {
			return err
		}
		return apperrors.ErrConflict
	}
	if err != nil {
		return err
	}
	if queued {
		h.mailer.Wake()
	}
	logNotification(result, kind.Lane)
	if email, ok := result.Channels[ChannelEmail]; ok && email.TaskID != nil {
		logAttachmentsQueued(*email.TaskID, attachments, email.Attachments)
	}

	return c.Status(fiber.StatusCreated).JSON(result)
}

// replay answers a request whose Idempotency-Key its caller already used:
// the first answer again for the same request, 422 for another. done is false
// when the key is new.
func (h *notificationHandlerImpl) replay(c fiber.Ctx, sentBy, key, hash string) (bool, error) {
	earlier, err := h.db.GetNotificationByIdempotencyKey(c.Context(), database.GetNotificationByIdempotencyKeyParams{SentBy: sentBy, IdempotencyKey: key})
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return true, err
	}
	if earlier.RequestSha256 != hash {
		return true, errIdempotencyKeyReused
	}
	var result NotificationResult
	if err := json.Unmarshal(earlier.Result, &result); err != nil {
		return true, err
	}
	c.Set("Idempotent-Replayed", "true")
	return true, c.Status(fiber.StatusCreated).JSON(result)
}

// logNotification writes the line the per-type and per-channel counts are
// read from: the type, the lane and each channel's counts. No person, address
// or variable is in it.
func logNotification(result NotificationResult, lane string) {
	for channel, outcome := range result.Channels {
		event := log.Info().
			Str("event", "notification_queued").
			Str("notification_id", result.ID.String()).
			Str("type", result.Type).
			Str("lane", lane).
			Str("channel", channel).
			Int("queued", outcome.Queued).
			Int("failed", outcome.Failed)
		for reason, n := range outcome.Skipped {
			event = event.Int("skipped_"+reason, n)
		}
		event.Msg("notification queued")
	}
}

// ListTypes godoc
//
//	@Summary		Bildirim türlerini listele
//	@Description	Arşivlenmişler dahil bütün bildirim türlerini anahtarlarıyla döndürür: tercih kategorisi, zorunlu olup olmadığı, varsayılan kanalları ve kuyruk şeridi.
//	@Description
//	@Description	Yetki: skynotify:templates:read ya da skynotify:mails:read rolü (yalnız okur).
//	@Tags			Bildirimler
//	@Produce		json
//	@Success		200	{array}		handlers.NotificationType
//	@Failure		403	{object}	apperrors.Problem	"Yetki yok"
//	@ID				listNotificationTypes
//	@Security		keycloak
//	@Router			/notification_types [get]
func (h *notificationHandlerImpl) ListTypes(c fiber.Ctx) error {
	rows, err := h.db.ListNotificationTypes(c.Context())
	if err != nil {
		return err
	}
	variants, err := h.db.ListNotificationVariants(c.Context())
	if err != nil {
		return err
	}
	inbox := make(map[string]*InboxVariant, len(variants))
	for _, v := range variants {
		if v.Channel == ChannelInbox {
			inbox[v.Type] = inboxVariantOf(v)
		}
	}
	types := make([]NotificationType, len(rows))
	for i, row := range rows {
		types[i] = notificationTypeOf(row, inbox[row.Key])
	}
	return c.JSON(types)
}

// GetType godoc
//
//	@Summary		Bildirim türünü getir
//	@Description	Bildirim türünü anahtarıyla döndürür.
//	@Description
//	@Description	Yetki: skynotify:templates:read ya da skynotify:mails:read rolü (yalnız okur).
//	@Tags			Bildirimler
//	@Produce		json
//	@Param			key	path		string	true	"Tür anahtarı"
//	@Success		200	{object}	handlers.NotificationType
//	@Failure		403	{object}	apperrors.Problem	"Yetki yok"
//	@Failure		404	{object}	apperrors.Problem	"Tür yok"
//	@ID				getNotificationType
//	@Security		keycloak
//	@Router			/notification_types/{key} [get]
func (h *notificationHandlerImpl) GetType(c fiber.Ctx) error {
	row, err := h.db.GetNotificationType(c.Context(), c.Params("key"))
	if err != nil {
		return err
	}
	var inbox *InboxVariant
	variant, err := h.db.GetNotificationVariant(c.Context(), database.GetNotificationVariantParams{Type: row.Key, Channel: ChannelInbox})
	switch {
	case err == nil:
		inbox = inboxVariantOf(variant)
	case !errors.Is(err, pgx.ErrNoRows):
		return err
	}
	return c.JSON(notificationTypeOf(row, inbox))
}

// PutType godoc
//
//	@Summary		Bildirim türünü yaz
//	@Description	Anahtarın türünü verilen haliyle yazar: tercih kategorisi (null: yok), zorunlu olup olmadığı (zorunlu türde tercihlere bakılmaz), varsayılan kanalları (email, inbox), kuyruk şeridi ve gelen kutusuna gidiyorsa gelen kutusu metni (title, summary, link; bildirimin değişkenleri üzerinde Go text/template). link / ile başlayan uygulama içi yol ya da yildizskylab.com veya alt alan adlarında şema ve alan adı açık yazılmış bir https adresidir. Var olan tür gelen kutusu metniyle birlikte üzerine yazılır; arşiv durumu değişmez. Türün e-posta biçimi aynı anahtarlı şablondur (PUT /templates/by-key/{key}).
//	@Description
//	@Description	Yetki: skynotify:templates:write rolü.
//	@Tags			Bildirimler
//	@Accept			json
//	@Produce		json
//	@Param			key		path		string							true	"Tür anahtarı; şablon anahtarlarıyla aynı karakterler"
//	@Param			body	body		requests.PutNotificationType	true	"Tür"
//	@Success		200		{object}	handlers.NotificationType
//	@Failure		400		{object}	apperrors.Problem	"Gövde geçersiz (validation.error), kategori geçersiz (notification_type.invalid_category), gelen kutusu metni gerekli (notification_type.inbox_variant_required), kullanılmıyor (notification_type.inbox_variant_unused) ya da geçersiz (notification_type.inbox_variant_invalid; params.part)"
//	@Failure		403		{object}	apperrors.Problem	"Yetki yok"
//	@ID				putNotificationType
//	@Security		keycloak
//	@Router			/notification_types/{key} [put]
func (h *notificationHandlerImpl) PutType(c fiber.Ctx) error {
	key := c.Params("key")
	if !validator.IsTemplateKey(key) {
		return errInvalidTemplateKey
	}
	var params requests.PutNotificationType
	if err := c.Bind().Body(&params); err != nil {
		return err
	}
	if params.Category != nil && !notificationCategory.MatchString(*params.Category) {
		return errNotificationCategory
	}
	if err := checkInboxVariant(params.DefaultChannels, params.Inbox); err != nil {
		return err
	}
	var row database.NotificationType
	var inbox *InboxVariant
	err := h.db.InTx(c.Context(), func(q *database.Queries) error {
		var err error
		row, err = q.UpsertNotificationType(c.Context(), database.UpsertNotificationTypeParams{
			Key:             key,
			Category:        params.Category,
			Required:        params.Required,
			DefaultChannels: params.DefaultChannels,
			Lane:            params.Lane,
		})
		if err != nil {
			return err
		}
		if params.Inbox == nil {
			return q.DeleteNotificationVariant(c.Context(), database.DeleteNotificationVariantParams{Type: key, Channel: ChannelInbox})
		}
		variant, err := q.UpsertNotificationVariant(c.Context(), database.UpsertNotificationVariantParams{
			Type: key, Channel: ChannelInbox, Title: params.Inbox.Title, Summary: params.Inbox.Summary, Link: params.Inbox.Link,
		})
		if err != nil {
			return err
		}
		inbox = inboxVariantOf(variant)
		return nil
	})
	if err != nil {
		return err
	}
	return c.JSON(notificationTypeOf(row, inbox))
}
