-- The index of the mails sent since a moment, built whole.
SELECT CASE WHEN EXISTS (
    SELECT 1 FROM pg_catalog.pg_index
    WHERE indexrelid = to_regclass('public.idx_mail_queue_sent_at') AND indisvalid)
THEN 1 ELSE 0 END;
