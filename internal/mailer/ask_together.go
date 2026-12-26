package mailer

import "github.com/skylab-kulubu/skynotify-backend/internal/consent"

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
// (mostToAsk). After a failure the named past most are left out too: they are
// named again when their rows are taken.
func roomToAsk[V any](named map[string]V, most int) int {
	if most >= consent.ResolveBatch {
		return (consent.ResolveBatch - len(named)%consent.ResolveBatch) % consent.ResolveBatch
	}
	for key := range named {
		if len(named) <= most {
			break
		}
		delete(named, key)
	}
	return most - len(named)
}

// mostToAsk is how many recipients a category's question holds after a round
// of most ended with err: core failing to answer so many is asked about fewer,
// and about more again as it answers.
func mostToAsk(most int, err error) int {
	if err != nil {
		return max(1, most/4)
	}
	return min(consent.ResolveBatch, 4*most+4)
}
