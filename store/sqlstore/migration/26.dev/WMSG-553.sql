-- WMSG-553: predictive dialing to the Mobile Voice SDK application (WMSG-512, stage 2).
--
-- An app resource (cc_outbound_resource.parameters->>'type' = 'app', WMSG-513) has no gateway.
-- The resource is picked by the communication type of its resource group (cc_outbound_resource_group.communication_id),
-- so an "app identifier" communication type bound to a group of app resources splits a mixed member list
-- (phones + app identifier) over its own resources and limits.
-- Here the resource selection no longer requires a gateway for app resources:
-- cc_distribute_stage_1, cc_attempt_flip_next_resource, cc_attempt_flip_next_communication.
-- Gateway resources behave as before (gateway must exist, and be enabled for distribution).

-- cc_distribute_stage_1 is also changed in feature/EM-21-email-distribution, so the view is patched in place
-- instead of being redefined: the change applies on top of whichever version is installed.
do
$do$
declare
    v_ text = pg_get_viewdef('call_center.cc_distribute_stage_1'::regclass);
begin
    if position('LEFT JOIN directory.sip_gateway gw ON' in v_) > 0 then
        return; -- already applied
    end if;

    if position('(cor_1.enabled AND gw.enable)' in v_) = 0
        or position('(cor2.enabled AND gw2.enable)' in v_) = 0
        or v_ !~ '\sJOIN directory\.sip_gateway gw ON' then
        raise exception 'cc_distribute_stage_1: unexpected definition, WMSG-553 patch not applied';
    end if;

    v_ = regexp_replace(v_, '(\s)JOIN directory\.sip_gateway gw ON', '\1LEFT JOIN directory.sip_gateway gw ON');
    v_ = replace(v_, '(cor_1.enabled AND gw.enable)',
                 '(cor_1.enabled AND (gw.enable OR ((cor_1.parameters ->> ''type''::text) = ''app''::text)))');
    v_ = replace(v_, '(cor2.enabled AND gw2.enable)',
                 '(cor2.enabled AND (gw2.enable OR ((cor2.parameters ->> ''type''::text) = ''app''::text)))');

    execute 'create or replace view call_center.cc_distribute_stage_1 as ' || v_;
end
$do$;


create or replace function call_center.cc_attempt_flip_next_resource(attempt_id_ bigint, skip_resources integer[])
    returns record
    language plpgsql
as
$$
declare destination_ varchar;
        type_id_ int4;
        queue_id_ int4;
        cur_res_id_ int4;

        resource_id_ int4;
        resource_updated_at_ int8;
        gateway_updated_at_ int8;
        allow_call_ bool;
        call_id_ varchar;
begin
    select a.destination->>'destination', (a.destination->'type'->>'id')::int, a.queue_id, a.resource_id
    from call_center.cc_member_attempt a
    where a.id = attempt_id_
    into destination_, type_id_, queue_id_, cur_res_id_;

    with r as (
        select r.id,
               r.updated_at                                 as resource_updated_at,
               call_center.cc_view_timestamp(gw.updated_at) as gateway_updated_at,
               r."limit" - coalesce(used.cnt, 0) > 0 as allow_call
        from call_center.cc_queue_resource qr
                 inner join call_center.cc_outbound_resource_group rq on rq.id = qr.resource_group_id
                 inner join call_center.cc_outbound_resource_in_group rig on rig.group_id = rq.id
                 inner join call_center.cc_outbound_resource r on r.id = rig.resource_id
                 left join directory.sip_gateway gw on gw.id = r.gateway_id
                 LEFT JOIN LATERAL ( SELECT count(*) AS cnt
                                     FROM (SELECT 1 AS cnt
                                           FROM call_center.cc_member_attempt c_1
                                           WHERE c_1.resource_id = r.id
                                             AND (c_1.state::text <> ALL
                                                  (ARRAY ['leaving'::character varying::text, 'processing'::character varying::text]))) c) used on true
        where qr.queue_id = queue_id_
          and rq.communication_id = type_id_
          and (array_length(coalesce(r.patterns::text[], '{}'), 1) isnull or exists(select 1 from unnest(r.patterns::text[]) pts
                                                                                    where destination_ similar to regexp_replace(regexp_replace(pts, 'x|X', '_', 'gi'), '\+', '\+', 'gi')))
          and r.enabled
          and (gw.id notnull or r.parameters ->> 'type' = 'app')
          and not r.id = any(call_center.cc_array_merge(array[cur_res_id_::int], skip_resources))
        order by r."limit" - coalesce(used.cnt, 0) > 0 desc nulls last, rig.priority desc
        limit 1
    )
    update call_center.cc_member_attempt a
    set resource_id = r.id,
        member_call_id = uuid_generate_v4()
    from r
    where a.id = attempt_id_
    returning r.id, r.resource_updated_at, r.gateway_updated_at, r.allow_call, a.member_call_id
        into resource_id_, resource_updated_at_, gateway_updated_at_, allow_call_, call_id_;

    return row(resource_id_, resource_updated_at_, gateway_updated_at_, allow_call_, call_id_);
end
$$;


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
                 left join directory.sip_gateway gw on gw.id = r.gateway_id
                 left join lateral (select count(*) as cnt
                                    from call_center.cc_member_attempt c_1
                                    where c_1.resource_id = r.id
                                      and c_1.id <> attempt_id_ -- the attempt's own resource is released on the flip
                                      and c_1.state::text <> all (array ['leaving', 'processing'])) used on true
        where qr.queue_id = attempt_.queue_id
          and rq.communication_id = cand.type_id
          and r.enabled
          and (gw.id notnull or r.parameters ->> 'type' = 'app')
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
