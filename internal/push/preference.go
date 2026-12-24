package push

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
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
// one it does not know is not in the answer (consent.Client).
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
// phone's channels are the same three groups.
func preferenceCategory(typ string) string {
	return strings.Replace(eventChannel(typ), "event_", "event:", 1)
}

// checkPreference refuses the delivery of a person who turned the type's push
// off after it was written. Asking about one person asks about the others
// whose deliveries of the type wait too: a queue left behind by an outage or
// a pause takes one question a minute per thousand people, not one each.
func (w *worker) checkPreference(ctx context.Context, d preparedDelivery, now time.Time) error {
	if d.Fresh {
		return nil
	}
	category := preferenceCategory(d.Input.Type)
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
