# 011 Team profile operations: S3 CAS, PITR, migrations, support policy (RL-NFR-11, RL-NFR-20, RL-T-30)

Backfilled after delivery from PR #22; SD-03 asks for this folder before coding.

## Problem

The team profile kept evidence blobs on a local file CAS, the metadata store had a restore drill
but no point-in-time recovery, embedded metadata migrations were not pinned, there was no published
support policy and nothing checked that the public install guide works on a clean host. RL-NFR-11
asks for RPO ≤ 15 min / RTO ≤ 2 h on the persistent profile with a restore drill; RL-NFR-20 and
RL-T-30 ask for install, upgrade and restore from public docs observed on a clean host with a pinned
release. PR #33 later moved the install and verify guides to the 0.1.1 release.

## Requirements

- RL-NFR-20: S3-compatible CAS (SHA-256 addressed, verified on read, configured only by
  `ROLLOUTLAB_CAS_S3_*`), digest-pinned metadata migrations with `db status` / `db downgrade`,
  upgrade docs, support policy, team Compose overlay.
- RL-NFR-11: WAL archive helper (`rolloutlab-walarchive`) to an S3-compatible bucket with SHA-256
  verification, PITR drill measuring crash RPO/RTO and a restore before an operator mistake.
- RL-T-30: `docs/guides/install.md` installs the published, signed release and is executed step by
  step by the install-from-docs workflow on a fresh runner.

## Acceptance scenarios

1. **S3 CAS round trip.** Given the S3 CAS, when a blob is stored and read, then it is addressed by
   its SHA-256, re-uploads of an existing object are skipped and the same bytes come back as from the
   file CAS.
2. **Corruption on read.** Given an object whose bytes or metadata do not match its address, when it
   is read, then the read fails as corrupt.
3. **Start-up configuration.** Given a partial S3 configuration or an unreachable endpoint, when the
   control plane starts, then start-up fails; it never falls back to the file CAS.
4. **WAL archive.** Given `archive_command` / `restore_command` set to `rolloutlab-walarchive`,
   when segments are pushed and fetched, then each is verified before PostgreSQL sees it, an archived
   segment is never overwritten with other bytes, and integrity or connection failures exit above 125.
5. **PITR drill.** Given `scripts/drills/pitr-drill.sh`, when the primary is killed and its volume
   deleted, then an end-of-archive restore and a restore to a point before an operator mistake are
   measured and verified (`docs/benchmarks/pitr-drill.md`).
6. **Pinned migrations.** Given `internal/storage/migrations/SHA256SUMS` compiled into the binary,
   when an embedded migration, an unknown schema version or an applied digest does not match, then
   start-up refuses with CONFLICT; `db status` shows whether start-up would accept the database and
   `db downgrade --to N --yes` runs Down sections.
7. **Install from docs.** Given a fresh GitHub-hosted runner, when every `<!-- ci:run -->` block of
   `docs/guides/install.md` runs in order, then the release is downloaded, cosign-verified,
   checksummed, the image digest matches the signed digest, Compose starts and the first campaign
   runs; the first failing step fails the job.

## Deny and edge cases

- Wrong-sized existing S3 objects are healed on put; mismatched metadata is rejected.
- Invalid WAL names are refused; a base backup must be a complete data-directory tar.
- `db downgrade` without `--yes` or without `--to` is refused.
- Released migration digests are frozen; editing one fails the test.
- The install workdir must be empty; a `ci:run` mark without a code block is an error.

## Non-goals

- Installation by an independent third party (install-from-docs is clean-host evidence only).
- Managed cloud object stores other than S3-compatible endpoints; PITR for the personal profile.
