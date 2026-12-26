-- A request to the inbox alone would go out as mail once the columns are gone:
-- an undecided one expires, with its history saying so; nobody is mailed about
-- it. One to both stays, a request for its mail.
SET lock_timeout = '5s';

WITH ended AS (
    UPDATE mail_approvals
        SET state = 'expired', updated_at = now()
        WHERE state IN ('pending', 'returned')
            AND NOT 'email' = ANY (channels)
        RETURNING id)
INSERT INTO mail_approval_events (approval_id, seq, kind, note, created_at)
SELECT ended.id,
       (SELECT COALESCE(max(e.seq), 0) + 1 FROM mail_approval_events e WHERE e.approval_id = ended.id),
       'expired'::mail_approval_event_kind,
       'Yalnız uygulama içi kutuya giden talep, kutu kanalı kaldırıldığı için kapatıldı; gönderim yapılmadı.',
       now()
FROM ended;

-- The deferred check of the rows just changed, before the table is altered.
SET CONSTRAINTS ALL IMMEDIATE;

ALTER TABLE mail_approvals
    DROP CONSTRAINT mail_approvals_channels,
    DROP COLUMN inbox,
    DROP COLUMN channels;

RESET lock_timeout;
