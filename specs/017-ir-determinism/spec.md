# 017 Deterministic IR contract order (RL-NFR-05, RL-FR-10, RL-FR-07)

Backfilled after delivery from PR #29; SD-03 asks for this folder before coding.

## Problem

The RolloutBench lab v1 run on the 0.1.1 catalogue replayed 73/74 campaigns identically: the replay
of `unsafe-db-contract-requires-dropped/memcached-py` reported an IR digest mismatch with the same
verdict. `inventory.Build` ranged over the approved contracts in Go map order, so two approved
contracts on one service version put their provenance, and same-channel declarations, into the IR
in a random order. RL-NFR-05 asks for identical replays. Two contracts that declare one channel with
different shapes also let the highest contract id win silently, which RL-FR-10 forbids (unknowns
must be reported, never guessed).

## Requirements

- RL-NFR-05, RL-FR-07: the IR is a deterministic function of its inputs: approved contracts are
  visited in id order and per-version channels are sorted stably.
- RL-FR-10: same-channel declarations with different kind, write or read shapes from two approved
  contracts of one service version become an UNKNOWN naming both contract ids; identical shapes
  (read order ignored) stay valid.

## Acceptance scenarios

1. **Repeated builds.** Given a release with two approved contracts on one service version, when the
   inventory is built repeatedly, then the IR digest is the same every time.
2. **Shuffled input order.** Given copies of every RolloutBench lab case with shuffled file order,
   when their IR is built, then the digests are identical (`TestCaseIRDigestDeterministic`).
3. **Reported case.** Given `unsafe-db-contract-requires-dropped/memcached-py`, when it is run and
   replayed through the engine, then the replay matches (`TestReportedCaseReplayMatchesCampaign`).
4. **Reference examples.** Given the reference examples with random extra approved contracts (seeded),
   then the IR digest is stable.
5. **Conflicting shapes.** Given two approved contracts with different shapes for one channel, then
   the version gets an UNKNOWN naming both ids, release inspect lists an inventory gap, the supplied
   order is MODEL_UNKNOWN and the campaign INCONCLUSIVE (before the fix it was MODEL_PASS).
6. **Identical shapes.** Given two approved contracts with the same shapes for one channel, then no
   UNKNOWN is added.

## Deny and edge cases

- A conflict is never resolved by picking one contract; it is an UNKNOWN and never a pass.
- Read order differences alone are not a conflict.
- The source-scan linearity test is judged by the time ratio for a 4x larger file, not by a
  wall-clock cap (RL-FR-27), so it does not flake on slow runners.

## Non-goals

- Merging compatible contract shapes into one model.
- Changing the IR schema.
