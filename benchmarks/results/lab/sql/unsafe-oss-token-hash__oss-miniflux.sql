-- rolloutbench migration add_token_hash (expand, migrations/01_add_token_hash.sql)
-- rolloutlab: Statement 1 of the api_keys migration in miniflux internal/database/migrations.go
-- rolloutlab: (line 1599) at 6f9bb6d362c7ae6a6c4875cb3c70c9685062cbbd, copied verbatim; upstream runs
-- rolloutlab: the five statements as one migration. Apache-2.0, Copyright The Miniflux Authors; see ../NOTICE.
-- rolloutlab-source: new internal/database/migrations.go
ALTER TABLE api_keys ADD COLUMN token_hash bytea;
-- rolloutbench migration backfill_token_hash (backfill, migrations/02_backfill_token_hash.sql)
-- rolloutlab: Statement 2 of the api_keys migration in miniflux internal/database/migrations.go
-- rolloutlab: (line 1599) at 6f9bb6d362c7ae6a6c4875cb3c70c9685062cbbd, copied verbatim; upstream runs
-- rolloutlab: the five statements as one migration. Apache-2.0, Copyright The Miniflux Authors; see ../NOTICE.
-- rolloutlab-source: new internal/database/migrations.go
UPDATE api_keys SET token_hash = sha256(convert_to(token, 'UTF8'));
-- rolloutbench migration token_hash_not_null (contract, migrations/03_token_hash_not_null.sql)
-- rolloutlab: Statements 3-4 of the api_keys migration in miniflux internal/database/migrations.go
-- rolloutlab: (line 1599) at 6f9bb6d362c7ae6a6c4875cb3c70c9685062cbbd, copied verbatim; upstream runs
-- rolloutlab: the five statements as one migration. Apache-2.0, Copyright The Miniflux Authors; see ../NOTICE.
-- rolloutlab-source: new internal/database/migrations.go
ALTER TABLE api_keys ALTER COLUMN token_hash SET NOT NULL;
CREATE UNIQUE INDEX api_keys_token_hash_idx ON api_keys (token_hash);
-- rolloutbench migration drop_token (contract, migrations/04_drop_token.sql)
-- rolloutlab: Statement 5 of the api_keys migration in miniflux internal/database/migrations.go
-- rolloutlab: (line 1599) at 6f9bb6d362c7ae6a6c4875cb3c70c9685062cbbd, copied verbatim; upstream runs
-- rolloutlab: the five statements as one migration. Apache-2.0, Copyright The Miniflux Authors; see ../NOTICE.
-- rolloutlab-source: new internal/database/migrations.go
ALTER TABLE api_keys DROP COLUMN token;
