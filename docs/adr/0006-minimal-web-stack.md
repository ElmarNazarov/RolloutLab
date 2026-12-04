# 0006 Minimal web stack

Status: accepted (RL-FR-31, RL-NFR-18)

**Context.** The UI shows evidence: matrices, timelines, coverage. It must be keyboard accessible,
bilingual, and must never hold an admin token in the browser.

**Decision.** Next.js App Router with React, plain CSS (semantic tables, focus styles, reduced
motion), server-side proxy route holding the token in an HTTP-only cookie, polling for campaign
progress. No CSS framework, graph library or client cache library.

**Consequences.** Small dependency surface and simple CSP. The state graph is rendered as tables,
not as an interactive graph; adding a graph view later needs its own accessibility review.
Lockfiles use npm rather than pnpm.
