package handlers

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/skynotify-backend/internal/apperrors"
	"github.com/skylab-kulubu/skynotify-backend/internal/database"
	"github.com/skylab-kulubu/skynotify-backend/internal/ptr"
	"github.com/skylab-kulubu/skynotify-backend/internal/requests"
)

// The templates whose sends carry a credential — a login or verification
// code, a password reset or account link, a ticket's code — are locked
// sensitive, whatever their row says: their links are never counted (the
// pixel only) and every opening of their content is recorded. Their content
// is shown as sent all the same (Yusuf, 2026-11-24: nothing is masked). The
// panel and the seed cannot unmark them, and a write that gives a template
// such a key marks it sensitive. This is the one list in Go;
// the database holds the same in template_key_content_locked() (migration
// 20261013140000), and a test keeps the two together.
//
// What sends to SkyNotify today (origin/main of every repo, 2026-10-12):
//   - e-skylab-keycloak SPI: keycloak.verify-email, keycloak.reset-password,
//     keycloak.update-email, keycloak.idp-link, keycloak.personal-email-confirm
//     (a 6-digit code) and keycloak.generic (any other Keycloak mail, an
//     e-mail login code or link among them);
//   - account center (skynotify-frontend emails/): account.security-alert,
//     account.primary-email-changed, account.deletion-requested (cancel
//     link), account.deletion-completed;
//   - core-backend: core.contact-consent-confirm (confirmation link), and the
//     event mails the repo holds for it: event.ticket-created and
//     event.reminder (ticket code, QR link); since 2026-11-24 the waiting
//     list mails event.waitlist-promoted (ticket code, QR, page link) and
//     event.waitlist-joined (page link), migration 20261124120000.
//
// Shown, and so not here: core.welcome, core.certificate (its VerifyURL is
// public), club.team-membership, forms.* (form ids, no token), mail.approval-*
// (links need a sign-in), ops.send-failed, event.updated, event.cancelled,
// free.basic. YıldızPlace mails its login link over its own SMTP, not SkyNotify;
// auth., login. and otp. are reserved for such flows when they move here.
var (
	lockedSensitiveKeyPrefixes = []string{"keycloak.", "account.", "auth.", "login.", "otp."}
	lockedSensitiveKeys        = []string{"core.contact-consent-confirm", "event.ticket-created", "event.reminder", "event.waitlist-promoted", "event.waitlist-joined"}
	// A key that names one of these as a word (between dots and dashes), or as
	// two words written with a dash (sign-in, log-in, 2-fa), is taken for a
	// credential mail too, whoever sends it: place.login-link,
	// place.sign-in-link, forms.guest-verify-email, event.ticket-issued.
	lockedSensitiveKeyWords = []string{
		"login", "signin", "code", "otp", "passcode", "password", "reset", "verify", "verification",
		"confirm", "confirmation", "token", "magic", "invite", "activation", "activate", "2fa", "mfa",
		"ticket", "link",
		// Turkish, without its letters: giris, kod, dogrulama, sifre, parola,
		// baglanti, davet, onay.
		"giris", "kod", "kodu", "dogrulama", "sifre", "parola", "baglanti", "baglantisi", "davet", "onay",
	}
)

// ContentSensitiveLocked reports whether a template of this key is locked
// sensitive.
func ContentSensitiveLocked(key *string) bool {
	if key == nil {
		return false
	}
	for _, prefix := range lockedSensitiveKeyPrefixes {
		if strings.HasPrefix(*key, prefix) {
			return true
		}
	}
	for _, locked := range lockedSensitiveKeys {
		if *key == locked {
			return true
		}
	}
	words := strings.FieldsFunc(*key, func(r rune) bool { return r == '.' || r == '-' })
	for i, word := range words {
		if slices.Contains(lockedSensitiveKeyWords, word) {
			return true
		}
		if i+1 < len(words) && slices.Contains(lockedSensitiveKeyWords, word+words[i+1]) {
			return true
		}
	}
	return false
}

var errSensitiveTemplateKey = apperrors.New(
	"template.sensitive_key_immutable",
	"This template's mail carries a code or a one-time link: its key, which keeps it sensitive, cannot be changed or removed.",
	fiber.StatusConflict,
)

var errContentSensitiveLocked = apperrors.New(
	"template.content_sensitive_locked",
	"This template's mail carries a code or a one-time link, so it stays sensitive.",
	fiber.StatusConflict,
)

// lockSensitive marks a template that has a locked key sensitive, recording
// the change, and returns the row as it is then. Other templates are returned
// as they are.
func lockSensitive(ctx context.Context, q *database.Queries, row database.Template, author database.VersionAuthor) (database.Template, error) {
	if !ContentSensitiveLocked(row.Key) || (row.ContentSensitive != nil && *row.ContentSensitive) {
		return row, nil
	}
	old := row.ContentSensitive
	updated, err := q.SetTemplateContentSensitive(ctx, database.SetTemplateContentSensitiveParams{ID: row.ID, ContentSensitive: true})
	if err != nil {
		return row, err
	}
	return updated, recordContentSensitiveChange(ctx, q, row.ID, author, old, updated.ContentSensitive)
}

// recordContentSensitiveChange keeps who changed a template's
// content_sensitive, and from what to what; a write that changed nothing
// records nothing.
func recordContentSensitiveChange(ctx context.Context, q *database.Queries, templateID uuid.UUID, author database.VersionAuthor, old, new *bool) error {
	if ptr.Equal(old, new) {
		return nil
	}
	return q.RecordTemplateContentSensitiveEvent(ctx, database.RecordTemplateContentSensitiveEventParams{
		TemplateID: templateID,
		ActorKind:  author.Kind,
		ActorSub:   author.Sub,
		ActorName:  author.Name,
		OldValue:   old,
		NewValue:   new,
	})
}

// SetContentSensitive godoc
//
//	@Summary		Şablonun gönderimlerini hassas olarak işaretle
//	@Description	Şablonun content_sensitive değerini değiştirir. true ise bundan sonraki gönderimler hassastır: bağlantıları sayılmaz (yalnız piksel) ve içeriğinin her açılışı kaydedilir; false bunu kaldırır. Kuyruğa girdiği anda hassas olan gönderim öyle kalır. İkisi de içeriği gizlemez; skynotify:mails:read rolü her gönderimin içeriğini gönderildiği gibi okur.
//	@Description	Kimlik bilgisi taşıyan şablonlar (keycloak.*, account.*, core.contact-consent-confirm, event.ticket-created, event.reminder) hep hassastır; false 409 döner. Her değişiklik kimin yaptığı ve önceki ile yeni değerle kaydedilir (GET /templates/{id}/content-sensitive/events); aynı değeri yazmak kayıt oluşturmaz. Sürüm yazılmaz, updated_at değişmez. Arşivlenmiş şablon 404 döner.
//	@Description
//	@Description	Yetki: skynotify:templates:write rolü.
//	@Tags			Şablonlar
//	@Accept			json
//	@Produce		json
//	@Param			id		path		string							true	"Şablon kimliği"
//	@Param			body	body		requests.SetContentSensitive	true	"Yeni değer"
//	@Success		200		{object}	handlers.Template
//	@Failure		400		{object}	apperrors.Problem	"Gövde geçersiz"
//	@Failure		403		{object}	apperrors.Problem	"Yetki yok"
//	@Failure		404		{object}	apperrors.Problem	"Şablon yok ya da arşivlenmiş"
//	@Failure		409		{object}	apperrors.Problem	"Şablon kimlik bilgisi taşıdığı için hassas kalır (template.content_sensitive_locked; params.key)"
//	@Failure		500		{object}	apperrors.Problem	"Sunucu hatası"
//	@ID				setContentSensitive
//	@Security		keycloak
//	@Router			/templates/{id}/content-sensitive [put]
func (h *templateHandlerImpl) SetContentSensitive(c fiber.Ctx) error {
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return err
	}
	var params requests.SetContentSensitive
	if err := c.Bind().Body(&params); err != nil {
		return err
	}
	value := *params.ContentSensitive

	var template database.Template
	err = h.db.InTx(c.Context(), func(q *database.Queries) error {
		existing, err := q.LockTemplate(c.Context(), id)
		if err != nil {
			return err
		}
		if !value && ContentSensitiveLocked(existing.Key) {
			return errContentSensitiveLocked.WithParams(map[string]interface{}{"key": *existing.Key})
		}
		if existing.ContentSensitive != nil && *existing.ContentSensitive == value {
			template = existing
			return nil
		}
		template, err = q.SetTemplateContentSensitive(c.Context(), database.SetTemplateContentSensitiveParams{ID: id, ContentSensitive: value})
		if err != nil {
			return err
		}
		return recordContentSensitiveChange(c.Context(), q, id, versionAuthor(c, database.TemplateAuthorKindOperator), existing.ContentSensitive, template.ContentSensitive)
	})
	if err != nil {
		return err
	}
	return h.sendTemplate(c, fiber.StatusOK, template)
}

// ContentSensitiveEvent is one change of a template's content_sensitive.
type ContentSensitiveEvent struct {
	ID uuid.UUID `json:"id"`
	// Who: a person, or the template seed; sub and name as their token carried them.
	Actor database.VersionAuthor `json:"actor"`
	// The value before and after; null is "left to the kind of send".
	OldValue  *bool     `json:"old_value"`
	NewValue  *bool     `json:"new_value"`
	CreatedAt time.Time `json:"created_at"`
}

// ListContentSensitiveEvents godoc
//
//	@Summary		Şablonun hassaslık değişikliklerini listele
//	@Description	Şablonun content_sensitive değerindeki her değişikliği en yeni başta döndürür: kim (kişi ya da seed), ne zaman, önceki ve yeni değer. Arşivlenmiş şablonlar dahildir. X-Total-Count değişiklik sayısını verir.
//	@Description
//	@Description	Yetki: skynotify:templates:read ya da skynotify:mails:read rolü (yalnız okur).
//	@Tags			Şablonlar
//	@Produce		json
//	@Param			id		path		string	true	"Şablon kimliği"
//	@Param			_start	query		int		false	"Başlangıç sırası"
//	@Param			_end	query		int		false	"Bitiş sırası"
//	@Success		200		{array}		handlers.ContentSensitiveEvent
//	@Header			200		{integer}	X-Total-Count		"Değişiklik sayısı"
//	@Failure		400		{object}	apperrors.Problem	"Parametre geçersiz"
//	@Failure		404		{object}	apperrors.Problem	"Şablon yok"
//	@ID				listContentSensitiveEvents
//	@Security		keycloak
//	@Router			/templates/{id}/content-sensitive/events [get]
func (h *templateHandlerImpl) ListContentSensitiveEvents(c fiber.Ctx) error {
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return err
	}
	if _, err := h.db.GetTemplateByIdIncludingArchived(c.Context(), id); err != nil {
		return err
	}
	limit, offset := getPaginationParams(c)
	rows, err := h.db.ListTemplateContentSensitiveEvents(c.Context(), database.ListTemplateContentSensitiveEventsParams{
		TemplateID: id, RowLimit: limit, RowOffset: offset,
	})
	if err != nil {
		return err
	}
	count, err := h.db.CountTemplateContentSensitiveEvents(c.Context(), id)
	if err != nil {
		return err
	}
	events := make([]ContentSensitiveEvent, len(rows))
	for i, row := range rows {
		events[i] = ContentSensitiveEvent{
			ID:        row.ID,
			Actor:     database.VersionAuthor{Kind: row.ActorKind, Sub: row.ActorSub, Name: row.ActorName},
			OldValue:  row.OldValue,
			NewValue:  row.NewValue,
			CreatedAt: row.CreatedAt,
		}
	}
	c.Response().Header.Set("X-Total-Count", strconv.FormatInt(count, 10))
	return c.JSON(events)
}
