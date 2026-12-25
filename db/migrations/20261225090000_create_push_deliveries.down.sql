-- push goes out of every type (each keeps inbox, which push needs) and of
-- their revisions, so that restoring one still works; the deliveries go too.
SET lock_timeout = '5s';

DROP TABLE IF EXISTS push_deliveries;
UPDATE notification_types
SET default_channels = array_remove(default_channels, 'push')
WHERE 'push' = ANY (default_channels);
UPDATE notification_type_revisions
SET snapshot = jsonb_set(snapshot, '{default_channels}', (snapshot -> 'default_channels') - 'push')
WHERE snapshot -> 'default_channels' ? 'push';
ALTER TABLE notification_types
    DROP CONSTRAINT notification_types_channels,
    ADD CONSTRAINT notification_types_channels CHECK (cardinality(default_channels) >= 1
        AND default_channels <@ ARRAY ['email', 'inbox']::text[]);

RESET lock_timeout;
