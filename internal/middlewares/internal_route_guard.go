package middlewares

import (
	"strings"

	"github.com/gofiber/fiber/v3"
)

// InternalRouteGuard keeps a route to callers inside the container, as core's
// and SkyMail's /v1/metrics (ADR-0016): a connection that does not come from
// 127.0.0.1 or ::1 gets a bare 404. Traefik adds forwarding headers to
// everything it passes on, so a request that carries one came through the
// public ingress and gets the same 404. On /v1/metrics, which asks
// for no token (it is registered before the /v1 group's Authenticate), this
// guard is the application's only boundary. An internal caller must not set
// these headers.
func InternalRouteGuard() fiber.Handler {
	return func(c fiber.Ctx) error {
		if cameThroughIngress(c) || !fromLoopback(c) {
			c.Status(fiber.StatusNotFound)
			return nil
		}
		return c.Next()
	}
}

// fromLoopback reports whether the connection itself comes from 127.0.0.1
// or ::1. It reads the socket's peer, never a header, so a caller elsewhere
// on the network cannot claim it.
func fromLoopback(c fiber.Ctx) bool {
	return c.RequestCtx().RemoteIP().IsLoopback()
}

func cameThroughIngress(c fiber.Ctx) bool {
	for name := range c.GetReqHeaders() {
		name = strings.ToLower(name)
		if strings.HasPrefix(name, "x-forwarded-") || name == "forwarded" || name == "x-real-ip" {
			return true
		}
	}
	return false
}
