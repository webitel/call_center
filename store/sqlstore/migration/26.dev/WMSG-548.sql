-- WMSG-548: predictive queue, dial every communication of a member within one attempt (WMSG-512, stage 1).
--
-- Accounting rule. Every call except the attempt's last one is accounted by
-- cc_attempt_flip_next_communication when it moves the attempt to the next
-- communication. The last call stays on the attempt and is accounted by the
-- existing finishing functions (cc_attempt_abandoned, cc_attempt_leaving, ...),
-- so they need no changes and old queues keep their behaviour.
-- An attempt that dialed nothing (no communication had a free resource) is
-- finished by cc_attempt_no_resources and is not counted.

alter table call_center.cc_member_attempt
    add column if not exists communication_trail jsonb;

alter table call_center.cc_member_attempt_history
    add column if not exists communication_trail jsonb;

comment on column call_center.cc_member_attempt.communication_trail is
    'Sequential mode: communications chosen for dialing and skipped within the attempt, in order';
comment on column call_center.cc_member_attempt_history.communication_trail is
    'Sequential mode: communications chosen for dialing and skipped within the attempt, in order';


-- Moves the attempt to the next communication of its member that can be dialed now.
--
-- Candidates: communications without stop_at whose index is neither in tried_
-- nor already in the attempt's trail (one pass per attempt), ordered by
-- priority desc, then by position in the member's communications.
-- A candidate is skipped (and written to the trail) when the queue has no
-- enabled resource for its type and destination with a free limit, or when its
-- destination is in the queue's DNC list. A resource pinned to the
-- communication is the only one considered for it.
--
-- called_ tells whether the attempt's current communication was dialed. When a
-- next communication is found, that call is accounted on the member
-- (attempts, last_activity_at, attempt_id; stop_at when per_number_ is set and
-- max_attempts_ is reached), the same way cc_attempt_abandoned does it. When
-- nothing is found, the current communication is left for the finishing
-- function, so it is never accounted twice.
--
-- Returns communication_idx null when there is nothing left to dial.
create or replace function call_center.cc_attempt_flip_next_communication(
    attempt_id_ bigint,
    tried_ integer[],
    called_ boolean,
    max_attempts_ integer default 0,
    per_number_ boolean default false
)
    returns record
    language plpgsql
as
$$
declare
    attempt_      call_center.cc_member_attempt%rowtype;
    dnc_list_id_  int8;
    member_name_  varchar;
    now_ms_       int8 = (extract(epoch from now()) * 1000)::int8;

    cand          record;
    res           record;
    skipped_      int[] = '{}';
    trail_        jsonb = '[]'::jsonb;

    next_idx_     int;
    next_comm_    jsonb;
    call_id_      varchar;
    waiting_      int;
begin
    select *
    from call_center.cc_member_attempt a
    where a.id = attempt_id_
    for update
    into attempt_;

    if attempt_.id isnull or attempt_.member_id isnull then
        return row (null::int, null::jsonb, null::int, null::int8, null::int8, null::varchar, null::int[]);
    end if;

    select q.dnc_list_id
    from call_center.cc_queue q
    where q.id = attempt_.queue_id
    into dnc_list_id_;

    for cand in
        select (x.n - 1)::int                                  as idx,
               x.c                                             as comm,
               x.c ->> 'destination'                           as destination,
               (x.c -> 'type' ->> 'id')::int                   as type_id,
               nullif((x.c -> 'resource' ->> 'id')::int, 0)    as pinned_resource_id
        from call_center.cc_member m,
             jsonb_array_elements(m.communications) with ordinality as x(c, n)
        where m.id = attempt_.member_id
          and coalesce((x.c -> 'stop_at')::int8, 0) < 1
          and not (x.n - 1)::int = any (coalesce(tried_, '{}'))
          -- one pass per attempt: a communication already dialed or skipped in it is not looked at again
          and not exists(select 1
                         from jsonb_array_elements(coalesce(attempt_.communication_trail, '[]'::jsonb)) t(e)
                         where (t.e ->> 'idx')::int = (x.n - 1)::int)
        order by coalesce((x.c ->> 'priority')::int, 0) desc, x.n
    loop
        if dnc_list_id_ notnull and exists(select 1
                                           from call_center.cc_list_communications lc
                                           where lc.list_id = dnc_list_id_
                                             and lc.number = cand.destination) then
            skipped_ = skipped_ || cand.idx;
            trail_ = trail_ || jsonb_build_object('idx', cand.idx, 'type_id', cand.type_id,
                                                  'destination', cand.destination,
                                                  'result', 'skipped_block_list', 'at', now_ms_);
            continue;
        end if;

        select r.id,
               rq.id                                        as resource_group_id,
               r.updated_at                                 as resource_updated_at,
               call_center.cc_view_timestamp(gw.updated_at) as gateway_updated_at
        from call_center.cc_queue_resource qr
                 inner join call_center.cc_outbound_resource_group rq on rq.id = qr.resource_group_id
                 inner join call_center.cc_outbound_resource_in_group rig on rig.group_id = rq.id
                 inner join call_center.cc_outbound_resource r on r.id = rig.resource_id
                 inner join directory.sip_gateway gw on gw.id = r.gateway_id
                 left join lateral (select count(*) as cnt
                                    from call_center.cc_member_attempt c_1
                                    where c_1.resource_id = r.id
                                      and c_1.id <> attempt_id_ -- the attempt's own resource is released on the flip
                                      and c_1.state::text <> all (array ['leaving', 'processing'])) used on true
        where qr.queue_id = attempt_.queue_id
          and rq.communication_id = cand.type_id
          and r.enabled
          and (cand.pinned_resource_id isnull or r.id = cand.pinned_resource_id)
          and (array_length(coalesce(r.patterns::text[], '{}'), 1) isnull or
               exists(select 1
                      from unnest(r.patterns::text[]) pts
                      where cand.destination similar to
                            regexp_replace(regexp_replace(pts, 'x|X', '_', 'gi'), '\+', '\+', 'gi')))
          and r."limit" - coalesce(used.cnt, 0) > 0
        order by rig.priority desc, r."limit" - coalesce(used.cnt, 0) desc
        limit 1
        into res;

        if not found then
            skipped_ = skipped_ || cand.idx;
            trail_ = trail_ || jsonb_build_object('idx', cand.idx, 'type_id', cand.type_id,
                                                  'destination', cand.destination,
                                                  'result', 'skipped_no_resource', 'at', now_ms_);
            continue;
        end if;

        next_idx_ = cand.idx;
        next_comm_ = cand.comm;
        exit;
    end loop;

    if next_idx_ isnull then
        -- nothing to dial; the current communication (if dialed) is accounted by the finishing function
        update call_center.cc_member_attempt a
        set communication_trail = coalesce(a.communication_trail, '[]'::jsonb) || trail_
        where a.id = attempt_id_;

        return row (null::int, null::jsonb, null::int, null::int8, null::int8, null::varchar, skipped_);
    end if;

    if called_ then
        update call_center.cc_member m
        set communications = jsonb_set(m.communications, array [attempt_.communication_idx::text],
                                       m.communications -> attempt_.communication_idx ||
                                       jsonb_build_object('last_activity_at', now_ms_) ||
                                       jsonb_build_object('attempt_id', attempt_id_) ||
                                       jsonb_build_object('attempts', coalesce((m.communications #> array [attempt_.communication_idx::text, 'attempts'])::int, 0) + 1) ||
                                       case
                                           when per_number_ is true and
                                                coalesce((m.communications #> array [attempt_.communication_idx::text, 'attempts'])::int, 0) + 1 >= max_attempts_
                                               then jsonb_build_object('stop_at', now_ms_)
                                           else '{}'::jsonb end
            )
        where m.id = attempt_.member_id
          -- jsonb_set with a null value returns null: never account a communication that is gone
          -- (e.g. removed from the member during the attempt), or all communications are wiped
          and jsonb_typeof(m.communications -> attempt_.communication_idx) = 'object';
    end if;

    select m.name,
           (select count(*)
            from jsonb_array_elements(m.communications) with ordinality as x(c, n)
            where coalesce((x.c -> 'stop_at')::int8, 0) < 1
              and (x.n - 1)::int <> next_idx_)
    from call_center.cc_member m
    where m.id = attempt_.member_id
    into member_name_, waiting_;

    call_id_ = case when called_ then uuid_generate_v4()::varchar else attempt_.member_call_id end;

    update call_center.cc_member_attempt a
    set communication_idx     = next_idx_,
        destination           = jsonb_set(next_comm_, '{type,channel}'::text[],
                                          coalesce(to_jsonb((select cc.channel::text
                                                             from call_center.cc_communication cc
                                                             where cc.id = (next_comm_ -> 'type' ->> 'id')::int)),
                                                   'null'::jsonb)) ||
                                jsonb_build_object('name', member_name_),
        resource_id           = res.id,
        resource_group_id     = res.resource_group_id,
        member_call_id        = call_id_,
        waiting_other_numbers = waiting_,
        communication_trail   = coalesce(a.communication_trail, '[]'::jsonb) || trail_ ||
                                jsonb_build_object('idx', next_idx_,
                                                   'type_id', (next_comm_ -> 'type' ->> 'id')::int,
                                                   'destination', next_comm_ ->> 'destination',
                                                   'call_id', call_id_,
                                                   'result', 'dialed', 'at', now_ms_)
    where a.id = attempt_id_;

    return row (next_idx_, (select a.destination from call_center.cc_member_attempt a where a.id = attempt_id_),
                res.id::int, res.resource_updated_at::int8, res.gateway_updated_at::int8, call_id_, skipped_);
end
$$;


-- Finishes an attempt of sequential mode that dialed nothing because no
-- communication had a free resource. The attempt is not counted on the member
-- (neither attempts nor communications change), the member is postponed by
-- next_after_ seconds so it does not come back to the dialer at once.
create or replace function call_center.cc_attempt_no_resources(attempt_id_ bigint, next_after_ integer default 0)
    returns record
    language plpgsql
as
$$
declare
    attempt_ call_center.cc_member_attempt%rowtype;
begin
    update call_center.cc_member_attempt
    set leaving_at        = now(),
        last_state_change = now(),
        result            = 'no_resources',
        state             = 'leaving'
    where id = attempt_id_
    returning * into attempt_;

    if attempt_.member_id notnull then
        update call_center.cc_member
        set ready_at = now() + (coalesce(next_after_, 0) || ' sec')::interval
        where id = attempt_.member_id;
    end if;

    return row (attempt_.last_state_change::timestamptz, null::varchar, attempt_.result::varchar);
end;
$$;
