#!/usr/bin/env python3
"""Statistics and report for the reference-host series (RL-NFR-02 planner p95, RL-NFR-04 lab setup median).

`report` merges the raw samples of the series that were run into benchmarks/results/reference-host.json
and renders docs/benchmarks/reference-host.md from that JSON alone; a series not given on the command
line keeps its section from the existing JSON (or stays `pending`). Nothing here invents a number:
a section without raw samples is `pending`, and a series with failed runs or an under-sized model is
`inconclusive`, never a pass.

Run the tests: python3 -m unittest -q scripts/bench/test_benchstats.py
"""

from __future__ import annotations

import argparse
import json
import math
import sys
from pathlib import Path

PLANNER_TARGET_P95_S = 5.0
PLANNER_MIN_STATES = 1_000
PLANNER_MIN_EDGES = 10_000
LAB_TARGET_MEDIAN_S = 300.0
LAB_MIN_RUNS = 20
REFERENCE = "8 vCPU / 32 GiB"


def nearest_rank(values: list[float], p: float) -> float:
    """Nearest-rank percentile: sorted[ceil(n*p/100) - 1], the rule of crates/planner/tests/nfr02_bench.rs."""
    if not values:
        raise ValueError("percentile of an empty series")
    if not 0 < p <= 100:
        raise ValueError(f"percentile {p} outside (0, 100]")
    s = sorted(values)
    k = math.ceil(round(len(s) * p / 100, 9))
    return s[max(k, 1) - 1]


def median(values: list[float]) -> float:
    if not values:
        raise ValueError("median of an empty series")
    s = sorted(values)
    n = len(s)
    mid = n // 2
    return s[mid] if n % 2 else (s[mid - 1] + s[mid]) / 2


def _r(x: float) -> float:
    return round(x, 3)


def summarize(values: list[float]) -> dict[str, float | int]:
    return {"n": len(values), "min_s": _r(min(values)), "p50_s": _r(nearest_rank(values, 50)),
            "median_s": _r(median(values)), "p95_s": _r(nearest_rank(values, 95)), "max_s": _r(max(values))}


def parse_hardware(text: str) -> dict[str, str]:
    """key=value lines (scripts/bench/hw-probe.sh); blank lines and # comments are skipped."""
    out: dict[str, str] = {}
    for line in text.splitlines():
        line = line.strip()
        if not line or line.startswith("#"):
            continue
        key, sep, value = line.partition("=")
        if not sep or not key.strip():
            raise ValueError(f"hardware line is not key=value: {line!r}")
        out[key.strip()] = value.strip()
    return out


def planner_section(processes: list[dict], hardware: dict[str, str]) -> dict:
    """RL-NFR-02: cold = the first plan() call of each fresh process, warm = the later calls."""
    if not processes:
        raise ValueError("no planner processes")
    stats = processes[0]["stats"]
    key = (stats["states"], stats["edges"], stats["truncated"])
    for p in processes[1:]:
        st = p["stats"]
        if (st["states"], st["edges"], st["truncated"]) != key:
            raise ValueError("planner processes explored different models")
    cold = [float(p["samples_s"][0]) for p in processes]
    warm = [float(x) for p in processes for x in p["samples_s"][1:]]
    every = cold + warm
    model_ok = not stats["truncated"] and stats["states"] >= PLANNER_MIN_STATES and stats["edges"] >= PLANNER_MIN_EDGES
    sec = {
        "requirement": "RL-NFR-02",
        "status": "measured" if model_ok else "inconclusive",
        "engine": processes[0].get("engine", ""),
        "processes": len(processes),
        "runs_per_process": len(processes[0]["samples_s"]),
        "model": stats,
        "cold": summarize(cold),
        "warm": summarize(warm) if warm else None,
        "all": summarize(every),
        "target_p95_s": PLANNER_TARGET_P95_S,
        "hardware": hardware,
        "raw_samples_s": [p["samples_s"] for p in processes],
    }
    worst = max(sec["cold"]["p95_s"], sec["all"]["p95_s"])
    sec["meets_target"] = bool(model_ok and worst <= PLANNER_TARGET_P95_S)
    return sec


def lab_section(doc: dict, hardware: dict[str, str]) -> dict:
    """RL-NFR-04: median request-to-ready time; failed setups stay in the run count."""
    samples = doc.get("samples", [])
    ok = [float(s["setup_s"]) for s in samples if not s.get("error")]
    failures = [{"run": s["run"], "error": s["error"]} for s in samples if s.get("error")]
    runs = len(samples)
    complete = runs >= LAB_MIN_RUNS and not failures and ok
    sec = {
        "requirement": "RL-NFR-04",
        "status": "measured" if complete else "inconclusive",
        "runs": runs,
        "failures": len(failures),
        "failed_runs": failures,
        "topology": doc.get("topology", {}),
        "lab_cpuset": doc.get("labCpuset", ""),
        "setup": summarize(ok) if ok else None,
        "infra_up": summarize([float(s["infra_up_s"]) for s in samples if not s.get("error")]) if ok else None,
        "teardown": summarize([float(s["teardown_s"]) for s in samples if not s.get("error")]) if ok else None,
        "target_median_s": LAB_TARGET_MEDIAN_S,
        "hardware": hardware,
        "raw": samples,
    }
    sec["meets_target"] = bool(complete and sec["setup"]["median_s"] <= LAB_TARGET_MEDIAN_S)
    return sec


def _pending(req: str) -> dict:
    return {"requirement": req, "status": "pending", "meets_target": False}


def build_report(previous: dict | None, planner: dict | None, lab: dict | None, generated_at: str) -> dict:
    prev = previous or {}
    return {
        "benchmark": "reference-host",
        "requirements": ["RL-NFR-02", "RL-NFR-04"],
        "reference": REFERENCE,
        # Emulated: an 8-CPU cgroup on a bigger host, memory capped at what the Docker VM offers.
        "reference_host": False,
        "method": ("Series run in containers pinned to 8 CPUs (docker --cpuset-cpus, --cpus) with the memory "
                   "limit at the Docker VM maximum; lab containers pinned to the same CPUs. Fewer resources "
                   "than the reference make a passing result conservative; the CPU model differs from the "
                   "unspecified reference vCPU."),
        "generated_at": generated_at,
        "planner": planner or prev.get("planner") or _pending("RL-NFR-02"),
        "lab": lab or prev.get("lab") or _pending("RL-NFR-04"),
    }


def _fmt(x: object) -> str:
    return f"{x:.3f}" if isinstance(x, (int, float)) else "–"


def _hw_rows(hw: dict[str, str]) -> list[str]:
    return [f"| {k} | {v.replace('|', '/')} |" for k, v in sorted(hw.items())]


def _verdict(sec: dict) -> str:
    if sec["status"] == "pending":
        return "**pending** (not measured)"
    if sec["status"] == "inconclusive":
        return "**INCONCLUSIVE** (not a pass)"
    return "**meets target**" if sec["meets_target"] else "**misses target**"


def render_markdown(rep: dict) -> str:
    p, lab = rep["planner"], rep["lab"]
    out = [
        "# Reference-host series (RL-NFR-02, RL-NFR-04)",
        "",
        "Generated by `scripts/bench/reference-host.sh` from `benchmarks/results/reference-host.json`"
        " (do not edit by hand).",
        "",
        f"Reference host in the specification: {rep['reference']}. {rep['method']}",
        "",
        f"Last generated: {rep['generated_at']}",
        "",
        "## RL-NFR-02 — planner p95 (target p95 ≤ 5 s)",
        "",
        f"Status: {_verdict(p)}",
        "",
    ]
    if p["status"] == "pending":
        out += ["Not measured yet: run `scripts/bench/reference-host.sh planner`.", ""]
    else:
        m = p["model"]
        out += [
            f"Measured: {p.get('measured_at') or '?'}",
            "",
            f"Model: {m['states']} states, {m['edges']} edges, truncated={str(m['truncated']).lower()}, "
            f"verdict {m.get('verdict', '?')}; engine {p['engine']}; {p['processes']} fresh processes × "
            f"{p['runs_per_process']} plan() calls.",
            "",
            "| Series | n | min s | p50 s | median s | p95 s | max s |",
            "|---|---|---|---|---|---|---|",
        ]
        for name, label in (("cold", "cold (first call per process)"), ("warm", "warm (later calls)"), ("all", "all")):
            s = p.get(name)
            if s:
                out.append(f"| {label} | {s['n']} | {_fmt(s['min_s'])} | {_fmt(s['p50_s'])} | {_fmt(s['median_s'])} "
                           f"| {_fmt(s['p95_s'])} | {_fmt(s['max_s'])} |")
        out += ["", "Hardware seen inside the planner container:", "", "| Key | Value |", "|---|---|",
                *_hw_rows(p.get("hardware", {})), ""]
    out += ["## RL-NFR-04 — cached lab setup median (target median ≤ 5 min)", "", f"Status: {_verdict(lab)}", ""]
    if lab["status"] == "pending":
        out += ["Not measured yet: run `scripts/bench/reference-host.sh lab` (needs the Docker socket).", ""]
    else:
        t = lab.get("topology", {})
        out += [
            f"Measured: {lab.get('measured_at') or '?'}",
            "",
            f"Topology: {t.get('example', '?')} {t.get('release', '')}; timed from the lab request "
            "(rehearsal Env.open: lab Up, baseline, fixture, old revision healthy) to `lab.ready`; "
            f"images cached; lab containers pinned to CPUs {lab.get('lab_cpuset') or 'unpinned'}.",
            "",
            f"Runs: {lab['runs']}, failed: {lab['failures']} (failed runs stay in the count).",
            "",
            "| Phase | n | min s | p50 s | median s | p95 s | max s |",
            "|---|---|---|---|---|---|---|",
        ]
        for name, label in (("setup", "request → ready"), ("infra_up", "infrastructure up"), ("teardown", "teardown")):
            s = lab.get(name)
            if s:
                out.append(f"| {label} | {s['n']} | {_fmt(s['min_s'])} | {_fmt(s['p50_s'])} | {_fmt(s['median_s'])} "
                           f"| {_fmt(s['p95_s'])} | {_fmt(s['max_s'])} |")
        for f in lab.get("failed_runs", []):
            out.append(f"\n* run {f['run']} failed: {f['error']}")
        out += ["", "Hardware seen inside the lab test container:", "", "| Key | Value |", "|---|---|",
                *_hw_rows(lab.get("hardware", {})), ""]
    out += [
        "## Limits of this evidence",
        "",
        "* Not the reference host: an 8-CPU cgroup on a larger machine. Memory is capped at the Docker VM",
        "  maximum shown above, below the reference 32 GiB; fewer resources make a passing result conservative.",
        "* The CPU model differs from the unspecified reference vCPU; single-thread speed is not normalised.",
        "* The CPU set pins CPUs of the Docker VM. Under a hypervisor (Docker Desktop, WSL2) the host still",
        "  schedules those vCPUs on physical cores; on a hybrid CPU (performance and efficiency cores) that",
        "  mapping is not controlled. Other load on the host during the run is not controlled either.",
        "* Cold image pulls and builds (RL-NFR-04 \"measured separately\") are not part of this series.",
        "",
    ]
    return "\n".join(out)


def _load_json(path: str | None) -> dict | None:
    if not path:
        return None
    p = Path(path)
    return json.loads(p.read_text(encoding="utf-8")) if p.is_file() else None


def _hw(path: str | None) -> dict[str, str]:
    return parse_hardware(Path(path).read_text(encoding="utf-8")) if path else {}


def main(argv: list[str] | None = None) -> int:
    ap = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    sub = ap.add_subparsers(dest="cmd", required=True)
    r = sub.add_parser("report", help="merge raw series into the JSON report and render the markdown")
    r.add_argument("--planner-procs", help="directory of per-process planner sample files (proc-*.json)")
    r.add_argument("--planner-hw", help="hardware key=value file of the planner container")
    r.add_argument("--lab", help="lab setup series file written by TestReferenceLabSetupSeries")
    r.add_argument("--lab-hw", help="hardware key=value file of the lab test container")
    r.add_argument("--host-hw", help="host-side key=value facts (Docker version, VM CPUs/memory), merged into both")
    r.add_argument("--generated-at", default="")
    r.add_argument("--json-out", required=True)
    r.add_argument("--md-out", required=True)
    a = ap.parse_args(argv)
    host = _hw(a.host_hw)
    planner = None
    if a.planner_procs:
        files = sorted(Path(a.planner_procs).glob("proc-*.json"))
        if not files:
            raise ValueError(f"no proc-*.json in {a.planner_procs}")
        planner = planner_section([json.loads(f.read_text(encoding="utf-8")) for f in files],
                                  {**host, **_hw(a.planner_hw)})
        planner["measured_at"] = a.generated_at
    lab = None
    if a.lab:
        lab = lab_section(json.loads(Path(a.lab).read_text(encoding="utf-8")), {**host, **_hw(a.lab_hw)})
        lab["measured_at"] = a.generated_at
    rep = build_report(_load_json(a.json_out), planner, lab, a.generated_at)
    Path(a.json_out).write_text(json.dumps(rep, indent=2, sort_keys=True) + "\n", encoding="utf-8")
    Path(a.md_out).write_text(render_markdown(rep), encoding="utf-8")
    return 0


if __name__ == "__main__":
    sys.exit(main())
