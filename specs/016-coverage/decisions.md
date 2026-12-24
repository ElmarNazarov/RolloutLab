# Decisions — 016 Statement and branch coverage

- D1 (reversible): floors are the measured levels rounded down and only ratcheted upwards; campaign
  and rehearsal statement floors were first set to 85 for timing margin (PR #19), then raised.
- D2 (reversible): branch coverage uses one pinned tool per language; Rust branch instrumentation
  needs a pinned nightly (nightly-2026-12-15) because it is unstable on stable rustc.
- D3 (reversible): campaign and rehearsal are covered through an in-memory lab runtime
  (`internal/rehearsal/rehearsaltest`) behind the optional `rehearsal.DBConnector` interface;
  container runtimes do not implement it, so production behaviour is unchanged.
- D4 (reversible): the measurement runs with a PostgreSQL DSN and `ROLLOUTLAB_PLANNER` and without
  Docker lab tests, the same configuration locally and in CI.
- No ADR or RFC applies.
