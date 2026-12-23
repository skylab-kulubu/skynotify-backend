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
// now (source.current_version); nil reads none.
func WithNewsSources(sources NewsSources) MailHandlerOption {
	return func(h *mailHandlerImpl) { h.newsSources = sources }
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
	// The record's version now, on GET /mail_tasks/{id} only: null when the CMS did not answer within 2 seconds or no longer has the record, and always null in a list, which never reads the CMS.
	CurrentVersion *int `json:"current_version" extensions:"x-nullable"`
	// Who it was sent to: every Member, or the teams named.
	AudienceType string `json:"audience_type" enums:"members,teams"`
	// The teams' Group paths; empty for members.
	Teams []string `json:"teams"`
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
		Version: *send.SourceVersion, Teams: []string{}, ResendOf: resendOf(send.SourceCounts),
	}
	if send.SourceAudience != nil {
		if audienceType, teams, ok := news.ParseAudienceKey(*send.SourceAudience); ok {
			source.AudienceType = audienceType
			source.Teams = append(source.Teams, teams...)
		}
	}
	return source
}

// currentVersion is the record's version in the CMS now, nil when it cannot
// be read: a send's page never waits long for the CMS nor fails with it.
func (h *mailHandlerImpl) currentVersion(ctx context.Context, slug string) *int {
	if h.newsSources == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, currentVersionBudget)
	defer cancel()
	record, err := h.newsSources.Get(ctx, slug)
	if err != nil {
		if !errors.Is(err, news.ErrNotFound) {
			log.Warn().Ctx(ctx).Err(err).Msg("send page: the CMS did not answer the record's version")
		}
		return nil
	}
	return &record.Version
}

// validSourceRef says raw is a News send's source_ref: news:<slug>.
func validSourceRef(raw string) bool {
	slug, ok := strings.CutPrefix(raw, newsSourcePrefix)
	return ok && slug != "" && len(slug) <= maxNewsSlug && utf8.ValidString(slug) && !strings.ContainsRune(slug, 0)
}
