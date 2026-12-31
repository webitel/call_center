CREATE TABLE IF NOT EXISTS call_center.cc_user_missed_call_seen
(
    domain_id bigint                   NOT NULL,
    user_id   bigint                   NOT NULL,
    seen_at   timestamp with time zone NOT NULL,
    CONSTRAINT cc_user_missed_call_seen_pk PRIMARY KEY (domain_id, user_id),
    CONSTRAINT cc_user_missed_call_seen_wbt_user_fk FOREIGN KEY (domain_id, user_id)
        REFERENCES directory.wbt_user (dc, id) MATCH SIMPLE
        ON UPDATE NO ACTION
        ON DELETE CASCADE
);
