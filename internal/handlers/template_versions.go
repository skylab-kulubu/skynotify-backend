package handlers

import (
	"encoding/json"
	"strconv"
	"strings"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/skynotify-backend/internal/apperrors"
	"github.com/skylab-kulubu/skynotify-backend/internal/database"
)

// TemplateVersionSummary is one entry of a Mail template's version history,
// without its sources or render.
type TemplateVersionSummary struct {
	ID         uuid.UUID `json:"id"`
	TemplateID uuid.UUID `json:"template_id"`
	// 1, 2, 3… within the template, in the order versions were written.
	Seq int `json:"seq"`
	// The template's name in this version; publishing it names the template so.
	Name    string `json:"name"`
	Subject string `json:"subject"`
	// The subject the template seed sent for its version. Null on a person's version and on a template's first versions.
	RequestedSubject *string `json:"requested_subject"`
	// The Authoring mode whose source is the Main source: its render is what the version sends.
	MainMode  string                 `json:"main_mode" enums:"jsx,visual,html"`
	Author    database.VersionAuthor `json:"author"`
	CreatedAt time.Time              `json:"created_at"`
	// When the version was published; null for a draft.
	PublishedAt *time.Time `json:"published_at"`
	// The published version a draft started from; null for a template's first version.
	BaseVersionID *uuid.UUID `json:"base_version_id"`
	// Whether this is the published version the template sends.
	Current bool `json:"current"`
	// Whether an operator gave this draft up: it stays in the history and can be restored, but it is nobody's draft in progress and is never published.
	Discarded bool `json:"discarded"`
}

// TemplateVersion is one Mail template version whole: at most one source per
// Authoring mode, and the Main source's render.
type TemplateVersion struct {
	TemplateVersionSummary
	// The JSX source, React Email code; null when the version has none.
	JSXSource *string `json:"jsx_source"`
	// The Visual source, the block editor's document; null when the version has none.
	VisualSource json.RawMessage `json:"visual_source" swaggertype:"object"`
	// The HTML source; null when the version has none.
	HTMLSource *string `json:"html_source"`
	// The Main source rendered as HTML, as the browser or the template seed rendered it.
	HTMLContent string `json:"html_content"`
	// The Main source rendered as plain text.
	PlainTextContent string `json:"plain_text_content"`
}

// versionSummary is a version as the version routes serve it.
func versionSummary(s database.TemplateVersionSummary) TemplateVersionSummary {
	return TemplateVersionSummary{
		ID:               s.ID,
		TemplateID:       s.TemplateID,
		Seq:              s.Seq,
		Name:             s.Name,
		Subject:          s.Subject,
		RequestedSubject: s.RequestedSubject,
		MainMode:         string(s.MainMode),
		Author:           s.Author(),
		CreatedAt:        s.CreatedAt,
		PublishedAt:      s.PublishedAt,
		BaseVersionID:    s.BaseVersionID,
		Current:          s.IsCurrent,
		Discarded:        s.DiscardedAt != nil,
	}
}

// ListTemplateVersions godoc
//
//	@Summary		Şablonun sürümlerini listele
//	@Description	Şablonun sürüm geçmişini en yeni başta döndürür: her sürümü kimin yazdığı (token'daki adıyla kişi ya da seed), ne zaman, yayımlanmış mı taslak mı (published_at null), ana kaynağın türü, başladığı yayımlanmış sürüm ve şablonun gönderdiği sürüm (current). Kaynaklar ve işlenmiş çıktı dönmez; onlar için sürüm tek tek okunur. Arşivlenmiş şablonun geçmişi de okunur.
//	@Description
//	@Description	Yetki: skynotify:templates:read ya da skynotify:mails:read rolü (yalnız okur).
//	@Tags			Şablonlar
//	@Produce		json
//	@Param			id		path		string	true	"Şablon kimliği"
//	@Param			_start	query		int		false	"Başlangıç sırası"
//	@Param			_end	query		int		false	"Bitiş sırası"
//	@Param			state	query		string	false	"Hangi sürümler: published (yayımlanmış), draft (taslaklar; vazgeçilenler işaretli olarak dahil) ya da all"	Enums(published,draft,all)	default(all)
//	@Success		200		{array}		handlers.TemplateVersionSummary
//	@Header			200		{integer}	X-Total-Count		"Şablonun bu durumdaki sürüm sayısı"
//	@Failure		400		{object}	apperrors.Problem	"Bilinmeyen durum (validation.error)"
//	@Failure		403		{object}	apperrors.Problem	"Yetki yok"
//	@Failure		404		{object}	apperrors.Problem	"Şablon yok"
//	@Failure		500		{object}	apperrors.Problem	"Sunucu hatası"
//	@ID				listTemplateVersions
//	@Security		keycloak
//	@Router			/templates/{id}/versions [get]
func (h *templateHandlerImpl) ListTemplateVersions(c fiber.Ctx) error {
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return apperrors.ErrStatusNotFound
	}
	if _, err := h.db.GetTemplateByIdIncludingArchived(c.Context(), id); err != nil {
		return err
	}

	published, err := parseVersionState(c.Query("state"))
	if err != nil {
		return err
	}
	limit, offset := getPaginationParams(c)
	rows, err := h.db.ListTemplateVersions(c.Context(), database.ListTemplateVersionsParams{
		TemplateID: id, Published: published, Limit: limit, Offset: offset,
	})
	if err != nil {
		return err
	}
	count, err := h.db.CountTemplateVersions(c.Context(), database.CountTemplateVersionsParams{TemplateID: id, Published: published})
	if err != nil {
		return err
	}

	versions := make([]TemplateVersionSummary, 0, len(rows))
	for _, row := range rows {
		versions = append(versions, versionSummary(row))
	}

	c.Response().Header.Set("X-Total-Count", strconv.FormatInt(count, 10))
	return c.JSON(versions)
}

// parseVersionState reads the history filter: nil for every version, true
// for published ones only, false for drafts only.
func parseVersionState(raw string) (*bool, error) {
	published, drafts := true, false
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "all":
		return nil, nil
	case "published":
		return &published, nil
	case "draft":
		return &drafts, nil
	default:
		return nil, apperrors.ErrValidation.WithParams(map[string]interface{}{
			"state": "must be one of published, draft, all",
		})
	}
}

// GetTemplateVersion godoc
//
//	@Summary		Şablonun bir sürümünü getir
//	@Description	Şablonun bir sürümünü bütünüyle döndürür: kaynakları (her tür için en çok bir, olmayan null), hangisinin ana kaynak olduğu ve ana kaynağın HTML ve düz metin çıktısı. Başka şablonun sürümü 404 döner.
//	@Description
//	@Description	Yetki: skynotify:templates:read ya da skynotify:mails:read rolü (yalnız okur).
//	@Tags			Şablonlar
//	@Produce		json
//	@Param			id			path		string	true	"Şablon kimliği"
//	@Param			versionId	path		string	true	"Sürüm kimliği"
//	@Success		200			{object}	handlers.TemplateVersion
//	@Failure		403			{object}	apperrors.Problem	"Yetki yok"
//	@Failure		404			{object}	apperrors.Problem	"Şablon ya da sürüm yok"
//	@Failure		500			{object}	apperrors.Problem	"Sunucu hatası"
//	@ID				getTemplateVersion
//	@Security		keycloak
//	@Router			/templates/{id}/versions/{versionId} [get]
func (h *templateHandlerImpl) GetTemplateVersion(c fiber.Ctx) error {
	templateID, versionID, err := versionPath(c)
	if err != nil {
		return err
	}

	row, err := h.db.GetTemplateVersion(c.Context(), database.GetTemplateVersionParams{
		TemplateID: templateID, ID: versionID,
	})
	if err != nil {
		return err
	}

	return c.JSON(templateVersion(row))
}

// templateVersion is one version whole as the version routes serve it.
func templateVersion(row database.GetTemplateVersionRow) TemplateVersion {
	return TemplateVersion{
		TemplateVersionSummary: versionSummary(row.TemplateVersionSummary),
		JSXSource:              row.JsxSource,
		VisualSource:           row.VisualSource,
		HTMLSource:             row.HtmlSource,
		HTMLContent:            row.HtmlContent,
		PlainTextContent:       row.PlainTextContent,
	}
}
