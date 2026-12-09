-- EM-21: inbound Email distribution to agents — Email limits, base/Extra slots, Sticky and the shared cc_distribute.
-- Applies once on top of EM-19/EM-20 and WTEL-10766.

ALTER TABLE call_center.cc_agent
    ADD COLUMN email_count smallint DEFAULT 1 NOT NULL,
    ADD COLUMN extra_email_count smallint DEFAULT 0 NOT NULL,
    ADD CONSTRAINT cc_agent_email_count_c CHECK (email_count >= 0),
    ADD CONSTRAINT cc_agent_extra_email_count_c CHECK (extra_email_count >= 0);

-- sticky_until: absolute end of waiting for the previous agent of the Thread.
ALTER TABLE call_center.cc_member_attempt
    ADD COLUMN sticky_until timestamp with time zone,
    ADD COLUMN extra_email_count boolean DEFAULT false NOT NULL,
    ADD COLUMN email_slot_type text,
    ADD CONSTRAINT cc_member_attempt_email_slot_c CHECK (
        email_slot_type IS NULL OR
        (channel IS NOT DISTINCT FROM 'email' AND agent_id IS NOT NULL
         AND (email_slot_type = 'base' OR (email_slot_type = 'extra' AND extra_email_count))));

ALTER TABLE call_center.cc_agent_channel
    ADD COLUMN email_idle_since timestamp with time zone;

CREATE TABLE call_center.cc_email_distribution_cursor (
    singleton boolean PRIMARY KEY DEFAULT true CHECK (singleton),
    last_queue_id integer NOT NULL DEFAULT 0 CHECK (last_queue_id >= 0)
);

CREATE OR REPLACE FUNCTION call_center.cc_agent_init_channel() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
        insert into call_center.cc_agent_channel (agent_id, channel, state)
        select new.id, c, 'waiting'
        from unnest('{chat,call,task,out_call,im,email}'::text[]) c;
        RETURN NEW;
    END;
$$;

-- Email channel for existing agents; online follows their chat channel.
INSERT INTO call_center.cc_agent_channel (agent_id, channel, state, online)
SELECT a.id, 'email', 'waiting', coalesce(ch.online, false)
FROM call_center.cc_agent a
         LEFT JOIN call_center.cc_agent_channel ch ON ch.agent_id = a.id AND ch.channel = 'chat'
ON CONFLICT (agent_id, channel) DO NOTHING;

-- An assigned Email does not count as another chat of the agent.
CREATE OR REPLACE FUNCTION call_center.cc_attempt_end_reporting(attempt_id_ bigint, status_ character varying, description_ character varying DEFAULT NULL::character varying, expire_at_ timestamp with time zone DEFAULT NULL::timestamp with time zone, next_offering_at_ timestamp without time zone DEFAULT NULL::timestamp without time zone, sticky_agent_id_ integer DEFAULT NULL::integer, variables_ jsonb DEFAULT NULL::jsonb, max_attempts_ integer DEFAULT 0, wait_between_retries_ integer DEFAULT 60, exclude_dest boolean DEFAULT NULL::boolean, per_number_ boolean DEFAULT false, only_current_communication_ boolean DEFAULT false) RETURNS record
    LANGUAGE plpgsql
    AS $$
declare
    attempt call_center.cc_member_attempt%rowtype;
    agent_timeout_ timestamptz;
    time_ int8 = extract(EPOCH  from now()) * 1000;
    user_id_ int8 = null;
    domain_id_ int8;
    wrap_time_ int;
    other_cnt_ int;
    stop_cause_ varchar;
    agent_channel_ varchar;
begin

    if next_offering_at_ notnull and not attempt.result in ('success', 'cancel', 'canceled_by_timeout') and next_offering_at_ < now() then
        -- todo move to application
        raise exception 'bad parameter: next distribute at';
    end if;


    update call_center.cc_member_attempt
    set state  =  'leaving',
        reporting_at = now(),
        leaving_at = case when leaving_at isnull then now() else leaving_at end,
        result = status_,
        variables = case when variables_ notnull then coalesce(variables::jsonb, '{}') || variables_ else variables end,
        description = description_
    where id = attempt_id_ and state != 'leaving'
    returning * into attempt;

    if attempt.id isnull then
        return null;
--         raise exception  'not found %', attempt_id_;
    end if;

    if attempt.member_id notnull then
        update call_center.cc_member m
        set last_hangup_at  = time_,
            variables = case when variables_ notnull then coalesce(m.variables::jsonb, '{}') || variables_ else m.variables end,
            expire_at = case when expire_at_ isnull then m.expire_at else expire_at_ end,
            agent_id = case when sticky_agent_id_ isnull then m.agent_id else sticky_agent_id_ end,

            stop_at = case when next_offering_at_ notnull or
                                m.stop_at notnull or
                                only_current_communication_ or
                                (not attempt.result in ('success', 'cancel', 'canceled_by_timeout') and
                                 case when per_number_ is true then (attempt.waiting_other_numbers > 0 or (max_attempts_ > 0 and coalesce((m.communications#>(format('{%s,attempts}', attempt.communication_idx::int)::text[]))::int, 0) + 1 < max_attempts_)) else (max_attempts_ > 0 and (m.attempts + 1 < max_attempts_)) end
                                    )
                               then m.stop_at else  attempt.leaving_at end,
            stop_cause = case when next_offering_at_ notnull or
                                   m.stop_at notnull or
                                   only_current_communication_ or
                                   (not attempt.result in ('success', 'cancel', 'canceled_by_timeout') and
                                    case when per_number_ is true then (attempt.waiting_other_numbers > 0 or (max_attempts_ > 0 and coalesce((m.communications#>(format('{%s,attempts}', attempt.communication_idx::int)::text[]))::int, 0) + 1 < max_attempts_)) else (max_attempts_ > 0 and (m.attempts + 1 < max_attempts_)) end
                                       )
                                  then m.stop_cause else  attempt.result end,

            ready_at = (case when next_offering_at_ notnull then (next_offering_at_)::timestamp at time zone tz.names[1]
                            else (now() + (wait_between_retries_ || ' sec')::interval)::timestamptz end)::timestamptz,

            last_agent      = coalesce(attempt.agent_id, m.last_agent),
            communications =  jsonb_set(
                --WTEL-5908
                    case when only_current_communication_
                             then (select jsonb_agg(x || case
                                                             when coalesce((x->>'stop_at')::int8, 0) = 0 and rn - 1 != attempt.communication_idx::int
                                                                 then jsonb_build_object('stop_at', time_)
                                                             else '{}'
                            end order by rn)
                                   from jsonb_array_elements(m.communications) WITH ORDINALITY AS t (x, rn)
                        ) else m.communications end
                , (array[attempt.communication_idx::int])::text[], m.communications->(attempt.communication_idx::int) ||
                                                                   jsonb_build_object('last_activity_at', case when next_offering_at_ notnull then '0'::text::jsonb else time_::text::jsonb end) ||
                                                                   jsonb_build_object('attempt_id', attempt_id_) ||
                                                                   jsonb_build_object('attempts', coalesce((m.communications#>(format('{%s,attempts}', attempt.communication_idx::int)::text[]))::int, 0) + 1) ||
                                                                   case when exclude_dest or
                                                                             (per_number_ is true and coalesce((m.communications#>(format('{%s,attempts}', attempt.communication_idx::int)::text[]))::int, 0) + 1 >= max_attempts_) then jsonb_build_object('stop_at', time_) else '{}'::jsonb end
                ),
            attempts        = m.attempts + 1                     --TODO
        from call_center.cc_member m2
                 left join flow.calendar_timezone_offsets tz on tz.id = m2.sys_offset_id
        where m.id = attempt.member_id and m.id = m2.id
        returning m.stop_cause into stop_cause_;
    end if;

    if attempt.agent_id notnull then
        select a.user_id, a.domain_id, case when a.on_demand then null else coalesce(tm.wrap_up_time, 0) end,
               case when attempt.channel = 'chat' then (select count(1)
                                                        from call_center.cc_member_attempt aa
                                                        where aa.agent_id = attempt.agent_id and aa.id != attempt.id and aa.state != 'leaving'
                                                          and aa.channel != 'email') else 0 end as other
        into user_id_, domain_id_, wrap_time_, other_cnt_
        from call_center.cc_agent a
                 left join call_center.cc_team tm on tm.id = attempt.team_id
        where a.id = attempt.agent_id;

        if other_cnt_ > 0 then
            update call_center.cc_agent_channel c
            set last_bucket_id = coalesce(attempt.bucket_id, last_bucket_id)
            where (c.agent_id, c.channel) = (attempt.agent_id, attempt.channel)
            returning null, channel into agent_timeout_, agent_channel_;
        elseif wrap_time_ > 0 or wrap_time_ isnull then
            update call_center.cc_agent_channel c
            set state = 'wrap_time',
                joined_at = now(),
                timeout = case when wrap_time_ > 0 then now() + (wrap_time_ || ' sec')::interval end,
                last_bucket_id = coalesce(attempt.bucket_id, last_bucket_id)
            where (c.agent_id, c.channel) = (attempt.agent_id, attempt.channel)
            returning timeout, channel into agent_timeout_, agent_channel_;
        else
            update call_center.cc_agent_channel c
            set state = 'waiting',
                joined_at = now(),
                timeout = null,
                last_bucket_id = coalesce(attempt.bucket_id, last_bucket_id),
                queue_id = null
            where (c.agent_id, c.channel) = (attempt.agent_id, attempt.channel)
            returning timeout, channel into agent_timeout_, agent_channel_;
        end if;
    end if;

    return row(call_center.cc_view_timestamp(now()),
        attempt.channel,
        attempt.queue_id,
        attempt.agent_call_id,
        attempt.agent_id,
        user_id_,
        domain_id_,
        call_center.cc_view_timestamp(agent_timeout_),
        stop_cause_,
        attempt.member_id
        );
end;
$$;

-- Confirming a progressive call does not cancel Email attempts of the agent.
CREATE OR REPLACE FUNCTION call_center.cc_confirm_agent_attempt(_agent_id bigint, _attempt_id bigint) RETURNS SETOF character varying
    LANGUAGE plpgsql
    AS $$
BEGIN
    return query update call_center.cc_member_attempt
    set result = case when id = _attempt_id then null else 'cancel' end,
        leaving_at = case when id = _attempt_id then null else now() end,
        answered_at = case when id = _attempt_id then now() end
    where agent_id = _agent_id and channel != 'email' and not exists(
       select 1
       from call_center.cc_member_attempt a
       where a.agent_id = _agent_id and a.channel != 'email' and a.leaving_at notnull and a.result = 'cancel'
       for update
    )
    returning member_call_id;
END;
$$;

-- Calendar state of an Inbound Email Queue: open, closed or invalid. Only open allows assignment.
CREATE OR REPLACE FUNCTION call_center.cc_email_queue_calendar(_domain_id bigint, _calendar_id integer)
    RETURNS text
    LANGUAGE plpgsql
    STABLE
AS $$
DECLARE
    _open boolean;
BEGIN
    IF _calendar_id IS NULL THEN
        RETURN 'invalid';
    END IF;

    SELECT x.accept AND x.excepted IS NULL AND NOT coalesce(x.expire, false)
    INTO _open
    FROM flow.calendar_check_timing(_domain_id, _calendar_id, null)
             AS x (name varchar, excepted varchar, accept bool, expire bool)
    WHERE x.name IS NOT NULL;

    IF NOT FOUND THEN
        RETURN 'invalid';
    END IF;

    RETURN CASE WHEN _open THEN 'open' ELSE 'closed' END;
EXCEPTION
    -- A lock or statement timeout must roll the whole cycle back, not mark the calendar invalid.
    WHEN lock_not_available OR query_canceled OR deadlock_detected THEN
        RAISE;
    WHEN OTHERS THEN
        RETURN 'invalid';
END;
$$;

-- Permanent eligibility only; presence and per-letter base/Extra capacity are separate.
CREATE OR REPLACE FUNCTION call_center.cc_email_agent_assignable(_queue_id integer, _agent_id integer)
    RETURNS boolean
    LANGUAGE sql
    STABLE
AS $$
    SELECT EXISTS (
        SELECT 1
        FROM call_center.cc_queue q
                 JOIN call_center.cc_agent a
                      ON a.domain_id = q.domain_id AND (q.team_id IS NULL OR a.team_id = q.team_id)
        WHERE q.id = _queue_id
          AND a.id = _agent_id
          AND 'email' = ANY (a.allow_channels)
          AND EXISTS (
              SELECT 1
              FROM call_center.cc_queue_skill qs
                       JOIN call_center.cc_skill_in_agent sia ON sia.skill_id = qs.skill_id
              WHERE qs.queue_id = q.id
                AND qs.enabled
                AND sia.agent_id = a.id
                AND sia.enabled
                AND sia.capacity BETWEEN qs.min_capacity AND qs.max_capacity
          )
    )
$$;

CREATE OR REPLACE FUNCTION call_center.cc_email_agent_capacity(_agent_id integer, _extra_allowed boolean DEFAULT false)
    RETURNS TABLE (used_base integer, used_extra integer, used_slots integer, base_limit integer, extra_limit integer,
                   has_slot_type boolean, slot_type text)
    LANGUAGE sql
    STABLE
AS $$
    SELECT u.used_base::integer, u.used_extra::integer, u.used_slots::integer,
           a.email_count::integer, a.extra_email_count::integer,
           a.email_count > 0 OR (_extra_allowed AND a.extra_email_count > 0),
           CASE
               -- An unclassified assignment fails capacity checks instead of being ignored.
               WHEN u.unknown_slots > 0 THEN NULL::text
               WHEN u.used_base < a.email_count THEN 'base'
               WHEN _extra_allowed AND u.used_extra < a.extra_email_count THEN 'extra'
           END
    FROM call_center.cc_agent a
             CROSS JOIN LATERAL (
                 SELECT count(*) FILTER (WHERE ea.email_slot_type = 'base') AS used_base,
                        count(*) FILTER (WHERE ea.email_slot_type = 'extra') AS used_extra,
                        count(*) AS used_slots,
                        count(*) FILTER (WHERE ea.email_slot_type IS NULL OR ea.email_slot_type NOT IN ('base', 'extra')) AS unknown_slots
                 FROM call_center.cc_member_attempt ea
                 WHERE ea.agent_id = a.id AND ea.channel = 'email'
                   AND ea.leaving_at IS NULL AND ea.state <> 'leaving'
             ) u
    WHERE a.id = _agent_id
$$;

CREATE OR REPLACE FUNCTION call_center.cc_email_sticky_wait_sec(_payload jsonb)
    RETURNS integer
    LANGUAGE plpgsql
    IMMUTABLE
AS $$
DECLARE
    _value jsonb := _payload -> 'sticky_agent_sec';
    _seconds numeric;
BEGIN
    IF jsonb_typeof(_value) IS DISTINCT FROM 'number' THEN
        RETURN 30;
    END IF;
    _seconds := _value::numeric;
    IF _seconds <> trunc(_seconds) OR _seconds < -2147483648 OR _seconds > 2147483647 THEN
        RETURN 30;
    END IF;
    -- Preserve signed-int32 nonpositive settings as no-wait; validate before casting.
    RETURN greatest(_seconds, 0)::integer;
END;
$$;

CREATE OR REPLACE FUNCTION call_center.cc_email_try_assign(_attempt_id bigint, _queue_id integer, _agent_id integer)
    RETURNS boolean
    LANGUAGE plpgsql
AS $$
DECLARE
    _q         call_center.cc_queue;
    _att       call_center.cc_member_attempt;
    _team_id   integer;
    _status_id integer;
    _system    boolean;
    _slot      text;
    _wait      integer;
BEGIN
    SELECT q.* INTO _q FROM call_center.cc_queue q
    WHERE q.id = _queue_id AND q.type = 11 AND q.enabled FOR SHARE SKIP LOCKED;
    IF NOT FOUND THEN
        RETURN false;
    END IF;
    PERFORM 1 FROM flow.calendar c WHERE c.id = _q.calendar_id FOR SHARE SKIP LOCKED;
    IF NOT FOUND OR call_center.cc_email_queue_calendar(_q.domain_id, _q.calendar_id) <> 'open' THEN
        RETURN false;
    END IF;

    SELECT a.* INTO _att FROM call_center.cc_member_attempt a
    WHERE a.id = _attempt_id AND a.queue_id = _q.id AND a.domain_id = _q.domain_id
      AND a.channel = 'email' AND a.queue_type = 11 AND a.state = 'waiting'
      AND a.agent_id IS NULL AND a.leaving_at IS NULL AND a.email_slot_type IS NULL
        FOR UPDATE SKIP LOCKED;
    IF NOT FOUND THEN
        RETURN false;
    END IF;

    _wait := call_center.cc_email_sticky_wait_sec(_q.payload);
    IF _att.sticky_agent_id IS NOT NULL AND (
        NOT _q.sticky_agent OR _att.sticky_agent_id <> _agent_id OR _att.sticky_until IS NULL
        OR (_wait > 0 AND _att.sticky_until <= clock_timestamp())
        OR (_wait = 0 AND _att.sticky_until < transaction_timestamp())
    ) THEN
        RETURN false;
    END IF;

    -- Serialize all assignments of this agent: agent before Email channel.
    SELECT a.status_id INTO _status_id FROM call_center.cc_agent a
    WHERE a.id = _agent_id FOR SHARE SKIP LOCKED;
    IF NOT FOUND THEN
        RETURN false;
    END IF;
    PERFORM 1 FROM call_center.cc_agent_channel ch
    WHERE ch.agent_id = _agent_id AND ch.channel = 'email' FOR UPDATE SKIP LOCKED;
    IF NOT FOUND THEN
        RETURN false;
    END IF;

    -- Keep a qualifying skill pair and online preset stable until commit.
    IF _status_id IS NOT NULL THEN
        SELECT os.is_system INTO _system FROM call_center.cc_online_skills os
        WHERE os.id = _status_id FOR SHARE SKIP LOCKED;
        IF NOT FOUND THEN
            RETURN false;
        END IF;
    END IF;
    IF _status_id IS NULL OR _system IS TRUE THEN
        PERFORM 1
        FROM call_center.cc_queue_skill qs
                 JOIN call_center.cc_skill_in_agent sia ON sia.skill_id = qs.skill_id
        WHERE qs.queue_id = _q.id AND qs.enabled
          AND sia.agent_id = _agent_id AND sia.enabled
          AND sia.capacity BETWEEN qs.min_capacity AND qs.max_capacity
        LIMIT 1 FOR SHARE OF qs, sia SKIP LOCKED;
    ELSE
        PERFORM 1
        FROM call_center.cc_queue_skill qs
                 JOIN call_center.cc_skill_in_agent sia ON sia.skill_id = qs.skill_id
                 JOIN call_center.cc_skills_in_online_skills sp
                      ON sp.online_skill_id = _status_id AND sp.skill_id = sia.skill_id
        WHERE qs.queue_id = _q.id AND qs.enabled
          AND sia.agent_id = _agent_id AND sia.enabled
          AND sia.capacity BETWEEN qs.min_capacity AND qs.max_capacity
        LIMIT 1 FOR SHARE OF qs, sia, sp SKIP LOCKED;
    END IF;
    IF NOT FOUND THEN
        RETURN false;
    END IF;

    SELECT c.team_id, c.slot_type INTO _team_id, _slot
    FROM call_center.cc_email_queue_candidates(_q.id, _agent_id, _att.extra_email_count) c;
    IF NOT FOUND THEN
        RETURN false;
    END IF;

    UPDATE call_center.cc_member_attempt a
    SET state = 'offering', agent_id = _agent_id, team_id = _team_id, email_slot_type = _slot,
        offering_at = now(), last_state_change = now(),
        offered_agent_ids = CASE WHEN _agent_id = ANY (a.offered_agent_ids) THEN a.offered_agent_ids
                                ELSE array_append(a.offered_agent_ids, _agent_id) END
    WHERE a.id = _att.id AND a.queue_id = _q.id AND a.domain_id = _q.domain_id
      AND a.channel = 'email' AND a.queue_type = 11 AND a.state = 'waiting'
      AND a.agent_id IS NULL AND a.leaving_at IS NULL AND a.email_slot_type IS NULL
      AND (a.sticky_agent_id IS NULL OR
           (a.sticky_agent_id = _agent_id AND a.sticky_until IS NOT NULL
            AND ((_wait = 0 AND a.sticky_until >= transaction_timestamp())
                 OR (_wait > 0 AND a.sticky_until > clock_timestamp()))));
    IF NOT FOUND THEN
        RETURN false;
    END IF;

    UPDATE call_center.cc_agent_channel SET last_offering_at = now()
    WHERE agent_id = _agent_id AND channel = 'email';
    RETURN true;
END;
$$;

-- Temporary High until the business value is confirmed.
CREATE OR REPLACE FUNCTION call_center.cc_email_high_priority()
    RETURNS integer
    LANGUAGE sql
    STABLE
AS $$
    SELECT 10
$$;

-- Web presence, as the generic distribution requires for queue types from 6.
CREATE OR REPLACE FUNCTION call_center.cc_email_web_present(_user_id bigint)
    RETURNS boolean
    LANGUAGE sql
    STABLE
AS $$
    SELECT EXISTS (SELECT 1 FROM directory.wbt_user_presence p
                   WHERE p.user_id = _user_id AND p.status = 'web' AND p.open > 0)
$$;

CREATE OR REPLACE FUNCTION call_center.cc_email_queue_candidates(
    _queue_id integer, _agent_id integer DEFAULT NULL, _extra_allowed boolean DEFAULT false)
    RETURNS TABLE (agent_id integer, team_id integer, used_slots integer, email_count integer,
                   last_offering_at timestamp with time zone, used_base integer, used_extra integer,
                   extra_email_count integer, slot_type text)
    LANGUAGE sql
    STABLE
AS $$
    SELECT a.id, a.team_id, c.used_slots, c.base_limit, ch.last_offering_at,
           c.used_base, c.used_extra, c.extra_limit, c.slot_type
    FROM call_center.cc_queue q
             JOIN call_center.cc_agent a
                  ON a.domain_id = q.domain_id AND (q.team_id IS NULL OR a.team_id = q.team_id)
             JOIN call_center.cc_agent_channel ch ON ch.agent_id = a.id AND ch.channel = 'email'
             LEFT JOIN call_center.cc_online_skills os ON os.id = a.status_id
             CROSS JOIN LATERAL call_center.cc_email_agent_capacity(a.id, _extra_allowed) c
    WHERE q.id = _queue_id AND q.type = 11 AND q.enabled
      AND (_agent_id IS NULL OR a.id = _agent_id)
      AND a.status = 'online' AND ch.online AND call_center.cc_email_web_present(a.user_id)
      AND 'email' = ANY (a.allow_channels)
      AND c.slot_type IS NOT NULL
      AND EXISTS (
          SELECT 1
          FROM call_center.cc_queue_skill qs
                   JOIN call_center.cc_skill_in_agent sia ON sia.skill_id = qs.skill_id
          WHERE qs.queue_id = q.id AND qs.enabled
            AND sia.agent_id = a.id AND sia.enabled
            AND sia.capacity BETWEEN qs.min_capacity AND qs.max_capacity
            AND (a.status_id IS NULL OR os.is_system IS TRUE OR EXISTS (
                SELECT 1 FROM call_center.cc_skills_in_online_skills sp
                WHERE sp.online_skill_id = a.status_id AND sp.skill_id = sia.skill_id
            ))
      )
    ORDER BY c.used_slots, ch.last_offering_at NULLS FIRST, a.id
$$;

CREATE OR REPLACE FUNCTION call_center.cc_email_sticky_prepare(
    _queue call_center.cc_queue, _candidates integer[], _limit integer, _attempt_id bigint DEFAULT NULL)
    RETURNS boolean
    LANGUAGE plpgsql
AS $$
DECLARE
    _q          call_center.cc_queue;
    _att        call_center.cc_member_attempt;
    _wait       integer;
    _ignore     boolean;
    _eligible   boolean;
    _configured boolean;
    _online     boolean;
    _slot       text;
    _until      timestamp with time zone;
    _now        timestamp with time zone := clock_timestamp();
    _candidate  integer;
    _weight     integer;
    _n          integer := 0;
BEGIN
    IF coalesce(_limit, 0) <= 0 THEN
        RETURN false;
    END IF;

    SELECT q.* INTO _q FROM call_center.cc_queue q
    WHERE q.id = _queue.id AND q.domain_id = _queue.domain_id AND q.type = 11 AND q.enabled
        FOR SHARE SKIP LOCKED;
    IF NOT FOUND THEN
        RETURN false;
    END IF;
    PERFORM 1 FROM flow.calendar c WHERE c.id = _q.calendar_id FOR SHARE SKIP LOCKED;
    IF NOT FOUND OR call_center.cc_email_queue_calendar(_q.domain_id, _q.calendar_id) <> 'open' THEN
        RETURN false;
    END IF;

    _wait := call_center.cc_email_sticky_wait_sec(_q.payload);
    _ignore := CASE WHEN jsonb_typeof(_q.payload -> 'sticky_ignore_status') = 'boolean'
                    THEN (_q.payload ->> 'sticky_ignore_status')::boolean ELSE false END;

    -- _candidates is retained for SQL compatibility, not used as authoritative agent state.
    -- Only actionable rows: unchanged full/offline waiters must not consume the entire batch.
    FOR _att IN
        SELECT w.*
        FROM call_center.cc_member_attempt w
                 LEFT JOIN call_center.cc_agent ag ON ag.id = w.sticky_agent_id
                 LEFT JOIN call_center.cc_agent_channel ch ON ch.agent_id = ag.id AND ch.channel = 'email'
        WHERE w.queue_id = _q.id AND w.domain_id = _q.domain_id
          AND (_attempt_id IS NULL OR w.id = _attempt_id)
          AND w.channel = 'email' AND w.queue_type = 11 AND w.state = 'waiting'
          AND w.agent_id IS NULL AND w.leaving_at IS NULL
          AND (w.sticky_until IS NULL OR
              (w.sticky_agent_id IS NOT NULL AND (
                  NOT _q.sticky_agent
                  OR NOT call_center.cc_email_agent_assignable(_q.id, w.sticky_agent_id)
                  OR NOT coalesce(ag.email_count > 0 OR (w.extra_email_count AND ag.extra_email_count > 0), false)
                  OR (NOT _ignore AND NOT coalesce(ag.status = 'online' AND ch.online AND call_center.cc_email_web_present(ag.user_id), false))
                  OR (_wait > 0 AND w.sticky_until <= _now)
                  OR _wait <= 0
              )))
        ORDER BY w.sticky_until NULLS LAST, w.weight DESC, w.joined_at, w.id
        LIMIT _limit
            FOR UPDATE OF w SKIP LOCKED
    LOOP
        _now := clock_timestamp();
        _candidate := _att.sticky_agent_id;
        _until := coalesce(_att.sticky_until, _now);
        _weight := _att.weight;

        IF NOT _q.sticky_agent OR _candidate IS NULL THEN
            _candidate := NULL; -- R1/R2, no automatic Thread lookup or priority change.
        ELSE
            SELECT call_center.cc_email_agent_assignable(_q.id, ag.id), c.has_slot_type,
                   ag.status = 'online' AND coalesce(ch.online, false) AND call_center.cc_email_web_present(ag.user_id), c.slot_type
            INTO _eligible, _configured, _online, _slot
            FROM call_center.cc_agent ag
                     CROSS JOIN LATERAL call_center.cc_email_agent_capacity(ag.id, _att.extra_email_count) c
                     LEFT JOIN call_center.cc_agent_channel ch ON ch.agent_id = ag.id AND ch.channel = 'email'
            WHERE ag.id = _candidate;

            IF NOT FOUND OR NOT _eligible OR NOT _configured THEN
                _candidate := NULL; -- Permanent/configuration fallback is not R5.
                _until := _now;
            ELSIF NOT _online AND NOT _ignore THEN
                _candidate := NULL; -- R5.
                _until := _now;
                _weight := greatest(_weight, call_center.cc_email_high_priority());
            ELSIF _att.sticky_until IS NULL AND _wait > 0 THEN
                _until := _now + make_interval(secs => _wait);
            ELSIF (_wait > 0 AND _until <= _now) OR
                  (_wait <= 0 AND ((_att.sticky_until IS NOT NULL AND _att.sticky_until < transaction_timestamp())
                                  OR NOT _online OR _slot IS NULL)) THEN
                _candidate := NULL;
                _until := _now;
                _weight := greatest(_weight, call_center.cc_email_high_priority());
            END IF;
        END IF;

        UPDATE call_center.cc_member_attempt
        SET sticky_agent_id = _candidate, sticky_until = _until, weight = _weight
        WHERE id = _att.id;
        _n := _n + 1;
    END LOOP;

    -- A false result does not block priority-0 work behind pending Sticky upkeep.
    RETURN _n < _limit;
END;
$$;

CREATE OR REPLACE FUNCTION call_center.cc_email_sticky_route(
    _queue call_center.cc_queue, _candidate integer, _extra_allowed boolean,
    _until timestamp with time zone, _priority integer)
    RETURNS TABLE (candidate_id integer, priority integer)
    LANGUAGE sql
    STABLE
AS $$
    SELECT CASE
               WHEN e.cancelled OR e.expired THEN NULL::integer
               ELSE _candidate
           END,
           CASE WHEN NOT e.cancelled AND e.expired THEN greatest(_priority, call_center.cc_email_high_priority()) ELSE _priority END
    FROM (
        SELECT NOT coalesce(_queue.sticky_agent, false) OR _candidate IS NULL
                   OR NOT call_center.cc_email_agent_assignable(_queue.id, _candidate)
                   OR NOT coalesce(a.email_count > 0 OR (_extra_allowed AND a.extra_email_count > 0), false)
                   AS cancelled,
               (NOT p.ignore_status AND NOT coalesce(a.status = 'online' AND ch.online AND call_center.cc_email_web_present(a.user_id), false))
                   OR (p.wait_sec > 0 AND _until <= clock_timestamp())
                   OR (p.wait_sec = 0 AND (
                       _until < transaction_timestamp()
                       OR NOT coalesce(a.status = 'online' AND ch.online AND call_center.cc_email_web_present(a.user_id), false)
                       OR NOT EXISTS (SELECT 1 FROM call_center.cc_email_agent_capacity(a.id, _extra_allowed) c
                                      WHERE c.slot_type IS NOT NULL)
                   )) AS expired
        FROM (SELECT call_center.cc_email_sticky_wait_sec(_queue.payload) AS wait_sec,
                     CASE WHEN jsonb_typeof(_queue.payload -> 'sticky_ignore_status') = 'boolean'
                          THEN (_queue.payload ->> 'sticky_ignore_status')::boolean ELSE false END AS ignore_status) p
                 LEFT JOIN call_center.cc_agent a ON a.id = _candidate
                 LEFT JOIN call_center.cc_agent_channel ch ON ch.agent_id = a.id AND ch.channel = 'email'
    ) e
$$;

DROP FUNCTION IF EXISTS call_center.cc_distribute_inbound_email_to_queue(uuid, bigint, bigint, integer, integer);

CREATE OR REPLACE FUNCTION call_center.cc_distribute_inbound_email_to_queue(
    _event_id uuid, _domain_id bigint, _thread_id bigint, _queue_id integer,
    _priority integer DEFAULT 0, _sticky_agent_id integer DEFAULT 0,
    _extra_email_count boolean DEFAULT false, _from_address text DEFAULT '')
    RETURNS TABLE (join_result text, join_attempt_id bigint, join_queue_id integer, join_requested_queue_id integer)
    LANGUAGE plpgsql
AS $$
DECLARE
    _queue         call_center.cc_queue;
    _call_id       varchar := _thread_id::text;
    _attempt_id    bigint;
    _attempt_queue integer;
    _candidate     integer;
    _address       text := lower(btrim(coalesce(_from_address, '')));
    _result        text;
BEGIN
    -- A Thread that is already queued keeps its attempt, whatever queue is requested.
    SELECT a.id, a.queue_id INTO _attempt_id, _attempt_queue
    FROM call_center.cc_member_attempt a
    WHERE a.domain_id = _domain_id AND a.member_call_id = _call_id
      AND a.channel = 'email' AND a.leaving_at IS NULL;
    IF FOUND THEN
        RETURN QUERY SELECT 'already_active'::text, _attempt_id, _attempt_queue, _queue_id;
        RETURN;
    END IF;

    SELECT * INTO _queue FROM call_center.cc_queue q WHERE q.id = _queue_id AND q.domain_id = _domain_id FOR SHARE;
    IF NOT FOUND THEN
        RAISE EXCEPTION USING ERRCODE = 'EMQNF', MESSAGE = format('email join: queue %s not found', _queue_id);
    END IF;
    IF _queue.type <> 11 THEN
        RAISE EXCEPTION USING ERRCODE = 'EMQTP',
            MESSAGE = format('email join: queue %s is not an inbound email queue', _queue_id);
    END IF;
    IF NOT _queue.enabled THEN
        RAISE EXCEPTION USING ERRCODE = 'EMQDS',
            MESSAGE = format('email join: queue %s is disabled', _queue_id);
    END IF;

    -- Presence and available base/Extra capacity are checked by the allocator.
    IF _queue.sticky_agent AND coalesce(_sticky_agent_id, 0) > 0
        AND call_center.cc_email_agent_assignable(_queue.id, _sticky_agent_id) THEN
        _candidate := _sticky_agent_id;
    END IF;

    FOR _try IN 1..3 LOOP
        INSERT INTO call_center.cc_member_attempt
            (domain_id, channel, state, queue_id, member_call_id, weight, destination, queue_params, queue_type,
             sticky_agent_id, extra_email_count)
        VALUES (_domain_id, 'email', 'waiting', _queue.id, _call_id, _priority,
                -- MemberCommunication as in IM: sender address and the Thread.
                jsonb_build_object('destination', _address, 'thread', jsonb_build_object('id', _call_id)),
                call_center.cc_queue_params(_queue), _queue.type, _candidate, _extra_email_count)
        ON CONFLICT (domain_id, member_call_id) WHERE channel = 'email' AND leaving_at IS NULL DO NOTHING
        RETURNING id, queue_id INTO _attempt_id, _attempt_queue;

        IF FOUND THEN
            _result := 'created';
            EXIT;
        END IF;

        SELECT a.id, a.queue_id INTO _attempt_id, _attempt_queue
        FROM call_center.cc_member_attempt a
        WHERE a.domain_id = _domain_id AND a.member_call_id = _call_id
          AND a.channel = 'email' AND a.leaving_at IS NULL;
        IF FOUND THEN
            _result := 'already_active';
            EXIT;
        END IF;
    END LOOP;

    IF _result IS NULL THEN
        RAISE EXCEPTION USING ERRCODE = '40001', MESSAGE = 'email join: active attempt kept changing';
    END IF;

    RETURN QUERY SELECT _result, _attempt_id, _attempt_queue, _queue_id;
END;
$$;

CREATE OR REPLACE FUNCTION call_center.cc_email_agent_strategy_refresh(
    _agent_id integer, _taken_at timestamp with time zone DEFAULT NULL)
    RETURNS void
    LANGUAGE plpgsql
AS $$
BEGIN
    IF coalesce(_agent_id, 0) <= 0 THEN
        RAISE EXCEPTION USING ERRCODE = '22023', MESSAGE = 'email strategy: positive agent ID is required';
    END IF;
    -- Caller holds agent/Email-channel locks before changing the slot ledger.
    UPDATE call_center.cc_agent_channel ch
    SET email_idle_since = CASE WHEN c.used_slots > 0 THEN NULL
                                ELSE coalesce(ch.email_idle_since, now()) END,
        last_bridged_at = CASE WHEN _taken_at IS NULL THEN ch.last_bridged_at
                               ELSE greatest(ch.last_bridged_at, _taken_at) END
    FROM call_center.cc_email_agent_capacity(_agent_id, true) c
    WHERE ch.agent_id = _agent_id AND ch.channel = 'email';
END;
$$;

CREATE OR REPLACE FUNCTION call_center.cc_email_apply_distributed(
    _attempt_id bigint, _queue_id integer, _agent_id integer)
    RETURNS TABLE (result text, queue_id integer, attempt_id bigint, agent_id integer)
    LANGUAGE plpgsql
AS $$
BEGIN
    IF coalesce(_attempt_id, 0) <= 0 OR coalesce(_queue_id, 0) <= 0 OR coalesce(_agent_id, 0) <= 0 THEN
        RAISE EXCEPTION USING ERRCODE = '22023', MESSAGE = 'email distribution: positive attempt, queue and agent IDs are required';
    END IF;
    IF call_center.cc_email_try_assign(_attempt_id, _queue_id, _agent_id) THEN
        PERFORM call_center.cc_email_agent_strategy_refresh(_agent_id);
        RETURN QUERY SELECT 'assigned'::text, _queue_id, _attempt_id, _agent_id;
    ELSE
        RETURN QUERY SELECT 'no_agent'::text, _queue_id, _attempt_id, NULL::integer;
    END IF;
END;
$$;

-- Append-only Agent read mapping; existing view columns retain their positions.
CREATE OR REPLACE VIEW call_center.cc_agent_list AS
 SELECT a.domain_id,
    a.id,
    (COALESCE(ct.name, ((ct.username)::text COLLATE "default")))::character varying AS name,
    a.status,
    a.description,
    ((date_part('epoch'::text, a.last_state_change) * (1000)::double precision))::bigint AS last_status_change,
    (date_part('epoch'::text, (now() - a.last_state_change)))::bigint AS status_duration,
    a.progressive_count,
    ch.x AS channel,
    (json_build_object('id', ct.id, 'name', COALESCE(ct.name, (ct.username)::text)))::jsonb AS "user",
    call_center.cc_get_lookup((a.greeting_media_id)::bigint, g.name) AS greeting_media,
    a.allow_channels,
    a.chat_count,
    ( SELECT jsonb_agg(sag."user") AS jsonb_agg
           FROM call_center.cc_agent_with_user sag
          WHERE (sag.id = ANY (a.supervisor_ids))) AS supervisor,
    ( SELECT jsonb_agg(call_center.cc_get_lookup(aud.id, (COALESCE(aud.name, (aud.username)::text))::character varying)) AS jsonb_agg
           FROM directory.wbt_user aud
          WHERE (aud.id = ANY (a.auditor_ids))) AS auditor,
    call_center.cc_get_lookup(t.id, t.name) AS team,
    call_center.cc_get_lookup((r.id)::bigint, r.name) AS region,
    a.supervisor AS is_supervisor,
    ( SELECT jsonb_agg(call_center.cc_get_lookup((sa.skill_id)::bigint, cs.name)) AS jsonb_agg
           FROM (call_center.cc_skill_in_agent sa
             JOIN call_center.cc_skill cs ON ((sa.skill_id = cs.id)))
          WHERE (sa.agent_id = a.id)) AS skills,
    a.team_id,
    a.region_id,
    a.supervisor_ids,
    a.auditor_ids,
    a.user_id,
    ct.extension,
    a.task_count,
    a.screen_control,
    (t.screen_control IS FALSE) AS allow_set_screen_control,
    row_number() OVER (PARTITION BY a.domain_id ORDER BY
        CASE
            WHEN ((a.status)::text = 'online'::text) THEN 0
            WHEN ((a.status)::text = 'pause'::text) THEN 1
            WHEN ((a.status)::text = 'offline'::text) THEN 2
            ELSE 3
        END, COALESCE(ct.name, (ct.username)::text)) AS "position",
    COALESCE(( SELECT array_agg(status.open) AS array_agg
           FROM ( SELECT 'dnd'::name AS "?column?"
                   FROM directory.wbt_user_status stt
                  WHERE ((stt.user_id = a.user_id) AND stt.dnd)
                UNION ALL
                ( SELECT stt.status
                   FROM directory.wbt_user_presence stt
                  WHERE ((stt.user_id = a.user_id) AND (stt.status IS NOT NULL) AND (stt.open > 0))
                  ORDER BY stt.prior, stt.status)) status(open)), '{}'::name[]) AS user_presence_status,
    a.extra_chat_count,
    COALESCE(a.status_payload, (os.name)::character varying, ''::character varying) AS status_type,
    (ct.deleted_at IS NOT NULL) AS user_deactivated,
    a.email_count,
    a.extra_email_count
   FROM ((((((call_center.cc_agent a
     LEFT JOIN directory.wbt_user ct ON ((ct.id = a.user_id)))
     LEFT JOIN storage.media_files g ON ((g.id = a.greeting_media_id)))
     LEFT JOIN call_center.cc_team t ON ((t.id = a.team_id)))
     LEFT JOIN flow.region r ON ((r.id = a.region_id)))
     LEFT JOIN LATERAL ( SELECT jsonb_agg(json_build_object('channel', c.channel, 'online', true, 'state', c.state, 'joined_at', ((date_part('epoch'::text, c.joined_at) * (1000)::double precision))::bigint)) AS x
           FROM call_center.cc_agent_channel c
          WHERE (c.agent_id = a.id)) ch ON (true))
     LEFT JOIN call_center.cc_online_skills os ON (((a.status_id IS NOT NULL) AND (a.status_id = os.id) AND (os.is_system IS FALSE))));

CREATE OR REPLACE VIEW call_center.cc_agent_in_queue_view AS
 WITH users_with_calls AS (
         SELECT DISTINCT c.user_id
           FROM call_center.cc_calls c
          WHERE ((c.user_id IS NOT NULL) AND (((c.hangup_at IS NULL) AND (NOT (EXISTS ( SELECT 1
                   FROM call_center.cc_calls cc
                  WHERE ((cc.parent_id = c.id) AND (cc.hangup_at IS NOT NULL)))))) OR ((c.hangup_at IS NOT NULL) AND (c.attempt_id IS NOT NULL) AND (EXISTS ( SELECT 1
                   FROM call_center.cc_agent_channel ch
                  WHERE ((ch.agent_id = c.agent_id) AND ((ch.channel)::text = ANY (ARRAY[('call'::character varying)::text, ('out_call'::character varying)::text])) AND ((ch.state)::text = 'processing'::text)))))))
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
            WHEN (q.min_online_agents > 0) THEN GREATEST(((COALESCE(array_length(a.agent_p_ids, 1), 0) + COALESCE(array_length(a.agent_on_ids, 1), 0)) - q.min_online_agents), 0)
            ELSE NULL::integer
        END, 'busy', COALESCE(array_length(a.agent_b_ids, 1), 0)) AS agents,
    q.max_member_limit
   FROM (( SELECT call_center.cc_get_lookup((q_1.id)::bigint, q_1.name) AS queue,
            q_1.priority,
            q_1.type,
            q_1.strategy,
            q_1.enabled,
            COALESCE(((q_1.payload -> 'min_online_agents'::text))::integer, 0) AS min_online_agents,
            COALESCE(((q_1.payload -> 'max_member_limit'::text))::integer, 0) AS max_member_limit,
            COALESCE(sum(cqs.member_count), (0)::bigint) AS count_members,
                CASE
                    WHEN (q_1.type = ANY (ARRAY[1, 6])) THEN ( SELECT count(*) AS count
                       FROM call_center.cc_member_attempt a_1_1
                      WHERE ((a_1_1.queue_id = q_1.id) AND ((a_1_1.state)::text = ANY (ARRAY[('wait_agent'::character varying)::text, ('offering'::character varying)::text])) AND (a_1_1.leaving_at IS NULL)))
                    WHEN (q_1.type = 11) THEN ( SELECT count(*) AS count
                       FROM call_center.cc_member_attempt a_1_1
                      WHERE ((a_1_1.queue_id = q_1.id) AND (a_1_1.agent_id IS NULL) AND ((a_1_1.state)::text = 'waiting'::text) AND (a_1_1.leaving_at IS NULL)))
                    ELSE COALESCE(sum(cqs.member_waiting), (0)::bigint)
                END AS waiting_members,
            ( SELECT count(*) AS count
                   FROM call_center.cc_member_attempt a_1_1
                  WHERE (a_1_1.queue_id = q_1.id)) AS active_members,
            q_1.id AS queue_id,
            q_1.name AS queue_name,
            q_1.team_id,
            a_1.domain_id,
            a_1.id AS agent_id,
                CASE
                    WHEN ((q_1.type >= 0) AND (q_1.type <= 5)) THEN 'call'::text
                    WHEN (q_1.type = 6) THEN 'chat'::text
                    WHEN (q_1.type = 11) THEN 'email'::text
                    ELSE 'task'::text
                END AS chan_name
           FROM ((call_center.cc_agent a_1
             JOIN call_center.cc_queue q_1 ON ((q_1.domain_id = a_1.domain_id)))
             LEFT JOIN call_center.cc_queue_statistics cqs ON ((q_1.id = cqs.queue_id)))
          WHERE (((q_1.team_id IS NULL) OR (a_1.team_id = q_1.team_id)) AND (EXISTS ( SELECT qs.queue_id
                   FROM (call_center.cc_queue_skill qs
                     JOIN call_center.cc_skill_in_agent csia ON ((csia.skill_id = qs.skill_id)))
                  WHERE (qs.enabled AND csia.enabled AND (csia.agent_id = a_1.id) AND (qs.queue_id = q_1.id) AND (csia.capacity >= qs.min_capacity) AND (csia.capacity <= qs.max_capacity)))))
          GROUP BY a_1.id, q_1.id, q_1.priority) q
     LEFT JOIN LATERAL ( SELECT DISTINCT array_agg(DISTINCT a_1.id) FILTER (WHERE (((a_1.status)::text = 'online'::text) AND ((a_1.status_id IS NULL) OR (sp.is_system IS TRUE) OR (spp.skill_id IS NOT NULL)))) AS agent_on_ids,
            array_agg(DISTINCT a_1.id) FILTER (WHERE ((a_1.status)::text = 'offline'::text)) AS agent_off_ids,
            array_agg(DISTINCT a_1.id) FILTER (WHERE ((a_1.status)::text = ANY (ARRAY[('pause'::character varying)::text, ('break_out'::character varying)::text]))) AS agent_p_ids,
            array_agg(DISTINCT a_1.id) FILTER (WHERE (((a_1.status)::text = 'online'::text) AND ((a_1.status_id IS NULL) OR (sp.is_system IS TRUE) OR (spp.skill_id IS NOT NULL)) AND
                CASE
                    WHEN ((ac.channel)::text = 'email'::text) THEN (ac.online AND (('email'::character varying)::text = ANY ((a_1.allow_channels)::text[])) AND EXISTS (
                        SELECT 1 FROM call_center.cc_email_agent_capacity(a_1.id, true) ec
                        WHERE ec.slot_type IS NOT NULL))
                    ELSE (((ac.state)::text = 'waiting'::text) AND ((ac_call.user_id IS NULL) OR ((ac.channel)::text = ANY (ARRAY['chat'::text, 'task'::text]))))
                END)) AS free,
            array_agg(DISTINCT a_1.id) FILTER (WHERE (((a_1.status)::text = 'online'::text) AND ((a_1.status_id IS NULL) OR (sp.is_system IS TRUE) OR (spp.skill_id IS NOT NULL)) AND (ac_call.user_id IS NOT NULL))) AS agent_b_ids,
            array_agg(DISTINCT a_1.id) AS total
           FROM ((((((call_center.cc_agent a_1
             JOIN call_center.cc_agent_channel ac ON (((ac.agent_id = a_1.id) AND ((ac.channel)::text = q.chan_name))))
             LEFT JOIN users_with_calls ac_call ON ((ac_call.user_id = a_1.user_id)))
             JOIN call_center.cc_queue_skill qs ON (((qs.queue_id = q.queue_id) AND qs.enabled)))
             JOIN call_center.cc_skill_in_agent sia ON (((sia.agent_id = a_1.id) AND sia.enabled)))
             LEFT JOIN call_center.cc_online_skills sp ON (((sp.id = a_1.status_id) AND ((a_1.status)::text = 'online'::text))))
             LEFT JOIN call_center.cc_skills_in_online_skills spp ON (((spp.online_skill_id = a_1.status_id) AND (spp.skill_id = sia.skill_id) AND ((a_1.status)::text = 'online'::text))))
          WHERE ((a_1.domain_id = q.domain_id) AND ((q.team_id IS NULL) OR (a_1.team_id = q.team_id)) AND (qs.skill_id = sia.skill_id) AND (sia.capacity >= qs.min_capacity) AND (sia.capacity <= qs.max_capacity))
          GROUP BY ROLLUP(q.queue_id)) a ON (true));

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
                          WHERE (((cand.slot_type = 'base'::text) OR a.extra_email_count) AND ((r.candidate_id IS NULL) OR (cand.agent_id = r.candidate_id)))))) AS min_wt
                   FROM (call_center.cc_member_attempt a
                     CROSS JOIN LATERAL ( SELECT r0.candidate_id
                           FROM call_center.cc_email_sticky_route(q_1.*, a.sticky_agent_id, a.extra_email_count, a.sticky_until, COALESCE(a.weight, 0)) r0(candidate_id, priority)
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
        PERFORM call_center.cc_email_apply_distributed(_ids[i], _queues[i], _agents[i]);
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

-- Used Email slots of an agent.
CREATE INDEX IF NOT EXISTS cc_member_attempt_email_agent_idx
    ON call_center.cc_member_attempt (agent_id) INCLUDE (state)
    WHERE channel = 'email' AND agent_id IS NOT NULL AND leaving_at IS NULL;

-- General order of waiting Emails of a Queue: High, then oldest.
CREATE INDEX IF NOT EXISTS cc_member_attempt_email_queue_idx
    ON call_center.cc_member_attempt (queue_id, weight DESC, joined_at, id)
    WHERE channel = 'email' AND state = 'waiting' AND agent_id IS NULL AND leaving_at IS NULL AND sticky_agent_id IS NULL;

-- Waiting Emails without a sticky decision yet, oldest first.
CREATE INDEX IF NOT EXISTS cc_member_attempt_email_undecided_idx
    ON call_center.cc_member_attempt (queue_id, joined_at, id)
    WHERE channel = 'email' AND state = 'waiting' AND agent_id IS NULL AND leaving_at IS NULL AND sticky_until IS NULL;

-- Emails waiting for their previous agent: per agent in order, and by the end of the wait.
CREATE INDEX IF NOT EXISTS cc_member_attempt_email_sticky_idx
    ON call_center.cc_member_attempt (queue_id, sticky_agent_id, weight DESC, joined_at, id)
    WHERE channel = 'email' AND state = 'waiting' AND agent_id IS NULL AND leaving_at IS NULL AND sticky_agent_id IS NOT NULL;

CREATE INDEX IF NOT EXISTS cc_member_attempt_email_sticky_until_idx
    ON call_center.cc_member_attempt (queue_id, sticky_until)
    WHERE channel = 'email' AND state = 'waiting' AND agent_id IS NULL AND leaving_at IS NULL AND sticky_agent_id IS NOT NULL;

-- lastBridged lookup by sender address.
CREATE INDEX IF NOT EXISTS cc_member_attempt_history_email_destination_idx
    ON call_center.cc_member_attempt_history (domain_id, (destination ->> 'destination'), leaving_at DESC)
    WHERE channel = 'email';
