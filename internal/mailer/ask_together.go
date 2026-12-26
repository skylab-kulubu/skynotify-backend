package mailer

import (
	"time"

	"github.com/skylab-kulubu/skynotify-backend/internal/consent"
)

// The two checks of a bulk row (consent_gate.go, preference_gate.go) ask core
// about a send's rows together. A row whose answer is not known goes to the back
// of the queue, and an answer lasts a minute: asked about the few rows a turn
// takes, a send whose round of the queue outlasts that minute would find every
// answer too old when its row came back, and never end. So a round asks, with
// the rows that wait, about the next rows of the lane core said nothing of
// lately, whatever their send, in the categories asked about, until the question
// is full (consent.ResolveBatch); the rows after those are asked about when
// their turn comes. How old an answer may be does not change: rows not sent
// within its minute are asked about again, together.

// nextRowsRead bounds the next rows a round reads. The rows of a send are due at
// one instant, so which of them the lane takes next is not known: the round
// reads past those it has asked about already.
const nextRowsRead = 10 * consent.ResolveBatch

// roomToAsk is how many more recipients the question about named holds, of most
// (askSize). After a failure the named past most are left out too: they are
// named again when their rows are taken. The closed addresses are the last to
// go: while it is not known whose one of them is, no row of its stream goes.
func roomToAsk[V any](named map[string]V, closed func(recipient string) bool, most int) int {
	if most >= consent.ResolveBatch {
		return (consent.ResolveBatch - len(named)%consent.ResolveBatch) % consent.ResolveBatch
	}
	for _, closedToo := range []bool{false, true} {
		for recipient := range named {
			if len(named) <= most {
				break
			}
			if closedToo || !closed(recipient) {
				delete(named, recipient)
			}
		}
	}
	return most - len(named)
}

// ceilingRounds is how many rounds a question stays at the size core last
// answered after a larger one failed: each failure keeps core unasked for the
// breaker's time and puts the rows taken meanwhile back for a minute.
const ceilingRounds = 5

// leastAsked is the smallest question: a few turns' rows. The answers to fewer
// grow old before their rows come back from the end of the queue, so nobody
// would be mailed on them.
const leastAsked = 10

// askSize is how many recipients a category's question holds: core failing to
// answer so many is asked about fewer, and about more again as it answers.
type askSize struct {
	most int
	// answered is the last size core answered, zero while it is not known or
	// failed since; ceiling is for how many rounds more it is not passed.
	answered, ceiling int
}

// after is the size after a round of s ended with err.
func (s askSize) after(err error) askSize {
	switch {
	case err != nil && s.answered > 0 && s.answered < s.most:
		return askSize{most: s.answered, answered: s.answered, ceiling: ceilingRounds}
	case err != nil:
		return askSize{most: max(leastAsked, s.most/4)}
	case s.ceiling > 0:
		return askSize{most: s.most, answered: s.most, ceiling: s.ceiling - 1}
	}
	return askSize{most: min(consent.ResolveBatch, 4*s.most+4), answered: s.most}
}

// failureGap is how long after its last failure core is no longer known to have
// failed all along: nothing was asked meanwhile (a paused send), as a row that
// waits for core is taken again within 15 minutes (consentBackoff).
const failureGap = 30 * time.Minute

// failingSince is when core's failures began, after a round that ended with err
// at now: zero while core answers. before is when they began until then, and
// openUntil the breaker's end after the last.
func failingSince(before, openUntil time.Time, err error, now time.Time) time.Time {
	switch {
	case err == nil:
		return time.Time{}
	case before.IsZero(), now.Sub(openUntil) > failureGap:
		return now
	}
	return before
}
