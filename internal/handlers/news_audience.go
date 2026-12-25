package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/gofiber/fiber/v3"
	"github.com/rs/zerolog/log"
	"github.com/skylab-kulubu/skynotify-backend/internal/apperrors"
	"github.com/skylab-kulubu/skynotify-backend/internal/news"
	"github.com/skylab-kulubu/skynotify-backend/internal/requests"
)

var (
	errNewsYear = apperrors.New("news_send.year_invalid",
		"audience year_members needs season_id to be sent: counts.year.season_id of POST /news_sends/count. The other audiences name none.", fiber.StatusBadRequest)
	errNewsYearNotSet = apperrors.New("news_send.year_not_set",
		"There is no membership year now, so it has no members to send to. Nothing was queued.", fiber.StatusConflict)
	errNewsYearChanged = apperrors.New("news_send.year_changed",
		"The membership year the send names is not the current one any more. Nothing was queued; count again and send to the current year's members.", fiber.StatusConflict)
)

// NewsSendYear is the membership year of an audience year_members.
type NewsSendYear struct {
	// What season_id takes to send to this year's members.
	SeasonID string `json:"season_id" format:"uuid"`
	// The year's name.
	Label string `json:"label" example:"2026–2027"`
}

// newsAudience is the audience a request names, checked, as core is asked;
// the record's kind and visibility are the caller's to add. A send says which
// year's members it goes to: the one its sender counted, never the one that
// is current when it goes.
func newsAudience(asked requests.NewsSendAudience, sending bool) (news.AudienceRequest, error) {
	audience := news.AudienceRequest{Type: asked.Type, Teams: asked.Teams}
	if (asked.Type == news.AudienceTypeTeams) != (len(asked.Teams) > 0) {
		return audience, errNewsTeams
	}
	ofYear := asked.Type == news.AudienceTypeYearMembers
	if asked.SeasonID != nil {
		audience.SeasonID = asked.SeasonID.String()
	}
	if named := asked.SeasonID != nil; (named && !ofYear) || (ofYear && sending && !named) {
		return audience, errNewsYear
	}
	return audience, nil
}

// newsAudienceError is the answer to core not saying who a record goes to.
// Nothing is sent then: a year that is over or not set, or a core that does
// not know year_members, never falls back to another audience.
func newsAudienceError(ctx context.Context, err error) error {
	switch {
	case errors.Is(err, news.ErrTeamUnknown):
		return errNewsTeamUnknown
	case errors.Is(err, news.ErrVisibilityNotEnabled):
		return errNewsPrivate
	case errors.Is(err, news.ErrYearNotSet):
		return errNewsYearNotSet
	case errors.Is(err, news.ErrYearChanged):
		return errNewsYearChanged
	}
	log.Error().Ctx(ctx).Err(err).Msg("news send: core did not answer the audience")
	return errNewsAudienceUnavailable
}

// newsAudienceName is a News send's audience as every list, page, report and
// notice names it: key is its source_audience, and sourceCounts name the year of
// a year's members. A team is named by its code, the last part of its Group path.
// The send list's search says the same names in SQL (ListMailTaskSends).
func newsAudienceName(key string, sourceCounts []byte) string {
	audience, _ := news.ParseAudienceKey(key)
	switch audience.Type {
	case news.AudienceTypeMembers:
		return "Kayıtlı herkes"
	case news.AudienceTypeYearMembers:
		if year := yearOf(sourceCounts); year != nil && year.Label != "" {
			return year.Label + " yılı üyeleri"
		}
		return "Yılın üyeleri"
	case news.AudienceTypeTeams:
		names := make([]string, len(audience.Teams))
		for i, team := range audience.Teams {
			names[i] = team[strings.LastIndex(team, "/")+1:]
		}
		return strings.Join(names, ", ")
	}
	return "Haber alıcıları" // no audience key: nothing writes one
}

// yearOf is the year a send's source_counts keep; nil for any other audience.
func yearOf(sourceCounts []byte) *NewsSendYear {
	var counts struct {
		Year *NewsSendYear `json:"year"`
	}
	if len(sourceCounts) == 0 || json.Unmarshal(sourceCounts, &counts) != nil {
		return nil
	}
	return counts.Year
}
