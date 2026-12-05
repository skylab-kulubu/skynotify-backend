-- The consumed events' records go: a delivery after this is handled again,
-- which every handler is safe for (it writes nothing twice). An image from
-- before reads none.
SET lock_timeout = '5s';

DROP TABLE IF EXISTS consumed_events;

RESET lock_timeout;
