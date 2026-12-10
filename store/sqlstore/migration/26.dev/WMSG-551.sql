-- WMSG-551: predictive-статистика з урахуванням послідовного перебору комунікацій (WMSG-512, етап 1).
--
-- Основа -- остання версія з postgresql-extension-wbt-cc (migration/26.06-26.10.sql), змінено лише час до відповіді.
-- Лічильники (connected / abandoned / AMD) не змінено: спроба перебору зупиняється на першій відповіді людини,
-- а member_call_id завжди вказує на останній дзвінок, тож вони вже рахуються по спробі.
-- Для спроб без communication_trail (звичайний режим) значення такі самі, як до зміни.

drop materialized view if exists call_center.cc_distribute_stats;

create materialized view call_center.cc_distribute_stats as
with pool_domains as (
    -- домени, де ввімкнено пули
    select s.domain_id
    from call_center.system_settings s
    where s.name::text = 'predict_pool_stats'::text
     and s.value = 'true'::jsonb
    group by 1
),
     q_agents as (
         select qs.queue_id, csia.agent_id
         from call_center.cc_queue_skill qs
                  join call_center.cc_queue qq on qq.id = qs.queue_id
                  join pool_domains pd on pd.domain_id = qq.domain_id
                  join call_center.cc_skill_in_agent csia
                       on csia.skill_id = qs.skill_id
                           and csia.enabled
                           and csia.capacity between qs.min_capacity and qs.max_capacity
                  join call_center.cc_agent aa
                       on aa.id = csia.agent_id
                           and aa.domain_id = qq.domain_id
                           and (qq.team_id isnull or aa.team_id = qq.team_id)
         where qs.enabled
         group by 1, 2
     ),
     q_pool as (
         -- ключ пулу = відсортований набір агентів
         select qa.queue_id,
                md5(array_agg(qa.agent_id order by qa.agent_id)::text) as pool_key,
                count(*)::bigint                                       as pool_agents
         from q_agents qa
         group by 1
     ),
     base as (
         select q.id                       as q_id,
                q.payload                  as q_payload,
                exists(select 1 from pool_domains pd where pd.domain_id = q.domain_id) as pool_mode,
                s.*
         from call_center.cc_queue q
                  LEFT JOIN LATERAL ( SELECT CASE
                                                 WHEN jsonb_typeof(s_1.value) = 'boolean'::text AND s_1.value::boolean THEN true
                                                 ELSE false
                                                 END AS amd_cancel_not_human
                                      FROM call_center.system_settings s_1
                                      WHERE s_1.domain_id = q.domain_id
                                        AND s_1.name::text = 'amd_cancel_not_human'::text) sys ON true
                  LEFT JOIN LATERAL ( SELECT CASE
                                                 WHEN sys.amd_cancel_not_human THEN tmp.v
                                                 ELSE tmp.v || 'CANCEL'::text
                                                 END AS arr
                                      FROM (SELECT CASE
                                                       WHEN ((q.payload -> 'amd'::text) -> 'allow_not_sure'::text)::boolean IS TRUE
                                                           THEN ARRAY ['HUMAN'::text, 'NOTSURE'::text]
                                                       ELSE ARRAY ['HUMAN'::text]
                                                       END AS v) tmp) amd ON true
                  JOIN LATERAL ( SELECT att.queue_id,
                                        att.bucket_id,
                                        min(att.joined_at) AS start_stat,
                                        max(att.joined_at) AS stop_stat,
                                        COALESCE(avg(date_part('epoch'::text,
                                                               COALESCE(att.reporting_at, att.leaving_at) - att.offering_at))
                                                 FILTER (WHERE att.bridged_at IS NOT NULL), 0::double precision) AS avg_handle,
                                        COALESCE(avg(DISTINCT round(date_part('epoch'::text,
                                                                              COALESCE(att.reporting_at, att.leaving_at) -
                                                                              att.offering_at))::real)
                                                 FILTER (WHERE att.bridged_at IS NOT NULL), 0::double precision) AS med_handle,
                                        COALESCE(avg(ans.sec)
                                                 FILTER (WHERE ch.answered_at IS NOT NULL), 0::double precision) AS avg_member_answer,
                                        COALESCE(avg(ans.sec)
                                                 FILTER (WHERE ch.answered_at IS NOT NULL AND ch.bridged_at IS NULL), 0::double precision) AS avg_member_answer_not_bridged,
                                        COALESCE(avg(ans.sec)
                                                 FILTER (WHERE ch.answered_at IS NOT NULL AND ch.bridged_at IS NOT NULL), 0::double precision) AS avg_member_answer_bridged,
                                        COALESCE(max(ans.sec)
                                                 FILTER (WHERE ch.answered_at IS NOT NULL), 0::double precision) AS max_member_answer,
                                        count(*)                                                                               AS raw_attempts,
                                        count(*) FILTER (WHERE ch.answered_at IS NOT NULL AND amd_res.human)                   AS connected_calls,
                                        count(*) FILTER (WHERE att.bridged_at IS NOT NULL)                                     AS bridged_calls,
                                        count(*) FILTER (WHERE ch.answered_at IS NOT NULL AND att.bridged_at IS NULL AND amd_res.human) AS abandoned_calls,
                                        count(*) FILTER (WHERE ch.answered_at IS NOT NULL AND amd_res.human)::double precision /
                                        count(*)::double precision                                                             AS connection_rate,
                                        CASE
                                            WHEN (count(*) FILTER (WHERE ch.answered_at IS NOT NULL AND amd_res.human)::double precision /
                                                  count(*)::double precision) > 0::double precision
                                                THEN 1::double precision /
                                                     (count(*) FILTER (WHERE ch.answered_at IS NOT NULL AND amd_res.human)::double precision /
                                                      count(*)::double precision)
                                            ELSE (count(*) / GREATEST(count(DISTINCT att.agent_id), 1::bigint) - 1)::double precision
                                            END                                                                                AS raw_over_dial,
                                        -- стара формула AR, байт-у-байт з upstream (з abandon_rate_adjustment)
                                        COALESCE((count(*)
                                                  FILTER (WHERE ch.answered_at IS NOT NULL AND att.bridged_at IS NULL AND amd_res.human)::double precision -
                                                  COALESCE((q.payload -> 'abandon_rate_adjustment'::text)::integer,
                                                           0)::double precision) /
                                                 NULLIF(count(*) FILTER (WHERE ch.answered_at IS NOT NULL AND amd_res.human),
                                                        0)::double precision * 100::double precision,
                                                 0::double precision)                                                          AS old_abandoned_rate,
                                        count(*) FILTER (WHERE ch.answered_at IS NOT NULL AND amd_res.human)::double precision /
                                        count(*)::double precision                                                             AS hit_rate,
                                        count(DISTINCT att.agent_id)                                                           AS agents,
                                        array_agg(DISTINCT att.agent_id) FILTER (WHERE att.agent_id IS NOT NULL) AS aggent_ids,
                                        -- WMSG-551: тривалість усього перебору до відповіді (лише послідовний режим), для аналітики
                                        avg(date_part('epoch'::text, ch.answered_at - att.joined_at))
                                            FILTER (WHERE ch.answered_at IS NOT NULL AND att.communication_trail IS NOT NULL) AS avg_sequential_answer
                                 FROM call_center.cc_member_attempt_history att
                                          LEFT JOIN LATERAL ( SELECT ch_1.created_at, ch_1.answered_at, ch_1.bridged_at, ch_1.amd_result, ch_1.amd_ai_positive
                                                              FROM call_center.cc_calls_history ch_1
                                                              WHERE ch_1.id = att.member_call_id::uuid
                                                                AND ch_1.domain_id = att.domain_id
                                                                AND ch_1.created_at > (now()::date - '1 day'::interval)
                                                              LIMIT 1) ch ON true
                                          -- WMSG-551: час до відповіді. Звичайна спроба -- від входу спроби (як було).
                                          -- Послідовний перебір (є communication_trail) -- від початку останнього дзвінка,
                                          -- інакше час роздувається на попередні недодзвони.
                                          LEFT JOIN LATERAL ( SELECT date_part('epoch'::text, ch.answered_at -
                                                                     CASE WHEN att.communication_trail IS NULL THEN att.joined_at
                                                                          ELSE ch.created_at END) AS sec) ans ON true
                                          LEFT JOIN LATERAL ( SELECT ch.amd_result IS NULL AND ch.amd_ai_positive IS NULL OR
                                                                     (ch.amd_result::text = ANY (amd.arr)) OR
                                                                     ch.amd_ai_positive IS TRUE AS human) amd_res ON true
                                 WHERE att.channel::text = 'call'::text
                                   AND att.joined_at > (now() - ((COALESCE((q.payload -> 'statistic_time'::text)::integer, 60) || ' min'::text)::interval))
                                   AND att.queue_id = q.id
                                   AND att.joined_at > (now()::date - '1 day'::interval)
                                   AND att.domain_id = q.domain_id
                                 GROUP BY att.queue_id, att.bucket_id) s ON s.queue_id IS NOT NULL
         where q.type = 5
           and q.enabled
     ),
     pool_stats as (
         -- те саме, зведене по пулу (лише домени з pool_mode -- решта не має pool_key)
         select p.pool_key,
                sum(b.connected_calls)::bigint                                   as pool_connected,
                sum(b.abandoned_calls)::bigint                                   as pool_abandoned,
                sum(b.bridged_calls)::bigint                                     as pool_bridged,
                sum(b.raw_attempts)::bigint                                      as pool_raw_attempts,
                100.0 * sum(b.abandoned_calls)::double precision
                    / nullif(sum(b.connected_calls), 0)::double precision        as pool_abandoned_rate,
                sum(b.avg_handle * b.bridged_calls)
                    / nullif(sum(b.bridged_calls), 0)::double precision          as pool_avg_handle,
                sum(b.avg_member_answer * b.connected_calls)
                    / nullif(sum(b.connected_calls), 0)::double precision        as pool_avg_member_answer
         from base b
                  join q_pool p on p.queue_id = b.q_id
         group by 1
     )
select b.queue_id,
       b.bucket_id,
       b.start_stat,
       b.stop_stat,

       -- КОНТРАКТ: гард вибірки
       --   старе: усі набори;  пули: підключення пулу
       case when not b.pool_mode then b.raw_attempts
            else coalesce(ps.pool_connected, b.connected_calls) end              as call_attempts,

       -- КОНТРАКТ: тайминги
       --   старе: власні;  пули: власні, поки є вибірка, інакше пулові
       case when not b.pool_mode or b.bridged_calls > 0 then b.avg_handle
            else coalesce(ps.pool_avg_handle, 0) end                             as avg_handle,
       b.med_handle,
       case when not b.pool_mode or b.connected_calls > 0 then b.avg_member_answer
            else coalesce(ps.pool_avg_member_answer, 0) end                      as avg_member_answer,
       b.avg_member_answer_not_bridged,
       b.avg_member_answer_bridged,
       b.max_member_answer,

       b.connected_calls,
       b.bridged_calls,
       b.abandoned_calls,
       b.connection_rate,

       -- КОНТРАКТ: over_dial
       --   старе: згасання від власного AR (сирого, як в upstream -- може бути < 0)
       --   пули:  гард по підключеннях пулу + згасання від пулового AR
       case
           when not b.pool_mode then
               call_center.cc_wrap_over_dial(
                       b.raw_over_dial::numeric,
                       b.old_abandoned_rate::numeric,
                       COALESCE((b.q_payload -> 'target_abandoned_rate')::numeric,
                                COALESCE((b.q_payload -> 'max_abandoned_rate')::numeric, 3.0)),
                       COALESCE((b.q_payload -> 'max_abandoned_rate')::numeric, 3.0),
                       COALESCE((b.q_payload -> 'load_factor')::numeric, 10.0))::double precision
           when coalesce(ps.pool_connected, 0)
                < coalesce((b.q_payload -> 'min_attempts')::int, 20)
               then 1.0::double precision    -- замало даних у пулі -> прогресив
           else
               call_center.cc_wrap_over_dial(
                       b.raw_over_dial::numeric,
                       greatest(coalesce(ps.pool_abandoned_rate, 0), 0)::numeric,
                       COALESCE((b.q_payload -> 'target_abandoned_rate')::numeric,
                                COALESCE((b.q_payload -> 'max_abandoned_rate')::numeric, 3.0)),
                       COALESCE((b.q_payload -> 'max_abandoned_rate')::numeric, 3.0),
                       COALESCE((b.q_payload -> 'load_factor')::numeric, 10.0))::double precision
end                                                                   as over_dial,

       -- КОНТРАКТ: AR
       --   старе: власний з abandon_rate_adjustment;  пули: пуловий
       case when not b.pool_mode then greatest(b.old_abandoned_rate, 0::double precision)
            else greatest(coalesce(ps.pool_abandoned_rate, 0), 0::double precision) end
                                                                                 as abandoned_rate,

       b.hit_rate,
       b.agents,
       b.aggent_ids,

       -- ── нижче -- нові колонки, розширення їх не читає, це для людей ──────
       b.pool_mode,
       100.0 * b.abandoned_calls::double precision
           / nullif(b.connected_calls, 0)::double precision                      as own_abandoned_rate,
       b.raw_attempts                                                            as own_attempts,
       b.raw_over_dial                                                           as raw_over_dial,
       p.pool_key,
       p.pool_agents,
       ps.pool_connected,
       ps.pool_abandoned,
       ps.pool_bridged,
       ps.pool_abandoned_rate,
       b.avg_sequential_answer
from base b
         left join q_pool p on p.queue_id = b.q_id
         left join pool_stats ps on ps.pool_key = p.pool_key
with no data;

refresh materialized view call_center.cc_distribute_stats;

create unique index cc_distribute_stats_v3_uidx
    on call_center.cc_distribute_stats (queue_id, bucket_id);

