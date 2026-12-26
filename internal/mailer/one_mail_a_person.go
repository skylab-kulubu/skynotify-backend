package mailer

import (
	"cmp"
	"context"
	"fmt"
	"slices"

	"github.com/google/uuid"
	"github.com/rs/zerolog"
	"github.com/skylab-kulubu/skynotify-backend/internal/consent"
	"github.com/skylab-kulubu/skynotify-backend/internal/database"
)

// samePersonError: the send mails the person at another of their addresses.
const samePersonError = suppressedErrorPrefix + "same_person"

// oneMailAPerson lets one row a person of a send go (in q's transaction, after
// every other check): persons are the respondents' rows whose account core
// names, whatever let them go (a team, the year's fee, a consent). It writes
// the person on the row that goes (mail_queue.person_sub), and the person's
// other rows of the send failed, samePersonError.
//
// The row is what remembers: a send that was stopped, or whose rows another
// process takes, mails the person at no second address, also when core has the
// first one as nobody's by then, and also when that mail failed for good. The
// row itself, put back before it went, goes again. A suppressed address
// never comes here, so it holds no other address back; who left the stream at
// one of theirs is held at all of them before this (settlePersons).
//
// The first turn to let one of the rows go decides. Of one turn's rows it is
// the address the account's consent mails, then one that goes without that
// consent, then the first in order. While the send still has a row for the
// address the account's consent mails, one that goes by that consent alone
// waits for it: it says same_person only once the other is the one that goes.
func (m *mailerImpl) oneMailAPerson(ctx context.Context, q *database.Queries, logger *zerolog.Logger, rows []database.MailQueue, persons []gatedRow) ([]database.MailQueue, error) {
	taken := make(map[uuid.UUID]bool, len(rows))
	for _, row := range rows {
		taken[row.ID] = true
	}
	persons = slices.DeleteFunc(slices.Clone(persons), func(row gatedRow) bool { return !taken[row.id] })
	if len(persons) == 0 {
		return rows, nil
	}
	slices.SortFunc(persons, func(a, b gatedRow) int {
		return cmp.Or(cmp.Compare(personRank(a), personRank(b)), cmp.Compare(a.address, b.address))
	})
	tasks, people := make([]uuid.UUID, len(persons)), make([]uuid.UUID, len(persons))
	for i, row := range persons {
		tasks[i], people[i] = row.task, row.person
	}
	found, err := q.GetSendPeople(ctx, database.GetSendPeopleParams{TaskIds: tasks, People: people})
	if err != nil {
		return nil, fmt.Errorf("read whom the sends mailed already: %w", err)
	}
	mailedBy := make(map[personOfSend]uuid.UUID, len(persons))
	for _, row := range found {
		mailedBy[personOfSend{row.TaskID, row.PersonSub}] = row.ID
	}
	consented, err := m.consentedRows(ctx, q, persons)
	if err != nil {
		return nil, err
	}
	held := map[uuid.UUID]string{}
	var waiting []gatedRow
	var ids, whose []uuid.UUID
	for _, row := range persons {
		person := personOfSend{row.task, row.person}
		if by, ok := mailedBy[person]; ok && by != row.id {
			held[row.id] = samePersonError
			continue
		}
		if row.granted && row.address != row.consented {
			if mailed, ok := consented[sendAddress{row.task, row.consented}]; mailed {
				held[row.id] = samePersonError
				continue
			} else if ok {
				waiting = append(waiting, row)
				continue
			}
		}
		mailedBy[person] = row.id
		ids, whose = append(ids, row.id), append(whose, row.person)
	}
	if err := m.writeHeld(ctx, q, logger, held); err != nil {
		return nil, err
	}
	if err := m.deferWaiting(ctx, q, logger, waiting, waitingRule{now: m.consentCache.now(), open: true,
		waitingMessage: "Respondents' rows wait for the person's row at the address their consent mails: put back, nothing tried"}); err != nil {
		return nil, err
	}
	if len(ids) > 0 {
		if _, err := q.SetClaimedRowsPerson(ctx, database.SetClaimedRowsPersonParams{Ids: ids, People: whose, ClaimedBy: m.claimant}); err != nil {
			return nil, fmt.Errorf("write whom the sends mail: %w", err)
		}
	}
	for _, row := range waiting {
		taken[row.id] = false
	}
	return slices.DeleteFunc(rows, func(row database.MailQueue) bool { return held[row.ID] != "" || !taken[row.ID] }), nil
}

// personOfSend is a person (core's account) in one send.
type personOfSend struct{ task, person uuid.UUID }

// sendAddress is an address (normalized) in one send.
type sendAddress struct {
	task    uuid.UUID
	address string
}

// consentedRows says of the addresses the persons' accounts' consents mail
// which the sends have a row for that went or may still go, and whether it is
// the one that went.
func (m *mailerImpl) consentedRows(ctx context.Context, q *database.Queries, persons []gatedRow) (map[sendAddress]bool, error) {
	var tasks []uuid.UUID
	var addresses []string
	for _, row := range persons {
		if row.granted && row.address != row.consented {
			tasks, addresses = append(tasks, row.task), append(addresses, row.consented)
		}
	}
	if len(tasks) == 0 {
		return nil, nil
	}
	found, err := q.GetSendAddresses(ctx, database.GetSendAddressesParams{TaskIds: tasks, Addresses: addresses})
	if err != nil {
		return nil, fmt.Errorf("read which consents' addresses the sends mail: %w", err)
	}
	mailed := make(map[sendAddress]bool, len(found))
	for _, row := range found {
		at := sendAddress{row.TaskID, consent.NormalizeAddress(row.RecipientEmail)}
		mailed[at] = mailed[at] || row.Mailed
	}
	return mailed, nil
}

func personRank(row gatedRow) int {
	switch {
	case row.address == row.consented:
		return 0
	case !row.granted:
		return 1
	}
	return 2
}
