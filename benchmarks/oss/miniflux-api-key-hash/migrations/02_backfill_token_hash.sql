-- rolloutlab: Statement 2 of the api_keys migration in miniflux internal/database/migrations.go
-- rolloutlab: (line 1599) at 6f9bb6d362c7ae6a6c4875cb3c70c9685062cbbd, copied verbatim; upstream runs
-- rolloutlab: the five statements as one migration. Apache-2.0, Copyright The Miniflux Authors; see ../NOTICE.
-- rolloutlab-source: new internal/database/migrations.go
UPDATE api_keys SET token_hash = sha256(convert_to(token, 'UTF8'));
