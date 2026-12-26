-- Whether a request's people were brought from a form by Forms' older
-- transfer, which hands them over by address (a Forms source's are in
-- form_source_id). Their mail is about their own answer: it is never a duyuru,
-- also when the request is resubmitted or copied.
--
-- Expand only: false for every request there is, none of which says where its
-- people came from, and for what an image from before writes.
SET lock_timeout = '5s';

ALTER TABLE mail_approvals
    ADD COLUMN from_form BOOLEAN NOT NULL DEFAULT false;

COMMENT ON COLUMN mail_approvals.from_form IS
    'The people were brought from a form by Forms'' older transfer: the request is never a duyuru.';

RESET lock_timeout;
