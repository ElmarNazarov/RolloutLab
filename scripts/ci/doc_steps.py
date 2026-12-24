#!/usr/bin/env python3
"""Run the command blocks of a Markdown guide that are marked <!-- ci:run --> (RL-NFR-20, RL-T-30).

    python3 scripts/ci/doc_steps.py list docs/guides/install.md
    python3 scripts/ci/doc_steps.py script docs/guides/install.md   # print the generated bash script
    python3 scripts/ci/doc_steps.py run docs/guides/install.md --workdir /tmp/install

All marked blocks run in one bash process (variables, functions and the working directory carry
over), in an empty work directory, with -euo pipefail. The first failing step stops the run and is
reported with its heading and line number. Only blocks of this repository's own documentation are
run, and they run exactly as written: the marker is an HTML comment that readers do not see.

A marker may carry checks that do not change the commands readers see:

    <!-- ci:run expect="Verdict TESTED_PASS" expect="OBSERVED_UNSAFE" -->
        the block must exit 0 and its output (stdout and stderr) must contain every expect text;
    <!-- ci:run exit=4 expect="MODEL_ONLY" -->
        the block must end with exactly this exit code. Such a block runs in a subshell (it stops
        at its first failing command), so variables it sets do not carry over.
"""
from __future__ import annotations

import os
import re
import shlex
import subprocess
import sys
import tempfile
from dataclasses import dataclass, field
from pathlib import Path

MARK_PREFIX = "<!-- ci:run"
MARK = re.compile(r'^<!--\s*ci:run(?P<attrs>(?:\s+[a-z]+=(?:"[^"]*"|[^\s"]+))*)\s*-->$')
ATTR = re.compile(r'([a-z]+)=(?:"([^"]*)"|([^\s"]+))')
FENCE = re.compile(r"^```(sh|bash)\s*$")


@dataclass
class Step:
    heading: str
    line: int
    code: str
    exit: int = 0
    expect: list[str] = field(default_factory=list)


def parse_mark(line: str, n: int) -> tuple[int, list[str]]:
    m = MARK.match(line.strip())
    if not m:
        raise ValueError(f"line {n}: malformed marker {line.strip()!r}")
    code, expect = 0, []
    for name, quoted, bare in ATTR.findall(m.group("attrs")):
        value = quoted or bare
        if name == "exit":
            if not value.isdigit() or int(value) > 255:
                raise ValueError(f"line {n}: exit must be a number from 0 to 255, got {value!r}")
            code = int(value)
        elif name == "expect":
            if not value:
                raise ValueError(f"line {n}: empty expect")
            expect.append(value)
        else:
            raise ValueError(f"line {n}: unknown marker attribute {name!r}")
    return code, expect


def extract(text: str) -> list[Step]:
    steps: list[Step] = []
    heading = ""
    lines = text.splitlines()
    i = 0
    while i < len(lines):
        line = lines[i]
        if line.startswith("#"):
            heading = line.lstrip("#").strip()
        if line.strip().startswith(MARK_PREFIX):
            code, expect = parse_mark(line, i + 1)
            j = i + 1
            while j < len(lines) and not lines[j].strip():
                j += 1
            if j >= len(lines) or not FENCE.match(lines[j]):
                raise ValueError(f"line {i + 1}: ci:run must be followed by a sh or bash code block")
            k = j + 1
            while k < len(lines) and lines[k].strip() != "```":
                k += 1
            if k >= len(lines):
                raise ValueError(f"line {j + 1}: unterminated code block")
            steps.append(Step(heading, j + 1, "\n".join(lines[j + 1:k]), code, expect))
            i = k
        i += 1
    return steps


TRAP = "trap 'echo \"::error::doc step failed: $step\" >&2' ERR"


def _checks(s: Step) -> list[str]:
    out = []
    for e in s.expect:
        q = shlex.quote(e)
        out.append(f'grep -qF -- {q} "$ci_out" || {{ echo "::error::doc step $step: the output lacks "{q} >&2; exit 1; }}')
    return out


def script(steps: list[Step]) -> str:
    out = ["set -euo pipefail", 'step="(none)"', TRAP]
    if any(s.exit or s.expect for s in steps):
        out.insert(2, 'ci_out="$(mktemp)"')
    for n, s in enumerate(steps, 1):
        label = f"{n}: {s.heading} (line {s.line})".replace("'", "")
        out += [f"step='{label}'", f"echo '::group::step {label}'"]
        if s.exit:
            # A documented non-zero exit: run the block in a subshell that stops at its first failure,
            # without the ERR trap, and compare the code it ends with.
            out += ["trap - ERR", "set +e", "(", "set -e", s.code, ') 2>&1 | tee "$ci_out"',
                    "ci_rc=${PIPESTATUS[0]}", "set -e", TRAP,
                    f'[ "$ci_rc" -eq {s.exit} ] || {{ echo "::error::doc step $step: exit $ci_rc, documented {s.exit}" >&2; exit 1; }}']
            out += _checks(s)
        elif s.expect:
            # Inline (state carries over), output copied to $ci_out for the checks.
            out += ["exec 3>&1 4>&2", 'exec > >(tee "$ci_out") 2>&1', "ci_tee=$!", s.code,
                    "exec 1>&3 2>&4 3>&- 4>&-", 'wait "$ci_tee"']
            out += _checks(s)
        else:
            out.append(s.code)
        out.append("echo '::endgroup::'")
    out.append("echo 'all documented steps passed'")
    return "\n".join(out) + "\n"


def main(argv: list[str]) -> int:
    if len(argv) < 2 or argv[0] not in ("list", "script", "run"):
        print(__doc__, file=sys.stderr)
        return 2
    steps = extract(Path(argv[1]).read_text(encoding="utf-8"))
    if not steps:
        print(f"{argv[1]}: no ci:run blocks", file=sys.stderr)
        return 2
    if argv[0] == "list":
        for n, s in enumerate(steps, 1):
            checks = "".join([f" exit={s.exit}" if s.exit else ""] + [f" expect={e!r}" for e in s.expect])
            print(f"{n}. {s.heading} (line {s.line}){checks}")
        return 0
    if argv[0] == "script":
        sys.stdout.write(script(steps))
        return 0
    workdir = argv[3] if len(argv) >= 4 and argv[2] == "--workdir" else tempfile.mkdtemp(prefix="doc-steps-")
    os.makedirs(workdir, exist_ok=True)
    if os.listdir(workdir):
        print(f"{workdir} is not empty", file=sys.stderr)
        return 2
    return subprocess.run(["bash", "-c", script(steps)], cwd=workdir, check=False).returncode


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
