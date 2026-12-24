# 009 Reference-host benchmark series (RL-NFR-02, RL-NFR-04)

Backfilled after delivery from PR #20; SD-03 asks for this folder before coding.

## Problem

RL-NFR-02 (planner p95 ≤ 5 s on the 8 vCPU / 32 GiB reference host for a model of at least 1k
states and 10k edges) and RL-NFR-04 (median cached lab setup ≤ 5 min on the reference small
topology; cold pulls and builds measured separately) were measured only on an unpinned 20-CPU
machine, and the lab setup median had no harness at all. Maintainers and adopters need a
repeatable series that emulates the reference host, records the hardware it actually saw and keeps
the raw samples, so the claim is a measurement and not a promise.

## Requirements

- RL-NFR-02: 8-CPU pinned planner series (20 fresh processes × 20 `plan()` calls), nearest-rank
  p95 over all calls and over cold calls, model size and truncation checked before a target is met.
- RL-NFR-04: 20 cached setups of `examples/warehouse` timed from the lab request to `lab.ready`
  with lab containers pinned to the same CPUs; median against the 5 min target; failed setups stay
  in the run count.

## Acceptance scenarios

1. **Planner series.** Given `scripts/bench/reference-host.sh planner`, when it runs in a container
   pinned to CPUs 0-7 (`--cpus=8`), then `benchmarks/results/reference-host.json` holds the raw
   per-call samples, the hardware seen inside the container, cold/warm/all summaries and a status
   computed from the worse of cold p95 and all-call p95.
2. **Lab setup series.** Given `scripts/bench/reference-host.sh lab` with the Docker socket, when
   `TestReferenceLabSetupSeries` runs 20 cached setups, then the report holds request → ready,
   infrastructure-up and teardown phases with the run and failure counts.
3. **Generated report.** Given the JSON, when `scripts/bench/benchstats.py` renders
   `docs/benchmarks/reference-host.md`, then every number in the Markdown comes from the JSON and
   earlier sections not re-measured are kept.
4. **CPU pinning.** Given `ROLLOUTLAB_LAB_CPUSET`, when the lab creates containers, then each is
   pinned to that CPU set; without it nothing is pinned; a malformed set is rejected.

## Deny and edge cases

- Fewer than 20 lab setups: the result is INCONCLUSIVE, never "meets target".
- Failed setups stay in the denominator; all setups failed is not a pass.
- A truncated planner model or one below 1k states / 10k edges never meets the target.
- Processes reporting different model sizes are rejected; no processes is rejected.
- A slow median fails the target; unmeasured sections are reported as pending.

## Non-goals

- Running on a physical 8 vCPU / 32 GiB machine (the series emulates it with a CPU set).
- Normalising single-thread speed across CPU models.
- Cold image pulls and builds (RL-NFR-04 measures them separately; not part of this series).
