package mailer

import "github.com/skylab-kulubu/skynotify-backend/internal/consent"

// The two checks of a bulk row (consent_gate.go, preference_gate.go) ask core
// about a send's rows together. A row whose answer is not known goes to the back
// of the queue, and an answer lasts a minute: asked about the few rows a turn
// takes, a send whose round of the queue outlasts that minute would find every
// answer too old when its row came back, and never end. So a round asks, with
// the rows that wait, about the rows the lane takes next, whatever their send,
// in the categories asked about, until the question is full
// (consent.ResolveBatch): the rows after those are asked about when their turn
// comes, so however many wait, a round reads no more. How old an answer may be
// does not change: rows not sent within its minute are asked about again,
// together.

// roomToAsk is how many more recipients fit in the last question about named.
func roomToAsk(named int) int {
	return (consent.ResolveBatch - named%consent.ResolveBatch) % consent.ResolveBatch
}

// nextRows is how many of the next rows a round reads after one that read rows
// ended with err: core failing to answer so many is asked about fewer, down to
// the waiting rows alone, and about more again as it answers.
func nextRows(rows int, err error) int {
	if err != nil {
		return rows / 4
	}
	return min(consent.ResolveBatch, 4*rows+4)
}
