package middlewares

import (
	"strings"

	"github.com/gofiber/fiber/v3"
)

// InternalRouteGuard keeps a route to callers on the Docker network
// (ADR-0016), as core's and SkyMail's /v1/metrics. Traefik adds forwarding
// headers to everything it passes on, so a request that carries one came
// through the public ingress and gets a bare 404. On /v1/metrics, which asks
// for no token (it is registered before the /v1 group's Authenticate), this
// guard is the application's only boundary. An internal caller must not set
// these headers.
func InternalRouteGuard() fiber.Handler {
	return func(c fiber.Ctx) error {
		if cameThroughIngress(c) {
			c.Status(fiber.StatusNotFound)
			return nil
		}
		return c.Next()
	}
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
