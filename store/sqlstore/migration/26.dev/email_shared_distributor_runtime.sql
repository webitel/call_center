-- After cc_sql 1.5 and Email preparation/validation; stop Email writers first.
BEGIN;
SET LOCAL lock_timeout = '5s';

DO $$
BEGIN
    IF to_regclass('call_center.cc_email_attempt_outbox') IS NOT NULL OR EXISTS (
        SELECT 1 FROM pg_attribute
        WHERE attrelid = 'call_center.cc_member_attempt'::regclass
          AND attname IN ('version', 'postponed_until', 'last_released_agent_id')
          AND NOT attisdropped
    ) THEN
        RAISE EXCEPTION 'email shared distributor runtime: EM-23/EM-24 overrides require an adapted migration';
    END IF;
    IF NOT EXISTS (
        SELECT 1 FROM pg_extension e
        JOIN pg_depend d ON d.refclassid = 'pg_extension'::regclass AND d.refobjid = e.oid AND d.deptype = 'e'
        JOIN pg_proc p ON d.classid = 'pg_proc'::regclass AND d.objid = p.oid
        WHERE e.extname = 'cc_sql' AND e.extversion = '1.5'
          AND e.extnamespace = 'call_center'::regnamespace
          AND p.oid = to_regprocedure('call_center.cc_sys_distribute(boolean,integer)')
          AND p.prosrc = 'cc_sys_distribute' AND p.proretset
    ) OR to_regprocedure('call_center.cc_email_apply_distributed(bigint,integer,integer)') IS NULL
       OR to_regprocedure('call_center.cc_email_agent_strategy_refresh(integer,timestamp with time zone)') IS NULL
       OR to_regprocedure('call_center.cc_email_web_present(bigint)') IS NULL
       OR to_regprocedure('call_center.cc_email_pair_available(call_center.cc_member_attempt,integer,integer,bigint[],integer[])') IS NULL
       OR NOT EXISTS (
           SELECT 1 FROM pg_attribute
           WHERE attrelid = 'call_center.cc_agent_channel'::regclass
             AND attname = 'email_idle_since' AND NOT attisdropped
       ) THEN
        RAISE EXCEPTION 'email shared distributor runtime: cc_sql 1.5 and Email preparation are required';
    END IF;
END
$$;

-- The separate Email cycle is replaced by queue type 11 in cc_distribute.
DROP FUNCTION IF EXISTS call_center.cc_email_distribute(integer, interval);
DROP VIEW IF EXISTS call_center.cc_email_distribute_stage_1;
DROP FUNCTION IF EXISTS call_center.cc_email_distribute_queue_status(bigint, integer, integer);

-- Email queues (type 11): own limit, Email calendar, age of the oldest letter that can be assigned now.
CREATE OR REPLACE VIEW call_center.cc_distribute_stage_1 AS
 WITH tz_now AS MATERIALIZED (
         SELECT t.id,
            t.names,
            t.utc_offset,
            ((to_char(timezone(t.names[1], now()), 'SSSS'::text))::integer / 60) AS min_of_day,
            (date_part('isodow'::text, timezone(t.names[1], now())))::integer AS iso_dow
           FROM flow.calendar_timezone_offsets t
        ), active_offsets AS MATERIALIZED (
         SELECT corg.id AS resource_group_id,
            array_agg(DISTINCT t.id) AS x
           FROM ((call_center.cc_outbound_resource_group corg
             CROSS JOIN LATERAL jsonb_array_elements(corg."time") e(value))
             CROSS JOIN tz_now t)
          WHERE ((t.min_of_day >= ((e.value -> 'start_time_of_day'::text))::integer) AND (t.min_of_day <= ((e.value -> 'end_time_of_day'::text))::integer))
          GROUP BY corg.id
        ), queues AS MATERIALIZED (
         SELECT q_1.domain_id,
            q_1.id,
            q_1.calendar_id,
            q_1.type,
            (q_1.sticky_agent AND (COALESCE(((q_1.payload -> 'sticky_agent_sec'::text))::integer, 30) > 0)) AS sticky_agent,
            q_1.recall_calendar,
                CASE
                    WHEN (jsonb_typeof((q_1.payload -> 'ignore_calendar'::text)) = 'boolean'::text) THEN ((q_1.payload -> 'ignore_calendar'::text))::boolean
                    ELSE false
                END AS ignore_calendar,
                CASE
                    WHEN q_1.sticky_agent THEN COALESCE(((q_1.payload -> 'sticky_agent_sec'::text))::integer, 30)
                    ELSE NULL::integer
                END AS sticky_agent_sec,
                CASE
                    WHEN ((q_1.strategy)::text = 'lifo'::text) THEN 1
                    WHEN ((q_1.strategy)::text = 'strict_fifo'::text) THEN 2
                    ELSE 0
                END AS strategy,
            q_1.priority,
            q_1.team_id,
            ((q_1.payload -> 'max_calls'::text))::integer AS lim,
            COALESCE((q_1.payload ->> 'resource_strategy'::text), ''::text) AS rs,
            ((q_1.payload -> 'wait_between_retries_desc'::text))::boolean AS wait_between_retries_desc,
            COALESCE(((q_1.payload -> 'strict_circuit'::text))::boolean, false) AS strict_circuit,
            array_agg(ROW((m.bucket_id)::integer, (m.member_waiting)::integer, m.op)::call_center.cc_sys_distribute_bucket ORDER BY cbiq.priority DESC NULLS LAST, cbiq.ratio DESC NULLS LAST, m.rnd) AS buckets,
            m.op,
            min(m.min_wt) AS min_wt
           FROM ((( WITH mem AS MATERIALIZED (
                         SELECT a.queue_id,
                            a.bucket_id,
                            count(*) AS member_waiting,
                            false AS op,
                            min((EXTRACT(epoch FROM a.joined_at))::bigint) AS min_wt,
                            random() AS rnd
                           FROM call_center.cc_member_attempt a
                          WHERE ((a.bridged_at IS NULL) AND (a.leaving_at IS NULL) AND ((a.state)::text = 'wait_agent'::text))
                          GROUP BY a.queue_id, a.bucket_id
                        UNION ALL
                         SELECT q_2.queue_id,
                            q_2.bucket_id,
                            q_2.member_waiting,
                            true AS op,
                            ((random() * (1000)::double precision))::bigint AS min_wt,
                            random() AS rnd
                           FROM call_center.cc_queue_statistics q_2
                          WHERE (q_2.member_waiting > 0)
                        )
                 SELECT rank() OVER (PARTITION BY mem.queue_id ORDER BY mem.op) AS pos,
                    mem.queue_id,
                    mem.bucket_id,
                    mem.member_waiting,
                    mem.op,
                    mem.min_wt,
                    mem.rnd
                   FROM mem) m
             JOIN call_center.cc_queue q_1 ON ((q_1.id = m.queue_id)))
             LEFT JOIN call_center.cc_bucket_in_queue cbiq ON (((cbiq.queue_id = m.queue_id) AND (cbiq.bucket_id = m.bucket_id))))
          WHERE ((m.member_waiting > 0) AND q_1.enabled AND (q_1.type > 0) AND (q_1.type <> 11) AND (NOT COALESCE(((q_1.payload -> 'manual_distribution'::text))::boolean, false)) AND ((cbiq.bucket_id IS NULL) OR (NOT cbiq.disabled)))
          GROUP BY q_1.domain_id, q_1.id, q_1.calendar_id, q_1.type, m.op
         LIMIT 1024
        ), calend AS MATERIALIZED (
         SELECT c.id AS calendar_id,
            queues.id AS queue_id,
            queues.rs,
                CASE
                    WHEN (queues.recall_calendar AND (NOT (tz.offset_id = ANY (array_agg(DISTINCT o1.id))))) THEN ((array_agg(DISTINCT o1.id))::integer[] + (tz.offset_id)::integer)
                    ELSE (array_agg(DISTINCT o1.id))::integer[]
                END AS l,
            (queues.recall_calendar AND (NOT (tz.offset_id = ANY (array_agg(DISTINCT o1.id))))) AS recall_calendar,
            (tz.offset_id = ANY (array_agg(DISTINCT o1.id))) AS in_calendar
           FROM ((((flow.calendar c
             LEFT JOIN flow.calendar_timezones tz ON ((tz.id = c.timezone_id)))
             JOIN queues ON ((queues.calendar_id = c.id)))
             JOIN LATERAL unnest(c.accepts) a(disabled, day, start_time_of_day, end_time_of_day, special) ON (true))
             JOIN tz_now o1 ON (((o1.iso_dow = (a.day + 1)) AND (o1.min_of_day >= a.start_time_of_day) AND (o1.min_of_day <= a.end_time_of_day))))
          WHERE ((NOT (a.disabled IS TRUE)) AND (NOT (EXISTS ( SELECT 1
                   FROM unnest(c.excepts) x(disabled, date, name, repeat, work_start, work_stop, working)
                  WHERE ((NOT (x.disabled IS TRUE)) AND
                        CASE
                            WHEN (x.repeat IS TRUE) THEN (to_char((((CURRENT_TIMESTAMP AT TIME ZONE tz.sys_name))::date)::timestamp with time zone, 'MM-DD'::text) = to_char((((to_timestamp(((x.date / 1000))::double precision) AT TIME ZONE tz.sys_name))::date)::timestamp with time zone, 'MM-DD'::text))
                            ELSE (((CURRENT_TIMESTAMP AT TIME ZONE tz.sys_name))::date = ((to_timestamp(((x.date / 1000))::double precision) AT TIME ZONE tz.sys_name))::date)
                        END AND (NOT (x.working AND (((to_char((CURRENT_TIMESTAMP AT TIME ZONE tz.sys_name), 'SSSS'::text))::integer / 60) >= x.work_start) AND (((to_char((CURRENT_TIMESTAMP AT TIME ZONE tz.sys_name), 'SSSS'::text))::integer / 60) <= x.work_stop))))))))
          GROUP BY c.id, queues.id, queues.rs, queues.recall_calendar, tz.offset_id
        ), used AS MATERIALIZED (
         SELECT cc_member_attempt.resource_id,
            (count(*))::integer AS cnt
           FROM call_center.cc_member_attempt
          WHERE (((cc_member_attempt.state)::text <> ALL (ARRAY[('leaving'::character varying)::text, ('processing'::character varying)::text])) AND (cc_member_attempt.resource_id IS NOT NULL))
          GROUP BY cc_member_attempt.resource_id
        ), resources AS MATERIALIZED (
         SELECT l_1.queue_id,
            array_agg(ROW(cor.communication_id, (cor.id)::bigint, ((l_1.l & (l2.x)::integer[]))::smallint[], (cor.resource_group_id)::integer)::call_center.cc_sys_distribute_type ORDER BY
                CASE
                    WHEN (l_1.rs = 'priority-based'::text) THEN cor.priority
                    ELSE NULL::integer
                END, (random())) AS types,
            array_agg(ROW((cor.id)::bigint, (cor."limit" - COALESCE(used.cnt, 0)), cor.patterns)::call_center.cc_sys_distribute_resource) AS resources,
            call_center.cc_array_merge_agg((l_1.l & (l2.x)::integer[])) AS offset_ids
           FROM (((calend l_1
             JOIN ( SELECT corg.queue_id,
                    corg.priority,
                    corg.resource_group_id,
                    corg.communication_id,
                    corg."time",
                    (corg.cor).id AS id,
                    (corg.cor)."limit" AS "limit",
                    (corg.cor).enabled AS enabled,
                    (corg.cor).updated_at AS updated_at,
                    (corg.cor).rps AS rps,
                    (corg.cor).domain_id AS domain_id,
                    (corg.cor).reserve AS reserve,
                    (corg.cor).variables AS variables,
                    (corg.cor).number AS number,
                    (corg.cor).max_successively_errors AS max_successively_errors,
                    (corg.cor).name AS name,
                    (corg.cor).last_error_id AS last_error_id,
                    (corg.cor).successively_errors AS successively_errors,
                    (corg.cor).created_at AS created_at,
                    (corg.cor).created_by AS created_by,
                    (corg.cor).updated_by AS updated_by,
                    (corg.cor).error_ids AS error_ids,
                    (corg.cor).gateway_id AS gateway_id,
                    (corg.cor).email_profile_id AS email_profile_id,
                    (corg.cor).payload AS payload,
                    (corg.cor).description AS description,
                    (corg.cor).patterns AS patterns,
                    (corg.cor).failure_dial_delay AS failure_dial_delay,
                    (corg.cor).last_error_at AS last_error_at
                   FROM (calend calend_1
                     JOIN ( SELECT DISTINCT cqr.queue_id,
                            corig.priority,
                            corg_1.id AS resource_group_id,
                            corg_1.communication_id,
                            corg_1."time",
                                CASE
                                    WHEN (cor_1.enabled AND gw.enable) THEN ROW(cor_1.id, cor_1."limit", cor_1.enabled, cor_1.updated_at, cor_1.rps, cor_1.domain_id, cor_1.reserve, cor_1.variables, cor_1.number, cor_1.max_successively_errors, cor_1.name, cor_1.last_error_id, cor_1.successively_errors, cor_1.created_at, cor_1.created_by, cor_1.updated_by, cor_1.error_ids, cor_1.gateway_id, cor_1.email_profile_id, cor_1.payload, cor_1.description, cor_1.patterns, cor_1.failure_dial_delay, cor_1.last_error_at, NULL::jsonb)::call_center.cc_outbound_resource
                                    WHEN (cor2.enabled AND gw2.enable) THEN ROW(cor2.id, cor2."limit", cor2.enabled, cor2.updated_at, cor2.rps, cor2.domain_id, cor2.reserve, cor2.variables, cor2.number, cor2.max_successively_errors, cor2.name, cor2.last_error_id, cor2.successively_errors, cor2.created_at, cor2.created_by, cor2.updated_by, cor2.error_ids, cor2.gateway_id, cor2.email_profile_id, cor2.payload, cor2.description, cor2.patterns, cor2.failure_dial_delay, cor2.last_error_at, NULL::jsonb)::call_center.cc_outbound_resource
                                    ELSE NULL::call_center.cc_outbound_resource
                                END AS cor
                           FROM ((((((call_center.cc_queue_resource cqr
                             JOIN call_center.cc_outbound_resource_group corg_1 ON ((cqr.resource_group_id = corg_1.id)))
                             JOIN call_center.cc_outbound_resource_in_group corig ON ((corg_1.id = corig.group_id)))
                             JOIN call_center.cc_outbound_resource cor_1 ON ((cor_1.id = (corig.resource_id)::integer)))
                             JOIN directory.sip_gateway gw ON ((gw.id = cor_1.gateway_id)))
                             LEFT JOIN call_center.cc_outbound_resource cor2 ON (((cor2.id = corig.reserve_resource_id) AND cor2.enabled)))
                             LEFT JOIN directory.sip_gateway gw2 ON (((gw2.id = cor2.gateway_id) AND cor2.enabled)))
                          WHERE (
                                CASE
                                    WHEN (cor_1.enabled AND gw.enable) THEN cor_1.id
                                    WHEN (cor2.enabled AND gw2.enable) THEN cor2.id
                                    ELSE NULL::integer
                                END IS NOT NULL)
                          ORDER BY cqr.queue_id, corig.priority DESC) corg ON ((corg.queue_id = calend_1.queue_id)))) cor ON ((cor.queue_id = l_1.queue_id)))
             JOIN active_offsets l2 ON ((l2.resource_group_id = cor.resource_group_id)))
             LEFT JOIN used ON ((used.resource_id = cor.id)))
          WHERE (cor.enabled AND ((cor.last_error_at IS NULL) OR (cor.last_error_at <= (now() - ((cor.failure_dial_delay || ' s'::text))::interval))) AND ((cor."limit" - COALESCE(used.cnt, 0)) > 0))
          GROUP BY l_1.queue_id
        ), email_queues AS MATERIALIZED (
         SELECT q_1.id,
            q_1.type,
            q_1.team_id,
            q_1.domain_id,
            q_1.priority,
            w.cnt,
            w.min_wt
           FROM (call_center.cc_queue q_1
             CROSS JOIN LATERAL ( WITH cand AS MATERIALIZED (
                         SELECT c.agent_id,
                            c.slot_type
                           FROM call_center.cc_email_queue_candidates(q_1.id, NULL::integer, true) c(agent_id, team_id, used_slots, email_count, last_offering_at, used_base, used_extra, extra_email_count, slot_type)
                        )
                 SELECT (count(*))::integer AS cnt,
                    min((EXTRACT(epoch FROM a.joined_at))::bigint) FILTER (WHERE (EXISTS ( SELECT 1
                           FROM cand
                          WHERE (((cand.slot_type = 'base'::text) OR a.email_extra_allowed) AND ((r.candidate_id IS NULL) OR (cand.agent_id = r.candidate_id)))))) AS min_wt
                   FROM (call_center.cc_member_attempt a
                     CROSS JOIN LATERAL ( SELECT r0.candidate_id
                           FROM call_center.cc_email_sticky_route(q_1.*, a.sticky_agent_id, a.email_extra_allowed, a.sticky_until, COALESCE(a.weight, 0)) r0(candidate_id, priority)
                          WHERE (a.sticky_agent_id IS NOT NULL)
                        UNION ALL
                         SELECT NULL::integer
                          WHERE (a.sticky_agent_id IS NULL)) r)
                  WHERE ((a.queue_id = q_1.id) AND ((a.channel)::text = 'email'::text) AND ((a.state)::text = 'waiting'::text) AND (a.agent_id IS NULL) AND (a.leaving_at IS NULL) AND (a.email_slot_type IS NULL))) w)
          WHERE ((q_1.type = 11) AND q_1.enabled AND (w.min_wt IS NOT NULL) AND (call_center.cc_email_queue_calendar(q_1.domain_id, q_1.calendar_id) = 'open'::text))
          ORDER BY q_1.priority DESC, w.min_wt, q_1.id
         LIMIT 1024
        )
 ( SELECT q.id,
    q.type,
    (q.strategy)::smallint AS strategy,
    q.team_id,
    q.buckets,
    r.types,
    r.resources,
        CASE
            WHEN (q.type = ANY ('{7,8}'::smallint[])) THEN calend.l
            ELSE r.offset_ids
        END AS offset_ids,
        CASE
            WHEN (q.lim = '-1'::integer) THEN NULL::integer
            ELSE GREATEST(((q.lim - COALESCE(l.usage, (0)::bigint)))::integer, 0)
        END AS lim,
    q.domain_id,
    q.priority,
    q.sticky_agent,
    q.sticky_agent_sec,
    calend.recall_calendar,
    q.wait_between_retries_desc,
    q.strict_circuit,
    q.op AS ins,
    q.min_wt
   FROM (((queues q
     LEFT JOIN calend ON ((calend.queue_id = q.id)))
     LEFT JOIN resources r ON ((q.op AND (r.queue_id = q.id))))
     LEFT JOIN LATERAL ( SELECT count(*) AS usage
           FROM call_center.cc_member_attempt a
          WHERE ((a.queue_id = q.id) AND ((a.state)::text <> 'leaving'::text))) l ON ((q.lim > 0)))
  WHERE ((q.type = 7) OR ((q.type = ANY (ARRAY[1, 6, 9])) AND ((NOT q.ignore_calendar) OR calend.in_calendar OR (calend.in_calendar IS NULL))) OR ((q.type = 8) AND (GREATEST(((q.lim - COALESCE(l.usage, (0)::bigint)))::integer, 0) > 0)) OR ((q.type = 5) AND (NOT q.op)) OR (q.op AND (q.type = ANY (ARRAY[2, 3, 4, 5])) AND (r.* IS NOT NULL)))
  ORDER BY q.domain_id, q.priority DESC, q.op)
UNION ALL
 SELECT e.id,
    (11)::smallint AS type,
    (0)::smallint AS strategy,
    e.team_id,
    ARRAY[ROW(NULL::integer, e.cnt, false)::call_center.cc_sys_distribute_bucket] AS buckets,
    NULL::call_center.cc_sys_distribute_type[] AS types,
    NULL::call_center.cc_sys_distribute_resource[] AS resources,
    NULL::integer[] AS offset_ids,
    NULL::integer AS lim,
    e.domain_id,
    e.priority,
    false AS sticky_agent,
    NULL::integer AS sticky_agent_sec,
    false AS recall_calendar,
    false AS wait_between_retries_desc,
    false AS strict_circuit,
    false AS ins,
    e.min_wt
   FROM email_queues e;


CREATE OR REPLACE PROCEDURE call_center.cc_distribute(IN disable_omnichannel boolean, IN email_queue_batch integer)
    LANGUAGE plpgsql
AS $$
DECLARE
    _email_queues integer[] := '{}';
    _last_queue integer;
    _queue_id integer;
    _q call_center.cc_queue;
    _before call_center.cc_member_attempt;
    _after call_center.cc_member_attempt;
    _agents integer[];
    _queues integer[];
    _buckets integer[];
    _ins boolean[];
    _ids bigint[];
    _resources integer[];
    _groups integer[];
    _comms integer[];
    _reserved integer[];
BEGIN
    IF NOT pg_try_advisory_xact_lock(132132117) THEN
        RAISE EXCEPTION 'LOCK';
    END IF;

    -- Without Email only the one-argument C function is used, so a cc_sql 1.4 rollback keeps working.
    IF coalesce(email_queue_batch, 0) > 0 THEN
        -- Sticky upkeep for a few queues per cycle; the cursor continues the walk in the next cycle.
        INSERT INTO call_center.cc_email_distribution_cursor(singleton) VALUES (true) ON CONFLICT DO NOTHING;
        SELECT c.last_queue_id INTO _last_queue FROM call_center.cc_email_distribution_cursor c WHERE c.singleton FOR UPDATE;
        FOR _q IN
            SELECT q.* FROM call_center.cc_queue q
            WHERE q.type = 11 AND q.enabled AND EXISTS (
                SELECT 1 FROM call_center.cc_member_attempt a
                WHERE a.queue_id = q.id AND a.channel = 'email' AND a.state = 'waiting'
                  AND a.agent_id IS NULL AND a.leaving_at IS NULL AND a.sticky_agent_id IS NOT NULL)
            ORDER BY (q.id <= _last_queue), q.id LIMIT 16
        LOOP
            PERFORM call_center.cc_email_sticky_prepare(_q, ARRAY[]::integer[], least(email_queue_batch, 128), NULL);
            _queue_id := _q.id;
        END LOOP;
        IF _queue_id IS NOT NULL THEN
            UPDATE call_center.cc_email_distribution_cursor c SET last_queue_id = _queue_id WHERE c.singleton;
        END IF;

        SELECT array_agg(x.agent_id), array_agg(x.queue_id), array_agg(x.bucket_id), array_agg(x.ins), array_agg(x.id),
               array_agg(x.resource_id), array_agg(x.resource_group_id), array_agg(x.comm_idx)
        INTO _agents, _queues, _buckets, _ins, _ids, _resources, _groups, _comms
        FROM call_center.cc_sys_distribute(disable_omnichannel, email_queue_batch)
            x (agent_id int, queue_id int, bucket_id int, ins bool, id int8, resource_id int, resource_group_id int, comm_idx int);
        SELECT coalesce(array_agg(q.id), '{}') INTO _email_queues
        FROM call_center.cc_queue q WHERE q.id = ANY (_queues) AND q.type = 11;
    ELSE
        SELECT array_agg(x.agent_id), array_agg(x.queue_id), array_agg(x.bucket_id), array_agg(x.ins), array_agg(x.id),
               array_agg(x.resource_id), array_agg(x.resource_group_id), array_agg(x.comm_idx)
        INTO _agents, _queues, _buckets, _ins, _ids, _resources, _groups, _comms
        FROM call_center.cc_sys_distribute(disable_omnichannel)
            x (agent_id int, queue_id int, bucket_id int, ins bool, id int8, resource_id int, resource_group_id int, comm_idx int);
    END IF;

    with dis as MATERIALIZED (
    select x.*, a.team_id
    from unnest(_agents, _queues, _buckets, _ins, _ids, _resources, _groups, _comms)
             x (agent_id, queue_id, bucket_id, ins, id, resource_id, resource_group_id, comm_idx)
           left join call_center.cc_agent a on a.id= x.agent_id
    where not x.queue_id = any (_email_queues)
      )
           , ins as (
            insert into call_center.cc_member_attempt (channel, member_id, queue_id, resource_id, agent_id, bucket_id, destination,
                                                       communication_idx, member_call_id, team_id, resource_group_id, domain_id, import_id, sticky_agent_id, queue_params, queue_type)
                select case when q.type = 7 then 'task' else 'call' end, --todo
                       dis.id,
                       dis.queue_id,
                       dis.resource_id,
                       dis.agent_id,
                       dis.bucket_id,
                       jsonb_set(x, '{type,channel}'::text[], to_jsonb(c.channel::text)) || jsonb_build_object('name', m.name),
                       dis.comm_idx,
                       uuid_generate_v4(),
                       dis.team_id,
                       dis.resource_group_id,
                       q.domain_id,
                       m.import_id,
                       case when q.type = 5 and q.sticky_agent and m.agent_id notnull then dis.agent_id end,
                       call_center.cc_queue_params(q),
                       q.type
                from dis
                         inner join call_center.cc_queue q on q.id = dis.queue_id
                         inner join call_center.cc_member m on m.id = dis.id
                         inner join lateral jsonb_extract_path(m.communications, (dis.comm_idx)::text) x on true
                         left join call_center.cc_communication c on c.id = (x->'type'->'id')::int
                where dis.ins
        )
    update call_center.cc_member_attempt a
    set agent_id = t.agent_id,
        team_id = t.team_id
      from (
                 select dis.id, dis.agent_id, dis.team_id
                 from dis
                          inner join call_center.cc_agent a on a.id = dis.agent_id
                          left join call_center.cc_queue q on q.id = dis.queue_id
                 where not dis.ins is true
                   and (q.type is null or q.type in (6, 7, 9) or not exists(select 1 from call_center.cc_calls cc where cc.user_id = a.user_id and cc.hangup_at isnull ))
             ) t
    where t.id = a.id
      and a.agent_id isnull;

    -- Email pairs: slot, offering and Sticky are applied by the Email SQL.
    FOR i IN 1 .. coalesce(cardinality(_ids), 0) LOOP
        CONTINUE WHEN _ins[i] OR NOT _queues[i] = ANY (_email_queues);
        SELECT a.* INTO _before FROM call_center.cc_member_attempt a
        WHERE a.id = _ids[i] AND a.queue_id = _queues[i] AND a.queue_type = 11 AND a.channel = 'email'
          AND a.state = 'waiting' AND a.agent_id IS NULL AND a.leaving_at IS NULL AND a.email_slot_type IS NULL;
        CONTINUE WHEN NOT FOUND;
        IF _before.sticky_agent_id IS NOT NULL THEN
            SELECT q.* INTO _q FROM call_center.cc_queue q
            WHERE q.id = _before.queue_id AND q.domain_id = _before.domain_id AND q.type = 11 AND q.enabled;
            CONTINUE WHEN NOT FOUND;
            PERFORM call_center.cc_email_sticky_prepare(_q, ARRAY[_agents[i]], 1, _before.id);
            SELECT a.* INTO _after FROM call_center.cc_member_attempt a WHERE a.id = _before.id;
            -- Sticky state changed after the selection: the letter waits for the next cycle.
            CONTINUE WHEN ROW(_before.sticky_agent_id, _before.sticky_until, _before.weight)
                IS DISTINCT FROM ROW(_after.sticky_agent_id, _after.sticky_until, _after.weight);
        END IF;
        -- The same exclusions as in the selection: agents reserved before this pair.
        _reserved := array_remove(_agents[1:i - 1], NULL);
        PERFORM call_center.cc_email_apply_distributed(_ids[i], _queues[i], _agents[i],
            array_fill(_ids[i], ARRAY[cardinality(_reserved)]), _reserved);
    END LOOP;
END;
$$;

CREATE OR REPLACE PROCEDURE call_center.cc_distribute(IN disable_omnichannel boolean)
    LANGUAGE plpgsql
AS $$
BEGIN
    CALL call_center.cc_distribute(disable_omnichannel, 0);
END;
$$;

-- Drop the legacy allocator only after its caller has been replaced.
DROP FUNCTION IF EXISTS call_center.cc_email_agent_head(integer, bigint[]);
ALTER TABLE call_center.cc_email_distribution_cursor DROP COLUMN IF EXISTS last_agent_id;

COMMIT;
