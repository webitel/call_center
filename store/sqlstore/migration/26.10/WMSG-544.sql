-- WMSG-544: flow_manager reports the conversation and the bot member of each IM session
-- to im-thread when the session is lost (node restart, cache evict).

alter table flow.session
    add column if not exists conversation_id uuid,
    add column if not exists member_id uuid;
