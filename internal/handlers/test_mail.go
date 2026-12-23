package handlers

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/gofiber/fiber/v3"
	"github.com/skylab-kulubu/skynotify-backend/internal/apperrors"
	"github.com/skylab-kulubu/skynotify-backend/internal/mailer"
	"github.com/skylab-kulubu/skynotify-backend/internal/middlewares"
	"github.com/skylab-kulubu/skynotify-backend/internal/news"
	"github.com/skylab-kulubu/skynotify-backend/internal/requests"
)

// errTestMailPeopleOnly refuses a service's test mail: a test is for its
// sender to look at.
var errTestMailPeopleOnly = apperrors.New("mail_test.people_only",
	"Only a signed-in person sends a test mail.", fiber.StatusForbidden)

// errTestMailUnavailable: this mailer sends no test mail (a test double).
var errTestMailUnavailable = apperrors.New("mail_test.unavailable",
	"Test mails cannot be sent here.", fiber.StatusNotImplemented)

// TestMail is what became of a test mail.
type TestMail struct {
	// How many of the addresses it goes to.
	Queued int `json:"queued" validate:"required"`
	// How many more test mails you may send this hour, those of News records included.
	Remaining int `json:"remaining" validate:"required"`
	// What became of each address, in the order of the request's recipients; the address itself is not repeated.
	Recipients []TestMailRecipient `json:"recipients" validate:"required"`
	// The variables the mail lacks: one its subject or HTML uses that body_variables does not have, or a Required one of them left empty. The test went all the same; a scheduled send would be refused (400 schedule.variables_missing). [] for none.
	Missing []string `json:"missing" validate:"required"`
}

// TestMailRecipient is what became of one address of a test mail.
type TestMailRecipient struct {
	// Whether the test goes to the address.
	Queued bool `json:"queued" validate:"required"`
	// Why not; null when it does. duplicate: named before in the same request. reserved_domain: a domain reserved for examples and tests. suppressed: the address is on the suppression list. unsubscribed: it left the duyuru stream. opted_out, inactive, ambiguous: core's answer about the account it belongs to. no_consent: a promotional mail, and the address gave no consent to those.
	SkipReason *string `json:"skip_reason" enums:"duplicate,reserved_domain,suppressed,unsubscribed,opted_out,inactive,ambiguous,no_consent"`
}

// SendTest godoc
//
//	@Summary		Send a test of a send
//	@Description	Sends the mail one recipient of a send not made yet would get to at most 5 addresses, to look at it in a real mailbox: the template (its published version, or template_version_id) with body_variables, rendered for sample_recipient, in the purpose's stream, with "[TEST]" before its subject. It is no send: it is not on the send list, in none of its counts, files and reports, never tracked, and its address and content are erased once it is sent or has failed. An address that is suppressed or left the duyuru stream gets none, whatever the template; core's preferences (SKYNOTIFY_BULK_PREFERENCE) and the consent to promotional mail hold it as they hold the send's, and an address without an account needs no announcement consent. recipients says what became of each address by its place in the request. The unsubscribe link, where the send's mail would have one, is a sample (the preferences page) that changes nothing, in the body only. At most 20 test mails an hour per person, those of POST /news_sends/test included, whether they reached anyone or not. Who sent it, when and to how many addresses is recorded, never the addresses. It writes no inbox item.
//	@Tags			Mail gönderimleri
//	@Accept			json
//	@Produce		json
//	@Param			test	body		requests.SendTestMail	true	"The send, the recipient to render it for and the addresses to send it to"
//	@Success		201		{object}	handlers.TestMail
//	@Failure		400		{object}	apperrors.Problem	"validation.error: no template_id; no recipients, more than 5, or a malformed address. The purpose's own refusals, mail_task.promotional_account_template and mail_task.category_unknown, as POST /mail_tasks/single gives them."
//	@Failure		403		{object}	apperrors.Problem	"server.forbidden: neither skynotify:mails:send nor skynotify:mails:write; mail_test.people_only: a service's token"
//	@Failure		404		{object}	apperrors.Problem	"server.not_found: no such template, or it is archived; mail_test.version_unavailable"
//	@Failure		422		{object}	apperrors.Problem	"mail_test.content_invalid: the mail does not render (params.error)"
//	@Failure		429		{object}	apperrors.Problem	"mail_test.rate_limited (Retry-After, params.limit)"
//	@Failure		503		{object}	apperrors.Problem	"mail_task.preference_unavailable (Retry-After 30): core did not say whom the mail may go to; nothing was sent"
//	@ID				sendTestMail
//	@Security		keycloak
//	@Router			/mail_tasks/test [post]
func (h *mailHandlerImpl) SendTest(c fiber.Ctx) error {
	var params requests.SendTestMail
	if err := c.Bind().Body(&params); err != nil {
		return err
	}
	tester, ok := h.mailer.(interface {
		SendTest(ctx context.Context, test mailer.TestMail) (mailer.TestMailResult, error)
	})
	if !ok {
		return errTestMailUnavailable
	}
	if middlewares.IsServiceAccount(c) {
		return errTestMailPeopleOnly
	}
	sentBy, _ := c.Locals("user_id").(string)
	if sentBy == "" {
		return apperrors.ErrForbidden
	}
	ctx := c.Context()
	purposesOn := h.mailer.PurposeAvailable()
	purpose, err := choosePurpose(purposesOn, h.mailer.PromotionalAvailable(), h.mailer.ListConsentAvailable(), h.mailer.PreferenceAvailable(), params.SendPurpose, targetPeople)
	if err != nil {
		return err
	}
	if err := refuseAccountPromotional(ctx, h.db, params.TemplateID, purpose); err != nil {
		return err
	}
	variables, err := json.Marshal(params.BodyVariables)
	if err != nil {
		return err
	}
	name, _ := c.Locals("user_name").(string)
	email, _ := c.Locals("user_email").(string)
	sample := mailer.RecipientInfo{FullName: strings.TrimSpace(name), Email: strings.TrimSpace(email), UnsubscribeURL: news.SampleUnsubscribeURL}
	if params.SampleRecipient != nil {
		sample.FullName, sample.Email = strings.TrimSpace(params.SampleRecipient.FullName), strings.TrimSpace(params.SampleRecipient.Email)
	}
	sent, err := tester.SendTest(ctx, mailer.TestMail{
		SentBy: sentBy, SentByName: localText(c, "user_name"),
		TemplateID: params.TemplateID, TemplateVersionID: params.TemplateVersionID, BodyVariables: variables,
		Sample: sample, Recipients: params.Recipients, Purpose: purposeOrDefault(purposesOn, purpose, duyuruByDefault),
	})
	if err != nil {
		return err
	}
	answer := TestMail{Queued: sent.Queued, Remaining: sent.Remaining, Recipients: make([]TestMailRecipient, len(sent.Skipped)),
		Missing: append([]string{}, sent.Missing...)}
	for i := range sent.Skipped {
		if reason := sent.Skipped[i]; reason != "" {
			answer.Recipients[i].SkipReason = &reason
			continue
		}
		answer.Recipients[i].Queued = true
	}
	return c.Status(fiber.StatusCreated).JSON(answer)
}
