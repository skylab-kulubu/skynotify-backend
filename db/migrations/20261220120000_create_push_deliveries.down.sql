-- push goes out of every type (each keeps inbox, which push needs), and the
-- deliveries with it.
SET lock_timeout = '5s';

DROP TABLE IF EXISTS push_deliveries;
UPDATE notification_types
SET default_channels = array_remove(default_channels, 'push')
WHERE 'push' = ANY (default_channels);
ALTER TABLE notification_types
    DROP CONSTRAINT notification_types_channels,
    ADD CONSTRAINT notification_types_channels CHECK (cardinality(default_channels) >= 1
        AND default_channels <@ ARRAY ['email', 'inbox']::text[]);

RESET lock_timeout;
