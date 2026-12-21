-- rolloutlab: Old-revision schema subset, statements copied verbatim from miniflux internal/database/migrations.go
-- rolloutlab: at the old commit: users as first created (later migrations change other users columns, none of
-- rolloutlab: which a statement of the scenario touches) and api_keys, which no later migration changed before this
-- rolloutlab: release. Apache-2.0, Copyright The Miniflux Authors; see ../NOTICE.
-- rolloutlab-source: old internal/database/migrations.go
CREATE TABLE users (
	id SERIAL,
	username text not null unique,
	password text,
	is_admin bool default 'f',
	language text default 'en_US',
	timezone text default 'UTC',
	theme text default 'default',
	last_login_at timestamp with time zone,
	primary key (id)
);

CREATE TABLE api_keys (
	id SERIAL,
	user_id int not null references users(id) on delete cascade,
	token text not null unique,
	description text not null,
	last_used_at timestamp with time zone,
	created_at timestamp with time zone default now(),
	primary key(id),
	unique (user_id, description)
);
