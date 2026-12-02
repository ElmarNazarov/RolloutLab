Create the two secret files before `docker compose up` (they are git-ignored):

    openssl rand -hex 24 > deploy/compose/secrets/metadata_password
    printf 'postgresql://rolloutlab:%s@metadata:5432/rolloutlab?sslmode=disable' "$(cat deploy/compose/secrets/metadata_password)" > deploy/compose/secrets/metadata_dsn

`scripts/compose-init.sh` does this for you.
