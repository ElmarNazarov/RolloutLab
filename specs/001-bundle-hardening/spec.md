# 001 Bundle hardening (RL-FR-27, RL-FR-04, RL-FR-10, RL-T-02, RL-NFR-19)

## Scenarios

1. **Windows signing key.** On Windows the `signing.key` DACL check (`internal/bundle/keyacl_windows.go`)
   runs in CI on `windows-latest`. A key created by the production path (`LoadOrCreateSigner`) is
   accepted. A key whose DACL grants Everyone or Users read access is refused with `POLICY_DENIED`.
2. **Large source files.** A file under a `sourcePaths` tree up to the analysis hard cap
   (default 64 MiB, server-side configurable) is read through one bounded pass, digested,
   statically analysed and snapshotted into the CAS. A file above the cap is still digested by
   streaming (drift stays visible) and is reported as a service unknown (`not statically analysed`),
   which turns a lab pass into `INCONCLUSIVE`.

## Deny and edge cases

- Exactly at the cap: analysed. One byte above: unknown. Below the old 4 MiB threshold: unchanged.
- A tree whose total exceeds the tree cap, or more than 5000 files: refused with `RESOURCE_LIMIT`.
- A configured cap of zero, negative, above the 1 GiB ceiling, or above the tree cap is refused at startup.
- Symlinks and special files stay excluded, never followed (RL-T-02).
- Bundle zip limits (entry, total, bundle bytes) are unchanged and still checked on import (§17.3);
  a snapshotted large source file larger than the per-entry bundle limit makes export fail loudly, not silently drop it.
- The Windows test never weakens the check: an unreadable ACL, a missing DACL or an unsupported ACE type is refused.

## Non-goals

- Analysing files above the hard cap; reading declared documents (contracts, recipes) above 4 MiB.
- Passing the Windows gap by unit tests alone: it closes only on a green `windows-latest` run.
