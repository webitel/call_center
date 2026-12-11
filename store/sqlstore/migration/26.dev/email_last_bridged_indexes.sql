-- lastBridged lookup by sender address. CONCURRENTLY: run outside a transaction.
CREATE INDEX CONCURRENTLY IF NOT EXISTS cc_member_attempt_history_email_destination_idx
    ON call_center.cc_member_attempt_history (domain_id, (destination ->> 'destination'), leaving_at DESC)
    WHERE channel = 'email';
