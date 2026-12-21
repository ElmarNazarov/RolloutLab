# Plan

1. `internal/releases`: `SourceLimits`, `SetSourceLimits`, `DefaultMaxSourceFileBytes`, `DefaultMaxSourceTreeBytes`;
   `ReadTree` analyses files up to the cap, marks larger ones `Oversized` with a streamed digest.
2. `internal/boot`: read the two environment variables into `Config`, validate, call `SetSourceLimits`.
3. `internal/inventory`: unknown reason names the configured cap, not `MaxFileBytes`.
4. `internal/bundle`: Windows-tagged tests (real key creation, Users/Everyone read refused).
5. CI: `windows` job on `windows-latest`, Go 1.27.5, `go test ./internal/bundle/...`.
6. Docs: compatibility, CHANGELOG, ci-integration guide, traceability RL-FR-27.

Failure model: limits invalid -> startup error; oversize -> unknown (never pass); unreadable file -> error, never skipped.
