# Point-in-time recovery drill (RL-NFR-11)

Run with `scripts/drills/pitr-drill.sh` on 2026-12-22: PostgreSQL 17.6 with
`rolloutlab-walarchive` (`deploy/docker/metadata-pitr.Dockerfile`), MinIO from
`deploy/compose/compose.team.yaml`, `archive_timeout=60`, single Docker host.

| Step | Result |
|---|---|
| Archive | base backup, then continuous WAL archiving to the `rolloutlab-pitr` bucket |
| Load | finished campaign + signed bundle (evidence in the S3 CAS), one committed tick per second |
| Mistake | `DELETE FROM campaigns` 2 s after T1 |
| Disaster | primary killed (SIGKILL) and its volume deleted 75 s after the mistake |
| Restore A (end of archive) | **RTO 3.9 s**; **crash RPO 51.7 s** (40 of 75 acknowledged ticks lost); the mistake is replayed (0 campaigns) |
| Restore B (to T1) | **RTO 14.0 s** including control-plane verification; **RPO at the target 0.6 s**; 16/16 ticks before T1, none after; campaign, result digest and bundle verified, bundle still trusted |

The crash RPO is bounded by `archive_timeout` plus the upload time of the last segment; the
reference `archive_timeout=60` keeps it far below the 15-minute target. The drill covers the
reference metadata size; replay time grows with the WAL volume since the last base backup.
