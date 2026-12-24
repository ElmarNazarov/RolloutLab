# Reference

Generated files are produced from the code by `just docs-reference` (`go run ./internal/docgen/gen`);
CI fails when a committed file is not current (`internal/docgen` test and the `docs-reference` step
in [ci.yml](../../.github/workflows/ci.yml)). Do not edit them by hand.

| Document | Contents | Source |
|---|---|---|
| [CLI](cli.md) | Every `rolloutlab` command, its arguments and flags with defaults | generated from the cobra command tree |
| [REST API](api.md) | Every `/v1` operation with parameters, request bodies, status codes, and the problem types | generated from [`internal/api/openapi.yaml`](../../internal/api/openapi.yaml) and the error codes |
| [Configuration](config.md) | Every environment variable the code reads and every Helm value, with defaults | generated from the code's environment lookups and [`values.yaml`](../../deploy/helm/rolloutlab/values.yaml) |
| [Exit codes and verdicts](exit-codes.md) | CLI exit codes, campaign, candidate and recovery verdicts, gate outcomes | generated from `internal/cli`, `internal/domain` and `internal/policy` |
| [Glossary](glossary.md) | Campaign, bundle, rehearsal, lab, oracle, holdout, IR, contract and other terms | written by hand |

Related: JSON Schemas of the public contracts in [`schemas/`](../../schemas), the
[quick start](../guides/quickstart.md) and [CI integration](../guides/ci-integration.md).
