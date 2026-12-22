# Upgrades and rollback

This page covers upgrading a RolloutLab install whose metadata lives in PostgreSQL (Compose, team
and Helm profiles), and rolling back (Master §13; RL-NFR-20). The personal profile without
PostgreSQL keeps its state in `state.json`; back up the data directory before you upgrade it.

## How the metadata schema is versioned

- Migrations are SQL files embedded in the binary (`internal/storage/migrations/NNNNN_name.sql`),
  applied by [goose](https://github.com/pressly/goose) at start-up of `serve`, `worker` and every
  CLI command that opens the database. goose records applied versions in `goose_db_version`.
- **Digest pinning.** `internal/storage/migrations/SHA256SUMS` lists every migration with its
  SHA-256 and is compiled into the binary, which the release signs (cosign, see
  [Verifying a release](../guides/verify-release.md)). At start-up RolloutLab refuses to run, with
  `CONFLICT`, when:
  - an embedded migration does not match the manifest, or a file is missing from either side;
  - the database has applied a version this binary does not know (the schema is newer than the
    binary: an older release must not run against it);
  - the digest recorded when a migration was applied (table `rolloutlab_schema_migrations`)
    differs from the manifest (the migration was modified after it was applied).
- Installs from before digests were recorded (0.1.0) adopt the manifest's digests on the first
  start of a newer binary.
- Migrations that were released are never edited (a test pins the digests of released
  migrations). Every schema change is a new migration with a `-- +goose Down` section.
- Migrations run under a PostgreSQL advisory lock, so API and workers that start together migrate
  one at a time.

`rolloutlab db status` lists the pinned migrations, which are applied, and whether start-up
would accept the database (exit 2 and the reason when it would not):

```sh
rolloutlab db status            # or: docker compose exec rolloutlab rolloutlab db status
```

## Upgrade

1. Read the release notes (`CHANGELOG.md`) and [verify the release](../guides/verify-release.md).
2. Back up: a base backup with WAL archiving ([point-in-time recovery](pitr.md)) or
   `pg_dump -Fc`, plus the data directory (`signing.key`, `plugins/`, `bootstrap-token`; `cas/`
   unless the CAS is on S3). Note the time: it is your rollback target.
3. Stop the workers, then the API (graceful drain: running campaigns are re-queued by lease expiry
   and re-run; approvals and finished evidence are kept).
4. Start the new API: it migrates the schema. Check `rolloutlab db status` and `/healthz`.
5. Start the new workers.

Bundle manifests and the other public contracts are versioned (`docs/compatibility.md`); bundles
exported by older releases are validated against their own schema version and are never partially
trusted.

## Rollback

An older binary refuses a schema that a newer release migrated. Roll back in one of two ways.

### Restore the pre-upgrade backup (always works)

Stop every RolloutLab process, restore the metadata database to the time noted in step 2 (PITR:
`recovery_target_time`, see [pitr.md](pitr.md); dump: `pg_restore` into an empty database),
restore the data directory if it changed, and start the old release. Writes made after the backup
are lost; campaigns run since then must be run again.

### Run the Down migrations (only when they keep data)

`rolloutlab db downgrade --to <version> --yes` runs the `Down` sections of the newer migrations
with the **newer** binary (an older binary does not contain them), then removes their recorded
digests. Stop every server and worker first. It refuses a database that fails verification.

| Version | Migration | Down keeps data? |
|---|---|---|
| 00001 | `metadata_v1`: all tables | **No**: drops every table. Never downgrade below 1; restore a backup instead |
| 00002 | `referential_integrity`: project foreign keys | Yes: drops the constraints only |

The downgrade from 00002 to 00001 and the upgrade back are tested against PostgreSQL in CI
(`TestMigrationDigestsPG`, Go job with a PostgreSQL service): data is kept, the constraints are
restored, and modified, unknown and newer migrations are refused.

## Adding a migration (contributors)

1. Add `internal/storage/migrations/NNNNN_name.sql` with `-- +goose Up` and `-- +goose Down`.
2. Regenerate the manifest: `cd internal/storage/migrations && sha256sum 0*.sql > SHA256SUMS`.
3. Extend `TestMigrationDigestsPG` if the Down section must keep data, and add a row to the table
   above. When the migration ships in a release, add its digest to `TestReleasedMigrationsAreFrozen`.
