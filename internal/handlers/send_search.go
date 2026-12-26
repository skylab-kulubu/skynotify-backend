package handlers

import (
	"context"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Nerzal/gocloak/v13"
	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/skynotify-backend/internal/apperrors"
	"github.com/skylab-kulubu/skynotify-backend/internal/database"
)

// maxSearch is the longest q a list takes, in characters: longer than any
// subject, name or address a person types to find one.
const maxSearch = 200

// Send kinds, as GET /mail_tasks filters and returns them; mail_task_kind()
// (20261124200000) is the rule: bulk (a list, a group, a Forms source, an
// approved send, a News send), system (mail a service or SkyNotify sent) and
// single (a person's single mail).
const (
	SendKindBulk   = "bulk"
	SendKindSingle = "single"
	SendKindSystem = "system"
)

// Send list orders (_sort): created_at, the default, and open_rate.
const (
	sendSortCreatedAt = "created_at"
	sendSortOpenRate  = "open_rate"
)

// sendListQuery is GET /mail_tasks's filters and order, read from the query.
type sendListQuery struct {
	filter    database.CountMailTaskSendsParams
	sort      string
	ascending bool
}

// read is the page of the send list the query asks for: newest first, the
// default, down idx_mail_tasks_created_at_id (ListMailTaskSends); any other
// order reads every matching send to order them (ListMailTaskSendsSorted).
func (q sendListQuery) read(ctx context.Context, db *database.Store, limit, offset int32) ([]database.ListMailTaskSendsRow, error) {
	if q.sort == "" && !q.ascending {
		return db.ListMailTaskSends(ctx, q.list(limit, offset))
	}
	rows, err := db.ListMailTaskSendsSorted(ctx, q.sorted(limit, offset))
	if err != nil {
		return nil, err
	}
	sends := make([]database.ListMailTaskSendsRow, len(rows))
	for i, row := range rows {
		// The two queries select the same columns.
		sends[i] = database.ListMailTaskSendsRow(row)
	}
	return sends, nil
}

// list is the page of the send list newest first.
func (q sendListQuery) list(limit, offset int32) database.ListMailTaskSendsParams {
	return database.ListMailTaskSendsParams{
		Limit:         limit,
		Offset:        offset,
		Status:        q.filter.Status,
		Search:        q.filter.Search,
		CreatedFrom:   q.filter.CreatedFrom,
		CreatedBefore: q.filter.CreatedBefore,
		Kinds:         q.filter.Kinds,
		TemplateID:    q.filter.TemplateID,
		ListID:        q.filter.ListID,
		SentBy:        q.filter.SentBy,
		SourceRef:     q.filter.SourceRef,
	}
}

// sorted is the page of the send list in the order the query asks for.
func (q sendListQuery) sorted(limit, offset int32) database.ListMailTaskSendsSortedParams {
	return database.ListMailTaskSendsSortedParams{
		Limit:         limit,
		Offset:        offset,
		Ascending:     q.ascending,
		Sort:          q.sort,
		Status:        q.filter.Status,
		Search:        q.filter.Search,
		CreatedFrom:   q.filter.CreatedFrom,
		CreatedBefore: q.filter.CreatedBefore,
		Kinds:         q.filter.Kinds,
		TemplateID:    q.filter.TemplateID,
		ListID:        q.filter.ListID,
		SentBy:        q.filter.SentBy,
		SourceRef:     q.filter.SourceRef,
	}
}

// parseSendListQuery reads status, q, from, to, kind, template_id, list_id,
// sent_by, source, _sort and _order. Every invalid value is named in one validation
// error; open_rate needs no role beyond the route's skynotify:mails:read.
func parseSendListQuery(c fiber.Ctx) (sendListQuery, error) {
	var out sendListQuery
	invalid := map[string]interface{}{}

	status, err := parseSendStatusFilter(c.Query("status"))
	if err != nil {
		return out, err
	}
	out.filter.Status = status

	if search, ok := searchParam(c.Query("q")); !ok {
		invalid["q"] = searchRule
	} else {
		out.filter.Search = search
	}

	out.filter.CreatedFrom, out.filter.CreatedBefore = createdRange(c, invalid)

	if kinds, ok := sendKindsParam(c); ok {
		out.filter.Kinds = kinds
	} else {
		invalid["kind"] = sendKindsRule
	}

	if raw := strings.TrimSpace(c.Query("template_id")); raw != "" {
		if id, err := uuid.Parse(raw); err == nil {
			out.filter.TemplateID = &id
		} else {
			invalid["template_id"] = "must be a UUID"
		}
	}
	if raw := strings.TrimSpace(c.Query("list_id")); raw != "" {
		if id, err := uuid.Parse(raw); err == nil {
			out.filter.ListID = &id
		} else {
			invalid["list_id"] = "must be a UUID"
		}
	}
	if raw := strings.TrimSpace(c.Query("sent_by")); raw != "" {
		if len(raw) > 255 || !utf8.ValidString(raw) || strings.ContainsRune(raw, 0) {
			invalid["sent_by"] = "must be valid UTF-8 text without NUL, at most 255 bytes"
		} else {
			out.filter.SentBy = &raw
		}
	}

	if raw := strings.TrimSpace(c.Query("source")); raw != "" {
		if validSourceRef(raw) {
			out.filter.SourceRef = &raw
		} else {
			invalid["source"] = "must be news:<slug>, valid UTF-8 without NUL"
		}
	}

	switch sort := strings.ToLower(strings.TrimSpace(c.Query("_sort"))); sort {
	case "", sendSortCreatedAt:
	case sendSortOpenRate:
		out.sort = sendSortOpenRate
	default:
		invalid["_sort"] = "must be one of created_at, open_rate"
	}
	switch order := strings.ToLower(strings.TrimSpace(c.Query("_order"))); order {
	case "", "desc":
	case "asc":
		out.ascending = true
	default:
		invalid["_order"] = "must be one of asc, desc"
	}

	if len(invalid) > 0 {
		return out, apperrors.ErrValidation.WithParams(invalid)
	}
	return out, nil
}

// sendKindsRule is what a kind must be.
const sendKindsRule = "must be one or more of bulk, single, system: kind=bulk,single or kind=bulk&kind=single"

// sendKindsParam is the send kinds the query's kind asks for: one, several
// comma separated (kind=bulk,single), or the parameter repeated
// (kind=bulk&kind=single), or both; any case, each once, in the order given.
// nil, every kind, when there is none; false when one is not a kind.
func sendKindsParam(c fiber.Ctx) ([]string, bool) {
	var kinds []string
	for _, raw := range c.Request().URI().QueryArgs().PeekMulti("kind") {
		for _, part := range strings.Split(string(raw), ",") {
			kind := strings.ToLower(strings.TrimSpace(part))
			switch kind {
			case "":
				continue
			case SendKindBulk, SendKindSingle, SendKindSystem:
			default:
				return nil, false
			}
			if !slices.Contains(kinds, kind) {
				kinds = append(kinds, kind)
			}
		}
	}
	return kinds, true
}

// searchRule is what a q must be.
const searchRule = "must be valid UTF-8 text without NUL, at most 200 characters"

// searchParam is a list's q: trimmed, nil when empty, false when it is not
// valid UTF-8, holds a NUL (PostgreSQL's text takes neither) or is longer than
// maxSearch characters.
func searchParam(raw string) (*string, bool) {
	q := strings.TrimSpace(raw)
	if q == "" {
		return nil, true
	}
	if !utf8.ValidString(q) || strings.ContainsRune(q, 0) || utf8.RuneCountInString(q) > maxSearch {
		return nil, false
	}
	return &q, true
}

// createdRange reads from and to, both optional, as the first instant asked for
// and the first one after the last; what is not valid is named in invalid.
func createdRange(c fiber.Ctx, invalid map[string]interface{}) (from, before *time.Time) {
	zone := summaryLocation()
	read := func(name string, end bool) *time.Time {
		raw := strings.TrimSpace(c.Query(name))
		if raw == "" {
			return nil
		}
		at, ok := parseSearchInstant(raw, zone, end)
		if !ok {
			invalid[name] = "must be a date (YYYY-MM-DD, Europe/Istanbul) or an RFC 3339 time"
			return nil
		}
		return &at
	}
	from, before = read("from", false), read("to", true)
	if from != nil && before != nil && !from.Before(*before) {
		invalid["to"] = "must not be before from"
	}
	return from, before
}

// parseSearchInstant reads from or to: a calendar day in zone, or an RFC 3339
// time. Both bounds include what they name, so to is returned as the first
// instant after it: the day after a date, a microsecond (PostgreSQL's
// precision) after a time.
func parseSearchInstant(raw string, zone *time.Location, end bool) (time.Time, bool) {
	if day, err := time.ParseInLocation(time.DateOnly, raw, zone); err == nil {
		if end {
			return day.AddDate(0, 0, 1), true
		}
		return day, true
	}
	at, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil && strings.Contains(raw, " ") {
		// An unencoded + in a query string reads as a space:
		// 2026-11-10T10:00:00+03:00 arrives as 2026-11-10T10:00:00 03:00.
		at, err = time.Parse(time.RFC3339Nano, strings.Replace(raw, " ", "+", 1))
	}
	if err != nil {
		return time.Time{}, false
	}
	if end {
		return at.Truncate(time.Microsecond).Add(time.Microsecond), true
	}
	return at, true
}

// summaryLocation is summaryTimeZone, or Türkiye's fixed UTC+3 when the
// image has no zone database.
func summaryLocation() *time.Location {
	if zone, err := time.LoadLocation(summaryTimeZone); err == nil {
		return zone
	}
	return time.FixedZone(summaryTimeZone, 3*60*60)
}

// errSearchTooLong refuses a q searchParam does not take.
var errSearchTooLong = apperrors.ErrValidation.WithParams(map[string]interface{}{
	"q": searchRule,
})

// recipientStatusSkipped is the recipient filter for failed rows not sent on
// purpose: a reserved domain, a suppressed or unsubscribed address, a
// preference, a cancelled send (mail_task_status() leaves them out of failed).
const recipientStatusSkipped = "skipped"

// recipientStatusNotReached is the recipient filter for the mail that was
// tried and did not reach: the failed rows that were not skipped, and the
// sent ones a hard bounce came back for (undelivered).
const recipientStatusNotReached = "not_reached"

// recipientListFilter is a send's recipients to list: those in a queue
// status, and with skipped or notReached only part of the failed ones.
type recipientListFilter struct {
	status              database.NullMailQueueStatus
	skipped, notReached bool
}

// parseRecipientListFilter is parseRecipientStatusFilter with skipped and
// not_reached.
func parseRecipientListFilter(raw string) (recipientListFilter, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case recipientStatusSkipped:
		return recipientListFilter{skipped: true, status: database.NullMailQueueStatus{MailQueueStatus: database.MailQueueStatusFailed, Valid: true}}, nil
	case recipientStatusNotReached:
		return recipientListFilter{notReached: true}, nil
	}
	status, err := parseRecipientStatusFilter(raw)
	if err != nil {
		return recipientListFilter{}, apperrors.ErrValidation.WithParams(map[string]interface{}{
			"status": "must be one of pending, processing, sent, failed, skipped, not_reached",
		})
	}
	return recipientListFilter{status: status}, nil
}

// groupsMatching is the Keycloak groups whose name or path contains search
// as searchFold compares them; every group when search is nil.
func groupsMatching(groups []*gocloak.Group, search *string) []*gocloak.Group {
	if search == nil {
		return groups
	}
	needle := searchFold(*search)
	kept := make([]*gocloak.Group, 0, len(groups))
	for _, g := range groups {
		if containsFold(g.Name, needle) || containsFold(g.Path, needle) {
			kept = append(kept, g)
		}
	}
	return kept
}

func containsFold(value *string, folded string) bool {
	return value != nil && strings.Contains(searchFold(*value), folded)
}

// turkishFold is skynotify_search_fold()'s translate (20261124200000): Turkish
// capitals to their small letters, the four i's to i.
var turkishFold = strings.NewReplacer("İ", "i", "I", "i", "ı", "i", "Ş", "ş", "Ğ", "ğ", "Ü", "ü", "Ö", "ö", "Ç", "ç")

// searchFold is text as skynotify_search_fold() compares it.
func searchFold(value string) string {
	return strings.ToLower(turkishFold.Replace(value))
}
