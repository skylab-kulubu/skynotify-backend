SELECT CASE WHEN EXISTS (
    SELECT 1 FROM pg_catalog.pg_proc
    WHERE oid = to_regprocedure('public.mail_task_kind(uuid)')
      AND strpos(prosrc, 'mail_task_bulk') = 0
) THEN 1 ELSE 0 END;
