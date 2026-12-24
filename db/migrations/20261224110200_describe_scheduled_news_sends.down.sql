-- A scheduled News send that has not gone out never will: an image from before
-- takes it for a mail to one person. It is cancelled, and so is one that could
-- not go out, which would hold back the index the next step down brings back.
SET lock_timeout = '5s';

UPDATE mail_tasks
SET schedule_state      = 'cancelled',
    schedule_due_at     = NULL,
    schedule_claimed_by = NULL,
    schedule_claimed_at = NULL,
    cancelled_at        = now()
WHERE source_kind = 'news'
  AND schedule_state IN ('scheduled', 'firing', 'fire_failed')
  AND cancelled_at IS NULL;

COMMENT ON COLUMN mail_tasks.source_counts IS NULL;

RESET lock_timeout;
