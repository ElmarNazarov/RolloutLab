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
| `view_evidence` | read-only, size-capped; opens the evidence viewer on hosts with MCP Apps |

Resources: `rolloutlab://project/{p}/run/{r}/summary|result|coverage`, and the evidence viewer
`ui://rolloutlab/evidence-viewer.html` (`text/html;profile=mcp-app`). There is **no approval
tool**: approvals belong to authenticated human reviewers. Tool annotations describe effects, but
the server enforces scopes regardless of hints.

**Evidence viewer (optional MCP App).** `view_evidence` returns a run's bounded evidence (state,
verdict, gate, coverage, candidates, recovery checkpoints, digests) as structured content; hosts
without MCP Apps show it as text. Its tool metadata points to the `ui://` resource, a static HTML
page with a deny-by-default Content Security Policy that only renders the tool result: it makes no
network requests, calls no tools and has no buttons that change anything. Rendering has been tested
against the protocol in unit tests, not in a specific host.

Example client configuration (stdio):

```json
{"mcpServers": {"rolloutlab": {"command": "rolloutlab", "args": ["mcp"]}}}
```

`export_verified_plan` on a revoked bundle returns a normal result with `revoked: <reason>`,
`verified: false` and no download link; a revoked bundle is never a verified plan.
