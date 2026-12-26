-- One mail a person of a send to a Forms source's respondents, however many of
-- their addresses answered (docs/amac-riza-ve-cikis.md).
--
-- person_sub: the account core said the address is, written as the dispatcher
-- lets the row go. The person's other rows of the send read it and are written
-- failed, "suppressed: same_person": a send stopped halfway and taken up again
-- remembers who got it, whatever core says by then. Apart from recipient_sub,
-- which says the send knew the account when it queued the row.
--
-- same_person is the class of those rows: neither the address nor the person's
-- own no kept the mail back.
--
-- Expand only: a nullable column without a default is a catalog change, the
-- CHECK is NOT VALID (nothing is scanned) and allows all it did, and an image
-- from before neither reads nor writes the column.
SET lock_timeout = '5s';

ALTER TABLE mail_queue
    ADD COLUMN person_sub UUID,
    -- squawk-ignore ban-drop-constraint -- the same statement adds it back wider: every class it allowed still passes
    DROP CONSTRAINT mail_queue_failure_class_check,
    ADD CONSTRAINT mail_queue_failure_class_check CHECK (failure_class IN
        ('transient', 'permanent', 'suppressed', 'preference', 'same_person', 'reserved', 'render', 'cancelled', 'uncertain')) NOT VALID;

COMMENT ON COLUMN mail_queue.person_sub IS
    'The account a Forms source respondent''s address is, as core said when the row was let go: one row a person and send.';
COMMENT ON COLUMN mail_queue.failure_class IS
    'Why a failed row did not go out: transient, permanent, suppressed, preference, same_person, reserved, render, cancelled or uncertain (docs/delivery-failures.md). NULL on a row failed before 20261202190000: mail_failure_class(error) reads it.';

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
           WHEN error = 'suppressed: same_person' THEN 'same_person'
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
