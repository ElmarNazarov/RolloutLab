# Plan — 011 Team profile operations

1. `internal/storage/s3cas.go`, `internal/storage/s3client.go`, `internal/storage/objstore.go`: S3
   CAS; `internal/boot/boot.go`: backend selection, fail-loud configuration; doctor reports the CAS.
2. `internal/pitr/archive.go`, `cmd/walarchive/main.go`: WAL and base-backup archive;
   `deploy/docker/metadata-pitr.Dockerfile`, `scripts/ops/pitr-basebackup.sh`.
3. `deploy/compose/compose.team.yaml`: MinIO and PostgreSQL 17.6 pinned by digest, WAL archiving.
4. `internal/storage/migrate.go`, `internal/storage/migrations/SHA256SUMS`, `internal/cli/cli.go`:
   pinned migrations, `db status`, `db downgrade`.
5. Drills: `scripts/drills/s3-cas-test.sh`, `scripts/drills/pitr-drill.sh`; results in
   `docs/benchmarks/pitr-drill.md`; procedures in `docs/operations/pitr.md`, `docs/operations/upgrade.md`.
6. Install from docs: `docs/guides/install.md`, `scripts/ci/doc_steps.py`,
   `.github/workflows/install-from-docs.yml`; guides moved to 0.1.1 in PR #33.
7. `docs/support-policy.md`, README, SECURITY.md, deployment and operations guides, CI deploy-config
   (team overlay render, PITR image build), traceability.

Failure model: corrupt or mismatched blob → corrupt read error; partial S3 config or unreachable
endpoint → start-up failure; WAL integrity or connection failure → exit > 125, recovery aborts;
migration mismatch → CONFLICT at start-up; failing install step → job failure.
