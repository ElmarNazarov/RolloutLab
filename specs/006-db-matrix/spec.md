# 006 Database matrix (RL-FR-11, RL-FR-13, RL-FR-14, RL-FR-04, RL-FR-20, RL-FR-35, RL-NFR-16)

Extends the certified lab database profile beyond PostgreSQL 17 with Liquibase: PostgreSQL 16, MySQL 8
and the Alembic and Flyway migration tools run in the lab.

## Scenarios

1. **PostgreSQL 16 and 17.** The lab database image comes from the topology (digest-pinned). Both
   `postgres:16.x` and `postgres:17.x` produce the same hardened container (read-only root
   filesystem, tmpfs data directory, minimal capabilities, ephemeral identity). Migrations, oracle
   predicates, acked-write checks and `pg_dump`/`pg_restore` snapshots behave identically.
2. **MySQL 8.** A topology database image `mysql:8.x` starts a MySQL lab database with the same
   hardening (container `mysql`, port 3306, `MYSQL_*` ephemeral identity, binary log and flush
   durability off). Services get a MySQL URL with the lab identity (scheme kept). The worker drives the
   server through the official client inside the database container (fixed argv, SQL on stdin):
   migrations, fixtures (ANSI quotes), flags, `mysqldump` snapshots and restores into a recreated
   database. Oracle predicates run as a SELECT-only account (`rl_oracle`) in a rolled-back READ ONLY
   transaction with a 10 s limit; acknowledged-write checks send ids as hexadecimal literals.
   The runtime profile `compose-mysql` is a lab runtime.
3. **Flyway.** A recipe `kind: flyway` names a versioned file `V<version>__<desc>.sql` and a runner image
   (`runner`, an `images[].ref`, pinned and bound to the recipe approval). Static view: the file is
   analysed by the trusted DDL parser like an sql recipe. Lab: Flyway runs the file with fixed argv
   (placeholders off, clean disabled, baseline below the target, earlier versions tolerated as missing).
4. **Alembic.** A recipe `kind: alembic` names one revision script, its `revision` and a runner image.
   Static view: literal `op.*` calls of `upgrade()` and `downgrade()` are rendered as DDL for the
   parser and the destructive-effect check. Lab: the runner gets a generated `alembic.ini`, a
   platform `env.py`, the script and an empty placeholder for its down revision; it stamps the schema
   at the down revision and upgrades; the reverse step runs `downgrade`.
5. **Runner isolation.** Every tool invocation runs in its own container: digest-pinned image, user
   65534, read-only root filesystem, no capabilities, `no-new-privileges`, memory/CPU/pids limits, only
   tmpfs writable, attached only to a private internal network whose other member is the lab database.
   The container idles (`sleep`) until the launcher unpacks the job files and execs the fixed steps.
   Container and network are removed after the job; `Down` and the reaper remove leftovers.
6. **Backfill on MySQL.** A `backfill` recipe on a MySQL lab database runs through the database's own
   client with the PostgreSQL semantics: key-ordered batches, each one script holding one
   transaction (lock the next keys, fill only NULL targets from the rows' old values, move the
   checkpoint to the batch's largest key); an interrupted run resumes from its checkpoint, a
   completed run starts over to pick up rows written since, and a `partialBackfill` fault
   interrupts and resumes it. Keys convert exactly between their type and the checkpoint text
   (integers, decimals, dates and datetimes, character keys in their own collation, binary keys
   as hex); fallback values travel as hexadecimal literals.
7. **Flyway repeatable and undo.** A recipe file `R__<desc>.sql` is a repeatable migration: analysed
   like a versioned file and run by the runner without a target version (Flyway applies it when its
   checksum is new). A recipe's `reversible` script may be the Flyway undo `U<version>__<desc>.sql`
   of the recipe's versioned file (same version, checked at load). Flyway OSS has no undo command,
   so the undo script runs as the reverse step through the lab connection and, in the same
   transaction on PostgreSQL, the undone script leaves `flyway_schema_history` (if present), so a
   later forward step runs the version again instead of skipping it. The same history cleanup
   follows any reverse script of a flyway recipe.
8. **Alembic revision graphs.** `down_revision` may be a tuple or list (merge revision),
   `branch_labels` and `depends_on` literal strings, tuples or lists. Every revision the step starts
   from (down revisions, then `depends_on`) gets a generated empty base placeholder; the schema is
   stamped at all of them (several heads), then upgraded to the revision. `downgrade` targets the
   first down revision (for a merge this unapplies the merge and the other branch's placeholder).
9. **Runners in the Kubernetes lab.** The kube lab runtime runs each tool job in a runner pod of its
   own: the digest-pinned runner image as user 65534 under restricted Pod Security (read-only root
   filesystem, all capabilities dropped, RuntimeDefault seccomp, no service account token, memory
   emptyDirs for `/tmp` and `/work` only), idle (`sleep`) until the launcher unpacks the job files
   and execs the fixed steps through pods/exec. The pod is not on the lab network; two
   NetworkPolicies allow only runner-to-database traffic on the database port (no DNS, no other
   egress, no ingress to the runner). Pod and policies are deleted after the job; `Down` deletes
   the namespace.
10. **Atomic MySQL restore.** Each snapshot (`mysqldump`) is loaded once into a verification scratch
   database; its tables and `CHECKSUM TABLE` values are the snapshot manifest (consistent with the
   dump by construction, and proof that it loads). A restore loads the dump into the scratch
   database `rl_restore`, compares its tables and checksums with the manifest, closes the other
   sessions on the lab database (`KILL CONNECTION` by server id) and then moves every current
   table to `rl_restore_old` and every restored table into the lab database in one `RENAME TABLE`
   statement (atomic in MySQL; lock wait bounded to 60 s), and drops both scratch databases.

## Deny and edge cases

- Database engines without a lab implementation (MariaDB, others) are `UNSUPPORTED` at manifest build.
- A database version outside the certified matrix (PostgreSQL 16/17, MySQL 8), an untagged image, a
  project `database` declaration that contradicts the topology image, or a runtime profile naming
  another engine is an UNKNOWN lab note: the run happens, but no `TESTED_PASS` claims it.
- MySQL DDL commits implicitly: every MySQL migration step is non-transactional in the inventory.
- Backfill keys on MySQL of other types (floating point, JSON, BLOB, ENUM, ...) are `UNSUPPORTED`;
  a backfill on a connection without a batched runner is `UNSUPPORTED`.
- A MySQL restore cannot be one transaction (DDL commits implicitly); it is atomic from the lab's
  point of view instead (scenario 10). A failed load, a scratch database that does not match the
  snapshot manifest or a failed swap leaves the lab database untouched and is an infrastructure
  error. A lab database or snapshot holding views, routines, triggers or events is `UNSUPPORTED`
  for restore (RENAME TABLE cannot move them atomically); the database stays untouched.
- Oracle queries on MySQL with more than one statement, client terminators or positional arguments are
  refused before reaching the server; writes are refused by the server (SELECT-only account).
- Runner jobs: tool other than alembic/flyway, unpinned image, argv not starting with the tool, newline or
  NUL in an argument, absolute or `..` paths, more than 64 files, files above 4 MiB or 8 MiB in total,
  credential-looking env values: refused before anything is created.
- Non-literal revision identifiers, a tuple as `revision`, malformed identifiers, a revision that
  names itself as a start revision, a branch label equal to a revision identifier, a missing revision
  or a recipe revision that differs from the script are UNKNOWN statically and refused in the lab. Non-literal or uninterpreted
  `op.*` calls and any other Python statement are UNKNOWN (unparsed). A partly interpreted
  `downgrade()` is not a reverse step and its unknown parts count as destructive.
- Flyway file names that are neither versioned nor repeatable migrations, and an undo script used as a
  forward step, are UNKNOWN statically and INVALID_INPUT in the lab; an undo script of another
  version than the recipe's file (or of a repeatable file) is refused at load.
- A lab runtime without runner support reports alembic and flyway steps as `UNSUPPORTED`. A runner
  pod that cannot start is an infrastructure error, never a migration failure.

## Non-goals

- Running the project's own `env.py` or importing application modules in the Alembic runner.
- Flyway Redgate-edition commands (the `undo` command itself), callbacks, Java migrations.
- MariaDB, PostgreSQL < 16, MySQL 5.7.
- Alembic histories beyond the step's own script: earlier revisions are generated placeholders.
