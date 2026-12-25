package database

import (
	"context"
	"testing"

	"github.com/google/uuid"
)

// Account erasure replaces the person in the record of their CSV downloads
// and leaves another's as it was.
func TestEraseAccountReplacesWhoDownloadedAFile(t *testing.T) {
	store := erasureStore(t)
	ctx := context.Background()
	for sub, name := range map[string]string{erasedSub: "Deniz Yılmaz", otherSub: "Ayşe Kaya"} {
		if err := store.RecordCSVDownload(ctx, RecordCSVDownloadParams{
			Kind: "suppressions", Filters: []byte(`{}`), RowCount: 3, ActorSub: &sub, ActorName: &name,
		}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := store.EraseAccount(ctx, eraseDeniz(uuid.New())); err != nil {
		t.Fatal(err)
	}
	for _, want := range [][2]string{{DeletedUserSubject, DeletedUserName}, {otherSub, "Ayşe Kaya"}} {
		if n := queryCount(t, store, `SELECT count(*) FROM csv_downloads WHERE actor_sub = $1 AND actor_name = $2`, want[0], want[1]); n != 1 {
			t.Errorf("downloads of %s: %d, want 1", want[1], n)
		}
	}
}

// The content sweep's turn deletes the records older than their retention, a
// batch at a time, and leaves the newer ones.
func TestOldCSVDownloadRecordsAreDeleted(t *testing.T) {
	store := lifecycleStore(t)
	ctx := context.Background()
	if _, err := store.Conn.Exec(ctx, `
		INSERT INTO csv_downloads (kind, row_count, actor_sub, created_at)
		SELECT 'sends', 1, 'okur', now() - interval '800 days' FROM generate_series(1, 5);
		INSERT INTO csv_downloads (kind, row_count, actor_sub, created_at) VALUES ('sends', 1, 'okur', now() - interval '10 days');`); err != nil {
		t.Fatal(err)
	}
	deleted, err := store.DeleteCSVDownloads(ctx, 730, 2)
	if err != nil {
		t.Fatal(err)
	}
	if left := queryCount(t, store, `SELECT count(*) FROM csv_downloads`); deleted != 5 || left != 1 {
		t.Errorf("deleted %d, left %d; want the five past 730 days gone and the recent one kept", deleted, left)
	}
}
