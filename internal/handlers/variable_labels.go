package handlers

import (
	"encoding/json"
	"slices"
	"strings"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/skynotify-backend/internal/apperrors"
	"github.com/skylab-kulubu/skynotify-backend/internal/database"
	"github.com/skylab-kulubu/skynotify-backend/internal/requests"
	"github.com/skylab-kulubu/skynotify-backend/pkg/validator"
)

// VariableLabel is the name a person reads for a variable of a template, as
// the template routes serve it.
type VariableLabel struct {
	// The variable, as the body reaches it with .Name.
	Name string `json:"name"`
	// What an editor shows for the variable, in place of its name.
	Label string `json:"label"`
	// A sentence on what goes in it; null for none.
	Description *string `json:"description"`
	// Who wrote it: seed (written by the template seed) or operator (written by a person). A person's label wins over the seed's of the same name; removing it brings the seed's back.
	Source string `json:"source" enums:"seed,operator"`
}

// variableLabels is a template's labels as served: the operators' over the
// seed's, sorted by name byte by byte. Never nil.
func variableLabels(row database.Template) []VariableLabel {
	served := make([]VariableLabel, 0, len(row.SeedVariableLabels)+len(row.OperatorVariableLabels))
	for _, label := range row.OperatorVariableLabels {
		served = append(served, VariableLabel{Name: label.Name, Label: label.Label, Description: label.Description, Source: "operator"})
	}
	for _, label := range row.SeedVariableLabels {
		if slices.ContainsFunc(row.OperatorVariableLabels, func(own database.VariableLabel) bool { return own.Name == label.Name }) {
			continue
		}
		served = append(served, VariableLabel{Name: label.Name, Label: label.Label, Description: label.Description, Source: "seed"})
	}
	slices.SortFunc(served, func(a, b VariableLabel) int { return strings.Compare(a.Name, b.Name) })
	return served
}

// labelText is a label or description trimmed; a blank description is none.
func labelText(label string, description *string) (string, *string) {
	label = strings.TrimSpace(label)
	if description != nil {
		trimmed := strings.TrimSpace(*description)
		if trimmed == "" {
			description = nil
		} else {
			description = &trimmed
		}
	}
	return label, description
}

// operatorLabelsMax is how many labels operators may write on one template,
// as many as the seed may send.
const operatorLabelsMax = 100

// blankLabel refuses a label that is only whitespace.
func blankLabel(field string) error {
	return apperrors.ErrValidation.WithParams(map[string]interface{}{
		"errors": []validator.FieldError{{Field: field, Code: "required"}},
	})
}

// labelSet is the labels a seed sent as the database keeps them: trimmed,
// sorted by name byte by byte, each name once (its first entry wins). nil, a
// set not sent, stays nil.
func labelSet(sent *[]requests.VariableLabel) ([]byte, error) {
	if sent == nil {
		return nil, nil
	}
	set := make(database.VariableLabels, 0, len(*sent))
	for _, entry := range *sent {
		if slices.ContainsFunc(set, func(kept database.VariableLabel) bool { return kept.Name == entry.Name }) {
			continue
		}
		label, description := labelText(entry.Label, entry.Description)
		if label == "" {
			return nil, blankLabel("variable_labels.label")
		}
		set = append(set, database.VariableLabel{Name: entry.Name, Label: label, Description: description})
	}
	slices.SortFunc(set, func(a, b database.VariableLabel) int { return strings.Compare(a.Name, b.Name) })
	return json.Marshal(set)
}

// SetVariableLabel godoc
//
//	@Summary		Şablon değişkenine etiket ver
//	@Description	Bir değişken için düzenleme ekranında adın yerine gösterilen etiketi ve isteğe bağlı açıklamasını yazar. Kişinin önceki etiketinin yerine geçer ve seed'in aynı adlı etiketinden önce gelir. Bir şablonda en çok 100 kişi etiketi olur. Değişkenin gövdede kullanılması gerekmez. Sürüm yazılmaz; onay bekleyen istek etkilenmez.
//	@Description
//	@Description	Yetki: skynotify:templates:write rolü.
//	@Tags			Şablonlar
//	@Accept			json
//	@Produce		json
//	@Param			id		path		string						true	"Şablon kimliği"
//	@Param			name	path		string						true	"Değişken adı"
//	@Param			label	body		requests.SetVariableLabel	true	"Etiket"
//	@Success		200		{object}	handlers.Template
//	@Failure		400		{object}	apperrors.Problem	"Ad bir değişken adı değil (template.invalid_variable_name), etiket boş ya da çok uzun, ya da şablon 100'den çok etiket taşıyacak (validation.error)"
//	@Failure		403		{object}	apperrors.Problem	"Yetki yok"
//	@Failure		404		{object}	apperrors.Problem	"Şablon yok ya da arşivlenmiş"
//	@Failure		500		{object}	apperrors.Problem	"Sunucu hatası"
//	@ID				setVariableLabel
//	@Security		keycloak
//	@Router			/templates/{id}/variable-labels/{name} [put]
func (h *templateHandlerImpl) SetVariableLabel(c fiber.Ctx) error {
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return apperrors.ErrStatusNotFound
	}
	name := c.Params("name")
	if !validator.IsVariableName(name) {
		return errInvalidVariableName
	}
	var params requests.SetVariableLabel
	if err := c.Bind().Body(&params); err != nil {
		return err
	}
	label, description := labelText(params.Label, params.Description)
	if label == "" {
		return blankLabel("label")
	}

	var template database.Template
	err = h.db.InTx(c.Context(), func(q *database.Queries) error {
		written, err := q.SetOperatorVariableLabel(c.Context(), database.SetOperatorVariableLabelParams{
			ID:          id,
			Name:        name,
			Label:       label,
			Description: description,
		})
		if err != nil {
			return err
		}
		if len(written.OperatorVariableLabels) > operatorLabelsMax {
			return apperrors.ErrValidation.WithParams(map[string]interface{}{
				"errors": []validator.FieldError{{Field: "variable_labels", Code: "max"}},
			})
		}
		template = written
		return nil
	})
	if err != nil {
		return err
	}
	return h.sendTemplate(c, fiber.StatusOK, template)
}

// RemoveVariableLabel godoc
//
//	@Summary		Değişkenin etiketini kaldır
//	@Description	Kişinin verdiği etiketi kaldırır; varsa seed'in etiketi, yoksa addan üretilen etiket görünür. Seed'in etiketleri bu uçla kaldırılmaz. Olmayan etiketi kaldırmak bir şey değiştirmez. Sürüm yazılmaz.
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
//	@Failure		500		{object}	apperrors.Problem	"Sunucu hatası"
//	@ID				removeVariableLabel
//	@Security		keycloak
//	@Router			/templates/{id}/variable-labels/{name} [delete]
func (h *templateHandlerImpl) RemoveVariableLabel(c fiber.Ctx) error {
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return apperrors.ErrStatusNotFound
	}
	name := c.Params("name")
	if !validator.IsVariableName(name) {
		return errInvalidVariableName
	}

	template, err := h.db.RemoveOperatorVariableLabel(c.Context(), database.RemoveOperatorVariableLabelParams{ID: id, Name: name})
	if err != nil {
		return err
	}
	return h.sendTemplate(c, fiber.StatusOK, template)
}
