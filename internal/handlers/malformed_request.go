package handlers

import (
	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/skynotify-backend/internal/apperrors"
	"github.com/skylab-kulubu/skynotify-backend/pkg/validator"
)

// errIDInvalid: an id in the path is not a UUID; params.field names it.
var errIDInvalid = apperrors.New("request.id_invalid",
	"An id in the path is not a UUID.", fiber.StatusBadRequest)

// pathID reads the path's UUID named name (id, recipientId, itemId).
func pathID(c fiber.Ctx, name string) (uuid.UUID, error) {
	id, err := uuid.Parse(c.Params(name))
	if err != nil {
		return uuid.Nil, errIDInvalid.WithParams(map[string]interface{}{"field": name})
	}
	return id, nil
}

// MalformedBody is the answer to a request body that is not the documented
// shape — not JSON, or a field of the wrong type: the caller's mistake, like
// any other invalid field. It says which field, never what the decoder said:
// that quotes the body.
func MalformedBody(malformed *fiber.BindError) *apperrors.AppError {
	field := malformed.Field
	if field == "" {
		field = "body"
	}
	return apperrors.ErrValidation.WithParams(map[string]interface{}{
		"errors": []validator.FieldError{{Field: field, Code: "invalid"}},
	})
}
