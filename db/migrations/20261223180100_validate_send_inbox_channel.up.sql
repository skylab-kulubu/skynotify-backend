-- Reads the rows there are against the constraints of 20261223180000. A
-- validation lets reads and writes go on.
SET lock_timeout = '5s';

ALTER TABLE mail_tasks VALIDATE CONSTRAINT mail_tasks_channels;
ALTER TABLE inbox_items VALIDATE CONSTRAINT inbox_items_task_id_fkey;
ALTER TABLE inbox_items VALIDATE CONSTRAINT inbox_items_one_source;

RESET lock_timeout;
