# 006 Database matrix (RL-FR-11, RL-FR-13, RL-FR-04, RL-FR-20, RL-NFR-16)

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

## Deny and edge cases

- Database engines without a lab implementation (MariaDB, others) are `UNSUPPORTED` at manifest build.
- A database version outside the certified matrix (PostgreSQL 16/17, MySQL 8), an untagged image, a
  project `database` declaration that contradicts the topology image, or a runtime profile naming
  another engine is an UNKNOWN lab note: the run happens, but no `TESTED_PASS` claims it.
- MySQL DDL commits implicitly: every MySQL migration step is non-transactional in the inventory.
- Backfill recipes on MySQL are `UNSUPPORTED` (the batched runner is PostgreSQL-only).
- Oracle queries on MySQL with more than one statement, client terminators or positional arguments are
  refused before reaching the server; writes are refused by the server (SELECT-only account).
- Runner jobs: tool other than alembic/flyway, unpinned image, argv not starting with the tool, newline or
  NUL in an argument, absolute or `..` paths, more than 64 files, files above 4 MiB or 8 MiB in total,
  credential-looking env values: refused before anything is created.
- Alembic merge revisions, branch labels, `depends_on`, a missing revision or a recipe revision that
  differs from the script are UNKNOWN statically and refused in the lab. Non-literal or uninterpreted
  `op.*` calls and any other Python statement are UNKNOWN (unparsed). A partly interpreted
  `downgrade()` is not a reverse step and its unknown parts count as destructive.
- Flyway file names that are not versioned migrations are UNKNOWN; Flyway undo is not run (declare a
  `reversible` script instead).
- A lab runtime without runner support reports alembic and flyway steps as `UNSUPPORTED`.

## Non-goals

- Running the project's own `env.py` or importing application modules in the Alembic runner.
- Flyway Teams features (undo, callbacks), repeatable migrations, Java migrations.
- MariaDB, PostgreSQL < 16, MySQL 5.7.
- Cluster (kind) execution of the new profiles (RL-FR-35).
