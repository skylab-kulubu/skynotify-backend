package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/rs/zerolog/log"
	"github.com/skylab-kulubu/skynotify-backend/internal/apperrors"
	"github.com/skylab-kulubu/skynotify-backend/internal/keycloak"
	"github.com/skylab-kulubu/skynotify-backend/internal/mailer"
	"github.com/skylab-kulubu/skynotify-backend/internal/requests"
)

// SkipCount is how many of a send's recipients would get no mail, and why:
// counts only, never an address or a name.
type SkipCount struct {
	// How many the send would go to (its rows).
	Recipients int `json:"recipients"`
	// How many of them would get no mail.
	NotSent int `json:"not_sent"`
	// The ones that would get no mail by the failure class they would be written with: suppressed (an address on the suppression list), preference (the person said no: a category turned off, an inactive account, the address left the duyuru stream, no contact consent), reserved (an address in a domain reserved for examples and tests), render (the mail does not render for them). Every class is present.
	Classes map[string]int `json:"classes"`
	// The part of classes.preference held for want of a contact consent (promotional, or an address without an account with no announcement consent).
	NoConsent int `json:"no_consent"`
	// What core did not answer about, so is not counted: preference, consent. Empty when everything was counted.
	Unknown []string `json:"unknown"`
}

// The roles a direct send takes (main.go): a list's, and a person's.
const (
	mailsWriteRole = "skynotify:mails:write"
	mailsSendRole  = "skynotify:mails:send"
)

// skipCountTimeout bounds a count: the group's members, core's answers and
// the rolled-back queueing together. A count past it is cancelled (its
// transaction rolled back) and answered as an error; the form then leaves
// the line out. A 10 000-member group counts in about a quarter of a second
// of database work (2026-12-02, local), so this is room for Keycloak and core.
const skipCountTimeout = 20 * time.Second

// skipCountSlots is how many counts one process runs at once; one more is
// refused at once with 503 skip_count.busy and Retry-After (the form leaves
// the line out). Not per person: a count is the form's last step.
var skipCountSlots = make(chan struct{}, 2)

// errSkipCountBusy: as many counts as the process runs are under way.
var errSkipCountBusy = apperrors.New("skip_count.busy",
	"Other counts are under way: try again in a moment.", fiber.StatusServiceUnavailable).WithRetryAfter(5)

// takeSkipCountSlot takes one of the slots, never waiting: ok false when
// all are taken. release gives it back.
func takeSkipCountSlot() (release func(), ok bool) {
	select {
	case skipCountSlots <- struct{}{}:
		return func() { <-skipCountSlots }, true
	default:
		return nil, false
	}
}

// errSkipCountUnavailable: this mailer cannot count (a test double).
var errSkipCountUnavailable = apperrors.New("mail_task.skip_count_unavailable",
	"The send's recipients cannot be counted here.", fiber.StatusNotImplemented)

// CountSkips godoc
//
//	@Summary		Gönderimin ulaşmayacağı alıcıları say
//	@Description	Gönderim gitmeden ya da onaya sunulmadan önce kaç alıcının e-posta almayacağını ve nedenini gönderimin kendi kurallarıyla sayar: gönderilmeyen adresler, örnekler için ayrılmış alan adları, duyurudan çıkanlar, core'daki tercihler, iletişim izinleri ve e-postanın işlenip işlenemediği. Hiçbir şey yazılmaz ya da gönderilmez; yalnız sayılar döner, adres, ad ya da satır dönmez. Gövde POST /mail_approvals gövdesi gibidir: bir şablon ve tek bir alıcı kitlesi (mail_list_id ya da 1–100 kişilik recipients), değişkenler ve amaç.
//	@Description	core cevap vermezse sayım yine döner; söylenmeyen kısım unknown içinde adlandırılır. Gönderim ucunun reddedeceği gönderim burada da reddedilir. Her sunucu süreci aynı anda en çok iki sayım çalıştırır; fazlası 503 döner. Bir sayım en çok 20 saniye sürer; aşarsa iptal edilip hata döner.
//	@Description
//	@Description	Yetki: listeye gönderimde skynotify:mails:write rolü ya da skynotify:templates:read ile skynotify:lists:read rolleri; kişilere gönderimde skynotify:mails:send ya da skynotify:mails:write rolü.
//	@Tags			Gönderimler
//	@Accept			json
//	@Produce		json
//	@Param			send	body		requests.SkipCount	true	"Gidecek haliyle gönderim"
//	@Success		200		{object}	handlers.SkipCount
//	@Failure		400		{object}	apperrors.Problem	"Gövde geçersiz (validation.error): template_id yok, mail_list_id ile recipients'tan tam biri yok, 100'den çok kişi ya da bozuk adres; POST /mail_tasks ve POST /mail_tasks/single'ın amaç retleri ve hesap şablonuyla tanıtım e-postası (mail_task.promotional_account_template)"
//	@Failure		403		{object}	apperrors.Problem	"Bu alıcı kitlesi için gerekli rol yok (server.forbidden; params.missing_roles)"
//	@Failure		404		{object}	apperrors.Problem	"Şablon ya da liste yok ya da liste arşivlenmiş"
//	@Failure		422		{object}	apperrors.Problem	"Keycloak grubu yok (mail.audience_unavailable)"
//	@Failure		503		{object}	apperrors.Problem	"Bu süreçte aynı anda iki sayım zaten çalışıyor (skip_count.busy); Retry-After 5"
//	@ID				countSkips
//	@Security		keycloak
//	@Router			/mail_tasks/skip-count [post]
func (h *mailHandlerImpl) CountSkips(c fiber.Ctx) error {
	counter, ok := h.mailer.(interface {
		CountSkips(ctx context.Context, params mailer.SkipCountParams) (mailer.SkipCount, error)
	})
	if !ok {
		return errSkipCountUnavailable
	}
	var params requests.SkipCount
	if err := c.Bind().Body(&params); err != nil {
		return err
	}
	if (params.MailListID == nil) == (len(params.Recipients) == 0) {
		return errNotOneAudience()
	}
	roles, _ := c.Locals("roles").([]string)
	has := func(role string) bool { return slices.Contains(roles, role) }
	if params.MailListID != nil && !has(mailsWriteRole) && !(has(templatesReadRole) && has(listsReadRole)) {
		return apperrors.ErrForbidden.WithParams(map[string]interface{}{"missing_roles": missingOf(roles, templatesReadRole, listsReadRole)})
	}
	if params.MailListID == nil && !has(mailsWriteRole) && !has(mailsSendRole) {
		return apperrors.ErrForbidden.WithParams(map[string]interface{}{"missing_roles": []string{mailsSendRole}})
	}
	sentBy, _ := c.Locals("user_id").(string)
	if sentBy == "" {
		return apperrors.ErrForbidden
	}
	ctx, cancel := context.WithTimeout(c.Context(), skipCountTimeout)
	defer cancel()
	if _, err := h.db.GetTemplateById(ctx, params.TemplateID); err != nil {
		return err
	}

	target := targetPeople
	if params.MailListID != nil {
		target = targetAudience
	}
	purposesOn := h.mailer.PurposeAvailable()
	purpose, err := choosePurpose(purposesOn, h.mailer.PromotionalAvailable(), h.mailer.ListConsentAvailable(), h.mailer.PreferenceAvailable(), params.SendPurpose, target)
	if err != nil {
		return err
	}
	// A promotional send of an account template is refused as the send would be.
	if err := refuseAccountPromotional(ctx, h.db, params.TemplateID, purpose); err != nil {
		return err
	}
	purpose = purposeOrDefault(purposesOn, purpose, duyuruByDefault)
	variables, err := json.Marshal(params.BodyVariables)
	if err != nil {
		return err
	}
	send := mailer.SkipCountParams{SentBy: sentBy, TemplateID: params.TemplateID, MailListID: params.MailListID,
		BodyVariables: variables, Purpose: purpose}

	source := "people"
	switch {
	case params.MailListID == nil:
		for _, r := range params.Recipients {
			send.Recipients = append(send.Recipients, mailer.RecipientInfo{FullName: strings.TrimSpace(r.FullName), Email: strings.TrimSpace(r.Email)})
		}
	default:
		_, err := h.db.GetMailingListById(ctx, *params.MailListID)
		if err == nil {
			send.List = true
			source = "list"
			break
		}
		if !isNotFound(err) {
			return err
		}
		if err := rejectArchivedInternalList(ctx, h.db, *params.MailListID); err != nil {
			return err
		}
		members, err := h.kc.GetGroupMembers(ctx, params.MailListID.String())
		if errors.Is(err, keycloak.ErrGroupNotFound) {
			return errMailAudienceUnavailable
		}
		if err != nil {
			return err
		}
		send.Recipients = groupRecipients(members)
		source = "group"
	}

	release, ok := takeSkipCountSlot()
	if !ok {
		return errSkipCountBusy
	}
	defer release()
	count, err := counter.CountSkips(ctx, send)
	if err != nil {
		return err
	}
	logSkipCount(sentBy, source, len(send.Recipients), count)
	unknown := count.Unknown
	if unknown == nil {
		unknown = []string{}
	}
	return c.JSON(SkipCount{Recipients: count.Recipients, NotSent: count.NotSent, Classes: count.Classes, NoConsent: count.NoConsent, Unknown: unknown})
}

// missingOf is which of roles the caller lacks.
func missingOf(have []string, roles ...string) []string {
	var missing []string
	for _, role := range roles {
		if !slices.Contains(have, role) {
			missing = append(missing, role)
		}
	}
	return missing
}

// logSkipCount writes who counted, what and the numbers: no address, name or
// list id. asked is the people or the group's members the count was given
// (0 for an internal list, read by the mailer).
func logSkipCount(sub, source string, asked int, count mailer.SkipCount) {
	event := log.Info().
		Str("event", "skip_count").
		Str("sub", sub).
		Str("source", source).
		Int("asked", asked).
		Int("recipients", count.Recipients).
		Int("not_sent", count.NotSent).
		Int("no_consent", count.NoConsent).
		Strs("unknown", count.Unknown)
	for class, n := range count.Classes {
		event = event.Int(class, n)
	}
	event.Msg("skip count")
}
