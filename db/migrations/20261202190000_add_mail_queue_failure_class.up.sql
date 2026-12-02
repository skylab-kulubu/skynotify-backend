-- Why a failed row did not go out, and whether a bulk row's send began
-- (motor 04; docs/delivery-failures.md).
--
-- failure_class: transient (the automatic attempts ran out on a failure
-- worth trying again), permanent (the same mail would be refused again, or a
-- reason no rule knows), suppressed, preference, reserved, render, cancelled
-- (never sent, on purpose or by the template), uncertain (the send began and
-- its outcome was never written: the mail may have gone out). Every path that
-- writes a row failed writes it from this image on; NULL is a row failed
-- before, whose class mail_failure_class() reads from its error. No backfill.
--
-- send_started_at: stamped on a bulk row right before the relay is dialled or
-- Graph is asked, fenced by the claim. A bulk row whose lease runs out with it
-- set is written failed, uncertain, instead of being put back to pending: the
-- bulk lane sends a mail at most once rather than at least once (SPEC M4).
--
-- Expand only: two nullable columns without a default are a catalog change,
-- the CHECK is NOT VALID (nothing is scanned), and an image from before
-- neither reads nor writes them (sqlc lists its columns).
SET lock_timeout = '5s';

ALTER TABLE mail_queue
    ADD COLUMN failure_class TEXT,
    ADD COLUMN send_started_at TIMESTAMPTZ;

ALTER TABLE mail_queue
    ADD CONSTRAINT mail_queue_failure_class_check CHECK (failure_class IN
        ('transient', 'permanent', 'suppressed', 'preference', 'reserved', 'render', 'cancelled', 'uncertain')) NOT VALID;

COMMENT ON COLUMN mail_queue.failure_class IS
    'Why a failed row did not go out: transient, permanent, suppressed, preference, reserved, render, cancelled or uncertain (docs/delivery-failures.md). NULL on a row failed before 20261202190000: mail_failure_class(error) reads it.';
COMMENT ON COLUMN mail_queue.send_started_at IS
    'When this claim of a bulk row began handing the mail to the relay or Graph; a lease that runs out with it set makes the row uncertain, never sent again on its own.';

-- The class of a row failed with error, for a row without failure_class: the
-- fixed reasons SkyNotify writes, then the prefixes of the relay's and
-- Graph's replies. A reason no rule knows is permanent: never tried again.
-- internal/mailer/failure_class.go (failureClassOf) reads it the same way.
CREATE FUNCTION mail_failure_class(error TEXT) RETURNS TEXT
    LANGUAGE sql
    IMMUTABLE
    SET search_path = pg_catalog, public
AS
$$
SELECT CASE
           WHEN error = 'cancelled' THEN 'cancelled'
           WHEN error IN ('suppressed: unsubscribed', 'suppressed: no_promotional_consent',
                          'suppressed: no_announcement_consent', 'preference: opted_out',
                          'preference: inactive', 'preference: ambiguous') THEN 'preference'
           WHEN error IN ('preference: unavailable', 'consent: unavailable') THEN 'transient'
           WHEN error LIKE 'uncertain:%' THEN 'uncertain'
           WHEN error LIKE 'reserved\_domain:%' THEN 'reserved'
           WHEN error LIKE 'suppressed:%' THEN 'suppressed'
           WHEN error LIKE 'render %' THEN 'render'
           WHEN error LIKE 'smtp\_deferred:%' OR error LIKE 'graph\_deferred:%'
               OR error LIKE 'send failed:%' OR error LIKE 'dial failed:%' THEN 'transient'
           ELSE 'permanent'
           END
$$;

RESET lock_timeout;
