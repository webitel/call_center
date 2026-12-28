alter table storage.media_files
    add column if not exists source smallint not null default 0;

create index if not exists media_files_domain_id_created_by_index
    on storage.media_files (domain_id, created_by);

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
