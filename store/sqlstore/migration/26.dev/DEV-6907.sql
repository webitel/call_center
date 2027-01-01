CREATE OR REPLACE FUNCTION call_center.cc_call_active_numbers()
 RETURNS SETOF character varying
 LANGUAGE plpgsql STABLE
AS $function$declare
        c call_center.cc_calls;
BEGIN
    for c in select *
            from call_center.cc_calls cc where cc.hangup_at isnull and not cc.direction isnull
            and ( (cc.gateway_id notnull and cc.direction = 'outbound') or (cc.gateway_id notnull and cc.direction = 'inbound') )
    loop
        if c.gateway_id notnull and c.direction = 'outbound' then
            return next c.destination;
        elseif c.gateway_id notnull and c.direction = 'inbound' then
            return next c.from_number;
        end if;

    end loop;
    END;
$function$;

CREATE OR REPLACE FUNCTION call_center.cc_distribute_members_list(_queue_id integer, _bucket_id integer, strategy smallint, wait_between_retries_desc boolean DEFAULT false, l smallint[] DEFAULT '{}'::smallint[], lim integer DEFAULT 40, offs integer DEFAULT 0, sticky_agent boolean DEFAULT false, sticky_agent_sec integer DEFAULT 0, _agent_id integer DEFAULT 0) RETURNS SETOF bigint
    LANGUAGE plpgsql STABLE
    AS $function$begin return query
    select m.id::int8
    from call_center.cc_member m
    where m.queue_id = _queue_id
        and m.stop_at isnull
        and m.skill_id isnull
        and case when _bucket_id isnull then m.bucket_id isnull else m.bucket_id = _bucket_id end
        and (m.expire_at isnull or m.expire_at > now())
        and (m.ready_at isnull or m.ready_at < now())
        and (not sticky_agent or (m.agent_id isnull or m.agent_id = _agent_id))
        and m.search_destinations is not null
        and not exists (select 1 from unnest(m.search_destinations) d(n)
                        where coalesce(d.n in (select call_center.cc_call_active_numbers()), false))
        and m.id not in (select distinct a.member_id from call_center.cc_member_attempt a where a.member_id notnull)
        and m.sys_offset_id = any($5::int2[])
    order by m.bucket_id nulls last,
             m.skill_id,
             m.agent_id,
             m.priority desc,
             case when coalesce(wait_between_retries_desc, false) then m.ready_at end desc nulls last ,
             case when not coalesce(wait_between_retries_desc, false) then m.ready_at end asc nulls last ,

             case when coalesce(strategy, 0) = 1 then m.id end desc ,
             case when coalesce(strategy, 0) != 1 then m.id end asc
    limit lim
    offset offs
        ;
end
$function$;
