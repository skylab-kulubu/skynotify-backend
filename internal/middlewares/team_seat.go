package middlewares

import (
	"context"
	"slices"

	"github.com/gofiber/fiber/v3"
	"github.com/rs/zerolog/log"
	"github.com/skylab-kulubu/skynotify-backend/internal/apperrors"
	"github.com/skylab-kulubu/skynotify-backend/internal/teams"
)

// TeamLeaders says which Teams a person leads (teams.Core.Led: what core said
// up to a minute ago).
type TeamLeaders interface {
	Led(ctx context.Context, sub string) ([]teams.Team, error)
}

const teamSeatKey = "skynotify.team_seat"

// Entry is how a caller gets into SkyNotify.
type Entry string

const (
	// EntryRoles: with skynotify:access, by their roles.
	EntryRoles Entry = "roles"
	// EntryTeamSeat: without it, as a Leader core named: Team mail only.
	EntryTeamSeat Entry = "team_seat"
	// EntryNone: neither.
	EntryNone Entry = "none"
)

// EntryOf says how the caller gets in, and for a Team mail seat which Teams
// they lead; TeamSeat is then true for what runs after it. Core is asked only
// about a caller without skynotify:access; when it does not answer, that is
// teams.ErrLeadershipUnavailable (503 with Retry-After), never EntryNone.
// Without leaders (Team mail off) there is no seat. It is what
// RequireAccessOrTeamLeader guards Team mail's routes with and what GET
// /v1/me/access answers.
func EntryOf(c fiber.Ctx, leaders TeamLeaders) (Entry, []teams.Team, error) {
	roles, _ := c.Locals("roles").([]string)
	if slices.Contains(roles, AccessRole) {
		return EntryRoles, nil, nil
	}
	sub, _ := c.Locals("user_id").(string)
	if leaders == nil || sub == "" {
		return EntryNone, nil, nil
	}
	led, err := leaders.Led(c.Context(), sub)
	if err != nil {
		log.Warn().Ctx(c.Context()).Err(err).Str("event", "team_mail_leadership_unavailable").Msg("Team mail: core did not say which Teams the caller leads")
		c.Set(fiber.HeaderCacheControl, "no-store")
		return "", nil, teams.ErrLeadershipUnavailable
	}
	if len(led) == 0 {
		return EntryNone, nil, nil
	}
	c.Locals(teamSeatKey, true)
	return EntryTeamSeat, led, nil
}

// RequireAccessOrTeamLeader is the seat of Team mail's routes (ADR-0067): a caller with skynotify:access goes on as on /v1;
// one without it goes on only when core says they lead at least one Team,
// and then TeamSeat is true for the handler, which keeps them to Team mail.
// Core not answering refuses only these callers, 503
// team_mail.leadership_unavailable with Retry-After; anyone with
// skynotify:access never waits for core here. It follows
// AuthenticateTeamSender and the account access gate.
func RequireAccessOrTeamLeader(leaders TeamLeaders) fiber.Handler {
	return func(c fiber.Ctx) error {
		entry, _, err := EntryOf(c, leaders)
		if err != nil {
			return err
		}
		if entry == EntryNone {
			return apperrors.ErrForbidden
		}
		return c.Next()
	}
}

// TeamSeat says the caller reached a Team mail route without skynotify:access,
// as a Leader core named: they may do Team mail and nothing else.
func TeamSeat(c fiber.Ctx) bool {
	seat, _ := c.Locals(teamSeatKey).(bool)
	return seat
}
