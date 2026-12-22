# Checklist

- [x] Every rule in spec.md has a failing-first test (see tasks.md); the Windows tests and the bundle limit test could only be written together with the code (no Windows host; Build limits).
- [x] Boundary tests: cap-1, cap, cap+1 for the file limit, the tree limit and the release budget; invalid configuration.
- [x] Oversized file never scanned as empty content; reported unknown names path and version.
- [x] No limit read from imported input; only boot configuration.
- [x] Windows tests compile with `GOOS=windows go vet` and run only on Windows.
- [x] Windows tests green on `windows-latest` (ci.yml job `windows`, green since CI run 50779651067).
- [x] Traceability keeps the Windows gap until the windows CI job is green.
- [x] Docs carry only requirement IDs; CHANGELOG and compatibility updated.
