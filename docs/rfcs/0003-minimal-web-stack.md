# RFC 0003: Minimal web stack without Tailwind, TanStack Query and React Flow

- Requirements affected: RL-FR-31, RL-NFR-18, RL-T-27, SD-10
- Status: Proposed (awaiting owner decision; nothing in the Master changes until the owner approves, SD-01, SD-10, Master §16)
- Related ADR: [ADR 0006](../adr/0006-minimal-web-stack.md)
- Date: 2026-12-22

## Context

Master §6 names "Next.js/React TS, Tailwind, TanStack Query, React Flow for dependency/time graph,
no agent executing from browser", and §10 lists `pnpm-lock.yaml`. The web UI (`apps/web`) uses
Next.js App Router and React with plain CSS, a server-side proxy route that keeps the token in an
HTTP-only cookie, polling for campaign progress, and captioned tables (with row headers) for the
state graph, service dependencies and timelines. Lockfiles are npm's. ADR 0006 records the decision;
the Master text was not changed.

## Master text affected

- §6, paragraph "Use modular monorepo …", sentence "Next.js/React TS, Tailwind, TanStack Query,
  React Flow for dependency/time graph, no agent executing from browser."
- §10, line "`.github/{workflows,ISSUE_TEMPLATE}; justfile; go.mod; Cargo.lock; uv.lock; pnpm-lock.yaml`".

## Proposed Master change

```diff
-Next.js/React TS, Tailwind, TanStack Query, React Flow for dependency/time graph, no agent executing from browser.
+Next.js/React TS with plain CSS (no CSS framework), server-side data access through a proxy route
+that keeps the token in an HTTP-only cookie, polling for job progress, and the dependency/time graph
+rendered as accessible captioned tables (an interactive graph view may be added later behind its own
+accessibility review); no agent executing from browser.
```

```diff
-  .github/{workflows,ISSUE_TEMPLATE}; justfile; go.mod; Cargo.lock; uv.lock; pnpm-lock.yaml
+  .github/{workflows,ISSUE_TEMPLATE}; justfile; go.mod; Cargo.lock; uv.lock; package-lock.json (npm)
```

## Rationale

- RL-NFR-18 (keyboard and screen-reader access, bilingual UI) is easier to prove on semantic tables
  than on a canvas/SVG graph; RL-T-27 tests (vitest and Playwright) exercise the keyboard-only flow.
- Fewer runtime dependencies in the browser bundle and a simpler Content Security Policy.
- Data volume per page is small (one campaign); a client cache library adds little over polling.
- npm ships with Node, so the reference install and CI need no extra package manager.

## Alternatives

1. Adopt the named stack as written: three more dependencies, a graph component whose
   accessibility has to be proved separately.
2. Tailwind only: styling convenience without functional need.

## Consequences

- The state graph is a table, not an interactive picture; large graphs are paged and filtered.
- If rejected: Tailwind, TanStack Query and React Flow become mandatory, RL-T-27 accessibility tests
  must cover the graph component, and the lockfile moves to pnpm.

## Tests

Existing: RL-T-27 tests listed in `docs/specifications/traceability.yaml` (`apps/web/test/*.test.tsx`,
`apps/web/e2e/select-keyboard.spec.ts`). No behaviour changes with this RFC.
