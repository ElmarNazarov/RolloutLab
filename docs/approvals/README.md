# Approval records (SD-01, SD-07, SD-09, SD-12)

This folder is the audit trail of owner and maintainer decisions. A decision is a small YAML file,
`APR-NNNN.yaml`, added by the person who decides, in their own pull request. Nothing else in the
repository (CI, scripts, agents) creates, edits or signs these records: tools and agents never
imitate an independent human approval.

## What can be approved

- requirement entries of [`docs/specifications/traceability.yaml`](../specifications/traceability.yaml)
  (`RL-FR-07`, `SD-01`, ...);
- the internal specification documents: `master` (the technical specification), `constitution`
  and `rfc-NNNN`. Their text lives in the private repository `ElmarNazarov/RolloutLab-internal`;
  their digests and the RFC statuses are public in
  [`specs/revision-manifest.json`](../../specs/revision-manifest.json)
  (schema: [`specs/revision-manifest.schema.json`](../../specs/revision-manifest.schema.json)), which
  carries no specification text.

## What the check does

`just spec-check` (`scripts/spec/check.py`) reads every record and:

- validates it against [`approval.schema.json`](approval.schema.json) (Draft 2020-12);
- for the constitution, the Master, every RFC whose status is `Accepted` or `Approved`, and every
  traceability entry with status `accepted`, takes the latest record by date and compares its
  `revision` with the current content. A mismatch is an **unapproved change** and fails the check;
  a document or entry that must be approved and has no record fails too (an accepted entry, an RFC
  marked Accepted);
- while the constitution or the Master has no record at all, it only warns that they await
  approval, so CI stays green; `just spec-release-check` turns those warnings into failures and
  also requires every requirement to be `accepted` (SD-09).

Document digests come from the internal files when a clone of the private repository is available
(`RL_INTERNAL_DIR`, default `.internal/` in the repository root), and from
`specs/revision-manifest.json` otherwise. With the clone, the check also proves that the manifest
matches the internal files; without it, that one check is reported as
`SKIPPED: requirements freshness against the Master (...)`, never as a pass, and the release gate
fails. A `commit:` revision of a document is looked up in this repository's history and then in the
internal clone's history; without the clone it is reported as SKIPPED (and fails the release gate).

## Record format

```yaml
id: APR-0001                 # unique, equals the file name
subject: [constitution]      # requirement IDs (RL-FR-07, SD-01, ...), constitution, master or rfc-NNNN
revision: sha256:<64 hex>    # or commit:<40 hex>
approver: your-github-login  # GitHub login of the person deciding; must author the pull request
role: owner                  # owner | maintainer (constitution, master and RFCs need the owner)
decision: approved           # approved | rejected
date: 2026-12-24             # YYYY-MM-DD
signature: docs/approvals/APR-0001.yaml.sig   # optional detached signature (path or URL)
notes: Approved as written.  # optional
```

`revision` pins exactly what was approved:

- `sha256:<hex>` approves one subject at its current content. Print the value with
  `python3 scripts/spec/check.py --digest SUBJECT` (for example `--digest constitution`,
  `--digest master`, `--digest rfc-0005`, `--digest RL-FR-07`). Documents are hashed with line
  endings normalised to LF (the value equals the `digest` recorded in the revision manifest); a
  requirement is hashed over its traceability entry without the `status` field, so moving an
  approved entry from `verified` to `accepted` keeps the digest, and any other change to the entry
  (tests, gaps, artifacts, links) needs a new approval.
- `commit:<sha>` approves every listed subject as it is at that commit (the commit must be in the
  history the check runs on; CI checks out the full history).

## How the owner records an approval

1. Read the document or entries to approve at a fixed revision (internal documents in the private
   repository, entries in `traceability.yaml`).
2. Create a branch and add `docs/approvals/APR-NNNN.yaml` with the next free number, your GitHub
   login, `role: owner`, the decision and the revision (`--digest` output or the commit).
3. For an approved RFC change its `Status:` line to `Accepted` in the private repository, run
   `just spec-extract` with the internal clone and commit the updated `specs/revision-manifest.json`
   in the same pull request; for requirements move the entries to `status: accepted` in
   `docs/specifications/traceability.yaml` (only entries that are `verified`, have tests and no gaps
   can be accepted).
4. Optionally sign the record (`ssh-keygen -Y sign -f ~/.ssh/id_ed25519 -n file APR-NNNN.yaml` or
   `gpg --detach-sign`) and commit the signature next to it, referenced by `signature`. The check
   verifies that the file exists, not the signature itself.
5. Open the pull request yourself and merge it under branch protection. Run `just spec-check`
   first, with the internal clone: it must pass.

A rejection is recorded the same way with `decision: rejected`; a later record for the same subject
supersedes an earlier one. Never edit or delete a merged record: add a new one.
