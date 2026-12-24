# Decisions — 011 Team profile operations

- D1 (reversible): S3 objects live at `<prefix>sha256/<2>/<62>` with the hex digest as object
  metadata; uploads are staged locally to compute the address first; every read is verified.
- D2 (reversible): the S3 CAS is configured only by `ROLLOUTLAB_CAS_S3_*` with secrets via `_FILE`;
  a partial configuration fails start-up instead of silently using the file CAS. Client: minio-go
  v7.4.1.
- D3 (reversible): WAL archiving uses PostgreSQL's own `archive_command` / `restore_command` with a
  small helper instead of an external backup tool; failures exit above 125 so recovery aborts rather
  than promoting early. Reference `archive_timeout=60`.
- D4 (reversible): the migration manifest is compiled into the signed binary; 0.1.0 installs adopt it
  on first start; migrations run under an advisory lock.
- D5 (reversible): the install guide itself is the test: blocks marked `<!-- ci:run -->` are run by
  `scripts/ci/doc_steps.py`, so the documentation and the check cannot drift apart.
- D6 (reversible): support policy: latest 0.x minor supported, previous minor gets security fixes for
  90 days; upstream EOL dates from official sources accessed 2026-12-22 (MySQL 8.4 end dates could
  not be verified).
- D7: durable metadata on PostgreSQL
  ([ADR 0003](../../docs/adr/0003-durable-campaigns-without-workflow-engine.md),
  [RFC 0001](../../docs/rfcs/0001-durable-campaigns-instead-of-temporal.md)).
- D8 (awaiting owner): an independent third-party installation needs a person outside the project.
- D0 (ADR 0010): this folder uses the local Spec Kit templates
  ([ADR 0010](../../docs/adr/0010-local-spec-kit-templates.md)) and was backfilled after delivery.
