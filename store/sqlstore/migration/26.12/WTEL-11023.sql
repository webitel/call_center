-- WTEL-11023: media file source and personal greetings recorded by agents.

alter table storage.media_files
    add column if not exists source varchar(32);

create index if not exists media_files_personal_greeting_index
    on storage.media_files (domain_id, created_by)
    where source = 'personal_greeting';

create or replace view storage.media_files_view as
SELECT f.id,
       f.name,
       f.created_at,
       storage.get_lookup(c.id, c.name::character varying) AS created_by,
       f.updated_at,
       storage.get_lookup(u.id, u.name::character varying) AS updated_by,
       f.mime_type,
       f.size,
       f.properties,
       f.domain_id,
       f.source
FROM storage.media_files f
         LEFT JOIN directory.wbt_user c ON f.created_by = c.id
         LEFT JOIN directory.wbt_user u ON f.updated_by = u.id;

-- Saves an agent's personal greeting within the per user limit.
create or replace function storage.media_file_personal_greeting_create(
    p_domain_id bigint,
    p_user_id bigint,
    p_name varchar,
    p_size bigint,
    p_mime_type varchar,
    p_properties jsonb,
    p_instance varchar,
    p_created_at bigint,
    p_max integer
)
returns table(
  id bigint,
  name text,
  created_at bigint,
  created_by jsonb,
  updated_at bigint,
  updated_by jsonb,
  mime_type text,
  size bigint,
  properties jsonb,
  domain_name text,
  source text
)
language plpgsql
as $$
#variable_conflict use_column
declare
  v_count integer;
begin
    perform 1
    from call_center.cc_agent a
    where (a.domain_id, a.user_id) = (p_domain_id, p_user_id)
    for update;

    if not found then
        raise exception 'Personal greeting is available to agents only'
            using errcode = 'CC403',
                  detail  = format('user_id=%s, domain_id=%s', p_user_id, p_domain_id);
    end if;

    select count(*)
    into v_count
    from storage.media_files m
    where m.domain_id = p_domain_id
      and m.created_by = p_user_id
      and m.source = 'personal_greeting';

    if v_count >= p_max then
        raise exception 'Maximum number of personal greetings reached'
            using errcode = 'CC400',
                  detail  = format('user_id=%s, domain_id=%s, max=%s', p_user_id, p_domain_id, p_max);
    end if;

    return query
    with media_ins as (
        insert into storage.media_files (name, size, mime_type, properties, instance,
                                         created_by, created_at, updated_by, updated_at, domain_id, source)
        values (p_name, p_size, p_mime_type, p_properties, p_instance,
                p_user_id, p_created_at, p_user_id, p_created_at, p_domain_id, 'personal_greeting')
        returning *
    )
    select f.id::bigint,
           f.name::text,
           f.created_at::bigint,
           call_center.cc_get_lookup(c.id, c.name)::jsonb,
           f.updated_at::bigint,
           call_center.cc_get_lookup(u.id, u.name)::jsonb,
           f.mime_type::text,
           f.size::bigint,
           f.properties::jsonb,
           d.name::text,
           f.source::text
    from media_ins f
         left join directory.wbt_user c on c.id = f.created_by
         left join directory.wbt_user u on u.id = f.updated_by
         inner join directory.wbt_domain d on d.dc = f.domain_id;
end;
$$;
