-- The wider check stays: the events it lets in stay too, and it still refuses
-- every event an image from before must not write.
SET lock_timeout = '5s';
SELECT 1;
RESET lock_timeout;
