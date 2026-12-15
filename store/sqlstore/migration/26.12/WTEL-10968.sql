alter table flow.acr_routing_scheme
    add column if not exists modules jsonb default '[]'::jsonb not null;

update flow.acr_routing_scheme s
set modules = (
    select coalesce(jsonb_agg(jsonb_build_object('kind', 'module', 'id', p ->> 'id', 'name', p ->> 'name') order by t.o), '[]'::jsonb)
    from jsonb_array_elements(s.payload -> 'pages') with ordinality as t(p, o)
    where coalesce(p ->> 'id', '') <> ''
)
where jsonb_typeof(s.payload -> 'pages') = 'array'
  and s.modules = '[]'::jsonb;

create or replace view flow.acr_routing_scheme_view as
select s.id,
       s.domain_id,
       s.name,
       s.created_at,
       flow.get_lookup(c.id, (c.name)::character varying) as created_by,
       s.updated_at,
       flow.get_lookup(u.id, (u.name)::character varying) as updated_by,
       s.debug,
       s.scheme as schema,
       s.payload,
       s.type,
       s.editor,
       s.tags,
       s.modules
from flow.acr_routing_scheme s
         left join directory.wbt_user c on c.id = s.created_by
         left join directory.wbt_user u on u.id = s.updated_by;
