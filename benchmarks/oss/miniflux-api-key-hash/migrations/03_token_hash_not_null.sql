-- rolloutlab: Statements 3-4 of the api_keys migration in miniflux internal/database/migrations.go
-- rolloutlab: (line 1599) at 6f9bb6d362c7ae6a6c4875cb3c70c9685062cbbd, copied verbatim; upstream runs
-- rolloutlab: the five statements as one migration. Apache-2.0, Copyright The Miniflux Authors; see ../NOTICE.
-- rolloutlab-source: new internal/database/migrations.go
ALTER TABLE api_keys ALTER COLUMN token_hash SET NOT NULL;
CREATE UNIQUE INDEX api_keys_token_hash_idx ON api_keys (token_hash);
