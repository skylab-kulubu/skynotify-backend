-- Nothing to take back: a valid constraint is what the one before it was.
SET lock_timeout = '5s';
SELECT 1;
RESET lock_timeout;
