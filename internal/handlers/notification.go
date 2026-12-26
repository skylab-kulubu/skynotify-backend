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
	"github.com/skylab-kulubu/skynotify-backend/internal/consent"
	"github.com/skylab-kulubu/skynotify-backend/internal/database"
	"github.com/skylab-kulubu/skynotify-backend/internal/mailer"
	"github.com/skylab-kulubu/skynotify-backend/internal/push"
	"github.com/skylab-kulubu/skynotify-backend/internal/requests"
	"github.com/skylab-kulubu/skynotify-backend/internal/unsubscribe"
	"github.com/skylab-kulubu/skynotify-backend/pkg/validator"
)

// NotificationsSendRole lets a service send POST /v1/notifications;
// core's service account holds it.
const NotificationsSendRole = "skynotify:notifications:send"

// IdempotencyKeyHeader names the header every POST /v1/notifications carries.
const IdempotencyKeyHeader = "Idempotency-Key"

// The channels a notification type may go by: e-mail and the in-app inbox
// (ChannelInbox, inbox.go) and push, which needs the inbox (docs/push.md).
const (
	ChannelEmail = "email"
	ChannelPush  = "push"
)

// Why a recipient got nothing on a channel.
const (
	// The person's allowed_channels do not hold the channel: for an optional
	// type, and for push whatever the type.
	SkipNotAllowed = "not_allowed"
	// Keycloak has no user of that sub, or the recipient has no account: the
	// inbox and push are an account's.
	SkipUnknownPerson = "unknown_person"
	// The Keycloak account is disabled, or core is erasing it.
	SkipDisabled = "disabled"
	// No address on the channel: none in the request and none in Keycloak.
	SkipNoAddress = "no_address"
	// The address Keycloak holds is not verified.
	SkipUnverified = "unverified"
	// Another address of the person's left the duyuru stream
	// (account_addresses). The one the mail goes to is the mailer's to see.
	SkipUnsubscribed = "unsubscribed"
	// Push: SKYNOTIFY_PUSH is off.
	SkipPushOff = "push_off"
	// Push: the person has no phone registered.
	SkipNoDevice = "no_device"
	// Push: none of the person's phones may show a notification.
	SkipPermissionDenied = "permission_denied"
	// Push: Keycloak did not answer a lookup only push needed.
	SkipDirectoryUnavailable = "directory_unavailable"
	// Push: the phones have no notification channel for the type (push.Sends).
	SkipTypeUnsupported = "type_unsupported"
	// Push: the type's inbox text reads something a phone may not show
	// (lockScreenProblems).
	SkipTextNotAllowed = "text_not_allowed"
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
	errChannelsUnknown = apperrors.New(
		"notification.channels_unknown",
		"This version of SkyNotify knows none of the type's channels. Nothing was queued; retry with the same Idempotency-Key.",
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
	errSubRequired = apperrors.New(
		"notification.sub_required",
		"A recipient without a sub is somebody without an account: only an optional notification type of the bulk lane that goes by e-mail takes one.",
		fiber.StatusBadRequest,
	)
	errUnsubscribeLinkUnavailable = apperrors.New(
		"notification.unsubscribe_link_unavailable",
		"A recipient without a sub needs SkyNotify's own unsubscribe link, and it is off (SKYNOTIFY_UNSUBSCRIBE_LINK). Nothing was queued; retry with the same Idempotency-Key.",
		fiber.StatusServiceUnavailable,
	)
	errPushRequiresInbox = apperrors.New(
		"notification_type.push_requires_inbox",
		"If default_channels includes push, it must also include inbox.",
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
	PatchType(c fiber.Ctx) error
	ListTypeRevisions(c fiber.Ctx) error
	RestoreTypeRevision(c fiber.Ctx) error
	PreviewInboxText(c fiber.Ctx) error
}

type notificationHandlerImpl struct {
	db     *database.Store
	mailer mailer.Transactional
	people PersonDirectory
	inbox  *InboxMetrics
	push   push.Mode
	link   func(address string) (string, bool)
}

// NotificationOption changes how NewNotificationHandler makes the handler.
type NotificationOption func(*notificationHandlerImpl)

// WithInboxMetrics counts the inbox items the notifications write.
func WithInboxMetrics(metrics *InboxMetrics) NotificationOption {
	return func(h *notificationHandlerImpl) { h.inbox = metrics }
}

// WithPush is SKYNOTIFY_PUSH; off without it.
func WithPush(mode push.Mode) NotificationOption {
	return func(h *notificationHandlerImpl) { h.push = mode }
}

// WithAddressLink is SkyNotify's own unsubscribe link of an address
// (unsubscribe.Config.Link), for a recipient without an account. Without it
// such a recipient is refused.
func WithAddressLink(link func(address string) (string, bool)) NotificationOption {
	return func(h *notificationHandlerImpl) { h.link = link }
}

func NewNotificationHandler(db *database.Store, m mailer.Transactional, people PersonDirectory, opts ...NotificationOption) NotificationHandler {
	h := &notificationHandlerImpl{db: db, mailer: m, people: people}
	for _, opt := range opts {
		opt(h)
	}
	return h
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
	// The type's inbox text; null when it has none. While default_channels does not hold inbox the text is kept but not used.
	Inbox *InboxVariant `json:"inbox"`
	// Goes up by one with every change; PATCH names the one it was made from.
	Revision int `json:"revision"`
	// When an operator changed the type; null once the Template seed wrote it again, or while nobody has.
	OperatorChangedAt *time.Time `json:"operator_changed_at" extensions:"x-nullable"`
	// The name that operator's token carried; null when not known or operator_changed_at is null.
	OperatorChangedByName *string `json:"operator_changed_by_name" extensions:"x-nullable"`
	// One notification's variables as an example: the names an inbox text may use. Null when the seed gave none.
	SampleVariables json.RawMessage `json:"sample_variables" swaggertype:"object" extensions:"x-nullable"`
}

func notificationTypeOf(state database.NotificationTypeState) NotificationType {
	t := NotificationType{Key: state.Key, Category: state.Category, Required: state.Required, DefaultChannels: state.DefaultChannels, Lane: state.Lane,
		ArchivedAt: state.ArchivedAt, Inbox: inboxVariantOf(state.Inbox), Revision: state.Revision, OperatorChangedAt: state.OperatorChangedAt,
		OperatorChangedByName: state.OperatorName, SampleVariables: state.SampleVariables}
	if t.DefaultChannels == nil {
		t.DefaultChannels = []string{}
	}
	return t
}

// ChannelResult is what a notification did on one channel.
type ChannelResult struct {
	// The send its deliveries on this channel belong to (GET /mail_tasks/{id} for e-mail); null when nobody was queued.
	TaskID *uuid.UUID `json:"task_id"`
	// Recipients queued on the channel; for inbox, the items written; for push, the people with a delivery to at least one phone.
	Queued int `json:"queued"`
	// Recipients whose message did not render: for e-mail written failed on the send, for inbox and push nothing.
	Failed int `json:"failed"`
	// Recipients left out, by reason: not_allowed, unknown_person, disabled, no_address, unverified, unsubscribed; for push also push_off, no_device, permission_denied, type_unsupported, text_not_allowed, directory_unavailable.
	Skipped map[string]int `json:"skipped"`
	// E-mail only: how many of the request's Mail attachments go with the mail (ADR 0082); left out when none.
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
	// By channel, each of the type's default channels this version knows.
	Channels map[string]ChannelResult `json:"channels"`
}

// person is one recipient as the channels see them: the request's fields,
// and Keycloak's when the request left the address out.
type person struct {
	recipient requests.NotificationRecipient
	looked    bool
	user      *gocloak.User
}

// userOf is the person in Keycloak, asked once; nil when there is none.
func (h *notificationHandlerImpl) userOf(ctx context.Context, p *person) (*gocloak.User, error) {
	if !p.looked {
		user, err := h.people.GetUser(ctx, p.recipient.Sub.String())
		if err != nil {
			return nil, err
		}
		p.looked, p.user = true, user
	}
	return p.user, nil
}

// turnedOnAt is the request's turned_on_at; zero without one.
func turnedOnAt(p *person) time.Time {
	if at := p.recipient.TurnedOnAt; at != nil {
		return *at
	}
	return time.Time{}
}

// emailOf is the person's address and name for e-mail, or why there is none:
// the request's address when it has one; else Keycloak's primary e-mail,
// for an enabled account whose address is verified.
func (h *notificationHandlerImpl) emailOf(ctx context.Context, p *person) (mailer.RecipientInfo, string, error) {
	info := mailer.RecipientInfo{FullName: strings.TrimSpace(p.recipient.Name), Email: strings.TrimSpace(p.recipient.Email),
		UnsubscribeURL: p.recipient.UnsubscribeURL}
	if sub := p.recipient.Sub; sub != uuid.Nil {
		info.Sub = &sub
	}
	info.TurnedOnAt = turnedOnAt(p)
	if info.Email == "" {
		user, err := h.userOf(ctx, p)
		if err != nil {
			return info, "", err
		}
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

// addressLinks gives the recipients without a sub SkyNotify's own link: they
// have no account, so core has none for them.
func (h *notificationHandlerImpl) addressLinks(kind database.NotificationType, recipients []requests.NotificationRecipient) error {
	for i, r := range recipients {
		if r.Sub != uuid.Nil {
			continue
		}
		at := map[string]interface{}{"recipient": i}
		if kind.Required || kind.Lane != "bulk" || !slices.Contains(kind.DefaultChannels, ChannelEmail) {
			return errSubRequired.WithParams(at)
		}
		if r.UnsubscribeURL != "" {
			return errUnsubscribeURLNotAllowed.WithParams(at)
		}
		ok := false
		if h.link != nil {
			recipients[i].UnsubscribeURL, ok = h.link(consent.NormalizeAddress(r.Email))
		}
		if !ok {
			return errUnsubscribeLinkUnavailable.WithParams(at)
		}
	}
	return nil
}

// whoClosed is who of people closed the duyuru stream, whose account's
// addresses are the request's account_addresses: core is not asked again.
// Recipients without a sub have no account and are no one person.
func (h *notificationHandlerImpl) whoClosed(ctx context.Context, people []*person) (unsubscribe.People, error) {
	owners := map[string]string{}
	for _, p := range people {
		if p.recipient.Sub == uuid.Nil {
			continue
		}
		for _, address := range p.recipient.AccountAddresses {
			owners[consent.NormalizeAddress(address)] = p.recipient.Sub.String()
		}
	}
	if len(owners) == 0 {
		return unsubscribe.People{}, nil
	}
	closed, err := h.db.ListClosedAddresses(ctx)
	if err != nil {
		return unsubscribe.People{}, err
	}
	return unsubscribe.PeopleWhoClosed(closed, func(address string) (string, bool) { return owners[address], true }), nil
}

// channelAllowed is the rule: a required
// type goes on its channels whatever the person allows; an optional one only
// on those core says the person allows. The inbox does not look at
// preferences: it is written for an optional type too. Push
// always does: it goes only where core says the person allows it, for a
// required type too, and nowhere when core does not say.
func channelAllowed(required bool, allowed *[]string, channel string) bool {
	if channel == ChannelInbox || (required && channel != ChannelPush) {
		return true
	}
	return allowed != nil && slices.Contains(*allowed, channel)
}

// pushLookupFailures is how many lookups Keycloak may leave unanswered before
// a notification stops asking it for push: it is down, and the e-mail and the
// inbox wait for the answer.
const pushLookupFailures = 3

// pushLookupBudget is how long one lookup only push needs may take.
const pushLookupBudget = 2 * time.Second

// pushPeople are those of people push goes to, and why the others are left
// out; textAllowed is whether the type's inbox text may stand on a phone.
// Keycloak is asked only about a person who has a phone to send to and
// was not looked up for e-mail; when it does not answer in time, that person's
// push is left out and the other channels go.
func (h *notificationHandlerImpl) pushPeople(ctx context.Context, kind string, required, textAllowed bool, people []*person, erased map[uuid.UUID]bool) ([]uuid.UUID, ChannelResult, error) {
	outcome := ChannelResult{Skipped: map[string]int{}}
	if !h.push.Writes() {
		outcome.Skipped[SkipPushOff] = len(people)
		return nil, outcome, nil
	}
	var allowed []*person
	var subs []uuid.UUID
	for _, p := range people {
		if p.recipient.Sub == uuid.Nil {
			outcome.Skipped[SkipUnknownPerson]++
			continue
		}
		if erased[p.recipient.Sub] {
			outcome.Skipped[SkipDisabled]++
			continue
		}
		if !channelAllowed(required, p.recipient.AllowedChannels, ChannelPush) {
			outcome.Skipped[SkipNotAllowed]++
			continue
		}
		allowed = append(allowed, p)
		subs = append(subs, p.recipient.Sub)
	}
	if len(allowed) == 0 {
		return nil, outcome, nil
	}
	if !push.Sends(kind) {
		outcome.Skipped[SkipTypeUnsupported] = len(allowed)
		return nil, outcome, nil
	}
	if !textAllowed {
		outcome.Skipped[SkipTextNotAllowed] = len(allowed)
		return nil, outcome, nil
	}
	rows, err := h.db.ListPushPeople(ctx, subs)
	if err != nil {
		return nil, outcome, err
	}
	permitted := make(map[uuid.UUID]bool, len(rows))
	for _, row := range rows {
		permitted[row.UserID] = row.Permitted
	}
	var to []uuid.UUID
	failures := 0
	for _, p := range allowed {
		shows, hasPhone := permitted[p.recipient.Sub]
		if !hasPhone {
			outcome.Skipped[SkipNoDevice]++
			continue
		}
		if !shows {
			outcome.Skipped[SkipPermissionDenied]++
			continue
		}
		if !p.looked && failures >= pushLookupFailures {
			outcome.Skipped[SkipDirectoryUnavailable]++
			continue
		}
		lookup, cancel := context.WithTimeout(ctx, pushLookupBudget)
		user, err := h.userOf(lookup, p)
		cancel()
		switch {
		case err != nil:
			failures++
			outcome.Skipped[SkipDirectoryUnavailable]++
		case user == nil:
			outcome.Skipped[SkipUnknownPerson]++
		case !gocloak.PBool(user.Enabled):
			outcome.Skipped[SkipDisabled]++
		default:
			to = append(to, p.recipient.Sub)
		}
	}
	return to, outcome, nil
}

// checkPushChannel refuses push without the inbox.
func checkPushChannel(channels []string) error {
	if slices.Contains(channels, ChannelPush) && !slices.Contains(channels, ChannelInbox) {
		return errPushRequiresInbox
	}
	return nil
}

// splitChannels parts a type's channels into those this image sends on and
// those it does not know: a newer image with more channels may have written
// the type before this one was rolled back to.
func splitChannels(channels []string) (known, unknown []string) {
	for _, channel := range channels {
		switch channel {
		case ChannelEmail, ChannelInbox, ChannelPush:
			known = append(known, channel)
		default:
			unknown = append(unknown, channel)
		}
	}
	return known, unknown
}

// warnUnknownChannels writes a warning for each channel a notification was
// not sent on because this image does not know it. No person is in it; id is
// nil when the notification was refused.
func warnUnknownChannels(ctx context.Context, unknown []string, id *uuid.UUID, kind string, recipients int) {
	for _, channel := range unknown {
		event := log.Warn().Ctx(ctx).
			Str("event", "notification_channel_unknown").
			Str("type", kind).
			Str("channel", channel).
			Int("recipients", recipients)
		if id != nil {
			event = event.Str("notification_id", id.String())
		}
		event.Msg("notification: the type has a channel this version does not know; nothing went on it")
	}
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
//	@Summary		Send a notification to people
//	@Description	core says what happened (type) and to whom (recipients, by Keycloak sub); SkyNotify picks each person's channels: the type's default channels, for an optional type only those in the person's allowed_channels (a required type ignores them), and only where the person has an address. E-mail goes to the request's address or, without one, to the person's primary e-mail in Keycloak; a person Keycloak does not know, a disabled account and an unverified address are skipped and counted. The e-mail is the template of the type's key, queued in the type's lane. The inbox does not look at allowed_channels: every recipient gets an item, the type's inbox text rendered with the variables, kept 90 days or until expires_at. Push (SKYNOTIFY_PUSH, off by default) goes to the person's registered phones, only where allowed_channels hold push, for a required type too: the inbox item's title and at most 240 characters of its summary, with the type, the item's id and its link; an event.message push carries no link. When Keycloak does not answer a lookup only push needs, that person's push is left out (directory_unavailable) and the rest goes. A type whose inbox text reads what a phone may not show gets no push (text_not_allowed). An optional type of the bulk lane may give a recipient core's unsubscribe_url: the e-mail renders it as .UnsubscribeUrl and, while SKYNOTIFY_LIST_UNSUBSCRIBE is on, carries it in List-Unsubscribe and List-Unsubscribe-Post (RFC 8058) from the duyuru mailbox; any other type refuses it. Such a type with e-mail among its channels also takes somebody without an account, by email and without a sub: they get the e-mail and nothing on the other channels (skipped unknown_person), and it carries SkyNotify's own unsubscribe link. The Idempotency-Key header is required: the same key from the same caller answers the first answer again (Idempotent-Replayed: true) and queues nothing; a different request with it is 422. A notification to exactly one recipient may carry Mail attachments (ADR 0082), by the rules of POST /mail_tasks/single: only its e-mail carries them, the inbox ignores them; they are not part of the Idempotency-Key's digest. Only a service account's token with skynotify:notifications:send may call it.
//	@Tags			Bildirimler
//	@Accept			json
//	@Produce		json
//	@Param			Idempotency-Key	header		string						true	"The notification's own key: 1 to 255 visible ASCII characters, the same on every retry"
//	@Param			notification	body		requests.SendNotification	true	"The notification"
//	@Success		201				{object}	handlers.NotificationResult
//	@Header			201				{string}	Idempotent-Replayed	"true when the answer is the first answer to this Idempotency-Key"
//	@Failure		400				{object}	apperrors.Problem	"validation.error; notification.idempotency_key_required; notification.allowed_channels_required, notification.sub_required, notification.unsubscribe_url_not_allowed, notification.unsubscribe_url_invalid, notification.unsubscribe_url_required (an optional bulk-lane type's e-mail recipient without one while SKYNOTIFY_BULK_PREFERENCE is on) (params.recipient: its index); notification.expires_at_past; attachment.single_recipient_only, attachment.too_many, attachment.type_not_allowed, attachment.content_invalid, attachment.content_type_mismatch, attachment.too_large (params.index: which file)"
//	@Failure		403				{object}	apperrors.Problem	"server.forbidden: no skynotify:notifications:send; auth.service_account_required: a person's token"
//	@Failure		409				{object}	apperrors.Problem	"notification.email_variant_missing: the type goes by e-mail and has no template of its key; notification.inbox_variant_missing; notification.channels_unknown: this version knows none of the type's channels, nothing was queued"
//	@Failure		422				{object}	apperrors.Problem	"notification.type_unknown; notification.idempotency_key_reused"
//	@Failure		503				{object}	apperrors.Problem	"notification.directory_unavailable: Keycloak did not answer a lookup the e-mail needs; notification.unsubscribe_link_unavailable: a recipient without a sub while SkyNotify's own link is off; nothing was queued"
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
	if err := h.addressLinks(kind, params.Recipients); err != nil {
		return err
	}
	// An unsubscribe link only on mail one may unsubscribe from: an optional type in the bulk lane, never account or system
	// mail.
	// While every duyuru mail must carry its way out,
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
	// A channel this image does not know is left out, never taken for e-mail.
	// With no other channel the notification would be lost: it is refused
	// instead, and the caller's retry delivers once the channel is known.
	channels, unknownChannels := splitChannels(kind.DefaultChannels)
	if len(channels) == 0 {
		warnUnknownChannels(ctx, unknownChannels, nil, kind.Key, len(params.Recipients))
		return errChannelsUnknown.WithParams(map[string]interface{}{"type": kind.Key})
	}
	var template database.Template
	if slices.Contains(channels, ChannelEmail) {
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
	pushTextAllowed := true
	if slices.Contains(channels, ChannelInbox) {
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
		// A text from before the rule, or written past it: the phones are
		// left out, the inbox and the e-mail go.
		if slices.Contains(channels, ChannelPush) && h.push.Writes() {
			problems := lockScreenProblems(kind.Key, database.NotificationTypeInbox{Title: variant.Title, Summary: variant.Summary, Link: variant.Link})
			if len(problems) > 0 {
				pushTextAllowed = false
				log.Warn().Ctx(ctx).Str("type", kind.Key).Str("field", problems[0].Field).Str("name", problems[0].Name).
					Msg("notification: the inbox text reads what a phone may not show; no push was written")
			}
		}
	}

	// Each person once, in the order named.
	people := make([]*person, 0, len(params.Recipients))
	seen := make(map[string]bool, len(params.Recipients))
	result := NotificationResult{Type: kind.Key, Channels: map[string]ChannelResult{}}
	for _, r := range params.Recipients {
		who := r.Sub.String()
		if r.Sub == uuid.Nil {
			who = consent.NormalizeAddress(r.Email)
		}
		if seen[who] {
			result.Duplicates++
			continue
		}
		seen[who] = true
		people = append(people, &person{recipient: r})
	}
	result.Recipients = len(people)

	// A person whose account core is erasing gets nothing on any channel,
	// whatever the type: a row written now would outlive their erasure.
	subs := make([]uuid.UUID, 0, len(people))
	for _, p := range people {
		subs = append(subs, p.recipient.Sub)
	}
	gone, err := h.db.GetErasedPeople(ctx, subs)
	if err != nil {
		return err
	}
	erased := make(map[uuid.UUID]bool, len(gone))
	for _, sub := range gone {
		erased[sub] = true
	}

	var off unsubscribe.People
	if !kind.Required && kind.Lane == "bulk" {
		if off, err = h.whoClosed(ctx, people); err != nil {
			return err
		}
	}

	var emails []mailer.RecipientInfo
	var inboxPeople []uuid.UUID
	var inboxText renderedInbox
	for _, channel := range channels {
		outcome := ChannelResult{Skipped: map[string]int{}}
		if channel == ChannelPush {
			continue // after the others, below
		}
		if channel == ChannelInbox {
			// The inbox needs no address: the sub is the person's inbox. The
			// text is the same for everyone, so it renders once; when it does
			// not, nobody gets an item and every recipient is counted failed.
			for _, p := range people {
				if p.recipient.Sub == uuid.Nil {
					outcome.Skipped[SkipUnknownPerson]++
					continue
				}
				if erased[p.recipient.Sub] {
					outcome.Skipped[SkipDisabled]++
					continue
				}
				if !channelAllowed(kind.Required, p.recipient.AllowedChannels, channel) {
					outcome.Skipped[SkipNotAllowed]++
					continue
				}
				inboxPeople = append(inboxPeople, p.recipient.Sub)
			}
			var failure string
			if inboxText, failure = inbox.render(params.Variables); failure != "" {
				log.Error().Ctx(c.Context()).Str("type", kind.Key).Str("part", failure).Msg("notification: the inbox text did not render; no item was written")
				outcome.Failed, inboxPeople = len(inboxPeople), nil
			}
			result.Channels[channel] = outcome
			continue
		}
		for _, p := range people {
			if erased[p.recipient.Sub] {
				outcome.Skipped[SkipDisabled]++
				continue
			}
			if !channelAllowed(kind.Required, p.recipient.AllowedChannels, channel) {
				outcome.Skipped[SkipNotAllowed]++
				continue
			}
			// E-mail: the other channels splitChannels lets in are above.
			if off.Closed(p.recipient.Sub.String(), turnedOnAt(p)) {
				outcome.Skipped[SkipUnsubscribed]++
				continue
			}
			info, skip, err := h.emailOf(ctx, p)
			if err != nil {
				log.Error().Ctx(c.Context()).Err(err).Str("type", kind.Key).Msg("notification: Keycloak did not answer a recipient's lookup")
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

	// Push last: what it asks Keycloak about a person never changes their
	// e-mail. Each push needs the recipient's inbox item so the recipient
	// can open the full message from the notification.
	var pushPeople []uuid.UUID
	if slices.Contains(channels, ChannelPush) {
		to, outcome, err := h.pushPeople(ctx, kind.Key, kind.Required, pushTextAllowed, people, erased)
		if err != nil {
			return err
		}
		if len(inboxPeople) > 0 {
			pushPeople = to
		} else {
			outcome.Failed = len(to)
		}
		result.Channels[ChannelPush] = outcome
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
		if len(pushPeople) > 0 {
			reached, err := q.InsertPushDeliveries(ctx, database.InsertPushDeliveriesParams{NotificationID: id, UserIds: pushPeople, DeliveryMode: string(h.push)})
			if err != nil {
				return err
			}
			outcome := result.Channels[ChannelPush]
			outcome.Queued = reached
			// A phone deleted since it was looked up.
			if gone := len(pushPeople) - reached; gone > 0 {
				outcome.Skipped[SkipNoDevice] += gone
			}
			result.Channels[ChannelPush] = outcome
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
	h.inbox.wrote(inboxFromNotification, result.Channels[ChannelInbox].Queued)
	logNotification(c.Context(), result, kind.Lane)
	warnUnknownChannels(c.Context(), unknownChannels, &result.ID, kind.Key, result.Recipients)
	if email, ok := result.Channels[ChannelEmail]; ok && email.TaskID != nil {
		logAttachmentsQueued(c.Context(), *email.TaskID, attachments, email.Attachments)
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
func logNotification(ctx context.Context, result NotificationResult, lane string) {
	for channel, outcome := range result.Channels {
		event := log.Info().Ctx(ctx).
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
//	@Summary		List the notification types
//	@Description	Every notification type, archived ones included, by key: its preference category, whether it is required, its default channels, its lane, its inbox text, its revision and, while it is as an operator left it, who changed it and when.
//	@Tags			Bildirimler
//	@Produce		json
//	@Success		200	{array}		handlers.NotificationType
//	@Failure		403	{object}	apperrors.Problem	"Forbidden"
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
	operators, err := h.db.ListNotificationTypeOperators(c.Context(), nil)
	if err != nil {
		return err
	}
	inbox := make(map[string]*database.NotificationTypeInbox, len(variants))
	for _, v := range variants {
		if v.Channel == ChannelInbox {
			inbox[v.Type] = &database.NotificationTypeInbox{Title: v.Title, Summary: v.Summary, Link: v.Link}
		}
	}
	names := make(map[string]*string, len(operators))
	for _, o := range operators {
		names[o.Type] = o.AuthorName
	}
	types := make([]NotificationType, len(rows))
	for i, row := range rows {
		types[i] = notificationTypeOf(database.NotificationTypeState{NotificationType: row, Inbox: inbox[row.Key], OperatorName: names[row.Key]})
	}
	return c.JSON(types)
}

// GetType godoc
//
//	@Summary	Get a notification type
//	@Tags		Bildirimler
//	@Produce	json
//	@Param		key	path		string	true	"The type's key"
//	@Success	200	{object}	handlers.NotificationType
//	@Failure	403	{object}	apperrors.Problem	"Forbidden"
//	@Failure	404	{object}	apperrors.Problem	"Not Found"
//	@ID			getNotificationType
//	@Security	keycloak
//	@Router		/notification_types/{key} [get]
func (h *notificationHandlerImpl) GetType(c fiber.Ctx) error {
	state, err := h.db.ReadNotificationType(c.Context(), c.Params("key"))
	if err != nil {
		return err
	}
	return c.JSON(notificationTypeOf(state))
}

// PutType godoc
//
//	@Summary		State a notification type (Template seed)
//	@Description	Writes the type of the key as the Template seed states it: its preference category (null: none), whether it is required (preferences not looked at), its default channels (email, inbox, push; push needs inbox, and an inbox text that reads only what a lock screen may show), its queue lane and, when it goes to the inbox, its inbox text (title, summary, link: Go text/template over the notification's variables; the link an in-app path starting with one /, or an https address on yildizskylab.com or one of its subdomains with the scheme and host written out). A type that exists is written over, its inbox text with it (left out, its inbox text goes); its archive stays as it is. Every write is a new revision; a seed that asks for what the type already is writes nothing. What an operator changed since the last seed, the text a closed inbox keeps too, is not written over unless force=true: 409, and only sample_variables is written, with no new revision; forced, the operator's revision stays in the history and can be restored. sample_variables, one notification's variables as an example, are what an operator's text is checked and previewed with. The type's e-mail variant is the template of the same key (PUT /templates/by-key/{key}).
//	@Tags			Bildirimler
//	@Accept			json
//	@Produce		json
//	@Param			key		path		string							true	"The type's key, the Template key's alphabet"
//	@Param			force	query		bool							false	"Write even over an operator's change"	default(false)
//	@Param			body	body		requests.PutNotificationType	true	"The type"
//	@Success		200		{object}	handlers.NotificationType
//	@Failure		400		{object}	apperrors.Problem	"validation.error; notification_type.invalid_category; notification_type.push_requires_inbox; notification_type.inbox_variant_required; notification_type.inbox_variant_unused; notification_type.inbox_variant_invalid (params.part; params.name: the action, function or, for a type with push, field an inbox text may not use)"
//	@Failure		403		{object}	apperrors.Problem	"Forbidden"
//	@Failure		409		{object}	apperrors.Problem	"notification_type.seed_conflict (params: changed_by_name, changed_at, fields: default_channels, inbox.title, inbox.summary, inbox.link)"
//	@ID				putNotificationType
//	@Security		keycloak
//	@Router			/notification_types/{key} [put]
func (h *notificationHandlerImpl) PutType(c fiber.Ctx) error {
	key := c.Params("key")
	if !validator.IsTemplateKey(key) {
		return errInvalidTemplateKey
	}
	force, err := seedForce(c)
	if err != nil {
		return err
	}
	var params requests.PutNotificationType
	if err := c.Bind().Body(&params); err != nil {
		return err
	}
	if params.Category != nil && !notificationCategory.MatchString(*params.Category) {
		return errNotificationCategory
	}
	if err := checkPushChannel(params.DefaultChannels); err != nil {
		return err
	}
	if err := checkInboxVariant(key, params.DefaultChannels, params.Inbox); err != nil {
		return err
	}
	var sample json.RawMessage
	if params.SampleVariables != nil {
		if sample, err = json.Marshal(params.SampleVariables); err != nil {
			return err
		}
	}
	state, err := h.db.SeedNotificationType(c.Context(), key, notificationTypeAuthor(c), database.NotificationTypeSnapshot{
		Category: params.Category, Required: params.Required, DefaultChannels: params.DefaultChannels, Lane: params.Lane,
		Inbox: inboxTextOf(params.Inbox), SampleVariables: sample,
	}, force)
	if err != nil {
		return notificationTypeError(err)
	}
	return c.JSON(notificationTypeOf(state))
}
