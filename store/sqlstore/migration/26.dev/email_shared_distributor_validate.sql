-- After email_shared_distributor_prepare.sql commits; no enclosing transaction.

-- Waiting unassigned letters in queue-age order: the shared selection stops at the first assignable one.
CREATE INDEX IF NOT EXISTS cc_member_attempt_email_waiting_idx
    ON call_center.cc_member_attempt (queue_id, joined_at, id)
    WHERE channel = 'email' AND state = 'waiting' AND agent_id IS NULL AND leaving_at IS NULL AND email_slot_type IS NULL;
