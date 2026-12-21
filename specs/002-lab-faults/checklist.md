# Checklist

- [x] Every rule in spec.md has a failing-first test (tasks.md).
- [x] Proxy runs without capabilities, read-only, non-root, internal network only (TestProxyContainerSpecHardening).
- [x] A delay that could not be set is UNSUPPORTED with its reason, never `fault.injected`.
- [x] A latency that cannot be removed is INFRA; a stall that cannot be thawed is INFRA.
- [x] workerInterrupt kills exactly one replica; single replica restarted and recovery time recorded.
- [x] workerInterrupt without an `ackedPresent` invariant is UNSUPPORTED.
- [ ] Docker lab tests (T6, T7) green, run once at the end.
- [ ] Traceability, compatibility, CHANGELOG updated; docs carry only requirement IDs (CHANGELOG pending).
