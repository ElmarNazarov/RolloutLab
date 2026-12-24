# Analyze — 009 Reference-host benchmark series

This folder was backfilled after delivery from PR #20 (e075a1b); it was not written before coding
as SD-03 asks.

- IDs used: RL-NFR-02, RL-NFR-04, SD-03; all exist in the requirement index (specs/revision-manifest.json) and traceability.yaml.
- Coverage: scenarios 1 and 3 map to T-009-01, T-009-03, T-009-06 and T-009-07; scenario 2 to
  T-009-05 and T-009-07; scenario 4 to T-009-04; deny cases to T-009-02. Every done task names files
  and tests that exist.
- Recorded numbers (from `docs/benchmarks/reference-host.md`): planner p95 0.337 s over 400 calls,
  cold p95 0.402 s, max 0.432 s on 9261 states / 15092 edges; cached lab setup median 3.365 s over
  20 runs, 0 failed, p95 6.674 s. Both "meets target".
- Conflicts: `benchmarks/README.md` still says the lab series (RL-NFR-04) is "pending — not run
  yet", while `docs/benchmarks/reference-host.md`, CHANGELOG and traceability record the measured
  lab series. The README line is stale. The PR's last commit title mentions cold pull/build timings,
  but the repository records none (see gaps).
- Gaps:
  - Not the reference host: an 8-CPU cgroup on a larger machine (Docker Desktop, WSL2); memory capped
    at the Docker VM maximum (15.6 GiB), below the reference 32 GiB.
  - The CPU model differs from the unspecified reference vCPU; single-thread speed is not normalised;
    the hypervisor's mapping of pinned vCPUs to performance or efficiency cores and other host load
    are not controlled.
  - Cold image pulls and builds (RL-NFR-04 "measured separately") are not part of this series and no
    separate measurement is committed (T-009-08 open).
  - traceability.yaml lists no gaps for RL-NFR-02 or RL-NFR-04; the limits above come from
    `docs/benchmarks/reference-host.md`.
- Open assumptions: fewer resources than the reference make the passing result conservative; the
  same series on a physical reference host would also meet the targets (not measured, T-009-09).
