package handlers

import (
	"context"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/rs/zerolog/log"
	"github.com/skylab-kulubu/skynotify-backend/internal/database"
	"github.com/skylab-kulubu/skynotify-backend/internal/news"
)

// newsSourcePrefix begins a News send's source_ref: news:<slug>.
const newsSourcePrefix = "news:"

// currentVersionBudget bounds how long a send's page waits for the CMS.
const currentVersionBudget = 2 * time.Second

// WithNewsSources sets where a News send's page reads the record's version
// now (source.current_version, current_state); nil reads none.
func WithNewsSources(sources NewsSources) MailHandlerOption {
	return func(h *mailHandlerImpl) { h.newsSources = sources }
}

// WithNewsSchedules sets what edits a scheduled News send.
func WithNewsSchedules(schedules NewsSchedules) MailHandlerOption {
	return func(h *mailHandlerImpl) { h.newsSchedules = schedules }
}

// SendSource is the News record a send was made of, and the audience it was
// sent to.
type SendSource struct {
	Kind string `json:"kind" enums:"news"`
	// news:<slug>: the source filter of GET /mail_tasks.
	Ref  string `json:"ref" example:"news:bahar-donemi-kayitlari"`
	Slug string `json:"slug"`
	// The record's version the mail was made of.
	Version int `json:"version"`
	// The record's version now, on GET /mail_tasks/{id} only: null unless current_state is published.
	CurrentVersion *int `json:"current_version" extensions:"x-nullable"`
	// What the CMS says of the record now, on GET /mail_tasks/{id} only: published; not_published, it has no published record of this slug (deleted, archived or never there); unavailable, it did not answer within 2 seconds. Always null in a list, which never reads the CMS.
	CurrentState *string `json:"current_state" enums:"published,not_published,unavailable" extensions:"x-nullable"`
	// The record's version now is not the one the mail was made of, on GET /mail_tasks/{id} only: a scheduled send still goes out as it was scheduled. False while the CMS does not say.
	Changed bool `json:"changed"`
	// Who it was sent to: everyone registered, the members of the membership year, or the teams named.
	AudienceType string `json:"audience_type" enums:"members,teams,year_members"`
	// The teams' Group paths; empty for the others.
	Teams []string `json:"teams"`
	// The membership year of year_members; null for the others.
	Year *NewsSendYear `json:"year" extensions:"x-nullable"`
	// On an extra send to who was missing (POST /news_sends/{id}/resend-missing), the send it completes; null otherwise.
	ResendOf *uuid.UUID `json:"resend_of" extensions:"x-nullable"`
}

// sendSource is a send's News record; nil for any other send.
func sendSource(send database.ListMailTaskSendsRow) *SendSource {
	if send.SourceRef == nil || send.SourceVersion == nil {
		return nil
	}
	source := &SendSource{
		Kind: "news", Ref: *send.SourceRef, Slug: strings.TrimPrefix(*send.SourceRef, newsSourcePrefix),
		Version: *send.SourceVersion, Teams: []string{}, Year: yearOf(send.SourceCounts), ResendOf: resendOf(send.SourceCounts),
	}
	if send.SourceAudience != nil {
		if audience, ok := news.ParseAudienceKey(*send.SourceAudience); ok {
			source.AudienceType = audience.Type
			source.Teams = append(source.Teams, audience.Teams...)
		}
	}
	return source
}

// What the CMS says of a send's record now (SendSource.CurrentState).
const (
	RecordPublished    = "published"
	RecordNotPublished = "not_published"
	RecordUnavailable  = "unavailable"
)

// readCurrent fills in the record as the CMS has it now: a send's page never
// waits long for the CMS nor fails with it.
func (h *mailHandlerImpl) readCurrent(ctx context.Context, source *SendSource) {
	state := RecordUnavailable
	source.CurrentState = &state
	if h.newsSources == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, currentVersionBudget)
	defer cancel()
	record, err := h.newsSources.Get(ctx, source.Slug)
	switch {
	case errors.Is(err, news.ErrNotFound):
		state = RecordNotPublished
	case err != nil:
		log.Warn().Ctx(ctx).Err(err).Msg("send page: the CMS did not answer the record's version")
	default:
		state = RecordPublished
		source.CurrentVersion = &record.Version
		source.Changed = record.Version != source.Version
	}
}

// validSourceRef says raw is a News send's source_ref: news:<slug>.
func validSourceRef(raw string) bool {
	slug, ok := strings.CutPrefix(raw, newsSourcePrefix)
	return ok && slug != "" && len(slug) <= maxNewsSlug && utf8.ValidString(slug) && !strings.ContainsRune(slug, 0)
}
