package handlers

import (
	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/skynotify-backend/internal/apperrors"
	"github.com/skylab-kulubu/skynotify-backend/internal/database"
	"github.com/skylab-kulubu/skynotify-backend/internal/requests"
	"github.com/skylab-kulubu/skynotify-backend/internal/requiredvars"
	"github.com/skylab-kulubu/skynotify-backend/pkg/validator"
)

// AddRequiredVariable godoc
//
//	@Summary		Şablon değişkenini zorunlu yap
//	@Description	Değişkeni şablonun zorunlu değişkenlerine ekler; bundan sonra her kayıt ve yayımlama onu kullanmalıdır. Yayımlanmış gövde değişkeni şimdiden kullanmalıdır: koşullu bölümün içi sayılır; yorum, düz metin, range ya da with öğesinin alanı ve index . sayılmaz. Gönderen servisin sözleşmesindeki değişken zaten zorunludur; onu ya da zaten zorunlu olanı eklemek bir şey değiştirmez. Sürüm yazılmaz.
//	@Description
//	@Description	Yetki: skynotify:templates:write rolü.
//	@Tags			Şablonlar
//	@Accept			json
//	@Produce		json
//	@Param			id			path		string							true	"Şablon kimliği"
//	@Param			variable	body		requests.AddRequiredVariable	true	"Zorunlu yapılacak değişken"
//	@Success		200			{object}	handlers.Template
//	@Failure		400			{object}	apperrors.Problem	"Ad bir değişken adı değil (validation.error)"
//	@Failure		403			{object}	apperrors.Problem	"Yetki yok"
//	@Failure		404			{object}	apperrors.Problem	"Şablon yok ya da arşivlenmiş"
//	@Failure		422			{object}	apperrors.Problem	"Yayımlanmış gövde değişkeni kullanmıyor (template.required_variables_missing) ya da ayrıştırılamıyor (template.unparseable; params.part html)"
//	@Failure		500			{object}	apperrors.Problem	"Sunucu hatası"
//	@ID				addRequiredVariable
//	@Security		keycloak
//	@Router			/templates/{id}/required-variables [post]
func (h *templateHandlerImpl) AddRequiredVariable(c fiber.Ctx) error {
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return apperrors.ErrStatusNotFound
	}
	var params requests.AddRequiredVariable
	if err := c.Bind().Body(&params); err != nil {
		return err
	}

	var template database.Template
	err = h.db.InTx(c.Context(), func(q *database.Queries) error {
		marked, err := q.AddOperatorRequiredVariable(c.Context(), database.AddOperatorRequiredVariableParams{ID: id, Name: params.Name})
		if err != nil {
			return err
		}
		template = marked
		return requiredvars.CheckBody(marked, marked.HtmlContent)
	})
	if err != nil {
		return err
	}
	return h.sendTemplate(c, fiber.StatusOK, template)
}

// RemoveRequiredVariable godoc
//
//	@Summary		Değişkenin zorunluluğunu kaldır
//	@Description	Kişilerin zorunlu yaptığı bir değişkeni zorunlu değişkenlerden çıkarır. Gönderen servisin sözleşmesindeki değişken bu uçla çıkarılamaz. Zorunlu olmayan değişkeni çıkarmak bir şey değiştirmez. Sürüm yazılmaz.
//	@Description
//	@Description	Yetki: skynotify:templates:write rolü.
//	@Tags			Şablonlar
//	@Produce		json
//	@Param			id		path		string	true	"Şablon kimliği"
//	@Param			name	path		string	true	"Değişken adı"
//	@Success		200		{object}	handlers.Template
//	@Failure		400		{object}	apperrors.Problem	"Ad bir değişken adı değil (template.invalid_variable_name)"
//	@Failure		403		{object}	apperrors.Problem	"Yetki yok"
//	@Failure		404		{object}	apperrors.Problem	"Şablon yok ya da arşivlenmiş"
//	@Failure		409		{object}	apperrors.Problem	"Değişken servisin sözleşmesinde (template.required_variable_in_contract; params.name)"
//	@Failure		500		{object}	apperrors.Problem	"Sunucu hatası"
//	@ID				removeRequiredVariable
//	@Security		keycloak
//	@Router			/templates/{id}/required-variables/{name} [delete]
func (h *templateHandlerImpl) RemoveRequiredVariable(c fiber.Ctx) error {
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return apperrors.ErrStatusNotFound
	}
	name := c.Params("name")
	if !validator.IsVariableName(name) {
		return errInvalidVariableName
	}

	var template database.Template
	err = h.db.InTx(c.Context(), func(q *database.Queries) error {
		released, err := q.RemoveOperatorRequiredVariable(c.Context(), database.RemoveOperatorRequiredVariableParams{ID: id, Name: name})
		if err != nil {
			return err
		}
		if _, inContract := released.ContractRequiredVariables.Find(name); inContract {
			return errContractRequiredVariable.WithParams(map[string]interface{}{"name": name})
		}
		template = released
		return nil
	})
	if err != nil {
		return err
	}
	return h.sendTemplate(c, fiber.StatusOK, template)
}
