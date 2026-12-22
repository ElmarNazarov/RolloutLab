Create the two secret files before `docker compose up` (they are git-ignored):

    chmod 700 deploy/compose/secrets
    openssl rand -hex 24 > deploy/compose/secrets/metadata_password
    printf 'postgresql://rolloutlab:%s@metadata:5432/rolloutlab?sslmode=disable' "$(cat deploy/compose/secrets/metadata_password)" > deploy/compose/secrets/metadata_dsn
    chmod 644 deploy/compose/secrets/metadata_password deploy/compose/secrets/metadata_dsn

Compose bind-mounts file secrets with their host permissions, and the containers run as uid 10001
(rolloutlab) and 999 (postgres), so the files must be world-readable (0644). The directory itself
is 0700 so other host users cannot reach them.

`scripts/compose-init.sh` does this for you, and also sets `DOCKER_GID`.

The team profile (`compose.team.yaml`) also needs the object store credentials, used by MinIO, the
S3 CAS and the WAL archive:

    printf 'rolloutlab-%s' "$(openssl rand -hex 6)" > deploy/compose/secrets/cas_access_key
    openssl rand -hex 24 > deploy/compose/secrets/cas_secret_key
    chmod 644 deploy/compose/secrets/cas_access_key deploy/compose/secrets/cas_secret_key

`scripts/compose-init.sh --team` creates them.
