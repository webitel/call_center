create or replace function call_center.cc_offline_members_count (
  p_domain_id bigint,
  p_agent_id integer,
  p_q text DEFAULT NULL
) returns bigint language sql stable AS $function$
with active_numbers as materialized (
    select array(select call_center.cc_call_active_numbers()) as nums
),
agent_queues as (
    select q.id as queue_id,
           q.calendar_id,
           q.recall_calendar,
           q.sticky_agent,
           array_agg(distinct coalesce(bb, 0)) as bb
    from call_center.cc_skill_in_agent sa
        inner join call_center.cc_queue_skill cqs
            on cqs.skill_id = sa.skill_id
           and sa.capacity between cqs.min_capacity and cqs.max_capacity
        inner join call_center.cc_queue q
            on q.id = cqs.queue_id
           and q.domain_id = p_domain_id
           and q.type = 0
           and q.enabled
        left join lateral unnest(cqs.bucket_ids) bb on true
    where sa.enabled and cqs.enabled and sa.agent_id = p_agent_id
    group by q.id, q.calendar_id, q.recall_calendar, q.sticky_agent
),
calend as materialized (
    select aq.queue_id,
           case
               when aq.recall_calendar and not (tz.offset_id = any(array_agg(distinct o1.id)))
                   then (array_agg(distinct o1.id))::int2[] + tz.offset_id::int2
               else (array_agg(distinct o1.id))::int2[]
           end as l
    from agent_queues aq
        inner join flow.calendar c on c.id = aq.calendar_id
        left join flow.calendar_timezones tz on tz.id = c.timezone_id
        inner join lateral unnest(c.accepts) a(disabled, day, start_time_of_day, end_time_of_day) on true
        inner join flow.calendar_timezone_offsets o1
            on (a.day + 1) = date_part('isodow', timezone(o1.names[1], now()))::int
           and (to_char(timezone(o1.names[1], now()), 'SSSS')::int / 60) between a.start_time_of_day and a.end_time_of_day
    where not (a.disabled is true)
    group by aq.queue_id, aq.recall_calendar, tz.offset_id
),waiting as materialized (
    select s.queue_id, s.bucket_id
    from call_center.cc_queue_statistics s
    where s.member_waiting > 0
      and s.queue_id in (select queue_id from agent_queues)
),
allowed_buckets as materialized (
    select aq.queue_id, w.bucket_id
    from agent_queues aq
        inner join waiting w on w.queue_id = aq.queue_id
        left join call_center.cc_bucket_in_queue cbiq
            on cbiq.queue_id = w.queue_id and cbiq.bucket_id = w.bucket_id
    where coalesce(w.bucket_id, 0) = any(aq.bb)
      and (cbiq.bucket_id is null or not cbiq.disabled)
)
select count(*)
from allowed_buckets ab
    inner join agent_queues aq on aq.queue_id = ab.queue_id
    inner join calend on calend.queue_id = ab.queue_id
    cross join active_numbers an
    inner join call_center.cc_member m
        on m.queue_id = ab.queue_id
       and m.bucket_id is not distinct from ab.bucket_id
       and m.skill_id is null
where m.stop_at is null
  and m.skill_id is null
  and (m.expire_at is null or m.expire_at > now())
  and (m.ready_at is null or m.ready_at < now())
  and (not aq.sticky_agent or m.agent_id is null or m.agent_id = p_agent_id)
  and not m.search_destinations && an.nums
  and m.sys_offset_id = any(calend.l)
  and not exists (select 1 from call_center.cc_member_attempt a where a.member_id = m.id)
  and exists (
      select 1 from call_center.cc_queue_statistics s
      where s.queue_id = m.queue_id
        and s.bucket_id is not distinct from m.bucket_id
        and s.member_waiting > 0
  )
  and (p_q is null or m.name ilike p_q)
$function$;
