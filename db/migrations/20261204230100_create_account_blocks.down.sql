-- The gate's record goes. Not for a database that holds an erased person:
-- with the gate on the record (ACCOUNT_ACCESS_GATE_SOURCE=postgres), their
-- old token would pass again until it expires. An image from before reads
-- none.
SET lock_timeout = '5s';

DROP TABLE IF EXISTS account_blocks;

RESET lock_timeout;
