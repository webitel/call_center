-- WMSG-513: outbound resource type, stored in cc_outbound_resource.parameters->>'type'
-- (the table row type is used by cc_distribute_stage_1, so no new column):
-- gateway - originates calls through the SIP gateway (default, as before);
-- app     - originates calls to the Mobile Voice SDK application (IM contact), no gateway.

create or replace view call_center.cc_outbound_resource_view as
SELECT s.id,
    s."limit",
    s.enabled,
    s.updated_at,
    s.rps,
    s.domain_id,
    s.reserve,
    s.variables,
    s.number,
    s.max_successively_errors,
    s.name,
    s.error_ids,
    s.last_error_id,
    s.successively_errors,
    s.last_error_at,
    s.created_at,
    call_center.cc_get_lookup(c.id, (c.name)::character varying) AS created_by,
    call_center.cc_get_lookup(u.id, (u.name)::character varying) AS updated_by,
    call_center.cc_get_lookup(gw.id, gw.name) AS gateway,
    s.gateway_id,
    s.description,
    s.patterns,
    s.failure_dial_delay,
    (COALESCE((s.parameters ->> 'type'::text), 'gateway'::text))::character varying AS type
   FROM (((call_center.cc_outbound_resource s
     LEFT JOIN directory.wbt_user c ON ((c.id = s.created_by)))
     LEFT JOIN directory.wbt_user u ON ((u.id = s.updated_by)))
     LEFT JOIN directory.sip_gateway gw ON ((gw.id = s.gateway_id)));
