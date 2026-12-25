package database

import "context"

// SendDraftRetentionDays is how long a draft of a send nobody writes is kept.
const SendDraftRetentionDays = 30

// DeleteSendDrafts deletes the drafts nobody has written for
// SendDraftRetentionDays, and the records of sent ones older than
// IdempotencyKeyRetentionHours, batchSize at a time. It returns how many drafts
// it deleted.
func (s *Store) DeleteSendDrafts(ctx context.Context, batchSize int) (int64, error) {
	drafts, err := inBatches(ctx, batchSize, func() (int64, error) {
		return s.DeleteOldMailTaskDrafts(ctx, DeleteOldMailTaskDraftsParams{RetentionDays: SendDraftRetentionDays, BatchSize: batchSize})
	})
	if err != nil {
		return drafts, err
	}
	_, err = inBatches(ctx, batchSize, func() (int64, error) {
		return s.DeleteOldMailTaskDraftSends(ctx, DeleteOldMailTaskDraftSendsParams{RetentionHours: IdempotencyKeyRetentionHours, BatchSize: batchSize})
	})
	return drafts, err
}

// inBatches runs delete until a batch comes back short.
func inBatches(ctx context.Context, batchSize int, delete func() (int64, error)) (int64, error) {
	var deleted int64
	for {
		n, err := delete()
		deleted += n
		if err != nil || n < int64(batchSize) {
			return deleted, err
		}
		if err := ctx.Err(); err != nil {
			return deleted, err
		}
	}
}
