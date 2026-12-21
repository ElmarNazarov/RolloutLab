# Checklist

- [x] Every rule in spec.md has a test (tasks.md); runtime rules are tested against client-go fake clients.
- [x] No path runs shell text: probes and execs are fixed argv; the e2e script runs only its own commands.
- [x] Verdicts never weakened: unsupported faults UNSUPPORTED, unready infrastructure INCONCLUSIVE, renamed in-lab names UNKNOWN.
- [x] The runtime never touches namespaces it did not create; live leases are never removed.
- [x] Worker RBAC: no cluster-wide pod or exec rights; admission policy confines namespaces and RoleBindings.
- [x] Helm kube profile renders; refuses missing or open API egress CIDRs (helm template, local).
- [x] Kind tests compile and skip without `ROLLOUTLAB_TEST_KIND=1`.
- [ ] Kind tests and `scripts/dev/kind-e2e.sh` green (pending the first `kind-e2e` CI run; the gap stays until then).
- [x] Traceability RL-FR-35 updated; status stays partial until the end-to-end run is green.
- [x] Stall and VOLUME additions are test-first (proxy, kube runtime, rehearsal, releases); kind tests compile and skip.
- [ ] Kind fault tests and the fault rehearsal green in `kind-e2e` (pending the next CI run).
