package apperrors

import "github.com/gofiber/fiber/v3"

var (
	ErrUnauthorized           = New("server.unauthorized", "Authentication failed.", fiber.StatusUnauthorized)
	ErrForbidden              = New("server.forbidden", "You do not have permission to access this resource.", fiber.StatusForbidden)
	ErrStatusNotFound         = New("server.not_found", "The requested resource was not found.", fiber.StatusNotFound)
	ErrStatusMethodNotAllowed = New("server.method_not_allowed", "The requested HTTP method is not allowed for this resource.", fiber.StatusMethodNotAllowed)
	ErrStatusTooManyRequests  = New("server.too_many_requests", "Too many requests have been made in a short period of time.", fiber.StatusTooManyRequests)
	ErrServiceUnavailable     = New("server.service_unavailable", "The service is temporarily unavailable.", fiber.StatusServiceUnavailable)
	ErrStatusInternalServer   = New("server.internal_server_error", "An internal server error occurred.", fiber.StatusInternalServerError)
	ErrUnknownError           = New("server.unknown_error", "An unknown error occurred.", fiber.StatusInternalServerError)
	ErrConflict               = New("server.conflict", "The resource conflicts with existing data.", fiber.StatusConflict)
)

// A request refused before a route's handler looked at what it asks for, or
// one whose path or query is not what the route takes.
var (
	ErrRequestMalformed       = New("request.malformed", "The request is malformed.", fiber.StatusBadRequest)
	ErrRequestTooLarge        = New("request.too_large", "The request body is too large.", fiber.StatusRequestEntityTooLarge)
	ErrRequestHeadersTooLarge = New("request.headers_too_large", "The request headers are too large.", fiber.StatusRequestHeaderFieldsTooLarge)
)

var (
	ErrValidation = New("validation.error", "One or more validation errors occurred.", fiber.StatusBadRequest)
)
