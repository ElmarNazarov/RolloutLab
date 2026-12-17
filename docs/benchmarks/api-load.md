# API metadata read load (RL-NFR-07)

Run: `GO_DOCKER_ARGS="-e ROLLOUTLAB_PLANNER=/src/bin/rolloutlab-planner -e ROLLOUTLAB_TEST_LOAD=1" bash scripts/dev/with-postgres.sh go test ./internal/api/ -run TestMetadataReadLoad -v`

Results recorded on 2026-12-17. Go toolchain container on a 20-thread x86_64 host, PostgreSQL 17.6
in a container, API in-process over HTTP, while other test suites ran on the same machine.

| Metric | Value |
|---|---|
| Profile | PostgreSQL metadata, file CAS |
| Concurrent clients | 50 (bearer tokens, owner and reviewer roles) |
| Duration | 20 s |
| Requests | 40,005 (about 2,000 req/s) |
| Errors | 0 |
| p50 / p95 / p99 / max | 18 ms / **71 ms** / 115 ms / 277 ms |
| Target | p95 ≤ 500 ms |

Endpoints: project, campaign list, audit, and per campaign the campaign, gate, candidates, coverage
and result documents of five finished campaigns. Artifact transfer (bundle download) is excluded,
as the requirement measures it separately. Numbers are from one host and must be re-measured on
the reference server.
