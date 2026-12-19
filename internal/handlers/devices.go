package handlers

import (
	"errors"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/skynotify-backend/internal/apperrors"
	"github.com/skylab-kulubu/skynotify-backend/internal/database"
	"github.com/skylab-kulubu/skynotify-backend/internal/requests"
	"github.com/skylab-kulubu/skynotify-backend/pkg/validator"
)

// A person's phones (docs/devices.md), written, listed and deleted with their
// own token (middlewares.AuthenticatePerson) at /v1/me/devices. A device's
// token is personal data: no answer, error or log line carries it.

var errDeviceInvalid = apperrors.New(
	"device.invalid",
	"The device is not valid: params.field names what is wrong with it.",
	fiber.StatusBadRequest,
)

// Device is one of the caller's phones. Its token is never served.
type Device struct {
	ID           uuid.UUID `json:"id"`
	App          string    `json:"app" example:"skyapp"`
	Platform     string    `json:"platform" enums:"ios,android"`
	OSPermission string    `json:"os_permission" enums:"granted,provisional,denied,unknown"`
	AppVersion   string    `json:"app_version" example:"0.2.0"`
	CreatedAt    time.Time `json:"created_at"`
	// The last time the app wrote the device.
	LastSeenAt time.Time `json:"last_seen_at"`
}

func deviceOf(row database.DeviceRegistration) Device {
	return Device{ID: row.ID, App: row.App, Platform: row.Platform, OSPermission: row.OsPermission,
		AppVersion: row.AppVersion, CreatedAt: row.CreatedAt.UTC(), LastSeenAt: row.LastSeenAt.UTC()}
}

// DeviceList is the caller's phones, the last seen first.
type DeviceList struct {
	Items []Device `json:"items"`
}

type DeviceHandler interface {
	List(c fiber.Ctx) error
	Put(c fiber.Ctx) error
	Delete(c fiber.Ctx) error
}

type deviceHandlerImpl struct {
	db *database.Store
}

func NewDeviceHandler(db *database.Store) DeviceHandler {
	return &deviceHandlerImpl{db: db}
}

// deviceID is the path's device: a UUID the app made, so never the nil one,
// which every app that failed to make one would share.
func deviceID(c fiber.Ctx) (uuid.UUID, error) {
	id, err := uuid.Parse(c.Params("id"))
	if err != nil || id == uuid.Nil {
		return uuid.Nil, deviceInvalid("id")
	}
	return id, nil
}

func deviceInvalid(field string) error {
	return errDeviceInvalid.WithParams(map[string]interface{}{"field": field})
}

// List godoc
//
//	@Summary		List my devices
//	@Description	The caller's phones that registered for push, the last seen first, without their tokens. Only a person's own token issued for SkyNotify (aud skynotify) may call it; no role is needed.
//	@Tags			Cihazlar
//	@Produce		json
//	@Success		200	{object}	handlers.DeviceList
//	@Failure		401	{object}	apperrors.Problem	"server.unauthorized: no live token, or one not issued for SkyNotify"
//	@Failure		403	{object}	apperrors.Problem	"auth.person_required: a service's token"
//	@ID				listDevices
//	@Security		keycloak
//	@Router			/me/devices [get]
func (h *deviceHandlerImpl) List(c fiber.Ctx) error {
	me, err := owner(c)
	if err != nil {
		return err
	}
	rows, err := h.db.ListDevices(c.Context(), me)
	if err != nil {
		return err
	}
	list := DeviceList{Items: make([]Device, 0, len(rows))}
	for _, row := range rows {
		list.Items = append(list.Items, deviceOf(row))
	}
	c.Set(fiber.HeaderCacheControl, "no-store")
	return c.JSON(list)
}

// Put godoc
//
//	@Summary		Register or refresh my device
//	@Description	Writes the app's installation as it is now, each time the app opens; last_seen_at moves every time. id is a UUID the app makes once per installation. An id or a token that another account registered is the caller's from now on, and no longer the other's. A person has at most 10 devices: one more deletes the one unseen the longest. Nothing is sent to a device yet.
//	@Tags			Cihazlar
//	@Accept			json
//	@Produce		json
//	@Param			id		path		string				true	"The installation's UUID, made by the app"
//	@Param			device	body		requests.PutDevice	true	"The device"
//	@Success		200		{object}	handlers.Device
//	@Failure		400		{object}	apperrors.Problem	"device.invalid (params.field: the field, id, or body when it is not the JSON asked for)"
//	@Failure		401		{object}	apperrors.Problem	"server.unauthorized"
//	@Failure		403		{object}	apperrors.Problem	"auth.person_required"
//	@ID				putDevice
//	@Security		keycloak
//	@Router			/me/devices/{id} [put]
func (h *deviceHandlerImpl) Put(c fiber.Ctx) error {
	me, err := owner(c)
	if err != nil {
		return err
	}
	id, err := deviceID(c)
	if err != nil {
		return err
	}
	var params requests.PutDevice
	if err := c.Bind().Body(&params); err != nil {
		// Only which field: the decoder's error quotes the body, which
		// holds the token.
		var fields validator.ValidationErrors
		if errors.As(err, &fields) && len(fields) > 0 {
			return deviceInvalid(fields[0].Field())
		}
		return deviceInvalid("body")
	}
	row, err := h.db.RegisterDevice(c.Context(), database.UpsertDeviceRegistrationParams{
		ID: id, UserID: me, App: params.App, Platform: params.Platform, TokenKind: params.TokenKind, Token: params.Token,
		OsPermission: params.OSPermission, AppVersion: params.AppVersion, Locale: params.Locale,
	})
	if errors.Is(err, database.ErrPersonBlocked) {
		// What the account access gate answers.
		c.Set(fiber.HeaderWWWAuthenticate, `Bearer error="invalid_token"`)
		return apperrors.ErrUnauthorized
	}
	if err != nil {
		return err
	}
	c.Set(fiber.HeaderCacheControl, "no-store")
	return c.JSON(deviceOf(row))
}

// Delete godoc
//
//	@Summary		Delete my device
//	@Description	Before the app signs out, or for a phone the caller no longer has. 204 too when the device is not there or not the caller's, which then stays.
//	@Tags			Cihazlar
//	@Param			id	path	string	true	"The device"
//	@Success		204
//	@Failure		400	{object}	apperrors.Problem	"device.invalid: id is not a UUID"
//	@Failure		401	{object}	apperrors.Problem	"server.unauthorized"
//	@Failure		403	{object}	apperrors.Problem	"auth.person_required"
//	@ID				deleteDevice
//	@Security		keycloak
//	@Router			/me/devices/{id} [delete]
func (h *deviceHandlerImpl) Delete(c fiber.Ctx) error {
	me, err := owner(c)
	if err != nil {
		return err
	}
	id, err := deviceID(c)
	if err != nil {
		return err
	}
	if err := h.db.DeleteDevice(c.Context(), database.DeleteDeviceParams{ID: id, UserID: me}); err != nil {
		return err
	}
	return c.SendStatus(fiber.StatusNoContent)
}
