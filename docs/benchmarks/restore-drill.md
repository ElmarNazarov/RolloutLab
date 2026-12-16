# Restore drill (RL-NFR-11)

Results recorded on 2026-12-16 for `scripts/drills/restore-drill.sh` (postgres:17.6-bookworm, single Docker host).

| Step | Result |
|---|---|
| Seed | project, finished model campaign, signed bundle in PostgreSQL + data dir |
| Backup | pg_dump -Fc + data-dir tarball in 2 s |
| Disaster | database container and data dir deleted |
| Restore + verify | fresh PostgreSQL, pg_restore, data dir restored, campaign/result/bundle verified, bundle still trusted |
| **RTO measured** | **11 s** (target ≤ 2 h) |
| RPO | equals the backup interval; with the documented 15-minute schedule ≤ 15 min (writes after the last backup are lost) |

Found by the drill: a data-dir copy that loses file modes leaves `signing.key` world-readable and
startup refuses it (POLICY_DENIED); the script now archives and restores with `tar -p`.

The drill covers the reference metadata size of a fresh install; restore time grows with the
database and CAS size and must be re-measured on the production-sized data set.
