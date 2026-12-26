-- The rows written same_person read preference again, as before the class.
SET lock_timeout = '5s';

UPDATE mail_queue SET failure_class = 'preference' WHERE failure_class = 'same_person';

ALTER TABLE mail_queue
    DROP CONSTRAINT mail_queue_failure_class_check,
    ADD CONSTRAINT mail_queue_failure_class_check CHECK (failure_class IN
        ('transient', 'permanent', 'suppressed', 'preference', 'reserved', 'render', 'cancelled', 'uncertain')) NOT VALID,
    DROP COLUMN person_sub;

COMMENT ON COLUMN mail_queue.failure_class IS
    'Why a failed row did not go out: transient, permanent, suppressed, preference, reserved, render, cancelled or uncertain (docs/delivery-failures.md). NULL on a row failed before 20261202190000: mail_failure_class(error) reads it.';

CREATE OR REPLACE FUNCTION mail_failure_class(error TEXT) RETURNS TEXT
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
