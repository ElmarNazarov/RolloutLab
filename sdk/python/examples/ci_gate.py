"""Create a release from the project registry, rehearse it, wait, print the matrix and gate.

Exit code follows the gate (0 only for a tested pass under policy).
    ROLLOUTLAB_SERVER=https://rolloutlab.internal ROLLOUTLAB_TOKEN=rlt_... python ci_gate.py demo-order release.yaml
"""

import os
import sys

from rolloutlab import Client


def main() -> int:
    project, spec = sys.argv[1], sys.argv[2]
    c = Client(os.environ["ROLLOUTLAB_SERVER"], os.environ["ROLLOUTLAB_TOKEN"], project)
    rel = c.create_release(spec)
    job = c.start_campaign(rel["id"], idempotency_key=f"ci-{os.environ.get('GITHUB_SHA', 'local')}-{rel['resolved']['digest']}")
    job = c.wait(job["id"])
    if job["state"] in ("WAITING_APPROVAL", "WAITING_INPUT"):
        print(f"campaign {job['id']} is {job['state']}: a reviewer must act in RolloutLab")
        return 2
    for cand in c.matrix(job["id"]):
        print(f"{cand['id']:<24} {cand['origin']:<9} model={cand['modelVerdict']:<13} lab={cand['labVerdict'] or '-'}")
    gate = c.gate(job["id"])
    print(f"gate {gate['mode']}: {gate['outcome']} (exit {gate['exitCode']})")
    return int(gate["exitCode"])


if __name__ == "__main__":
    raise SystemExit(main())
