package push

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/skynotify-backend/internal/consent"
)

const (
	// preferenceTTL is how old core's word on a person's preference may be
	// when their delivery goes, as for the bulk mail. What the notification
	// itself said (allowed_channels) counts from when the delivery was
	// written (PreparePushDelivery's fresh).
	preferenceTTL = time.Minute
	// preferenceTimeout bounds one question to core.
	preferenceTimeout = 3 * time.Second
	// preferenceBatch is the most people core is asked about in one call.
	preferenceBatch = 1000
)

// PreferenceReader says which of people let a push of category reach them now;
// one it does not know is not in the answer (consent.Client). The error of a
// core that does not take the push channel wraps consent.ErrPushRefused; of
// one that says it has no such category, consent.ErrPushCategoryRefused.
type PreferenceReader interface {
	PushAllowed(ctx context.Context, category string, people []uuid.UUID) (map[uuid.UUID]bool, error)
}

type preferenceKey struct {
	category string
	person   uuid.UUID
}

type preference struct {
	allowed bool
	at      time.Time
}

// preferenceCategory is core's preference category of a type's pushes. The
// phone's channels are the same groups, but a task's switch is its team's own:
// the team is the one the item's link opens (.../my-teams/{id}/tasks/{id}).
// Empty when the link names none: the push cannot be asked about.
func preferenceCategory(typ, link string) string {
	channel := eventChannel(typ)
	if channel == teamTasks {
		_, rest, _ := strings.Cut(link, "/my-teams/")
		team, _, ok := strings.Cut(rest, "/tasks/")
		if !ok || !validMessageID(team) {
			return ""
		}
		return "team:" + team + ":calisma"
	}
	return strings.Replace(channel, "_", ":", 1)
}

// optionalCategory is a category core has only while its phone preferences
// are on.
func optionalCategory(category string) bool { return !strings.HasPrefix(category, "event:") }

// checkPreference refuses the delivery of a person who turned the type's push
// off after it was written. Asking about one person asks about the others
// whose deliveries of the type wait too: a queue left behind by an outage or
// a pause takes one question a minute per thousand people, not one each.
func (w *worker) checkPreference(ctx context.Context, d preparedDelivery, now time.Time) error {
	if d.Fresh {
		return nil
	}
	category := preferenceCategory(d.Input.Type, d.Input.Link)
	if category == "" {
		return errFCMInput
	}
	if at, refused := w.refused[category]; refused && now.Sub(at) < preferenceTTL {
		return errCategoryRefused
	}
	key := preferenceKey{category, d.UserID}
	known, ok := w.allowed[key]
	if !ok || now.Sub(known.at) >= preferenceTTL {
		people, err := w.store.Waiting(ctx, w.mode, d.Input.Type, preferenceBatch-1)
		if err != nil {
			return errDeliveryStore
		}
		// This delivery is leased, but still pending: it may be listed too.
		if !slices.Contains(people, d.UserID) {
			people = append(people, d.UserID)
		}
		ask, cancel := context.WithTimeout(ctx, preferenceTimeout)
		defer cancel()
		answers, err := w.preferences.PushAllowed(ask, category, people)
		if errors.Is(err, consent.ErrPushRefused) {
			if !optionalCategory(category) {
				return errChannelRefused
			}
			if !errors.Is(err, consent.ErrPushCategoryRefused) {
				return errPreferenceUnavailable
			}
			w.rememberRefusal(category, now)
			return errCategoryRefused
		}
		if err != nil || ask.Err() != nil {
			return errPreferenceUnavailable
		}
		w.remember(category, answers, now)
		if known, ok = w.allowed[key]; !ok {
			// Keycloak has the account (checkRecipient), core not yet.
			return errPreferenceUnavailable
		}
	}
	if !known.allowed {
		return errOptedOut
	}
	return nil
}

// probePreferences asks core, once a minute until it answers, whether it takes
// the push channel. A delivery less than a minute old is not asked about, so a
// check with SKYNOTIFY_PUSH=validate would not show a core that refuses it.
func (w *worker) probePreferences(ctx context.Context) {
	now := w.clock()
	if w.probed || now.Before(w.nextProbe) {
		return
	}
	w.nextProbe = now.Add(time.Minute)
	ask, cancel := context.WithTimeout(ctx, preferenceTimeout)
	defer cancel()
	// An account nobody has: core answers that it does not know it.
	_, err := w.preferences.PushAllowed(ask, "event:updates", []uuid.UUID{uuid.New()})
	switch {
	case ctx.Err() != nil:
	case errors.Is(err, consent.ErrPushRefused):
		w.channelRefused(now)
	case err != nil:
		w.warn(&w.nextCoreWarning, now, "push_core_unavailable",
			"core did not answer a push preference check. It is asked again in a minute.")
	default:
		w.probed = true
		w.log().Info().Str("event", "push_core_ready").Msg("core answers push preferences.")
	}
}

// channelRefused reports a core too old for the push channel. Deliveries older
// than a minute wait for it, until they expire.
func (w *worker) channelRefused(now time.Time) {
	w.metrics.recordCause("core_channel_refused")
	w.warn(&w.nextChannelWarning, now, "push_core_channel_refused",
		"core does not know the push channel, so deliveries older than a minute wait. Release core's push preferences.")
}

// rememberRefusal keeps core's word that it has no such category as long as an
// answer, so the deliveries waiting for it do not each ask.
func (w *worker) rememberRefusal(category string, now time.Time) {
	if w.refused == nil {
		w.refused = map[string]time.Time{}
	}
	for other, at := range w.refused {
		if now.Sub(at) >= preferenceTTL {
			delete(w.refused, other)
		}
	}
	w.refused[category] = now
}

// remember keeps core's answers and forgets those too old to use.
func (w *worker) remember(category string, answers map[uuid.UUID]bool, now time.Time) {
	if w.allowed == nil {
		w.allowed = map[preferenceKey]preference{}
	}
	for key, known := range w.allowed {
		if now.Sub(known.at) >= preferenceTTL {
			delete(w.allowed, key)
		}
	}
	for person, allowed := range answers {
		w.allowed[preferenceKey{category, person}] = preference{allowed, now}
	}
}
