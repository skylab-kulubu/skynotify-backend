-- What the sender engine lived through, for the home screen's counts of the
-- last 24 hours (GET /v1/mail_tasks/summary, engine): events that leave no
-- countable row of their own, or whose row changes afterwards.
--
--   kind       throttle        the relay throttled the account and the bulk
--                              lane was held (one a throttling reply);
--              failure_pause   a send paused itself, its failure rate past
--                              the threshold;
--              retry_requested someone put a send's failures back;
--              uncertain       a bulk row was written uncertain (one a row).
--   created_at when.
--
-- No person, address, send or template: what happened to one send is in
-- mail_task_events. Kept 90 days, then deleted by the content sweep.
--
-- A new table only: an image from before neither reads nor writes it
-- (docs/database-migrations.md, expand).
SET lock_timeout = '5s';

CREATE TABLE mail_engine_events
(
    id         BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    kind       TEXT        NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    CONSTRAINT mail_engine_events_kind CHECK (kind IN ('throttle', 'failure_pause', 'retry_requested', 'uncertain'))
);

COMMENT ON TABLE mail_engine_events IS
    'The sender engine''s throttles, failure rate pauses, retries by hand and uncertain rows, counted for the last 24 hours; no person, address or send. Kept 90 days.';

CREATE INDEX idx_mail_engine_events_created_at ON mail_engine_events (created_at);

RESET lock_timeout;
