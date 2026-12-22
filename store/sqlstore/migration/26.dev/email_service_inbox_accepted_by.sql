-- Remember the worker that accepted the event after its lease is cleared.
ALTER TABLE flow.email_event
    ADD COLUMN IF NOT EXISTS accepted_by text;
