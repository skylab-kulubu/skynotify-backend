package main

import (
	"github.com/gofiber/fiber/v3"
	"github.com/skylab-kulubu/skynotify-backend/internal/handlers"
	"github.com/skylab-kulubu/skynotify-backend/internal/middlewares"
)

// registerNewsAddressClosureRoute serves POST
// /v1/news_sends/address-closure: since when News mail is closed to an
// account's own addresses. An application permission of core's service account
// alone: whether an address is closed is told to nobody else.
func registerNewsAddressClosureRoute(api fiber.Router, auth middlewares.AuthMiddleware, closure *handlers.NewsAddressClosureHandler) {
	api.Post("/news_sends/address-closure", auth.RequireAnyPermission(handlers.ApprovedNewsSendRole),
		middlewares.RequireServiceAccountOf(handlers.CoreClientID), closure.Get)
}
