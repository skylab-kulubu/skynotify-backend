package mailer

import (
	"context"
	"fmt"

	"github.com/google/uuid"
)

// withoutErased leaves out the recipients whose accounts core is erasing
// (account_blocks, reason erasure): not a queued row, not a failed one, so
// neither their name nor their address is written again. Keycloak keeps a
// disabled person in their Groups until the erasure's last step, which can
// wait days for another service, and SkyNotify's receipt stops a second
// erasure: a row written after it would stay.
//
// Only a recipient whose account the send knows can be told. A send that keeps
// no record of its recipient (erase_after_send) is left whole: core's mail
// that the deletion was received or done must reach the person.
func (q *queue) withoutErased(ctx context.Context, rows []commonMailRow) ([]commonMailRow, error) {
	var subs []uuid.UUID
	for _, row := range rows {
		if row.RecipientSub != nil && !row.EraseAfterSend {
			subs = append(subs, *row.RecipientSub)
		}
	}
	if len(subs) == 0 {
		return rows, nil
	}
	found, err := q.q.GetErasedPeople(ctx, subs)
	if err != nil {
		return nil, fmt.Errorf("read the erased accounts: %w", err)
	}
	if len(found) == 0 {
		return rows, nil
	}
	erased := make(map[uuid.UUID]bool, len(found))
	for _, sub := range found {
		erased[sub] = true
	}
	kept := make([]commonMailRow, 0, len(rows))
	for _, row := range rows {
		if row.RecipientSub == nil || row.EraseAfterSend || !erased[*row.RecipientSub] {
			kept = append(kept, row)
		}
	}
	q.logger.Info().Str("task_id", rows[0].TaskID.String()).Int("count", len(rows)-len(kept)).
		Msg("Recipients whose accounts are being erased are left out: no row is written for them")
	return kept, nil
}
