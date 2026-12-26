package main

import (
	"github.com/gofiber/fiber/v3"
	"github.com/skylab-kulubu/skynotify-backend/internal/handlers"
	"github.com/skylab-kulubu/skynotify-backend/internal/middlewares"
)

// registerNewsResultsRoutes serves GET /v1/news_sends?slug=: what came of
// every send of a News record together, for who reads the sends and for
// core's service account.
func registerNewsResultsRoutes(api fiber.Router, auth middlewares.AuthMiddleware, results *handlers.NewsResultsHandler) {
	api.Get("/news_sends", auth.RequireAnyPermission(handlers.ReadNewsResults...), results.OnlyCoreUnlessReader, results.Get)
}
