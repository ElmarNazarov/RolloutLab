# MCP server

`rolloutlab mcp` (stdio, local principal) or `POST /mcp` (Streamable HTTP, bearer token, same
authorization as REST).

| Tool | Kind |
|---|---|
| `get_release_diff` | read-only |
| `propose_rollout_plan` | lab job (model only), returns a run handle |
| `start_rehearsal` | lab job, returns a run handle |
| `get_run_status`, `list_candidates`, `get_counterexample`, `get_recovery_boundary`, `export_verified_plan` | read-only, paginated, size-capped |
| `replay_plan` | lab job (fresh replay, no model) |
| `cancel_rehearsal` | effect, idempotent |

Resources: `rolloutlab://project/{p}/run/{r}/summary|result|coverage`. There is **no approval
tool**: approvals belong to authenticated human reviewers. Tool annotations describe effects, but
the server enforces scopes regardless of hints.

Example client configuration (stdio):

```json
{"mcpServers": {"rolloutlab": {"command": "rolloutlab", "args": ["mcp"]}}}
```

`export_verified_plan` on a revoked bundle returns a normal result with `revoked: <reason>`,
`verified: false` and no download link; a revoked bundle is never a verified plan.
