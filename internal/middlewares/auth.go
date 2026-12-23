package middlewares

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/gofiber/fiber/v3"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"github.com/skylab-kulubu/skynotify-backend/internal/apperrors"
	"github.com/skylab-kulubu/skynotify-backend/internal/oidc"
)

type AuthMiddleware interface {
	Authenticate(c fiber.Ctx) error
	// AuthenticatePerson is the person's own routes' check (/v1/me): a
	// person's token issued for SkyNotify, no role (see its doc).
	AuthenticatePerson(c fiber.Ctx) error
	// AuthenticatePersonWithRoles is AuthenticatePerson for the route that
	// answers what the person may do (/v1/me/access): their roles are kept
	// too, as /v1's guards read them (see its doc).
	AuthenticatePersonWithRoles(c fiber.Ctx) error
	// AuthenticateTeamSender is Team mail's routes' check: Authenticate for
	// a token with skynotify:access, a person's own token without it (see its
	// doc). RequireAccessOrTeamLeader follows it.
	AuthenticateTeamSender(c fiber.Ctx) error
	RequireAnyPermission(permissions ...string) func(c fiber.Ctx) error
}

type authMiddlewareImpl struct {
	clientID string
	audience AudienceMode
	tokens   *oidc.Verifier
	logger   *zerolog.Logger
}

// NewAuthMiddleware authenticates /v1 with tokens of the realm at realmURL,
// verified locally (internal/oidc: the signature against the realm's keys,
// read from realmURL/protocol/openid-connect/certs and cached; iss =
// realmURL, exp, typ Bearer; no call to Keycloak per request), reads the
// roles on clientID, and treats a token whose aud does not name clientID as
// audience says (V1_TOKEN_AUDIENCE_MODE).
func NewAuthMiddleware(clientID string, realmURL string, audience AudienceMode) AuthMiddleware {
	return newAuthMiddleware(clientID, realmURL, audience, &log.Logger)
}

// KeysUnavailableEvent is the event of the line written when the realm's
// signing keys (JWKS) could not be read: at most once in ten seconds. The
// keys already held go on verifying tokens meanwhile.
const KeysUnavailableEvent = "v1_token_keys_unavailable"

func newAuthMiddleware(clientID string, realmURL string, audience AudienceMode, base *zerolog.Logger) *authMiddlewareImpl {
	logger := base.With().Str("component", "auth").Logger()
	return &authMiddlewareImpl{
		clientID: clientID,
		audience: audience,
		tokens: oidc.NewVerifier(oidc.Config{
			Issuer: strings.TrimRight(realmURL, "/"),
			OnKeysError: func(err error) {
				logger.Error().Err(err).Str("event", KeysUnavailableEvent).Msg("the realm's signing keys could not be read")
			},
		}),
		logger: &logger,
	}
}

// verify checks the bearer: 401 when the realm did not issue it or it is no
// longer good, 503 when its key is not held and the realm cannot be asked.
func (a *authMiddlewareImpl) verify(c fiber.Ctx, tokenStr string) (oidc.Claims, error) {
	claims, err := a.tokens.Verify(c.Context(), tokenStr)
	if errors.Is(err, oidc.ErrKeysUnavailable) {
		// The caller's token may be perfectly good; we simply could not
		// check it. That is our failure to report, not theirs to be blamed
		// for.
		return oidc.Claims{}, apperrors.ErrServiceUnavailable
	}
	if err != nil {
		c.Set(fiber.HeaderWWWAuthenticate, `Bearer error="invalid_token"`)
		return oidc.Claims{}, apperrors.ErrUnauthorized
	}
	return claims, nil
}

func (a *authMiddlewareImpl) Authenticate(c fiber.Ctx) error {
	authHeader := c.Get("Authorization")
	if authHeader == "" {
		return apperrors.ErrForbidden
	}

	if !strings.HasPrefix(authHeader, "Bearer ") {
		return apperrors.ErrForbidden
	}

	tokenStr := authHeader[7:]
	return a.handleKeycloakAuth(c, tokenStr, false)
}

// AccessRole is what /v1 asks of every caller: using SkyNotify.
const AccessRole = "skynotify:access"

// AuthenticateTeamSender authenticates Team mail's routes (ADR-0067), which a Leader reaches with or without SkyNotify's roles. A
// token that carries skynotify:access is checked exactly as Authenticate
// checks it. One that does not must be a person's own token issued for
// SkyNotify, as AuthenticatePerson holds it: its aud names SkyNotify whatever
// V1_TOKEN_AUDIENCE_MODE says (401), and a service account's token is 403
// auth.person_required.
// Such a caller goes on with no role at all, whatever else the token
// carries; whether they lead a Team is RequireAccessOrTeamLeader's to ask.
func (a *authMiddlewareImpl) AuthenticateTeamSender(c fiber.Ctx) error {
	authHeader := c.Get("Authorization")
	if !strings.HasPrefix(authHeader, "Bearer ") || len(authHeader) == len("Bearer ") {
		return apperrors.ErrForbidden
	}
	return a.handleKeycloakAuth(c, authHeader[len("Bearer "):], true)
}

func (a *authMiddlewareImpl) handleKeycloakAuth(c fiber.Ctx, tokenStr string, teamSender bool) error {
	claims, err := a.verify(c, tokenStr)
	if err != nil {
		return err
	}
	roles := claims.ClientRoles(a.clientID)

	if teamSender && !slices.Contains(roles, AccessRole) {
		return a.authenticateRoleless(c, claims)
	}

	forUs := true
	if a.audience == AudienceLog || a.audience == AudienceEnforce {
		forUs = claims.HasAudience(a.clientID)
	}
	if !forUs && a.audience == AudienceEnforce {
		a.logMissingAudience(c.Context(), claims.AuthorizedParty)
		c.Set(fiber.HeaderWWWAuthenticate, `Bearer error="invalid_token"`)
		return apperrors.ErrUnauthorized
	}

	if len(roles) == 0 {
		return apperrors.ErrForbidden
	}

	if !forUs {
		a.logMissingAudience(c.Context(), claims.AuthorizedParty)
	}

	setCaller(c, claims, roles)
	return c.Next()
}

// authenticateRoleless is AuthenticateTeamSender for a token without
// skynotify:access: a person's own, issued for SkyNotify.
func (a *authMiddlewareImpl) authenticateRoleless(c fiber.Ctx, claims oidc.Claims) error {
	if !claims.HasAudience(a.clientID) {
		a.logger.Warn().Ctx(c.Context()).
			Str("event", PersonAudienceMissingEvent).
			Str("azp", nonEmpty(claims.AuthorizedParty)).
			Msg("a Team mail route's token without skynotify:access has an aud that does not name SkyNotify")
		c.Set(fiber.HeaderWWWAuthenticate, `Bearer error="invalid_token"`)
		return apperrors.ErrUnauthorized
	}
	if claims.ClientID != "" {
		return errPersonRequired
	}
	// Whatever other SkyNotify role the token carries (an approver's, say)
	// counts for nothing without skynotify:access: such a caller is a Leader
	// on Team mail's routes, and nothing more.
	setCaller(c, claims, []string{})
	return c.Next()
}

// setCaller keeps who the caller is for the handlers: "user_id", the token
// accepted, "roles", "user_name", and "user_email" only once Keycloak has
// verified it ("user_email_unverified" says there was another). All of it is
// the verified token's claims.
func setCaller(c fiber.Ctx, claims oidc.Claims, roles []string) {
	c.Locals("user_id", claims.Subject)
	c.Locals(acceptedTokenIdentityKey, identityOf(claims))
	c.Locals("roles", roles)
	if name := displayName(claims); name != "" {
		c.Locals("user_name", name)
	}
	if email := strings.TrimSpace(claims.String("email")); email != "" {
		if verified, _ := claims.Bool("email_verified"); verified {
			c.Locals("user_email", email)
		} else {
			c.Locals("user_email_unverified", true)
		}
	}
}

var errPersonRequired = apperrors.New(
	"auth.person_required",
	"Only a person's own token may call this; a service's token (client credentials) has no inbox.",
	fiber.StatusForbidden,
)

// AuthenticatePerson authenticates a person's own routes (/v1/me: the inbox,; ADR 0070). The bearer must be a verified
// token of the realm, as on /v1. Then, whatever V1_TOKEN_AUDIENCE_MODE says,
// the token's aud must name SkyNotify's client — these routes ask for no
// role, so the audience is what keeps a token issued for another service out
// (401) — and it must be a person's: a service account's token (client_id
// set) gets 403 auth.person_required. The sub is kept ("user_id"), and the
// person's own addresses (PersonAddresses); roles are not read.
func (a *authMiddlewareImpl) AuthenticatePerson(c fiber.Ctx) error {
	claims, err := a.personClaims(c)
	if err != nil {
		return err
	}
	c.Locals("user_id", claims.Subject)
	c.Locals(acceptedTokenIdentityKey, identityOf(claims))
	c.Locals(personAddressesKey, ownAddresses(claims))
	return c.Next()
}

// AuthenticatePersonWithRoles authenticates as AuthenticatePerson does and
// keeps the caller as /v1 does (setCaller), so the functions that guard /v1
// read the same caller here. A token without skynotify:access goes on with no
// role at all, whatever else it carries: that is what those roles are worth on
// /v1 and on Team mail's routes (authenticateRoleless).
func (a *authMiddlewareImpl) AuthenticatePersonWithRoles(c fiber.Ctx) error {
	claims, err := a.personClaims(c)
	if err != nil {
		return err
	}
	roles := claims.ClientRoles(a.clientID)
	if !slices.Contains(roles, AccessRole) {
		roles = []string{}
	}
	setCaller(c, claims, roles)
	return c.Next()
}

// personClaims is the check both person authentications share: a verified
// token of the realm, issued for SkyNotify (401), a person's own (403
// auth.person_required).
func (a *authMiddlewareImpl) personClaims(c fiber.Ctx) (oidc.Claims, error) {
	authHeader := c.Get("Authorization")
	if !strings.HasPrefix(authHeader, "Bearer ") || len(authHeader) == len("Bearer ") {
		return oidc.Claims{}, apperrors.ErrUnauthorized
	}
	claims, err := a.verify(c, authHeader[len("Bearer "):])
	if err != nil {
		return oidc.Claims{}, err
	}
	if !claims.HasAudience(a.clientID) {
		a.logger.Warn().Ctx(c.Context()).
			Str("event", PersonAudienceMissingEvent).
			Str("azp", nonEmpty(claims.AuthorizedParty)).
			Msg("a person route's token aud does not name SkyNotify")
		c.Set(fiber.HeaderWWWAuthenticate, `Bearer error="invalid_token"`)
		return oidc.Claims{}, apperrors.ErrUnauthorized
	}
	if claims.ClientID != "" {
		return oidc.Claims{}, errPersonRequired
	}
	return claims, nil
}

const personAddressesKey = "person_addresses"

// PersonAddresses is what AuthenticatePerson found the caller's own
// addresses to be (GET /v1/me/email-delivery): the token's email, only when the token says Keycloak has verified it
// (email_verified true; unsaid is not verified, as on /v1), and the school
// address, school_email. Trimmed, lower-cased as the suppression list keys
// an address, each once. Nil when there is none, or on a route
// AuthenticatePerson did not run for.
func PersonAddresses(c fiber.Ctx) []string {
	addresses, _ := c.Locals(personAddressesKey).([]string)
	return addresses
}

func ownAddresses(claims oidc.Claims) []string {
	var addresses []string
	add := func(address string) {
		address = strings.ToLower(strings.TrimSpace(address))
		if address != "" && !slices.Contains(addresses, address) {
			addresses = append(addresses, address)
		}
	}
	if verified, _ := claims.Bool("email_verified"); verified {
		add(claims.String("email"))
	}
	add(claims.String("school_email"))
	return addresses
}

// PersonAudienceMissingEvent is the event of the line AuthenticatePerson
// writes for a token whose aud lacks SkyNotify: the caller's client (azp) and
// nothing else, as AudienceMissingEvent.
const PersonAudienceMissingEvent = "person_token_audience_missing"

func nonEmpty(azp string) string {
	if azp == "" {
		return "none"
	}
	return azp
}

// logMissingAudience writes the line a wizard counts per client: azp and the
// mode, nothing else (AudienceMissingEvent).
func (a *authMiddlewareImpl) logMissingAudience(ctx context.Context, azp string) {
	if azp == "" {
		azp = "none"
	}
	a.logger.Warn().Ctx(ctx).
		Str("event", AudienceMissingEvent).
		Str("azp", azp).
		Str("mode", string(a.audience)).
		Msg("v1 token aud does not name SkyNotify")
}

// displayName is what the caller is called: a person's token carries their
// name, a service account's only its username. Handlers read it as the
// "user_name" local beside "user_id", and the address the token carries as
// "user_email" — only once Keycloak has verified it; an unverified one is
// left out, and "user_email_unverified" says there was one.
func displayName(claims oidc.Claims) string {
	if name := claims.FullName(); name != "" {
		return name
	}
	return strings.TrimSpace(claims.String("preferred_username"))
}

// HoldsAny says roles hold any one of anyOf: the test RequireAnyPermission
// guards a route with, and GET /v1/me/access answers with.
func HoldsAny(roles []string, anyOf ...string) bool {
	return slices.ContainsFunc(anyOf, func(role string) bool { return slices.Contains(roles, role) })
}

func (a *authMiddlewareImpl) RequireAnyPermission(permissions ...string) func(c fiber.Ctx) error {
	return func(c fiber.Ctx) error {
		roles, ok := c.Locals("roles").([]string)

		if !ok {
			a.logger.Debug().Ctx(c.Context()).Msg("no roles found in context")
			return apperrors.ErrForbidden
		}

		if !HoldsAny(roles, permissions...) {
			return apperrors.ErrForbidden
		}
		return c.Next()
	}
}

// IssuerMismatchEvent is the event of the error line written when the
// realm's discovery document names another issuer than KEYCLOAK_REALM_URL:
// every token would be refused, and the task is kept not ready.
const IssuerMismatchEvent = "v1_token_issuer_mismatch"

// IssuerUncheckedEvent is the event of the line written while the realm's
// discovery document cannot be read (the check is asked again, from a second
// up to a minute apart); the task stays ready meanwhile.
const IssuerUncheckedEvent = "v1_token_issuer_unchecked"

// StartIssuerCheck compares realmURL with the issuer the realm's discovery
// document names (OpenID Connect Discovery 1.0 §4.3), in the background until
// the realm answers or ctx ends, and returns readiness's gate: nil until a
// mismatch, the mismatch after (health.Options.Gate). A realm that is down at
// start blocks nothing.
func StartIssuerCheck(ctx context.Context, realmURL string) func() error {
	check := oidc.NewIssuerCheck(oidc.Config{Issuer: strings.TrimRight(realmURL, "/")})
	logger := log.Logger.With().Str("component", "auth").Logger()
	go check.Run(ctx, func(err error) {
		if errors.Is(err, oidc.ErrIssuerMismatch) {
			logger.Error().Err(err).Str("event", IssuerMismatchEvent).
				Msg("KEYCLOAK_REALM_URL is not the realm's issuer: every token would be refused; the task is not ready")
			return
		}
		logger.Warn().Err(err).Str("event", IssuerUncheckedEvent).Msg("the realm's discovery document could not be read; asked again")
	})
	return check.Err
}
