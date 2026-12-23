-- Drops the record of who downloaded a CSV file with its rows: an image from
-- before neither reads nor writes it.
SET lock_timeout = '5s';

DROP TABLE IF EXISTS csv_downloads;

RESET lock_timeout;
