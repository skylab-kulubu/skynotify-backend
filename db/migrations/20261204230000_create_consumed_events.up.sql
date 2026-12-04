-- The events SkyNotify consumed from RabbitMQ (ADR-0071 karar 6; README
-- "Olaylar"): one row per event the skynotify.core consumer
-- handled, written in the same transaction as what the event did, so a
-- repeat delivery of the same (source, id) finds the row and has no second
-- effect (CloudEvents: source and id together are unique). The table is
-- skykit-go's events.Schema, as core's and SkyMail's: the module's Postgres
-- store reads and writes it, and its cleanup deletes a row after 30 days
-- (events.RecordRetention). Ids only, no personal data.
--
-- A new table only: an image from before neither reads nor writes it
-- (docs/database-migrations.md, expand).
SET lock_timeout = '5s';

CREATE TABLE consumed_events
(
    consumer     TEXT        NOT NULL CHECK (length(consumer) BETWEEN 1 AND 100),
    source       TEXT        NOT NULL CHECK (length(source) BETWEEN 1 AND 255),
    event_id     TEXT        NOT NULL CHECK (length(event_id) BETWEEN 1 AND 255),
    processed_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    CONSTRAINT consumed_events_pkey PRIMARY KEY (consumer, source, event_id)
);

CREATE INDEX consumed_events_processed_at_idx ON consumed_events (processed_at);

RESET lock_timeout;
