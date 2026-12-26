package mailer

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/rs/zerolog"
	"github.com/skylab-kulubu/skynotify-backend/internal/database"
	"github.com/skylab-kulubu/skynotify-backend/internal/unsubscribe"
)

// The unsubscribe record applied (ADR 0072; README, "Tek tık çıkış ucu"). An address that left the
// duyuru stream through SkyNotify's link is in mail_unsubscribes. Only mail of
// that stream stops: a send whose sender lane is duyuru (LaneOf: its purpose
// while SKYNOTIFY_MAIL_PURPOSE is on, else its queue priority). Account mail and the bilgi lane's (Forms
// confirmations, notices) are sent as before, and the bounce list applies to
// every stream as ever: an address in both is held by both.
//
// The record is read twice: when a send is queued, where such a recipient
// is written failed with unsubscribedError and never reaches the relay or
// the send budget; and when the dispatcher takes the duyuru rows, so an
// address that left after its mail was queued gets none of it either. It is
// applied whatever SKYNOTIFY_UNSUBSCRIBE_LINK says: turning the link off never
// mails an address that left.

// unsubscribedError is the error of a recipient skipped for the record.
// mail_task_status() counts it skipped, not failed, by suppressedErrorPrefix
// (20261021090100): it never makes a send read failed.
const unsubscribedError = suppressedErrorPrefix + "unsubscribed"

// streamLeft is when the duyuru stream was left (unsubscribesOf): at an address,
// and by a person at any of theirs, whichever address of theirs is mailed, or
// none. Nil says nothing of a send that is not in the stream.
type streamLeft struct {
	addresses map[string]time.Time
	people    *PreferenceVerdicts
}

// at is when the row's address or its person last left the stream; zero when
// neither did.
func (l *streamLeft) at(row commonMailRow) time.Time {
	at := l.addresses[suppressionAddress(row.RecipientEmail)]
	if person := l.people.closedAt(row.RecipientSub, row.RecipientEmail); person.After(at) {
		return person
	}
	return at
}

// unsubscribed says whether the row's address or person is out of the duyuru
// stream. They are not once the person turned the send's category on themselves
// after that (unsubscribe.Closed), for that category alone.
func (row commonMailRow) unsubscribed(left *streamLeft) bool {
	if left == nil {
		return false
	}
	at := left.at(row)
	return !at.IsZero() && unsubscribe.Closed(at, row.TurnedOnAt)
}

// turnedOnAt is when the person of r's row, whose account is sub, last turned
// the send's category on themselves: as core answered about the recipient before
// the transaction, or as its audience gave it for a News send. Zero without an
// account.
func (q *queue) turnedOnAt(sub *uuid.UUID, r RecipientInfo) time.Time {
	if result, _ := q.verdicts.of(sub, r.Email); !result.TurnedOnAt.IsZero() {
		return result.TurnedOnAt
	}
	if r.Sub == nil {
		return time.Time{}
	}
	return r.TurnedOnAt
}

// unsubscribesOf reads the unsubscribed among rows' recipients, and when they
// left, when their send is in the duyuru stream: nil for any other send. An islem send is
// never looked up, nor one without a purpose in the system lane (a login
// code waits for no lookup); a duyuru send always is, whatever its lane.
func (q *queue) unsubscribesOf(ctx context.Context, rows []commonMailRow) (*streamLeft, error) {
	purpose := q.lanes.purposeOf(rows[0].Purpose)
	switch {
	case purpose != nil && *purpose == PurposeIslem:
		return nil, nil
	case purpose == nil && q.priority > PriorityBulk:
		return nil, nil
	}
	addresses := make([]string, 0, len(rows))
	for _, row := range rows {
		addresses = append(addresses, suppressionAddress(row.RecipientEmail))
	}
	found, err := q.q.GetUnsubscribedAddresses(ctx, database.GetUnsubscribedAddressesParams{
		Stream: unsubscribe.StreamDuyuru, Addresses: addresses,
	})
	if err != nil {
		return nil, fmt.Errorf("read the unsubscribe record: %w", err)
	}
	left := &streamLeft{addresses: make(map[string]time.Time, len(found)), people: q.verdicts}
	for _, f := range found {
		left.addresses[f.Address] = f.CreatedAt
	}
	if !slices.ContainsFunc(rows, func(row commonMailRow) bool { return !left.at(row).IsZero() }) {
		return nil, nil
	}
	template, err := q.q.GetMailTaskTemplateKey(ctx, rows[0].TaskID)
	if err != nil {
		return nil, fmt.Errorf("read the send's template: %w", err)
	}
	if LaneOf(purpose, template.Key, template.System, q.priority) != LaneDuyuru {
		return nil, nil
	}
	return left, nil
}

// skipUnsubscribed writes failed, with unsubscribedError and nothing tried,
// the bulk rows this process just took (in q's transaction) whose address
// left the duyuru stream since they were queued, and returns the others:
// only those are sent and counted in the send budget.
func (m *mailerImpl) skipUnsubscribed(ctx context.Context, q *database.Queries, logger *zerolog.Logger, rows []database.MailQueue) ([]database.MailQueue, error) {
	if len(rows) == 0 {
		return rows, nil
	}
	ids := make([]uuid.UUID, 0, len(rows))
	priority := map[uuid.UUID]Priority{}
	for _, row := range rows {
		ids = append(ids, row.ID)
		priority[row.ID] = Priority(row.Priority)
	}
	found, err := q.GetUnsubscribedClaimedRows(ctx, database.GetUnsubscribedClaimedRowsParams{Ids: ids, ClaimedBy: m.claimant})
	if err != nil {
		return nil, fmt.Errorf("read the unsubscribe record: %w", err)
	}
	skip := map[uuid.UUID]bool{}
	var skipIDs []uuid.UUID
	for _, row := range found {
		// A test mail is held whatever its stream (test_mail.go).
		if row.TestSend || LaneOf(m.lanes.purposeOf(row.Purpose), row.Key, row.System, priority[row.ID]) == LaneDuyuru {
			skip[row.ID] = true
			skipIDs = append(skipIDs, row.ID)
		}
	}
	if len(skipIDs) == 0 {
		return rows, nil
	}
	if _, err := q.SkipUnsubscribedClaimedRows(ctx, database.SkipUnsubscribedClaimedRowsParams{
		Ids: skipIDs, ClaimedBy: m.claimant, Error: unsubscribedError, FailureClass: FailurePreference,
	}); err != nil {
		return nil, fmt.Errorf("skip the unsubscribed: %w", err)
	}
	logger.Warn().Int("count", len(skipIDs)).
		Msg("Recipients left the duyuru stream after their mail was queued: written failed, never sent")
	kept := make([]database.MailQueue, 0, len(rows)-len(skipIDs))
	for _, row := range rows {
		if !skip[row.ID] {
			kept = append(kept, row)
		}
	}
	return kept, nil
}
