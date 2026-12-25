-- Removing the mode leaves every delivery unclassified on a later upgrade.
SET lock_timeout = '5s';

DROP TRIGGER push_deliveries_mode_immutable ON push_deliveries;
DROP FUNCTION reject_push_delivery_mode_change();
ALTER TABLE push_deliveries
    DROP CONSTRAINT push_deliveries_mode,
    DROP COLUMN delivery_mode;

RESET lock_timeout;
