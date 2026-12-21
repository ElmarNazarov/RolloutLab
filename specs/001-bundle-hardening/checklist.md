# Checklist

- [ ] Every rule in spec.md has a failing-first test (see tasks.md).
- [ ] Boundary tests: cap-1, cap, cap+1 for the file limit; tree limit; invalid configuration.
- [ ] Oversized file never scanned as empty content; reported unknown names path and version.
- [ ] No limit read from imported input; only boot configuration.
- [ ] Windows tests compile with `GOOS=windows go vet` and skip on other systems.
- [ ] Traceability keeps the Windows gap until the windows CI job is green.
- [ ] Docs carry only requirement IDs; CHANGELOG and compatibility updated.
