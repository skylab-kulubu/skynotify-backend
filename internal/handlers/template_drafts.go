package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"sort"
	"strings"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/skynotify-backend/internal/apperrors"
	"github.com/skylab-kulubu/skynotify-backend/internal/database"
	"github.com/skylab-kulubu/skynotify-backend/internal/requests"
	"github.com/skylab-kulubu/skynotify-backend/internal/requiredvars"
	"github.com/skylab-kulubu/skynotify-backend/pkg/validator"
)

var errInvalidBase = apperrors.New(
	"template.invalid_base",
	"base_version_id must be a published version of this template: the one the draft started from.",
	fiber.StatusBadRequest,
)

var errMainSourceMissing = apperrors.New(
	"template.main_source_missing",
	"The Main source's Authoring mode holds no source.",
	fiber.StatusBadRequest,
)

var errDraftDiscarded = apperrors.New(
	"template.draft_discarded",
	"This draft was discarded, so it is not published. To use it again, restore it as a new draft (POST /v1/templates/{id}/versions/{versionId}/restore).",
	fiber.StatusConflict,
)

var errNotADraft = apperrors.New(
	"template.not_a_draft",
	"Only a draft is published. To publish this version again, restore it as a new draft (POST /v1/templates/{id}/versions/{versionId}/restore).",
	fiber.StatusConflict,
)

// errStaleBase refuses to publish a draft someone else's publish overtook. Its
// params name the three versions involved, so the editor can show the draft
// beside what is published now and let the operator choose.
var errStaleBase = apperrors.New(
	"template.stale_base",
	"A newer version was published after this draft was started. Compare the two; to replace it, publish again with force naming it: {\"force\": {\"over_version_id\": params.published_version_id}}.",
	fiber.StatusConflict,
)

// SaveTemplateDraft godoc
//
//	@Summary		Şablon taslağı kaydet
//	@Description	Şablonun bir taslağını kaydeder: yayımlanana kadar kimseye gönderilmeyen bir sürüm. Gönderilen şablon değişmez. Ana kaynağı değiştirmek de bir kayıttır: yeni main_mode ve kaynağın işlenmiş çıktısı gönderilir. Sunucu işlemez, verilen çıktıyı saklar; konu, düz metin ve HTML Go şablonu olarak ayrıştırılabilmeli, HTML şablonun o anki her zorunlu değişkenini kullanmalı ve taban, şablonun yayımlanmış bir sürümü olmalıdır.
//	@Description	Her kayıt yeni bir sürümdür; kişinin yayımlanmamış en yeni sürümü onun süren taslağıdır. Aynı tabandan başlayan kayıt o taslağı sürdürür. Gönderilmeyen ya da null kaynaklar ve ad sürdürülen sürümden alınır; gönderilen ad, taslak yayımlanınca şablonun adı olur. Hiçbir şey değiştirmeyen kayıt bir şey yazmaz ve sürdürdüğü sürümle 200 döner.
//	@Description
//	@Description	Yetki: skynotify:templates:write rolü.
//	@Tags			Şablonlar
//	@Accept			json
//	@Produce		json
//	@Param			id		path		string						true	"Şablon kimliği"
//	@Param			draft	body		requests.SaveTemplateDraft	true	"Taslak"
//	@Success		201		{object}	handlers.TemplateVersion	"Yazılan taslak"
//	@Success		200		{object}	handlers.TemplateVersion	"Değişiklik yok: kaydın tekrarlayacağı sürüm"
//	@Failure		400		{object}	apperrors.Problem			"Gövde geçersiz (validation.error; params.errors alana göre sıralı), taban geçersiz (template.invalid_base) ya da ana kaynak yok (template.main_source_missing)"
//	@Failure		403		{object}	apperrors.Problem			"Yetki yok"
//	@Failure		404		{object}	apperrors.Problem			"Şablon yok ya da arşivlenmiş"
//	@Failure		422		{object}	apperrors.Problem			"Konu, düz metin ya da HTML ayrıştırılamıyor (template.unparseable; params.part, params.error) ya da HTML zorunlu bir değişkeni kullanmıyor (template.required_variables_missing; params.missing: name, source, reason)"
//	@Failure		500		{object}	apperrors.Problem			"Sunucu hatası"
//	@ID				saveTemplateDraft
//	@Security		keycloak
//	@Router			/templates/{id}/drafts [post]
func (h *templateHandlerImpl) SaveTemplateDraft(c fiber.Ctx) error {
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return apperrors.ErrStatusNotFound
	}
	var params requests.SaveTemplateDraft
	if err := bindBody(c, &params); err != nil {
		return err
	}
	if problems := draftProblems(params); len(problems) > 0 {
		return apperrors.ErrValidation.WithParams(map[string]interface{}{"errors": problems})
	}

	draft, created, err := h.db.SaveTemplateDraft(c.Context(), id, versionAuthor(c, database.TemplateAuthorKindOperator), params.BaseVersionID, database.VersionContent{
		Name:             nameOrKept(params.Name),
		Subject:          params.Subject,
		JSXSource:        params.JSXSource,
		VisualSource:     jsonValue(params.VisualSource),
		HTMLSource:       params.HTMLSource,
		MainMode:         database.AuthoringMode(params.MainMode),
		HTMLContent:      params.HTMLContent,
		PlainTextContent: params.PlainTextContent,
	}, checkVersion)
	if err != nil {
		return draftError(err)
	}
	return sendDraft(c, draft, created)
}

// PublishTemplateVersion godoc
//
//	@Summary		Taslağı yayımla
//	@Description	Taslağı şablonun gönderilen sürümü yapar: ad, konu, HTML, düz metin ve react_email_content (ana kaynak JSX ise JSX kaynağı, değilse boş metin) tek işlemde şablona kopyalanır. Yanıt şablonun yeni halidir; zaten gönderilen sürümü yayımlamak bir şey değiştirmez. Taslak, şablonun yayımlama anındaki zorunlu değişkenlerine göre yeniden denetlenir.
//	@Description	base_version_id şablonun published_version_id değerinden farklıysa taslak eskidir: başlatıldıktan sonra başka bir sürüm yayımlanmıştır. Bu durumda 409 template.stale_base döner; params version_id, base_version_id ve published_version_id verir. Gövdede {"force": {"over_version_id": <çakışmadaki published_version_id>}} taslağı yine de yayımlar ve değişen sürüm geçmişte kalır. Arada başka bir sürüm yayımlandıysa yeni bir 409 döner.
//	@Description
//	@Description	Yetki: skynotify:templates:write rolü.
//	@Tags			Şablonlar
//	@Accept			json
//	@Produce		json
//	@Param			id			path		string							true	"Şablon kimliği"
//	@Param			versionId	path		string							true	"Taslağın sürüm kimliği"
//	@Param			publish		body		requests.PublishTemplateVersion	false	"Eski taslağın üzerine yayımlanacağı sürüm"
//	@Success		200			{object}	handlers.Template
//	@Failure		400			{object}	apperrors.Problem	"Gövde geçersiz (validation.error)"
//	@Failure		403			{object}	apperrors.Problem	"Yetki yok"
//	@Failure		404			{object}	apperrors.Problem	"Şablon ya da sürüm yok ya da şablon arşivlenmiş"
//	@Failure		409			{object}	apperrors.Problem	"Taslak eski sürümden başlamış (template.stale_base), sürüm taslak değil (template.not_a_draft) ya da taslaktan vazgeçilmiş (template.draft_discarded)"
//	@Failure		422			{object}	apperrors.Problem	"Konu, düz metin ya da HTML ayrıştırılamıyor (template.unparseable; params.part) ya da taslak şablonun şimdiki bir zorunlu değişkenini kullanmıyor (template.required_variables_missing; params.missing)"
//	@Failure		500			{object}	apperrors.Problem	"Sunucu hatası"
//	@ID				publishTemplateVersion
//	@Security		keycloak
//	@Router			/templates/{id}/versions/{versionId}/publish [post]
func (h *templateHandlerImpl) PublishTemplateVersion(c fiber.Ctx) error {
	templateID, versionID, err := versionPath(c)
	if err != nil {
		return err
	}
	var params requests.PublishTemplateVersion
	if len(bytes.TrimSpace(c.Body())) > 0 {
		if err := bindBody(c, &params); err != nil {
			return err
		}
	}

	var over *uuid.UUID
	if params.Force != nil {
		if params.Force.OverVersionID == uuid.Nil {
			return apperrors.ErrValidation.WithParams(map[string]interface{}{
				"errors": []validator.FieldError{{Field: "over_version_id", Code: "required"}},
			})
		}
		over = &params.Force.OverVersionID
	}

	template, err := h.db.PublishTemplateDraft(c.Context(), templateID, versionID, over, checkVersion)
	if err != nil {
		return draftError(err)
	}
	return h.sendTemplate(c, fiber.StatusOK, template)
}

// RestoreTemplateVersion godoc
//
//	@Summary		Sürümü taslak olarak geri yükle
//	@Description	Şablonun herhangi bir sürümünü (konu, kaynaklar, ana kaynak ve işlenmiş çıktı) çağıranın yeni taslağına kopyalar; taslak şu an yayımlanmış sürümden başlar. Gönderilen hiçbir şey değişmez; taslak öteki taslaklar gibi yayımlanır. Başka bir kişinin taslağı da geri yüklenebilir. Kopya sürdürdüğü sürümü tekrarlayacaksa hiçbir şey yazılmaz ve o sürüm 200 ile döner.
//	@Description
//	@Description	Yetki: skynotify:templates:write rolü.
//	@Tags			Şablonlar
//	@Produce		json
//	@Param			id			path		string						true	"Şablon kimliği"
//	@Param			versionId	path		string						true	"Sürüm kimliği"
//	@Success		201			{object}	handlers.TemplateVersion	"Yazılan taslak"
//	@Success		200			{object}	handlers.TemplateVersion	"Değişiklik yok: kopyanın tekrarlayacağı sürüm"
//	@Failure		403			{object}	apperrors.Problem			"Yetki yok"
//	@Failure		404			{object}	apperrors.Problem			"Şablon ya da sürüm yok ya da şablon arşivlenmiş"
//	@Failure		422			{object}	apperrors.Problem			"Kopya ayrıştırılamıyor (template.unparseable) ya da şablonun şimdiki bir zorunlu değişkenini kullanmıyor (template.required_variables_missing; params.missing)"
//	@Failure		500			{object}	apperrors.Problem			"Sunucu hatası"
//	@ID				restoreTemplateVersion
//	@Security		keycloak
//	@Router			/templates/{id}/versions/{versionId}/restore [post]
func (h *templateHandlerImpl) RestoreTemplateVersion(c fiber.Ctx) error {
	templateID, versionID, err := versionPath(c)
	if err != nil {
		return err
	}

	draft, created, err := h.db.RestoreTemplateVersion(c.Context(), templateID, versionID, versionAuthor(c, database.TemplateAuthorKindOperator), checkVersion)
	if err != nil {
		return draftError(err)
	}
	return sendDraft(c, draft, created)
}

// checkVersion is the one place for rules on what a version's content says,
// beyond what the store keeps whole: it runs on a draft before it is saved —
// a restored copy included — and again before it is published, inside the
// write's transaction with the template row locked, and whatever it returns
// refuses the write. template is that locked row, so the Required variables
// are the template's as they stand at that moment; content is the version's
// own, not the row's.
//
// The rules are requiredvars', the same the old panel's and the seed's
// writes obey: the mailer parses the subject, plain text and HTML, or every
// send of the version fails (template.unparseable, params.part), and the HTML
// references every Required variable (template.required_variables_missing).
func checkVersion(_ context.Context, _ *database.Queries, template database.Template, content database.VersionContent) error {
	if err := requiredvars.CheckParts(content.Subject, content.PlainTextContent, content.HTMLContent); err != nil {
		return err
	}
	return requiredvars.CheckBody(template, content.HTMLContent)
}

// nameOrKept is a draft's name as the store takes it: empty when the save
// leaves the name as the version it continues has it.
func nameOrKept(name *string) string {
	if name == nil {
		return ""
	}
	return *name
}

// draftProblems are what the struct tags on a draft cannot see: text that is
// only whitespace, and a Visual source that is not a JSON object.
func draftProblems(p requests.SaveTemplateDraft) []validator.FieldError {
	var problems []validator.FieldError
	for field, value := range map[string]string{
		"subject": p.Subject, "html_content": p.HTMLContent, "plain_text_content": p.PlainTextContent,
	} {
		if strings.TrimSpace(value) == "" {
			problems = append(problems, validator.FieldError{Field: field, Code: "required"})
		}
	}
	if p.Name != nil && strings.TrimSpace(*p.Name) == "" {
		problems = append(problems, validator.FieldError{Field: "name", Code: "required"})
	}
	if p.HTMLSource != nil && strings.TrimSpace(*p.HTMLSource) == "" {
		problems = append(problems, validator.FieldError{Field: "html_source", Code: "invalid"})
	}
	if visual := jsonValue(p.VisualSource); visual != nil {
		var document map[string]any
		if json.Unmarshal(visual, &document) != nil || document == nil {
			problems = append(problems, validator.FieldError{Field: "visual_source", Code: "invalid"})
		}
	}
	sort.Slice(problems, func(i, j int) bool { return problems[i].Field < problems[j].Field })
	return problems
}

// bindBody reads a JSON request body. A body that is not the documented shape
// — not JSON, or a field of the wrong type — is the caller's mistake, answered
// with 400 like any other invalid field.
func bindBody(c fiber.Ctx, out any) error {
	err := c.Bind().Body(out)
	var malformed *fiber.BindError
	if errors.As(err, &malformed) {
		field := malformed.Field
		if field == "" {
			field = "body"
		}
		return apperrors.ErrValidation.WithParams(map[string]interface{}{
			"errors": []validator.FieldError{{Field: field, Code: "invalid"}},
		})
	}
	return err
}

// draftError is the API error for what refused a draft, a restore or a
// publish, or err itself when it is none of those.
func draftError(err error) error {
	var stale *database.StaleBaseError
	var mainMissing *database.MainSourceMissingError
	switch {
	case errors.As(err, &stale):
		return errStaleBase.WithParams(map[string]interface{}{
			"version_id":           stale.VersionID,
			"base_version_id":      stale.BaseVersionID,
			"published_version_id": stale.PublishedVersionID,
		})
	case errors.As(err, &mainMissing):
		return errMainSourceMissing.WithParams(map[string]interface{}{"main_mode": mainMissing.MainMode})
	case errors.Is(err, database.ErrInvalidBase):
		return errInvalidBase
	case errors.Is(err, database.ErrNotADraft):
		return errNotADraft
	case errors.Is(err, database.ErrDraftDiscarded):
		return errDraftDiscarded
	case errors.Is(err, database.ErrNotJSXSource):
		return apperrors.ErrValidation.WithParams(map[string]interface{}{
			"errors": []validator.FieldError{{Field: "jsx_source", Code: "invalid"}},
		})
	}
	return err
}

// sendDraft answers with the version a draft save or a restore left: 201 when
// it wrote one, 200 when there was nothing to write.
func sendDraft(c fiber.Ctx, version database.GetTemplateVersionRow, created bool) error {
	status := fiber.StatusOK
	if created {
		status = fiber.StatusCreated
	}
	return c.Status(status).JSON(templateVersion(version))
}

// versionPath reads the template and version a version route names. An id
// that is not a UUID names nothing: 404.
func versionPath(c fiber.Ctx) (uuid.UUID, uuid.UUID, error) {
	templateID, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return uuid.Nil, uuid.Nil, apperrors.ErrStatusNotFound
	}
	versionID, err := uuid.Parse(c.Params("versionId"))
	if err != nil {
		return uuid.Nil, uuid.Nil, apperrors.ErrStatusNotFound
	}
	return templateID, versionID, nil
}

// jsonValue is a JSON field as the database stores it: nil when the field was
// left out or null.
func jsonValue(raw json.RawMessage) []byte {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	return trimmed
}

// DiscardTemplateVersion godoc
//
//	@Summary		Taslaktan vazgeç
//	@Description	Taslaktan vazgeçer: geçmişte okunabilir ve geri yüklenebilir kalır, ama artık kimsenin süren taslağı değildir ve yayımlanamaz; sonraki kayıt yayımlanmış sürümden başlar. Yazma rolü olan herkes her taslaktan vazgeçebilir. Vazgeçilmiş taslağa tekrar istek bir şey değiştirmez. Yanıt sürümün yeni halidir.
//	@Description
//	@Description	Yetki: skynotify:templates:write rolü.
//	@Tags			Şablonlar
//	@Produce		json
//	@Param			id			path		string	true	"Şablon kimliği"
//	@Param			versionId	path		string	true	"Taslağın sürüm kimliği"
//	@Success		200			{object}	handlers.TemplateVersion
//	@Failure		403			{object}	apperrors.Problem	"Yetki yok"
//	@Failure		404			{object}	apperrors.Problem	"Şablon ya da sürüm yok ya da şablon arşivlenmiş"
//	@Failure		409			{object}	apperrors.Problem	"Sürüm yayımlanmış (template.not_a_draft)"
//	@Failure		500			{object}	apperrors.Problem	"Sunucu hatası"
//	@ID				discardTemplateVersion
//	@Security		keycloak
//	@Router			/templates/{id}/versions/{versionId}/discard [post]
func (h *templateHandlerImpl) DiscardTemplateVersion(c fiber.Ctx) error {
	templateID, versionID, err := versionPath(c)
	if err != nil {
		return err
	}
	discarded, err := h.db.DiscardTemplateDraft(c.Context(), templateID, versionID)
	if err != nil {
		return draftError(err)
	}
	return c.JSON(templateVersion(discarded))
}
