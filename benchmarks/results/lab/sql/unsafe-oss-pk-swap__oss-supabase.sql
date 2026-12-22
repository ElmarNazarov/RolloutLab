-- rolloutbench migration identities_provider_id (contract, migrations/20231117164230_add_id_pkey_identities.sql)
-- rolloutlab: supabase auth migrations/20231117164230_add_id_pkey_identities.up.sql at v2.116.0
-- rolloutlab: (d8ec8015e50f6199786a9e5f05589888fa8862be) rendered with Namespace=public (the only change).
-- rolloutlab: MIT, Copyright (c) 2021-2025 Supabase; see ../NOTICE.
-- rolloutlab-source: new migrations/20231117164230_add_id_pkey_identities.up.sql
do $$
begin
    if not exists(select * 
        from information_schema.columns
        where table_schema = 'public' and table_name='identities' and column_name='provider_id')
    then
        alter table if exists public.identities 
        rename column id to provider_id;
    end if;
end$$;

alter table if exists public.identities 
    drop constraint if exists identities_pkey,
    add column if not exists id uuid default gen_random_uuid() primary key;

do $$
begin
  if not exists
     (select constraint_name
      from information_schema.table_constraints
      where table_schema = 'public'
      and table_name = 'identities'
      and constraint_name = 'identities_provider_id_provider_unique')
  then
    alter table if exists public.identities 
    add constraint identities_provider_id_provider_unique 
    unique(provider_id, provider);
  end if;
end $$;
