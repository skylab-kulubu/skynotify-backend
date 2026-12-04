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
	// What the panel shows for it, in place of its name.
	Label string `json:"label"`
	// A sentence on what goes in it; null for none.
	Description *string `json:"description"`
	// Who wrote it: seed (the repo, through the Template seed) or operator (the panel). An operator's label wins over the seed's of the same name; removing it brings the seed's back.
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
//	@Summary		Label a variable of a template
//	@Description	Writes an operator's label for a variable: the name the panel shows in its place, and optionally a sentence on what goes in it. It replaces the operator's label written before and wins over the Template seed's of the same name. A template holds at most 100 operators' labels. The variable need not be referenced by the body. Changes no version, so a request waiting on approval is not republished.
//	@Tags			Şablonlar
//	@Accept			json
//	@Produce		json
//	@Param			id		path		string						true	"Template ID"
//	@Param			name	path		string						true	"Variable name"
//	@Param			label	body		requests.SetVariableLabel	true	"The label"
//	@Success		200		{object}	handlers.Template
//	@Failure		400		{object}	apperrors.Problem	"The name is not a variable name (template.invalid_variable_name), the label is blank or too long, or the template would hold more than 100 operators' labels (validation.error)"
//	@Failure		403		{object}	apperrors.Problem	"Forbidden"
//	@Failure		404		{object}	apperrors.Problem	"No such template in use: unknown or archived"
//	@Failure		500		{object}	apperrors.Problem	"Internal Server Error"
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
//	@Summary		Remove an operator's label of a variable
//	@Description	Removes the operator's label of a variable, so the Template seed's shows again, or none: the panel then shows a label made from the name. The seed's labels are the repo's and are not removed here. Removing a label that is not there changes nothing. Changes no version.
//	@Tags			Şablonlar
//	@Produce		json
//	@Param			id		path		string	true	"Template ID"
//	@Param			name	path		string	true	"Variable name"
//	@Success		200		{object}	handlers.Template
//	@Failure		400		{object}	apperrors.Problem	"The name is not a variable name (template.invalid_variable_name)"
//	@Failure		403		{object}	apperrors.Problem	"Forbidden"
//	@Failure		404		{object}	apperrors.Problem	"No such template in use: unknown or archived"
//	@Failure		500		{object}	apperrors.Problem	"Internal Server Error"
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
