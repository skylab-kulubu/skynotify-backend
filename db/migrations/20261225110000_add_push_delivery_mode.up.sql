-- Older writers queued validation and real pushes alike. Never infer a
-- mode for these rows or for new rows they write while images overlap.
SET lock_timeout = '5s';

ALTER TABLE push_deliveries
    ADD COLUMN delivery_mode TEXT,
    ADD CONSTRAINT push_deliveries_mode CHECK (
        delivery_mode IS NULL
        OR (delivery_mode = 'validate' AND status <> 'sent')
        OR (delivery_mode = 'on' AND status <> 'validated')
    ) NOT VALID;

COMMENT ON COLUMN push_deliveries.delivery_mode IS
    'Mode at enqueue time. NULL means unknown: never claim, let the delivery expire.';

CREATE FUNCTION reject_push_delivery_mode_change() RETURNS TRIGGER
    LANGUAGE plpgsql
    SET search_path = pg_catalog, public
AS
$$
BEGIN
    RAISE EXCEPTION 'push delivery mode is immutable' USING ERRCODE = '23514';
END
$$;

CREATE TRIGGER push_deliveries_mode_immutable
    BEFORE UPDATE OF delivery_mode ON push_deliveries
    FOR EACH ROW
    WHEN (OLD.delivery_mode IS DISTINCT FROM NEW.delivery_mode)
EXECUTE FUNCTION reject_push_delivery_mode_change();

RESET lock_timeout;
