package handlers

import (
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/skynotify-backend/internal/apperrors"
	"github.com/skylab-kulubu/skynotify-backend/internal/database"
)

// CSVDownloadActor is who downloaded a file, as their token named them then.
// Account erasure replaces both with database.DeletedUserSubject and
// database.DeletedUserName.
type CSVDownloadActor struct {
	Sub  *string `json:"sub"`
	Name *string `json:"name"`
}

// CSVDownloadFilters are what narrowed a file: only the filters given are
// there. What is not a field here is never answered.
type CSVDownloadFilters struct {
	// sends: the derived status.
	Status *string `json:"status,omitempty" enums:"failed,sending,sent"`
	// sends: created at or after this instant.
	From *time.Time `json:"from,omitempty"`
	// sends: created before this instant (the first one after the to that was asked for).
	Before *time.Time `json:"before,omitempty"`
	// sends: the kinds of send.
	Kind []string `json:"kind,omitempty" enums:"bulk,single,system"`
	// sends: the template.
	TemplateID *uuid.UUID `json:"template_id,omitempty"`
	// sends: the list or the Keycloak group.
	ListID *uuid.UUID `json:"list_id,omitempty"`
	// suppressions: why the address is on the list.
	Reason *string `json:"reason,omitempty" enums:"bounce,unsubscribed"`
	// true when a text was searched for. The text can be a person and was not kept.
	Q bool `json:"q,omitempty"`
	// sends: true when one sender's sends were asked for. Whose was not kept.
	SentBy bool `json:"sent_by,omitempty"`
}

// CSVDownloadRecord is one download of a CSV file: who, when, which file and
// how many rows. It holds nothing of what the file did.
type CSVDownloadRecord struct {
	ID    int64            `json:"id"`
	Actor CSVDownloadActor `json:"actor"`
	// recipients (one send's people, GET /mail_tasks/{id}/recipients.csv), sends (GET /mail_tasks.csv) or suppressions (GET /suppressions.csv).
	Kind string `json:"kind" enums:"recipients,sends,suppressions"`
	// The send whose recipients were downloaded; null for the other kinds.
	TaskID *uuid.UUID `json:"task_id"`
	// How many rows the file had to hold when it was asked for; the reader may have stopped before its end.
	RowCount  int64              `json:"row_count"`
	Filters   CSVDownloadFilters `json:"filters"`
	CreatedAt time.Time          `json:"created_at"`
}

// ListCSVDownloads godoc
//
//	@Summary		List who downloaded a CSV file
//	@Description	Every download of a send's recipients, the send list or the suppression list as CSV, newest first: who, when, which file, how many rows and what narrowed it. Holds no recipient's name or address: of a search text or a sender only that one was given. Takes skynotify:audit:read, which skynotify:mails:read does not give (DK holds both). An erased account reads as Silinmiş kullanıcı. Records older than SENT_CONTENT_VIEWS_RETENTION_DAYS are gone. Never cached.
//	@Tags			Mail gönderimleri
//	@Produce		json
//	@Param			_start	query		int		false	"Start index"
//	@Param			_end	query		int		false	"End index"
//	@Param			kind	query		string	false	"Only this file"								Enums(recipients,sends,suppressions)
//	@Param			task_id	query		string	false	"Only the downloads of this send's recipients"	format(uuid)
//	@Param			from	query		string	false	"Downloaded on or after this date (YYYY-MM-DD, Europe/Istanbul) or RFC 3339 time (encode + as %2B)"
//	@Param			to		query		string	false	"Downloaded on or before this date (YYYY-MM-DD, Europe/Istanbul, the whole day) or RFC 3339 time (encode + as %2B)"
//	@Success		200		{array}		handlers.CSVDownloadRecord
//	@Header			200		{integer}	X-Total-Count		"Number of downloads matching the filter"
//	@Failure		400		{object}	apperrors.Problem	"A filter is not valid"
//	@Failure		403		{object}	apperrors.Problem	"Forbidden"
//	@Failure		500		{object}	apperrors.Problem	"Internal Server Error"
//	@ID				listCSVDownloads
//	@Security		keycloak
//	@Router			/csv_downloads [get]
func (h *mailHandlerImpl) ListCSVDownloads(c fiber.Ctx) error {
	c.Set(fiber.HeaderCacheControl, "no-store")
	filter, err := csvDownloadFilter(c)
	if err != nil {
		return err
	}
	limit, offset := getPaginationParams(c)
	rows, err := h.db.ListCSVDownloads(c.Context(), database.ListCSVDownloadsParams{
		Kind: filter.Kind, TaskID: filter.TaskID, CreatedFrom: filter.CreatedFrom, CreatedBefore: filter.CreatedBefore,
		RowLimit: limit, RowOffset: offset,
	})
	if err != nil {
		return err
	}
	count, err := h.db.CountCSVDownloads(c.Context(), filter)
	if err != nil {
		return err
	}
	records := make([]CSVDownloadRecord, len(rows))
	for i, row := range rows {
		records[i] = CSVDownloadRecord{
			ID: row.ID, Actor: CSVDownloadActor{Sub: row.ActorSub, Name: row.ActorName},
			Kind: row.Kind, TaskID: row.TaskID, RowCount: row.RowCount, CreatedAt: row.CreatedAt,
		}
		if err := json.Unmarshal(row.Filters, &records[i].Filters); err != nil {
			return err
		}
	}
	c.Set("X-Total-Count", strconv.FormatInt(count, 10))
	return c.JSON(records)
}

func csvDownloadFilter(c fiber.Ctx) (database.CountCSVDownloadsParams, error) {
	var filter database.CountCSVDownloadsParams
	invalid := map[string]interface{}{}
	if kind := strings.ToLower(strings.TrimSpace(c.Query("kind"))); kind != "" {
		if slices.Contains([]string{csvRecipients, csvSends, csvSuppressions}, kind) {
			filter.Kind = &kind
		} else {
			invalid["kind"] = "must be one of recipients, sends, suppressions"
		}
	}
	if raw := strings.TrimSpace(c.Query("task_id")); raw != "" {
		if id, err := uuid.Parse(raw); err == nil {
			filter.TaskID = &id
		} else {
			invalid["task_id"] = "must be a UUID"
		}
	}
	zone := summaryLocation()
	for _, bound := range []struct {
		name string
		at   **time.Time
	}{{"from", &filter.CreatedFrom}, {"to", &filter.CreatedBefore}} {
		raw := strings.TrimSpace(c.Query(bound.name))
		if raw == "" {
			continue
		}
		if at, ok := parseSearchInstant(raw, zone, bound.name == "to"); ok {
			*bound.at = &at
		} else {
			invalid[bound.name] = "must be a date (YYYY-MM-DD, Europe/Istanbul) or an RFC 3339 time"
		}
	}
	if filter.CreatedFrom != nil && filter.CreatedBefore != nil && !filter.CreatedFrom.Before(*filter.CreatedBefore) {
		invalid["to"] = "must not be before from"
	}
	if len(invalid) > 0 {
		return filter, apperrors.ErrValidation.WithParams(invalid)
	}
	return filter, nil
}
