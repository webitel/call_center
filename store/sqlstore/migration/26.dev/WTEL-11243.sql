alter table call_center.cc_calls_media_stats
    add column if not exists caller_packets bigint,
    add column if not exists callee_packets bigint;
