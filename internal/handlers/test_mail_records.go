package handlers

import (
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/skynotify-backend/internal/apperrors"
	"github.com/skylab-kulubu/skynotify-backend/internal/database"
	"github.com/skylab-kulubu/skynotify-backend/internal/mailer"
)

// TestMailRecord is one test mail: who sent it, when, of which template and to
// how many addresses. No address is kept.
type TestMailRecord struct {
	ID    int64       `json:"id"`
	Actor RecordActor `json:"actor"`
	// send (POST /mail_tasks/test) or news (a News record's, POST /news_sends/test).
	Kind       string    `json:"kind" enums:"send,news"`
	TemplateID uuid.UUID `json:"template_id"`
	// The template as it is named now.
	TemplateKey  *string `json:"template_key"`
	TemplateName *string `json:"template_name"`
	// The version that was sent, a draft too, and its number in the template's history.
	TemplateVersionID  *uuid.UUID `json:"template_version_id"`
	TemplateVersionSeq *int       `json:"template_version_seq"`
	// How many addresses it was for.
	Recipients int `json:"recipients"`
	// How many of them it went to; the others were skipped (POST /mail_tasks/test, skip_reason).
	Queued    int       `json:"queued"`
	CreatedAt time.Time `json:"created_at"`
}

// ListTestMails godoc
//
//	@Summary		List who sent a test mail
//	@Description	Every test mail (POST /mail_tasks/test, POST /news_sends/test), newest first: who, when, of which template version, to how many addresses and how many of them it went to. The addresses are not kept, so none is here. Takes skynotify:audit:read, which skynotify:mails:read does not give (DK holds both). An erased account reads as Silinmiş kullanıcı. Records older than SENT_CONTENT_VIEWS_RETENTION_DAYS are gone. Never cached.
//	@Tags			Mail gönderimleri
//	@Produce		json
//	@Param			_start	query		int		false	"Start index"
//	@Param			_end	query		int		false	"End index"
//	@Param			kind	query		string	false	"Only these tests"	Enums(send,news)
//	@Param			from	query		string	false	"Sent on or after this date (YYYY-MM-DD, Europe/Istanbul) or RFC 3339 time (encode + as %2B)"
//	@Param			to		query		string	false	"Sent on or before this date (YYYY-MM-DD, Europe/Istanbul, the whole day) or RFC 3339 time (encode + as %2B)"
//	@Success		200		{array}		handlers.TestMailRecord
//	@Header			200		{integer}	X-Total-Count		"Number of test mails matching the filter"
//	@Failure		400		{object}	apperrors.Problem	"A filter is not valid"
//	@Failure		403		{object}	apperrors.Problem	"Forbidden"
//	@Failure		500		{object}	apperrors.Problem	"Internal Server Error"
//	@ID				listTestMails
//	@Security		keycloak
//	@Router			/mail_test_sends [get]
func (h *mailHandlerImpl) ListTestMails(c fiber.Ctx) error {
	c.Set(fiber.HeaderCacheControl, "no-store")
	var filter database.CountTestMailsParams
	invalid := map[string]interface{}{}
	if kind := strings.ToLower(strings.TrimSpace(c.Query("kind"))); kind != "" {
		if slices.Contains([]string{mailer.TestKindSend, mailer.TestKindNews}, kind) {
			filter.Kind = &kind
		} else {
			invalid["kind"] = "must be one of send, news"
		}
	}
	filter.CreatedFrom, filter.CreatedBefore = createdRange(c, invalid)
	if len(invalid) > 0 {
		return apperrors.ErrValidation.WithParams(invalid)
	}
	limit, offset := getPaginationParams(c)
	rows, err := h.db.ListTestMails(c.Context(), database.ListTestMailsParams{
		Kind: filter.Kind, CreatedFrom: filter.CreatedFrom, CreatedBefore: filter.CreatedBefore, RowLimit: limit, RowOffset: offset,
	})
	if err != nil {
		return err
	}
	count, err := h.db.CountTestMails(c.Context(), filter)
	if err != nil {
		return err
	}
	records := make([]TestMailRecord, len(rows))
	for i, row := range rows {
		records[i] = TestMailRecord{
			ID: row.ID, Actor: RecordActor{Sub: &row.ActorSub, Name: row.ActorName}, Kind: row.Kind,
			TemplateID: row.TemplateID, TemplateKey: row.TemplateKey, TemplateName: row.TemplateName,
			TemplateVersionID: row.TemplateVersionID, TemplateVersionSeq: row.TemplateVersionSeq,
			Recipients: row.Recipients, Queued: row.Queued, CreatedAt: row.CreatedAt,
		}
	}
	c.Set("X-Total-Count", strconv.FormatInt(count, 10))
	return c.JSON(records)
}
