#!/usr/bin/env python3
"""Run the command blocks of a Markdown guide that are marked <!-- ci:run --> (RL-NFR-20, RL-T-30).

    python3 scripts/ci/doc_steps.py list docs/guides/install.md
    python3 scripts/ci/doc_steps.py run docs/guides/install.md --workdir /tmp/install

All marked blocks run in one bash process (variables and the working directory carry over), in an
empty work directory, with -euo pipefail. The first failing step stops the run and is reported with
its heading and line number. Only blocks of this repository's own documentation are run.
"""
from __future__ import annotations

import os
import re
import subprocess
import sys
import tempfile
from dataclasses import dataclass
from pathlib import Path

MARK = "<!-- ci:run -->"
FENCE = re.compile(r"^```(sh|bash)\s*$")


@dataclass
class Step:
    heading: str
    line: int
    code: str


def extract(text: str) -> list[Step]:
    steps: list[Step] = []
    heading = ""
    lines = text.splitlines()
    i = 0
    while i < len(lines):
        line = lines[i]
        if line.startswith("#"):
            heading = line.lstrip("#").strip()
        if line.strip() == MARK:
            j = i + 1
            while j < len(lines) and not lines[j].strip():
                j += 1
            if j >= len(lines) or not FENCE.match(lines[j]):
                raise ValueError(f"line {i + 1}: {MARK} must be followed by a sh or bash code block")
            k = j + 1
            while k < len(lines) and lines[k].strip() != "```":
                k += 1
            if k >= len(lines):
                raise ValueError(f"line {j + 1}: unterminated code block")
            steps.append(Step(heading, j + 1, "\n".join(lines[j + 1:k])))
            i = k
        i += 1
    return steps


def script(steps: list[Step]) -> str:
    out = ["set -euo pipefail", 'step="(none)"', 'trap \'echo "::error::doc step failed: $step" >&2\' ERR']
    for n, s in enumerate(steps, 1):
        label = f"{n}: {s.heading} (line {s.line})".replace("'", "")
        out += [f"step='{label}'", f"echo '::group::step {label}'", s.code, "echo '::endgroup::'"]
    out.append("echo 'all documented steps passed'")
    return "\n".join(out) + "\n"


def main(argv: list[str]) -> int:
    if len(argv) < 2 or argv[0] not in ("list", "run"):
        print(__doc__, file=sys.stderr)
        return 2
    steps = extract(Path(argv[1]).read_text(encoding="utf-8"))
    if not steps:
        print(f"{argv[1]}: no {MARK} blocks", file=sys.stderr)
        return 2
    if argv[0] == "list":
        for n, s in enumerate(steps, 1):
            print(f"{n}. {s.heading} (line {s.line})")
        return 0
    workdir = argv[3] if len(argv) >= 4 and argv[2] == "--workdir" else tempfile.mkdtemp(prefix="doc-steps-")
    os.makedirs(workdir, exist_ok=True)
    if os.listdir(workdir):
        print(f"{workdir} is not empty", file=sys.stderr)
        return 2
    return subprocess.run(["bash", "-c", script(steps)], cwd=workdir, check=False).returncode


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
