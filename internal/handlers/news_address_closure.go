package handlers

import (
	"errors"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/jackc/pgx/v5"
	"github.com/skylab-kulubu/skynotify-backend/internal/consent"
	"github.com/skylab-kulubu/skynotify-backend/internal/database"
	"github.com/skylab-kulubu/skynotify-backend/internal/requests"
)

// NewsAddressClosure answers POST /v1/news_sends/address-closure.
type NewsAddressClosure struct {
	// When the person last closed News mail from a mail's own link. Null while it is open.
	ClosedAt *time.Time `json:"closed_at" extensions:"x-nullable" example:"2026-12-20T09:00:00Z"`
}

// NewsAddressClosureHandler serves POST /v1/news_sends/address-closure.
type NewsAddressClosureHandler struct {
	db *database.Store
}

func NewNewsAddressClosureHandler(db *database.Store) *NewsAddressClosureHandler {
	return &NewsAddressClosureHandler{db: db}
}

// Get godoc
//
//	@Summary		Since when News mail is closed to an account's addresses
//	@Description	Application permission: only core's service account token (client credentials; client_id = azp = core) with skynotify:news:send. A person's token and another service's are refused with 403 whatever roles they hold (Kişinin token'ı rolü taşısa da 403 alır). core asks with the caller's own verified addresses, to show their communication preferences as the next News send would apply them: closed_at is when the person last closed the announcements from a mail's own link, for the address their mail goes to, or for another of theirs a News mail went to before they opened the account. A category they turned on themselves after that is open again. A bounced address is not in it: that is no choice of the person. Nothing is written and no address is logged.
//	@Tags			Servisler arası
//	@Accept			json
//	@Produce		json
//	@Param			addresses	body		requests.NewsAddressClosure	true	"One account's verified addresses"
//	@Success		200			{object}	handlers.NewsAddressClosure
//	@Header			200			{string}	Cache-Control		"no-store"
//	@Failure		400			{object}	apperrors.Problem	"validation.error"
//	@Failure		403			{object}	apperrors.Problem	"server.forbidden: no skynotify:news:send, or not core's service account; auth.service_account_required: a person's token"
//	@Failure		500			{object}	apperrors.Problem	"Internal Server Error"
//	@Security		keycloakApp[skynotify:news:send]
//	@ID				getNewsAddressClosure
//	@x-badges		[{"name":"Uygulama izni (yalnız servis hesabı)"}]
//	@Router			/news_sends/address-closure [post]
func (h *NewsAddressClosureHandler) Get(c fiber.Ctx) error {
	var params requests.NewsAddressClosure
	if err := c.Bind().Body(&params); err != nil {
		return err
	}
	others := make([]string, len(params.OtherEmails))
	for i, address := range params.OtherEmails {
		others[i] = consent.NormalizeAddress(address)
	}
	var answer NewsAddressClosure
	closed, err := h.db.GetNewsAddressClosure(c.Context(), database.GetNewsAddressClosureParams{
		Address: consent.NormalizeAddress(params.Email), OtherAddresses: others,
	})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
	case err != nil:
		return err
	default:
		closed = closed.UTC()
		answer.ClosedAt = &closed
	}
	c.Set(fiber.HeaderCacheControl, "no-store")
	return c.JSON(answer)
}
