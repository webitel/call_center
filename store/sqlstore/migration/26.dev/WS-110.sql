alter table call_center.cc_agent_state_history
    add column if not exists status_id bigint;

create index if not exists cc_audit_rate_rated_user_id_call_created_at_index
    on call_center.cc_audit_rate (rated_user_id, call_created_at desc);

create or replace function call_center.cc_set_agent_change_status() returns trigger
    language plpgsql
as
$$
BEGIN
    if TG_OP = 'INSERT' then
        return new;
    end if;

    insert into call_center.cc_agent_state_history (agent_id, joined_at, state, duration, payload, status_id)
    values (old.id, old.last_state_change, old.status, new.last_state_change - old.last_state_change, old.status_payload, old.status_id);

    insert into call_center.cc_agent_status_log (agent_id, joined_at, status, duration, payload)
    values (old.id, old.last_state_change, old.status, new.last_state_change - old.last_state_change, old.status_payload)
    on conflict do nothing;
    RETURN new;
END;
$$;

-- Every restart of last_state_change closes a period: also an online status switch,
-- a re-login and a pause cause set from none, which kept the old condition false.
create or replace trigger tg_cc_set_agent_change_status_u
    after update
    on call_center.cc_agent
    for each row
    when (old.last_state_change is distinct from new.last_state_change
        or old.status is distinct from new.status
        or old.status_payload is distinct from new.status_payload)
execute function call_center.cc_set_agent_change_status();

CREATE OR REPLACE VIEW call_center.cc_agent_in_queue_view
 AS
 WITH users_with_calls AS (
          SELECT DISTINCT c.user_id
            FROM call_center.cc_calls c
           WHERE c.user_id IS NOT NULL AND (c.hangup_at IS NULL AND NOT (EXISTS ( SELECT 1
                    FROM call_center.cc_calls cc
                   WHERE cc.parent_id = c.id AND cc.hangup_at IS NOT NULL)) OR c.hangup_at IS NOT NULL AND c.attempt_id IS NOT NULL AND (EXISTS ( SELECT 1
                    FROM call_center.cc_agent_channel ch
                   WHERE ch.agent_id = c.agent_id AND (ch.channel::text = ANY (ARRAY['call'::character varying::text, 'out_call'::character varying::text])) AND ch.state::text = 'processing'::text)))
         )
  SELECT q.queue,
     q.priority,
     q.type,
     q.strategy,
     q.enabled,
     q.count_members,
     q.waiting_members,
     q.active_members,
     q.queue_id,
     q.queue_name,
     q.team_id,
     q.domain_id,
     q.agent_id,
     jsonb_build_object('online', COALESCE(array_length(a.agent_on_ids, 1), 0), 'pause', COALESCE(array_length(a.agent_p_ids, 1), 0), 'offline', COALESCE(array_length(a.agent_off_ids, 1), 0), 'free', COALESCE(array_length(a.free, 1), 0), 'total', COALESCE(array_length(a.total, 1), 0), 'allow_pause',
         CASE
             WHEN q.min_online_agents > 0 THEN GREATEST(COALESCE(array_length(a.agent_p_ids, 1), 0) + COALESCE(array_length(a.agent_on_ids, 1), 0) - q.min_online_agents, 0)
             ELSE NULL::integer
         END, 'busy', COALESCE(array_length(a.agent_b_ids, 1), 0)) AS agents,
     q.max_member_limit,
     q.description
    FROM ( SELECT call_center.cc_get_lookup(q_1.id::bigint, q_1.name) AS queue,
             q_1.priority,
             q_1.type,
             q_1.strategy,
             q_1.enabled,
             COALESCE((q_1.payload -> 'min_online_agents'::text)::integer, 0) AS min_online_agents,
             COALESCE((q_1.payload -> 'max_member_limit'::text)::integer, 0) AS max_member_limit,
             COALESCE(sum(cqs.member_count), 0::bigint) AS count_members,
                 CASE
                     WHEN q_1.type = ANY (ARRAY[1, 6]) THEN ( SELECT count(*) AS count
                        FROM call_center.cc_member_attempt a_1_1
                       WHERE a_1_1.queue_id = q_1.id AND (a_1_1.state::text = ANY (ARRAY['wait_agent'::character varying::text, 'offering'::character varying::text])) AND a_1_1.leaving_at IS NULL)
                     ELSE COALESCE(sum(cqs.member_waiting), 0::bigint)
                 END AS waiting_members,
             ( SELECT count(*) AS count
                    FROM call_center.cc_member_attempt a_1_1
                   WHERE a_1_1.queue_id = q_1.id) AS active_members,
             q_1.id AS queue_id,
             q_1.name AS queue_name,
             q_1.description,
             q_1.team_id,
             a_1.domain_id,
             a_1.id AS agent_id,
                 CASE
                     WHEN q_1.type >= 0 AND q_1.type <= 5 THEN 'call'::text
                     WHEN q_1.type = 6 THEN 'chat'::text
                     ELSE 'task'::text
                 END AS chan_name
            FROM call_center.cc_agent a_1
              JOIN call_center.cc_queue q_1 ON q_1.domain_id = a_1.domain_id
              LEFT JOIN call_center.cc_queue_statistics cqs ON q_1.id = cqs.queue_id
           WHERE (q_1.team_id IS NULL OR a_1.team_id = q_1.team_id) AND (EXISTS (
		  		   SELECT qs.queue_id
                    FROM call_center.cc_queue_skill qs
                    JOIN call_center.cc_skill_in_agent csia ON csia.skill_id = qs.skill_id
                   WHERE qs.enabled AND csia.enabled AND csia.agent_id = a_1.id AND qs.queue_id = q_1.id AND csia.capacity >= qs.min_capacity AND csia.capacity <= qs.max_capacity))
           GROUP BY a_1.id, q_1.id, q_1.priority) q
      LEFT JOIN LATERAL ( SELECT DISTINCT array_agg(DISTINCT a_1.id) FILTER (WHERE a_1.status::text = 'online'::text AND (a_1.status_id IS NULL OR sp.is_system IS TRUE OR spp.skill_id IS NOT NULL)) AS agent_on_ids,
             array_agg(DISTINCT a_1.id) FILTER (WHERE a_1.status::text = 'offline'::text) AS agent_off_ids,
             array_agg(DISTINCT a_1.id) FILTER (WHERE a_1.status::text = ANY (ARRAY['pause'::character varying::text, 'break_out'::character varying::text])) AS agent_p_ids,
             array_agg(DISTINCT a_1.id) FILTER (WHERE a_1.status::text = 'online'::text AND (a_1.status_id IS NULL OR sp.is_system IS TRUE OR spp.skill_id IS NOT NULL) AND ac.state::text = 'waiting'::text AND (ac_call.user_id IS NULL OR (ac.channel::text = ANY (ARRAY['chat'::text, 'task'::text])))) AS free,
             array_agg(DISTINCT a_1.id) FILTER (WHERE a_1.status::text = 'online'::text AND (a_1.status_id IS NULL OR sp.is_system IS TRUE OR spp.skill_id IS NOT NULL) AND ac_call.user_id IS NOT NULL) AS agent_b_ids,
             array_agg(DISTINCT a_1.id) AS total
            FROM call_center.cc_agent a_1
              JOIN call_center.cc_agent_channel ac ON ac.agent_id = a_1.id AND ac.channel::text = q.chan_name
              LEFT JOIN users_with_calls ac_call ON ac_call.user_id = a_1.user_id
              JOIN call_center.cc_queue_skill qs ON qs.queue_id = q.queue_id AND qs.enabled
              JOIN call_center.cc_skill_in_agent sia ON sia.agent_id = a_1.id AND sia.enabled
              LEFT JOIN call_center.cc_online_skills sp ON sp.id = a_1.status_id AND a_1.status::text = 'online'::text
              LEFT JOIN call_center.cc_skills_in_online_skills spp ON spp.online_skill_id = a_1.status_id AND spp.skill_id = sia.skill_id AND a_1.status::text = 'online'::text
           WHERE a_1.domain_id = q.domain_id AND (q.team_id IS NULL OR a_1.team_id = q.team_id) AND qs.skill_id = sia.skill_id AND sia.capacity >= qs.min_capacity AND sia.capacity <= qs.max_capacity
           GROUP BY ROLLUP(q.queue_id)) a ON true;

