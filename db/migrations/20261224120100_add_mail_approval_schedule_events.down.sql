-- The values stay: Postgres drops none, the events that hold them are the
-- request's history, and an image from before reads them as they are.
SET lock_timeout = '5s';
SELECT 1;
RESET lock_timeout;
