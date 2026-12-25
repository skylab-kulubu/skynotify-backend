package mailer

import (
	"cmp"
	"context"
	"fmt"
	"slices"

	"github.com/google/uuid"
	"github.com/rs/zerolog"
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
// row itself, put back before it went, goes again. An address that gets no
// mail (suppressed, left the stream, turned off) never comes here, so it
// holds no other address back.
//
// The first turn to let one of the rows go decides. Of one turn's rows it is
// the address the account's consent mails, then one that goes without that
// consent, then the first in order.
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
	type personOfSend struct{ task, person uuid.UUID }
	mailedBy := make(map[personOfSend]uuid.UUID, len(persons))
	for _, row := range found {
		mailedBy[personOfSend{row.TaskID, row.PersonSub}] = row.ID
	}
	held := map[uuid.UUID]string{}
	var ids, whose []uuid.UUID
	for _, row := range persons {
		person := personOfSend{row.task, row.person}
		if by, ok := mailedBy[person]; ok && by != row.id {
			held[row.id] = samePersonError
			continue
		}
		mailedBy[person] = row.id
		ids, whose = append(ids, row.id), append(whose, row.person)
	}
	if err := m.writeHeld(ctx, q, logger, held); err != nil {
		return nil, err
	}
	if len(ids) > 0 {
		if _, err := q.SetClaimedRowsPerson(ctx, database.SetClaimedRowsPersonParams{Ids: ids, People: whose, ClaimedBy: m.claimant}); err != nil {
			return nil, fmt.Errorf("write whom the sends mail: %w", err)
		}
	}
	return slices.DeleteFunc(rows, func(row database.MailQueue) bool { return held[row.ID] != "" }), nil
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
