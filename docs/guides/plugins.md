# Writing a RolloutLab plugin (Extension SDK v1)

Plugins extend RolloutLab with **data, not code**. Contract `migration-adapter/v1` lets a plugin
teach RolloutLab a migration file format: the adapter rewrites a tool-specific file into plain
PostgreSQL that RolloutLab itself analyzes (static DDL effects) and executes in the isolated lab.
A plugin cannot run commands, read files outside its input, open network connections, change
policies, or influence verdict rules.

## Layout

```
my-plugin/
  plugin.yaml                       # schemas/plugin/plugin.v1.schema.json
  README.md, LICENSE                # optional
  conformance/<kind>/<case>/input.sql
                                     expected.sql | expected.error
                                     expected.rollback.sql (optional)
```

Any other file (scripts, binaries, symlinks) makes the plugin uninstallable.

## Manifest

See `examples/plugins/liquibase-formatted-sql/plugin.yaml` — the reference third-party-style plugin.
Fields: `name`, semantic `version`, SPDX `license` (allow-list), `compatibility.rolloutlab`
(major.minor), `compatibility.contract: migration-adapter/v1`, `capabilities: [migration-adapter]`
and up to four `migrationAdapters` with `kind` (the recipe kind it serves; `sql` and `backfill`
are reserved), `header`, `dropLines` (RE2 regular expressions — linear time), `rollbackPrefix`,
`nonTransactionalMarker`, `placeholders` (literal values only) and `maxBytes`.

## Contract suite

`rolloutlab plugin verify <dir>` runs your cases plus the host suite:

| Kind | Check |
|---|---|
| normal | each `expected.sql` / `expected.rollback.sql` matches exactly |
| denied | each `expected.error` substring is produced; unresolved `${…}` placeholders are rejected |
| mismatch | input without the declared header is rejected |
| timeout | input above `maxBytes` is refused instead of processed |
| cancel | a cancelled context aborts |
| retry | two runs on the same input are identical |
| cleanup | adapters are pure; nothing to clean up |

At least one normal and one denied case per adapter are mandatory.

## Installation and activation

1. An administrator reviews the directory and runs `rolloutlab plugin install <dir>` on the host
   (there is no remote or message-triggered installation). The tree is stored under
   `$ROLLOUTLAB_HOME/plugins/<name>/<version>` with its digest.
2. A project activates it by pinning the exact digest in `rolloutlab.yaml`:
   `plugins: [{name: …, version: …, digest: "sha256:…"}]`.
3. Every load re-hashes the installed tree; a changed file, another version or a different digest
   is `POLICY_DENIED`. An update that changes capabilities or recipe kinds needs
   `--allow-capability-change`.
4. The recipe digest that reviewers approve includes the plugin digest, so changing the plugin
   invalidates earlier approvals.

Without an activated adapter, a recipe of an unknown kind remains `UNKNOWN` in the inventory and
`UNSUPPORTED` in the lab — never silently valid.

## Not in v1

Runtime adapters (new lab runtimes) and contract adapters (new API/event schema formats) are not
pluggable yet; they are built in. See `docs/specifications/traceability.yaml` (RL-FR-33).
