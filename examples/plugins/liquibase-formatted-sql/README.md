# liquibase-formatted-sql (reference plugin)

Lets a RolloutLab project use Liquibase [formatted SQL](https://docs.liquibase.com/concepts/changelogs/sql-format.html)
changelogs as migration recipes:

```yaml
# rolloutlab.yaml
recipes:
  - {id: migration-01, kind: liquibase, file: db/changelog/001-expand.sql}
plugins:
  - {name: liquibase-formatted-sql, version: 1.0.0, digest: "sha256:…"}   # from `rolloutlab plugin list`
```

What it does: drops `--changeset`/`--comment`/precondition directives, turns `--rollback` lines into
the approved reverse migration (applied in reverse order), marks `runInTransaction:false`
changesets non-transactional and substitutes `${schema}` → `public`. Any other `${…}` placeholder
is rejected rather than guessed. The resulting SQL is analyzed and executed by RolloutLab itself;
the plugin cannot run commands.

Install (administrator, local only): `rolloutlab plugin install examples/plugins/liquibase-formatted-sql`.
