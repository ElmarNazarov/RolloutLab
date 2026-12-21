-- rolloutlab: Old-revision schema subset: supabase auth migrations at v2.115.1 rendered with Namespace=public (the
-- rolloutlab: only change): users as created by 00_init_auth_schema (later migrations add users columns no statement
-- rolloutlab: of the scenario touches), identities as created by 20210909172000 plus the generated email column of
-- rolloutlab: 20221215195800. Comments and indexes are left out. MIT, Copyright (c) 2021-2025 Supabase; see ../NOTICE.
-- rolloutlab-source: old migrations/00_init_auth_schema.up.sql
-- rolloutlab-source: old migrations/20210909172000_create_identities_table.up.sql
-- rolloutlab-source: old migrations/20221215195800_add_identities_email_column.up.sql
CREATE TABLE IF NOT EXISTS public.users (
	instance_id uuid NULL,
	id uuid NOT NULL UNIQUE,
	aud varchar(255) NULL,
	"role" varchar(255) NULL,
	email varchar(255) NULL UNIQUE,
	encrypted_password varchar(255) NULL,
	confirmed_at timestamptz NULL,
	invited_at timestamptz NULL,
	confirmation_token varchar(255) NULL,
	confirmation_sent_at timestamptz NULL,
	recovery_token varchar(255) NULL,
	recovery_sent_at timestamptz NULL,
	email_change_token varchar(255) NULL,
	email_change varchar(255) NULL,
	email_change_sent_at timestamptz NULL,
	last_sign_in_at timestamptz NULL,
	raw_app_meta_data jsonb NULL,
	raw_user_meta_data jsonb NULL,
	is_super_admin bool NULL,
	created_at timestamptz NULL,
	updated_at timestamptz NULL,
	CONSTRAINT users_pkey PRIMARY KEY (id)
);

CREATE TABLE IF NOT EXISTS public.identities (
    id text NOT NULL,
    user_id uuid NOT NULL,
    identity_data JSONB NOT NULL,
    provider text NOT NULL,
    last_sign_in_at timestamptz NULL,
    created_at timestamptz NULL,
    updated_at timestamptz NULL,
    CONSTRAINT identities_pkey PRIMARY KEY (provider, id),
    CONSTRAINT identities_user_id_fkey FOREIGN KEY (user_id) REFERENCES public.users(id) ON DELETE CASCADE
);

alter table only public.identities
  add column if not exists email text generated always as (lower(identity_data->>'email')) stored;
