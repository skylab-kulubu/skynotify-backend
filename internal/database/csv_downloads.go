package database

import "context"

// DeleteCSVDownloads runs DeleteOldCSVDownloads until a batch comes back
// short: it deletes every record of a CSV download older than retentionDays,
// batchSize at a time. It returns how many it deleted.
func (s *Store) DeleteCSVDownloads(ctx context.Context, retentionDays, batchSize int) (int64, error) {
	var deleted int64
	for {
		n, err := s.DeleteOldCSVDownloads(ctx, DeleteOldCSVDownloadsParams{
			RetentionDays: retentionDays,
			BatchSize:     batchSize,
		})
		deleted += n
		if err != nil || n < int64(batchSize) {
			return deleted, err
		}
		if err := ctx.Err(); err != nil {
			return deleted, err
		}
	}
}
