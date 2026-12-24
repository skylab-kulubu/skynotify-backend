package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/skylab-kulubu/skynotify-backend/internal/apperrors"
	"github.com/skylab-kulubu/skynotify-backend/internal/database"
	"github.com/skylab-kulubu/skynotify-backend/internal/mailer"
	"github.com/skylab-kulubu/skynotify-backend/internal/middlewares"
	"github.com/skylab-kulubu/skynotify-backend/internal/requests"
	"github.com/skylab-kulubu/skynotify-backend/pkg/validator"
)

// Drafts of a send (docs/gonderim-taslagi.md): what a person has filled in of
// the send form, for them alone. Another's draft is one that is not there.
// Sending a draft makes the send the way the send routes do, and deletes the
// draft in the same transaction, so a draft is sent once.

const (
	// maxSendDrafts is how many drafts a person keeps.
	maxSendDrafts = 50
	// maxSendDraftBytes is how large the body of one may be. A mail over 102 KB
	// is cut short by some mail readers, so no real one comes near.
	maxSendDraftBytes = 512 << 10
)

var (
	errDraftPersonRequired = apperrors.New("mail_task_draft.person_required",
		"A draft is a person's own: a service's token has none.",
		fiber.StatusForbidden)
	errDraftChanged = apperrors.New("mail_task_draft.changed",
		"The draft was written since the revision you sent: nothing was changed or sent. Read it again (params.revision is the current one).",
		fiber.StatusConflict)
	errDraftSent = apperrors.New("mail_task_draft.sent",
		"The draft was already sent: params.task_ids are its sends.",
		fiber.StatusConflict)
	errDraftLimit = apperrors.New("mail_task_draft.too_many",
		"You have params.limit drafts, the most a person keeps: delete one first.",
		fiber.StatusConflict)
	errDraftTooLarge = apperrors.New("mail_task_draft.too_large",
		"A draft is at most params.limit bytes.",
		fiber.StatusRequestEntityTooLarge)
	errDraftIncomplete = apperrors.New("mail_task_draft.incomplete",
		"The draft cannot be sent yet: params.missing names what it lacks (template_id, audience).",
		fiber.StatusUnprocessableEntity)
	errDraftTemplateUnavailable = apperrors.New("mail_task_draft.template_unavailable",
		"The draft's template is archived or gone: nothing was sent.",
		fiber.StatusUnprocessableEntity)
	errDraftAudienceUnavailable = apperrors.New("mail_task_draft.audience_unavailable",
		"The draft's list is archived, or nobody is on the list or in the group: nothing was sent.",
		fiber.StatusUnprocessableEntity)
	errDraftKeyRequired = apperrors.New("mail_task_draft.idempotency_key_required",
		"Sending a draft needs an Idempotency-Key: 1 to 255 visible ASCII characters, the same for every retry.",
		fiber.StatusBadRequest)
	errDraftKeyReused = apperrors.New("mail_task_draft.idempotency_key_reused",
		"This Idempotency-Key was already used to send another draft. Use a new key.",
		fiber.StatusUnprocessableEntity)
	// errDraftTaken rolls back the send of a draft that another request sent,
	// changed or deleted while this one was queueing.
	errDraftTaken = errors.New("the draft is not there at this revision any more")
)

// MailTaskDraftItem is a draft as the list of drafts shows it.
type MailTaskDraftItem struct {
	ID         uuid.UUID  `json:"id"`
	TemplateID *uuid.UUID `json:"template_id"`
	// The template's name now, archived or not; null when none is chosen.
	TemplateName *string `json:"template_name"`
	// The text of its Subject variable (a free announcement's subject), without the spaces around it, cut at 200 characters; null when it is empty, not a text or not there.
	Subject    *string    `json:"subject"`
	MailListID *uuid.UUID `json:"mail_list_id"`
	// The internal list's name; null for a Keycloak group, whose name is Keycloak's.
	MailListName *string `json:"mail_list_name"`
	// How many people it names; 0 with a list, a group or no audience yet.
	RecipientCount int  `json:"recipient_count"`
	Tracking       bool `json:"tracking"`
	SendPurposeFields
	// The time it is to be scheduled for once sent; null to go at once.
	ScheduledAt *time.Time `json:"scheduled_at"`
	// Where it is to go: email, inbox; null when it was not said, which is email.
	Channels []string `json:"channels" enums:"email,inbox" extensions:"x-nullable"`
	// Counts its writes, from 1. Send it back with a write or the send.
	Revision  int       `json:"revision"`
	CreatedAt time.Time `json:"created_at"`
	// When it was last written.
	UpdatedAt time.Time `json:"updated_at"`
	// When it is deleted unless it is written again: 30 days after updated_at.
	ExpiresAt time.Time `json:"expires_at"`
}

// MailTaskDraft is a draft whole.
type MailTaskDraft struct {
	MailTaskDraftItem
	Recipients    []requests.MailApprovalRecipient `json:"recipients"`
	BodyVariables json.RawMessage                  `json:"body_variables" swaggertype:"object"`
	// What its inbox items are to say; null when nothing was written.
	Inbox *requests.InboxText `json:"inbox" extensions:"x-nullable"`
}

// SentMailTaskDraft is what sending a draft made.
type SentMailTaskDraft struct {
	// The sends: one for a list or a group; for people one each, in the draft's order.
	Tasks []CreatedMailTask `json:"tasks"`
}

// draftOwner is whose drafts the request is about, and keeps the answer out of
// every cache.
func draftOwner(c fiber.Ctx) (string, error) {
	c.Set(fiber.HeaderCacheControl, "no-store")
	if middlewares.IsServiceAccount(c) {
		return "", errDraftPersonRequired
	}
	owner, _ := c.Locals("user_id").(string)
	if owner == "" {
		return "", apperrors.ErrForbidden
	}
	return owner, nil
}

// ListDrafts godoc
//
//	@Summary		List my drafts of sends
//	@Description	The caller's own drafts, last written first, without their people and, but for the subject, their variables (GET /mail_task_drafts/{id}). At most 50, so there are no pages. Nobody sees another's draft. Served with Cache-Control: no-store.
//	@Tags			Mail gönderimleri
//	@Produce		json
//	@Success		200	{array}		handlers.MailTaskDraftItem
//	@Header			200	{integer}	X-Total-Count		"Number of drafts"
//	@Failure		403	{object}	apperrors.Problem	"Forbidden; mail_task_draft.person_required: a service's token"
//	@ID				listMailTaskDrafts
//	@Security		keycloak
//	@Router			/mail_task_drafts [get]
func (h *mailHandlerImpl) ListDrafts(c fiber.Ctx) error {
	owner, err := draftOwner(c)
	if err != nil {
		return err
	}
	rows, err := h.db.ListMailTaskDrafts(c.Context(), owner)
	if err != nil {
		return err
	}
	items := make([]MailTaskDraftItem, len(rows))
	for i, row := range rows {
		items[i] = MailTaskDraftItem{
			ID: row.ID, TemplateID: row.TemplateID, TemplateName: row.TemplateName, Subject: draftSubject(row.Subject), MailListID: row.MailListID, MailListName: row.MailListName,
			RecipientCount: row.RecipientCount, Tracking: row.Tracking,
			SendPurposeFields: SendPurposeFields{
				Purpose: row.Purpose, Category: row.Category, TransactionalStatement: row.TransactionalStatement,
				CommercialContentAbsent: row.CommercialContentAbsent, OwnEventStatement: row.OwnEventStatement,
			},
			ScheduledAt: row.ScheduledAt, Channels: row.Channels, Revision: row.Revision, CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt,
			ExpiresAt: draftExpiry(row.UpdatedAt),
		}
	}
	c.Set("X-Total-Count", strconv.Itoa(len(items)))
	return c.JSON(items)
}

func draftSubject(text string) *string {
	if text == "" {
		return nil
	}
	return &text
}

func draftExpiry(updated time.Time) time.Time {
	return updated.AddDate(0, 0, database.SendDraftRetentionDays)
}

// GetDraft godoc
//
//	@Summary		Get one of my drafts of a send
//	@Description	The draft whole, with its people and variables. It stays readable when the caller may no longer send it. Another's draft is 404, like one that is not there. Served with Cache-Control: no-store.
//	@Tags			Mail gönderimleri
//	@Produce		json
//	@Param			id	path		string	true	"Draft ID"
//	@Success		200	{object}	handlers.MailTaskDraft
//	@Failure		400	{object}	apperrors.Problem	"request.id_invalid: the id is not a UUID"
//	@Failure		403	{object}	apperrors.Problem	"Forbidden; mail_task_draft.person_required: a service's token"
//	@Failure		404	{object}	apperrors.Problem	"Not Found: no such draft of the caller's"
//	@ID				getMailTaskDraft
//	@Security		keycloak
//	@Router			/mail_task_drafts/{id} [get]
func (h *mailHandlerImpl) GetDraft(c fiber.Ctx) error {
	id, err := pathID(c, "id")
	if err != nil {
		return err
	}
	owner, err := draftOwner(c)
	if err != nil {
		return err
	}
	row, err := h.db.GetMailTaskDraft(c.Context(), database.GetMailTaskDraftParams{ID: id, OwnerSub: owner})
	if err != nil {
		return err
	}
	return answerDraft(c, fiber.StatusOK, row)
}

func answerDraft(c fiber.Ctx, status int, row database.GetMailTaskDraftRow) error {
	d := row.MailTaskDraft
	recipients, err := draftRecipients(d)
	if err != nil {
		return err
	}
	return c.Status(status).JSON(MailTaskDraft{
		MailTaskDraftItem: MailTaskDraftItem{
			ID: d.ID, TemplateID: d.TemplateID, TemplateName: row.TemplateName, Subject: draftSubject(row.Subject), MailListID: d.MailListID, MailListName: row.MailListName,
			RecipientCount: len(recipients), Tracking: d.Tracking,
			SendPurposeFields: SendPurposeFields{
				Purpose: d.Purpose, Category: d.Category, TransactionalStatement: d.TransactionalStatement,
				CommercialContentAbsent: d.CommercialContentAbsent, OwnEventStatement: d.OwnEventStatement,
			},
			ScheduledAt: d.ScheduledAt, Channels: d.Channels, Revision: d.Revision, CreatedAt: d.CreatedAt, UpdatedAt: d.UpdatedAt,
			ExpiresAt: draftExpiry(d.UpdatedAt),
		},
		Recipients:    recipients,
		BodyVariables: d.BodyVariables,
		Inbox:         inboxOf[requests.InboxText](d.Inbox),
	})
}

func draftRecipients(d database.MailTaskDraft) ([]requests.MailApprovalRecipient, error) {
	recipients := []requests.MailApprovalRecipient{}
	return recipients, json.Unmarshal(d.Recipients, &recipients)
}

// SaveDraft godoc
//
//	@Summary		Write a draft of a send
//	@Description	Makes or replaces the caller's draft, whole: a field left out is emptied. The client picks a new draft's id (a random UUID) and writes it with revision 0 (201); after that it sends the revision it read (200, revision one higher). A write at an older revision is refused with 409 mail_task_draft.changed, so two tabs never overwrite each other silently. Repeating a write whose answer was lost is safe: when the draft already says the same, it is answered as it is. Nothing of the send is checked but its shape, so an unfinished one is kept. A draft is deleted 30 days after its last write, and when it is sent. Whoever may send (skynotify:mails:write, skynotify:mails:send) or submit for approval (skynotify:templates:read). Served with Cache-Control: no-store. A field the draft does not know is refused, never dropped: what is sent later is all of what was written.
//	@Tags			Mail gönderimleri
//	@Accept			json
//	@Produce		json
//	@Param			id		path		string						true	"Draft ID, the client's own for a new one"
//	@Param			draft	body		requests.SaveMailTaskDraft	true	"The draft"
//	@Success		200		{object}	handlers.MailTaskDraft		"Replaced, or already as sent"
//	@Success		201		{object}	handlers.MailTaskDraft		"Made"
//	@Failure		400		{object}	apperrors.Problem			"request.id_invalid; validation.error: a field's shape, an address named twice, or both a list and people; validation.error on body: a field a draft does not know; send.inbox_not_enabled: it names the inbox while MANUAL_INBOX_CHANNEL is off"
//	@Failure		403		{object}	apperrors.Problem			"Forbidden; mail_task_draft.person_required: a service's token"
//	@Failure		404		{object}	apperrors.Problem			"Not Found: with a revision, no such draft of the caller's (deleted meanwhile)"
//	@Failure		409		{object}	apperrors.Problem			"mail_task_draft.changed: written since revision (params.revision, the current one); mail_task_draft.sent (params.task_ids): already sent; mail_task_draft.too_many (params.limit)"
//	@Failure		413		{object}	apperrors.Problem			"mail_task_draft.too_large (params.limit, in bytes)"
//	@ID				saveMailTaskDraft
//	@Security		keycloak
//	@Router			/mail_task_drafts/{id} [put]
func (h *mailHandlerImpl) SaveDraft(c fiber.Ctx) error {
	id, err := pathID(c, "id")
	if err != nil {
		return err
	}
	owner, err := draftOwner(c)
	if err != nil {
		return err
	}
	if len(c.Body()) > maxSendDraftBytes {
		return errDraftTooLarge.WithParams(map[string]interface{}{"limit": maxSendDraftBytes})
	}
	var params requests.SaveMailTaskDraft
	if err := bindKnownFields(c, &params); err != nil {
		return err
	}
	if params.AsksInbox() && !h.manualInbox {
		return errInboxNotEnabled
	}
	content, err := draftContent(id, owner, params)
	if err != nil {
		return err
	}
	ctx := c.Context()
	created := false
	var written database.GetMailTaskDraftRow
	err = h.db.InTx(ctx, func(q *database.Queries) error {
		var err error
		if created, err = writeDraft(ctx, q, content, params.Revision); err != nil {
			return err
		}
		// Read while the write still holds the row: the revision answered is this
		// write's, never one another tab made after it.
		written, err = q.GetMailTaskDraft(ctx, database.GetMailTaskDraftParams{ID: id, OwnerSub: owner})
		return err
	})
	if err != nil {
		return draftTextError(err)
	}
	status := fiber.StatusOK
	if created {
		status = fiber.StatusCreated
	}
	return answerDraft(c, status, written)
}

// draftContent is the draft a request writes.
func draftContent(id uuid.UUID, owner string, params requests.SaveMailTaskDraft) (database.CreateMailTaskDraftParams, error) {
	if params.MailListID != nil && len(params.Recipients) > 0 {
		return database.CreateMailTaskDraftParams{}, apperrors.ErrValidation.WithParams(map[string]interface{}{
			"errors": []validator.FieldError{{Field: "recipients", Code: "invalid"}},
		})
	}
	people, err := recipientsOf(params.Recipients)
	if err != nil {
		return database.CreateMailTaskDraftParams{}, err
	}
	kept := make([]requests.MailApprovalRecipient, len(people))
	for i, person := range people {
		kept[i] = requests.MailApprovalRecipient{Email: person.Email, FullName: person.FullName}
	}
	recipients, err := json.Marshal(kept)
	if err != nil {
		return database.CreateMailTaskDraftParams{}, err
	}
	if params.BodyVariables == nil {
		params.BodyVariables = map[string]interface{}{}
	}
	variables, err := json.Marshal(params.BodyVariables)
	if err != nil {
		return database.CreateMailTaskDraftParams{}, err
	}
	var inbox []byte
	if params.Inbox != nil {
		if inbox, err = json.Marshal(params.Inbox); err != nil {
			return database.CreateMailTaskDraftParams{}, err
		}
	}
	return database.CreateMailTaskDraftParams{
		ID: id, OwnerSub: owner, TemplateID: params.TemplateID, MailListID: params.MailListID, Recipients: recipients,
		BodyVariables: variables, Tracking: params.Tracking, Purpose: params.Purpose, Category: params.Category,
		TransactionalStatement: params.TransactionalStatement, CommercialContentAbsent: params.CommercialContentAbsent,
		OwnEventStatement: params.OwnEventStatement, ScheduledAt: params.ScheduledAt, Channels: params.Channels, Inbox: inbox,
	}, nil
}

// writeDraft replaces the draft at revision, or makes it when revision is 0.
func writeDraft(ctx context.Context, q *database.Queries, d database.CreateMailTaskDraftParams, revision int) (created bool, err error) {
	if revision == 0 {
		// One new draft of a person's at a time: the limit is counted, and the
		// same first write sent twice makes one.
		if err := q.LockMailTaskDrafts(ctx, d.OwnerSub); err != nil {
			return false, err
		}
	} else {
		replaced, err := q.ReplaceMailTaskDraft(ctx, database.ReplaceMailTaskDraftParams{
			ID: d.ID, OwnerSub: d.OwnerSub, Revision: revision, TemplateID: d.TemplateID, MailListID: d.MailListID, Recipients: d.Recipients,
			BodyVariables: d.BodyVariables, Tracking: d.Tracking, Purpose: d.Purpose, Category: d.Category,
			TransactionalStatement: d.TransactionalStatement, CommercialContentAbsent: d.CommercialContentAbsent,
			OwnEventStatement: d.OwnEventStatement, ScheduledAt: d.ScheduledAt, Channels: d.Channels, Inbox: d.Inbox,
		})
		if err != nil || replaced == 1 {
			return false, err
		}
	}
	now, err := q.CompareMailTaskDraft(ctx, database.CompareMailTaskDraftParams{
		ID: d.ID, OwnerSub: d.OwnerSub, TemplateID: d.TemplateID, MailListID: d.MailListID, Recipients: d.Recipients,
		BodyVariables: d.BodyVariables, Tracking: d.Tracking, Purpose: d.Purpose, Category: d.Category,
		TransactionalStatement: d.TransactionalStatement, CommercialContentAbsent: d.CommercialContentAbsent,
		OwnEventStatement: d.OwnEventStatement, ScheduledAt: d.ScheduledAt, Channels: d.Channels, Inbox: d.Inbox,
	})
	switch {
	case err == nil && now.Same:
		return false, nil
	case err == nil:
		return false, errDraftChanged.WithParams(map[string]interface{}{"revision": now.Revision})
	case !isNotFound(err):
		return false, err
	}
	sent, err := q.FindMailTaskDraftSend(ctx, database.FindMailTaskDraftSendParams{OwnerSub: d.OwnerSub, DraftID: d.ID})
	if err == nil {
		return false, draftSent(sent)
	}
	if !isNotFound(err) || revision > 0 {
		return false, err
	}
	count, err := q.CountMailTaskDrafts(ctx, d.OwnerSub)
	if err != nil {
		return false, err
	}
	if count >= maxSendDrafts {
		return false, errDraftLimit.WithParams(map[string]interface{}{"limit": maxSendDrafts})
	}
	made, err := q.CreateMailTaskDraft(ctx, d)
	if err != nil {
		return false, err
	}
	if made != 1 {
		// Another person's draft has the id.
		return false, pgx.ErrNoRows
	}
	return true, nil
}

// draftSent refuses a draft that was sent, naming its sends.
func draftSent(sent database.FindMailTaskDraftSendRow) error {
	var tasks []CreatedMailTask
	if err := json.Unmarshal(sent.Result, &tasks); err != nil {
		return err
	}
	ids := make([]uuid.UUID, len(tasks))
	for i, task := range tasks {
		ids[i] = task.ID
	}
	return errDraftSent.WithParams(map[string]interface{}{"task_ids": ids})
}

// draftTextError is what text Postgres does not store (a NUL character) means
// to the caller: the body's mistake.
func draftTextError(err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && (pgErr.Code == "22P05" || pgErr.Code == "22021") {
		return apperrors.ErrValidation.WithParams(map[string]interface{}{
			"errors": []validator.FieldError{{Field: "body", Code: "invalid"}},
		})
	}
	return err
}

// DeleteDraft godoc
//
//	@Summary		Delete one of my drafts of a send
//	@Description	Deletes the caller's draft for good, whatever its revision. Another's draft is 404, like one that is not there.
//	@Tags			Mail gönderimleri
//	@Param			id	path	string	true	"Draft ID"
//	@Success		204	"Deleted"
//	@Failure		400	{object}	apperrors.Problem	"request.id_invalid: the id is not a UUID"
//	@Failure		403	{object}	apperrors.Problem	"Forbidden; mail_task_draft.person_required: a service's token"
//	@Failure		404	{object}	apperrors.Problem	"Not Found: no such draft of the caller's"
//	@ID				deleteMailTaskDraft
//	@Security		keycloak
//	@Router			/mail_task_drafts/{id} [delete]
func (h *mailHandlerImpl) DeleteDraft(c fiber.Ctx) error {
	id, err := pathID(c, "id")
	if err != nil {
		return err
	}
	owner, err := draftOwner(c)
	if err != nil {
		return err
	}
	deleted, err := h.db.DeleteMailTaskDraft(c.Context(), database.DeleteMailTaskDraftParams{ID: id, OwnerSub: owner})
	if err != nil {
		return err
	}
	if deleted == 0 {
		return pgx.ErrNoRows
	}
	return c.SendStatus(fiber.StatusNoContent)
}

// SendDraft godoc
//
//	@Summary		Send one of my drafts
//	@Description	Makes the send the draft describes, as the send routes do and by the same rules (purpose, category, tracking, preferences): to a list or a group as POST /mail_tasks, to people as POST /mail_tasks/single for each of them, all or none; with scheduled_at, as POST /mail_tasks/scheduled/list and /mail_tasks/scheduled/single. The draft is deleted in the same transaction, so it is sent once; when the send is refused the draft stays. The Idempotency-Key is required: after a lost answer the same key gets the first answer again (Idempotent-Replayed: true) and sends nothing, for 72 hours; another key gets 409 mail_task_draft.sent. Unlike a send made at once, a draft that lacks a variable its template uses is refused (schedule.variables_missing). The caller's roles are read now: to a list or a group, or with scheduled_at, skynotify:mails:write; to people skynotify:mails:send or skynotify:mails:write. Whoever may only submit for approval submits the draft's content (POST /mail_approvals) and deletes the draft. Served with Cache-Control: no-store. Its channels are POST /mail_tasks' own: a draft to the inbox alone queues no mail, and one to people cannot go there.
//	@Tags			Mail gönderimleri
//	@Accept			json
//	@Produce		json
//	@Param			id				path		string						true	"Draft ID"
//	@Param			Idempotency-Key	header		string						true	"The client's own key for this send: 1 to 255 visible ASCII characters, the same on every retry"
//	@Param			draft			body		requests.SendMailTaskDraft	true	"The revision to send"
//	@Success		201				{object}	handlers.SentMailTaskDraft
//	@Header			201				{string}	Idempotent-Replayed	"true when the answer is the first answer to this Idempotency-Key"
//	@Failure		400				{object}	apperrors.Problem	"request.id_invalid; mail_task_draft.idempotency_key_required; schedule.too_soon, schedule.too_far; schedule.variables_missing (params.missing); otherwise as the send routes; the inbox channel's refusals (send.inbox_not_enabled, send.inbox_needs_accounts, send.inbox_invalid…)"
//	@Failure		403				{object}	apperrors.Problem	"Forbidden: the caller may not send to this audience (any more); schedule.not_allowed; mail_task_draft.person_required"
//	@Failure		404				{object}	apperrors.Problem	"Not Found: no such draft of the caller's, or its id is that of a draft another person sent in the last 72 hours; nothing was sent"
//	@Failure		409				{object}	apperrors.Problem	"mail_task_draft.changed: written since revision (params.revision, the current one); mail_task_draft.sent (params.task_ids): already sent under another key"
//	@Failure		422				{object}	apperrors.Problem	"mail_task_draft.incomplete (params.missing: template_id, audience); mail_task_draft.template_unavailable; mail_task_draft.audience_unavailable; mail.audience_unavailable: the Keycloak group is gone; schedule.content_invalid (params.error); mail_task_draft.idempotency_key_reused; send.inbox_no_recipients (params.counts)"
//	@Failure		503				{object}	apperrors.Problem	"mail_task.preference_unavailable (Retry-After): core did not say whom the send may go to; nothing is sent"
//	@ID				sendMailTaskDraft
//	@Security		keycloak
//	@Router			/mail_task_drafts/{id}/send [post]
func (h *mailHandlerImpl) SendDraft(c fiber.Ctx) error {
	id, err := pathID(c, "id")
	if err != nil {
		return err
	}
	owner, err := draftOwner(c)
	if err != nil {
		return err
	}
	var params requests.SendMailTaskDraft
	if err := bindKnownFields(c, &params); err != nil {
		return err
	}
	key := c.Get(IdempotencyKeyHeader)
	if !validIdempotencyKey(key) {
		return errDraftKeyRequired
	}
	draft, done, err := h.draftToSend(c, owner, id, key)
	if done || err != nil {
		return err
	}
	if draft.Revision != params.Revision {
		return errDraftChanged.WithParams(map[string]interface{}{"revision": draft.Revision})
	}

	var sent []CreatedMailTask
	err = h.sendDraft(c, draft, func(ctx context.Context, q *database.Queries, created []CreatedMailTask) error {
		taken, err := q.TakeMailTaskDraft(ctx, database.TakeMailTaskDraftParams{ID: id, OwnerSub: owner, Revision: draft.Revision})
		if err != nil {
			return err
		}
		if taken != 1 {
			return errDraftTaken
		}
		result, err := json.Marshal(created)
		if err != nil {
			return err
		}
		sent = created
		return q.RecordMailTaskDraftSend(ctx, database.RecordMailTaskDraftSendParams{
			DraftID: id, OwnerSub: owner, IdempotencyKey: key, Result: result,
		})
	})
	var pgErr *pgconn.PgError
	keyTaken := errors.As(err, &pgErr) && pgErr.ConstraintName == "mail_task_draft_sends_key"
	if errors.Is(err, errDraftTaken) || keyTaken {
		// Another request came first while this one was on its way: this one
		// sent nothing.
		now, done, err := h.draftToSend(c, owner, id, key)
		if done || err != nil {
			return err
		}
		return errDraftChanged.WithParams(map[string]interface{}{"revision": now.Revision})
	}
	if pgErr != nil && pgErr.ConstraintName == "mail_task_draft_sends_pkey" {
		// Another person sent a draft of this id: it is theirs, like one that is
		// still a draft.
		return pgx.ErrNoRows
	}
	if err != nil {
		return err
	}
	return c.Status(fiber.StatusCreated).JSON(SentMailTaskDraft{Tasks: sent})
}

// draftToSend is the draft, or done when the request is answered already: the
// draft was sent, or the key was. The draft is read before the record of its
// send: one that another request sends in between is then seen in one of the
// two, never missed in both.
func (h *mailHandlerImpl) draftToSend(c fiber.Ctx, owner string, id uuid.UUID, key string) (draft database.MailTaskDraft, done bool, err error) {
	row, missing := h.db.GetMailTaskDraft(c.Context(), database.GetMailTaskDraftParams{ID: id, OwnerSub: owner})
	if missing != nil && !isNotFound(missing) {
		return draft, false, missing
	}
	if done, err := h.replayDraftSend(c, owner, id, key); done || err != nil {
		return draft, true, err
	}
	return row.MailTaskDraft, false, missing
}

// replayDraftSend answers the send of a draft that was sent: the first answer
// again under its key, a refusal under another. done is false when neither the
// draft nor the key was used.
func (h *mailHandlerImpl) replayDraftSend(c fiber.Ctx, owner string, id uuid.UUID, key string) (done bool, err error) {
	earlier, err := h.db.FindMailTaskDraftSend(c.Context(), database.FindMailTaskDraftSendParams{OwnerSub: owner, DraftID: id, IdempotencyKey: key})
	switch {
	case isNotFound(err):
		return false, nil
	case err != nil:
		return true, err
	case earlier.DraftID != id:
		return true, errDraftKeyReused
	case earlier.IdempotencyKey != key:
		return true, draftSent(earlier)
	}
	var tasks []CreatedMailTask
	if err := json.Unmarshal(earlier.Result, &tasks); err != nil {
		return true, err
	}
	c.Set("Idempotent-Replayed", "true")
	return true, c.Status(fiber.StatusCreated).JSON(SentMailTaskDraft{Tasks: tasks})
}

// sendDraft makes the sends a draft describes; done runs in their transaction.
func (h *mailHandlerImpl) sendDraft(c fiber.Ctx, draft database.MailTaskDraft, done createdHook) error {
	recipients, err := draftRecipients(draft)
	if err != nil {
		return err
	}
	// A list or a group takes the role of a send to one. The route asked for
	// the role of a send to people.
	if draft.MailListID != nil && !SendToLists.allows(c) {
		return apperrors.ErrForbidden
	}
	if draft.ScheduledAt != nil {
		if err := scheduleAsker(c); err != nil {
			return err
		}
	}
	var missing []string
	if draft.TemplateID == nil {
		missing = append(missing, "template_id")
	}
	if draft.MailListID == nil && len(recipients) == 0 {
		missing = append(missing, "audience")
	}
	if len(missing) > 0 {
		return errDraftIncomplete.WithParams(map[string]interface{}{"missing": missing})
	}
	channels := requests.SendChannels{Channels: draft.Channels, Inbox: inboxOf[requests.InboxText](draft.Inbox)}
	onlyInbox := false
	if draft.MailListID == nil {
		err = refuseInbox(h.manualInbox, requests.InboxUnsupported(channels), errInboxNeedsAccounts)
	} else {
		_, onlyInbox, err = asksInbox(h.manualInbox, channels)
	}
	if err != nil {
		return err
	}
	template, err := h.db.GetTemplateById(c.Context(), *draft.TemplateID)
	if isNotFound(err) {
		return errDraftTemplateUnavailable
	}
	if err != nil {
		return err
	}
	if draft.ScheduledAt == nil && !onlyInbox {
		// A draft may be unfinished, and the form that would show it need not
		// be open. A scheduled send is held to the same when it is written.
		// One to the inbox alone renders no mail.
		var first *mailer.RecipientInfo
		if len(recipients) > 0 {
			first = &mailer.RecipientInfo{FullName: recipients[0].FullName, Email: recipients[0].Email}
		}
		if err := mailer.CheckContent(template.Subject, template.PlainTextContent, template.HtmlContent, draft.BodyVariables, mailer.RequiredNames(template), first); err != nil {
			return err
		}
	}
	purpose := requests.SendPurpose{
		Purpose: draft.Purpose, Category: draft.Category, TransactionalStatement: draft.TransactionalStatement,
		CommercialContentAbsent: draft.CommercialContentAbsent, OwnEventStatement: draft.OwnEventStatement,
	}
	if draft.MailListID == nil {
		err := h.sendToPeople(c, draft, recipients, purpose, done)
		if isNotFound(err) {
			return errDraftTemplateUnavailable // archived meanwhile
		}
		return err
	}

	var variables map[string]interface{}
	if err := json.Unmarshal(draft.BodyVariables, &variables); err != nil {
		return err
	}
	_, err = h.createTask(c, requests.CreateMailTask{
		TemplateID: template.ID, MailListID: *draft.MailListID, BodyVariables: variables, Tracking: draft.Tracking, SendPurpose: purpose,
		SendChannels: channels,
	}, draft.ScheduledAt, done)
	if isNotFound(err) || errors.Is(err, fiber.ErrNotFound) || errors.Is(err, mailer.ErrNobody) {
		return errDraftAudienceUnavailable
	}
	return err
}

// sendToPeople sends a draft to its people, each a send of their own as POST
// /mail_tasks/single makes one, all or none: at once, or at the draft's time.
func (h *mailHandlerImpl) sendToPeople(c fiber.Ctx, draft database.MailTaskDraft, recipients []requests.MailApprovalRecipient, asked requests.SendPurpose, done createdHook) error {
	ctx := c.Context()
	purpose, tracking, err := h.personsMail(ctx, *draft.TemplateID, asked, draft.Tracking)
	if err != nil {
		return err
	}
	answer := func(id uuid.UUID) CreatedMailTask { return createdMailTask(id, tracking, purpose) }
	hook := func(ctx context.Context, q *database.Queries, ids []uuid.UUID) error {
		created := make([]CreatedMailTask, len(ids))
		for i, id := range ids {
			created[i] = answer(id)
		}
		return done(ctx, q, created)
	}
	if draft.ScheduledAt != nil {
		sends := make([]mailer.ScheduleParams, len(recipients))
		for i, to := range recipients {
			sends[i] = mailer.ScheduleParams{
				At: *draft.ScheduledAt, SentBy: draft.OwnerSub, SentByName: localText(c, "user_name"), TemplateID: *draft.TemplateID,
				Recipient:     &mailer.RecipientInfo{FullName: to.FullName, Email: to.Email},
				BodyVariables: draft.BodyVariables, Tracking: tracking, Purpose: purpose,
			}
		}
		answer = func(id uuid.UUID) CreatedMailTask { return scheduledMailTask(id, sends[0]) }
		_, err := h.mailer.SchedulePeople(ctx, sends, hook)
		return err
	}
	service := false
	sends := make([]database.CreateSingleMailTaskParams, len(recipients))
	for i, to := range recipients {
		sends[i] = database.CreateSingleMailTaskParams{
			SentBy: draft.OwnerSub, TemplateID: draft.TemplateID, BodyVariables: draft.BodyVariables,
			RecipientFullName: to.FullName, RecipientEmail: to.Email, TrackingRequested: tracking,
			Purpose: purpose.Purpose, Category: purpose.Category, TransactionalStatement: purpose.TransactionalStatement,
			CommercialContentAbsent: purpose.CommercialContentAbsent, SentByService: &service,
		}
	}
	// The lane of one such mail (sendSingle).
	_, err = h.mailer.EnqueuePeople(ctx, sends, tracking || isDuyuru(purpose), hook)
	return err
}
