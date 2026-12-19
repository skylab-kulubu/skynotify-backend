-- The registrations go; each phone writes its own again the next time the app
-- opens on an image that has the table.
SET lock_timeout = '5s';

DROP TABLE IF EXISTS device_registrations;

RESET lock_timeout;
