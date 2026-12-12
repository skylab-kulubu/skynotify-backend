-- Only after the consumer and relay stop. Never drop an unsent reply.
SET lock_timeout = '5s';

LOCK TABLE skynotify_event_outbox IN ACCESS EXCLUSIVE MODE;
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM skynotify_event_outbox) THEN
        RAISE EXCEPTION 'cannot drop an outbox with pending replies';
    END IF;
END;
$$;

DROP TABLE skynotify_event_outbox;
RESET lock_timeout;
