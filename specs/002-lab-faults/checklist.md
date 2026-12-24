# Checklist

- [x] Every rule in spec.md has a failing-first test (tasks.md).
- [x] Proxy runs without capabilities, read-only, non-root, internal network only (TestProxyContainerSpecHardening).
- [x] A delay that could not be set is UNSUPPORTED with its reason, never `fault.injected`.
- [x] A latency that cannot be removed is INFRA; a stall that cannot be thawed is INFRA.
- [x] workerInterrupt kills exactly one replica; single replica restarted and recovery time recorded.
- [x] workerInterrupt without an `ackedPresent` invariant is UNSUPPORTED.
- [x] Docker lab tests (T-002-06, T-002-07) run in ci.yml job `go`, step lab tests (traceability RL-FR-19, RL-T-18).
- [x] Traceability, compatibility, CHANGELOG updated (CHANGELOG entry added with PR #10); docs carry only requirement IDs.
