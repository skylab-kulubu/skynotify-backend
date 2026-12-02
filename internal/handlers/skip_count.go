package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/gofiber/fiber/v3"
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
	// The ones that would get no mail by the failure class they would be written with (docs/delivery-failures.md): suppressed (an address on the suppression list), preference (the person said no: a category turned off, an inactive account, the address left the duyuru stream, no contact consent), reserved (an address in a domain reserved for examples and tests), render (the mail does not render for them). Every class is present.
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

// errSkipCountUnavailable: this mailer cannot count (a test double).
var errSkipCountUnavailable = apperrors.New("mail_task.skip_count_unavailable",
	"The send's recipients cannot be counted here.", fiber.StatusNotImplemented)

// CountSkips godoc
//
//	@Summary		Count who a send would not reach
//	@Description	Before a send goes, or is submitted for approval, how many of its recipients would get no mail and why, by the rules the send itself goes by: the suppression list, a domain reserved for examples, the duyuru stream's unsubscribe record and core's preferences (while SKYNOTIFY_BULK_PREFERENCE is on), the contact consents (consent_gate.go), and whether the mail renders. The send is queued through its own path in a transaction that is always rolled back: nothing is written or sent, and the dispatcher is not told. Counts only: no address, name or row is returned. The body is the send's (as POST /mail_approvals takes it): a template and exactly one of mail_list_id (an internal list or a Keycloak group) and recipients (1..100 people), with its variables and purpose. A list takes skynotify:mails:write, or skynotify:templates:read with skynotify:lists:read (as submitting it for approval does); people take skynotify:mails:send or skynotify:mails:write (who sends to them sees the outcome anyway). Core not answering never fails the count: what it did not say is left out and named in unknown. A count takes at most 20 seconds in all (Keycloak, core, the rolled-back queueing); past that it is cancelled and answered as an error.
//	@Tags			Mail
//	@Accept			json
//	@Produce		json
//	@Param			send	body		requests.SkipCount	true	"The send as it would go"
//	@Success		200		{object}	handlers.SkipCount
//	@Failure		400		{object}	apperrors.Problem	"validation.error: no template_id; not exactly one of mail_list_id and recipients (mail_list_id, exactly_one_of); more than 100 people; a malformed address. The purpose's own refusals, as POST /mail_tasks and POST /mail_tasks/single give them."
//	@Failure		403		{object}	apperrors.Problem	"server.forbidden: params.missing_roles names what the caller lacks for this audience"
//	@Failure		404		{object}	apperrors.Problem	"The template or the list does not exist, or the list is archived"
//	@Failure		422		{object}	apperrors.Problem	"mail.audience_unavailable: the Keycloak group is unknown or gone"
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
	purpose = purposeOrDefault(purposesOn, purpose, duyuruByDefault)
	variables, err := json.Marshal(params.BodyVariables)
	if err != nil {
		return err
	}
	send := mailer.SkipCountParams{SentBy: sentBy, TemplateID: params.TemplateID, MailListID: params.MailListID,
		BodyVariables: variables, Purpose: purpose}

	switch {
	case params.MailListID == nil:
		for _, r := range params.Recipients {
			send.Recipients = append(send.Recipients, mailer.RecipientInfo{FullName: strings.TrimSpace(r.FullName), Email: strings.TrimSpace(r.Email)})
		}
	default:
		_, err := h.db.GetMailingListById(ctx, *params.MailListID)
		if err == nil {
			send.List = true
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
	}

	count, err := counter.CountSkips(ctx, send)
	if err != nil {
		return err
	}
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
