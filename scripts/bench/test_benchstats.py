"""Tests for scripts/bench/benchstats.py (RL-NFR-02, RL-NFR-04).
Run: python3 -m unittest -q scripts/bench/test_benchstats.py"""

from __future__ import annotations

import importlib.util
import json
import tempfile
import unittest
from pathlib import Path

_SPEC = importlib.util.spec_from_file_location("benchstats", Path(__file__).with_name("benchstats.py"))
assert _SPEC and _SPEC.loader
bs = importlib.util.module_from_spec(_SPEC)
_SPEC.loader.exec_module(bs)


def proc(samples, states=9261, edges=15092, truncated=False):
    return {"engine": "rolloutlab-planner/0.1.0", "samples_s": samples,
            "stats": {"states": states, "edges": edges, "truncated": truncated, "candidates": 20,
                      "verdict": "ModelCandidates"}}


def lab(setups, errors=None, runs=None):
    errors = errors or {}
    samples = []
    for i, s in enumerate(setups, 1):
        smp = {"run": i, "setup_s": s, "infra_up_s": s / 2, "teardown_s": 1.0, "containers": 2}
        if i in errors:
            smp["error"] = errors[i]
        samples.append(smp)
    return {"benchmark": "nfr04-lab-setup", "requirement": "RL-NFR-04", "runs": runs or len(setups),
            "topology": {"example": "examples/warehouse", "release": "release.yaml"}, "labCpuset": "0-7",
            "samples": samples}


HW = {"cpu_model": "Some CPU", "nproc": "8", "cpuset": "0-7", "cpu_max": "800000 100000",
      "memory_max": "16767426560", "kernel": "6.18", "arch": "x86_64", "docker_version": "29.7.2"}


class Percentiles(unittest.TestCase):
    def test_nearest_rank_matches_planner_harness(self):
        # The Rust harness takes times[ceil(n*95/100) - 1] of the sorted series.
        vals = [float(i) for i in range(1, 21)]  # 1..20
        self.assertEqual(bs.nearest_rank(vals, 95), 19.0)
        self.assertEqual(bs.nearest_rank(vals, 50), 10.0)
        self.assertEqual(bs.nearest_rank(vals, 100), 20.0)

    def test_nearest_rank_is_order_independent(self):
        self.assertEqual(bs.nearest_rank([5.0, 1.0, 3.0, 2.0, 4.0], 95), 5.0)
        self.assertEqual(bs.nearest_rank([5.0, 1.0, 3.0, 2.0, 4.0], 50), 3.0)

    def test_nearest_rank_single_value(self):
        self.assertEqual(bs.nearest_rank([0.25], 95), 0.25)

    def test_nearest_rank_rejects_empty_and_bad_p(self):
        with self.assertRaises(ValueError):
            bs.nearest_rank([], 95)
        for p in (0, -1, 101):
            with self.assertRaises(ValueError):
                bs.nearest_rank([1.0], p)

    def test_median_odd_and_even(self):
        self.assertEqual(bs.median([3.0, 1.0, 2.0]), 2.0)
        self.assertEqual(bs.median([4.0, 1.0, 3.0, 2.0]), 2.5)
        with self.assertRaises(ValueError):
            bs.median([])

    def test_summarize(self):
        s = bs.summarize([0.2, 0.1, 0.3, 0.4])
        self.assertEqual(s, {"n": 4, "min_s": 0.1, "p50_s": 0.2, "median_s": 0.25, "p95_s": 0.4, "max_s": 0.4})


class Hardware(unittest.TestCase):
    def test_parse_hardware_key_values(self):
        hw = bs.parse_hardware("cpu_model=Intel(R) Core(TM) i7 = x\nnproc=8\n\n# comment\nempty=\n")
        self.assertEqual(hw, {"cpu_model": "Intel(R) Core(TM) i7 = x", "nproc": "8", "empty": ""})

    def test_parse_hardware_rejects_garbage_line(self):
        with self.assertRaises(ValueError):
            bs.parse_hardware("not a key value line")


class Planner(unittest.TestCase):
    def test_cold_is_first_sample_of_each_process(self):
        sec = bs.planner_section([proc([1.0, 0.2, 0.3]), proc([2.0, 0.4, 0.5])], HW)
        self.assertEqual(sec["cold"]["n"], 2)
        self.assertEqual(sec["cold"]["max_s"], 2.0)
        self.assertEqual(sec["warm"]["n"], 4)
        self.assertEqual(sec["warm"]["max_s"], 0.5)
        self.assertEqual(sec["all"]["n"], 6)
        self.assertEqual(sec["processes"], 2)
        self.assertEqual(sec["status"], "measured")
        self.assertTrue(sec["meets_target"])
        self.assertEqual(sec["hardware"], HW)
        self.assertEqual(sec["engine"], "rolloutlab-planner/0.1.0")

    def test_target_uses_worst_of_cold_and_all(self):
        sec = bs.planner_section([proc([6.0, 0.1]), proc([6.0, 0.1])], HW)
        self.assertFalse(sec["meets_target"])

    def test_truncated_or_too_small_model_never_meets_target(self):
        for p in (proc([0.1, 0.1], truncated=True), proc([0.1, 0.1], states=999), proc([0.1, 0.1], edges=9999)):
            sec = bs.planner_section([p], HW)
            self.assertFalse(sec["meets_target"])
            self.assertEqual(sec["status"], "inconclusive")

    def test_inconsistent_models_across_processes_rejected(self):
        with self.assertRaises(ValueError):
            bs.planner_section([proc([0.1, 0.1]), proc([0.1, 0.1], states=9000)], HW)

    def test_no_processes_rejected(self):
        with self.assertRaises(ValueError):
            bs.planner_section([], HW)


class Lab(unittest.TestCase):
    def test_median_over_twenty_setups(self):
        sec = bs.lab_section(lab([float(i) for i in range(1, 21)]), HW)
        self.assertEqual(sec["status"], "measured")
        self.assertEqual(sec["setup"]["median_s"], 10.5)
        self.assertEqual(sec["setup"]["n"], 20)
        self.assertEqual(sec["failures"], 0)
        self.assertTrue(sec["meets_target"])

    def test_failed_setups_stay_in_the_denominator(self):
        sec = bs.lab_section(lab([10.0] * 20, errors={3: "boom"}), HW)
        self.assertEqual(sec["failures"], 1)
        self.assertEqual(sec["runs"], 20)
        self.assertEqual(sec["setup"]["n"], 19)
        self.assertEqual(sec["status"], "inconclusive")
        self.assertFalse(sec["meets_target"])

    def test_fewer_than_twenty_setups_is_inconclusive(self):
        sec = bs.lab_section(lab([10.0] * 5), HW)
        self.assertEqual(sec["status"], "inconclusive")
        self.assertFalse(sec["meets_target"])

    def test_slow_median_fails_target(self):
        sec = bs.lab_section(lab([301.0] * 20), HW)
        self.assertEqual(sec["status"], "measured")
        self.assertFalse(sec["meets_target"])

    def test_all_failed(self):
        sec = bs.lab_section(lab([1.0] * 20, errors={i: "x" for i in range(1, 21)}), HW)
        self.assertIsNone(sec["setup"])
        self.assertEqual(sec["status"], "inconclusive")


class Report(unittest.TestCase):
    def test_unmeasured_sections_are_pending(self):
        rep = bs.build_report(None, planner=None, lab=None, generated_at="2026-12-22T00:00:00Z")
        self.assertEqual(rep["planner"]["status"], "pending")
        self.assertEqual(rep["lab"]["status"], "pending")
        self.assertFalse(rep["reference_host"])
        md = bs.render_markdown(rep)
        self.assertIn("RL-NFR-02", md)
        self.assertIn("RL-NFR-04", md)
        self.assertIn("Not measured yet", md)

    def test_previous_sections_are_kept(self):
        first = bs.build_report(None, planner=bs.planner_section([proc([0.3, 0.2])], HW), lab=None,
                                generated_at="t1")
        second = bs.build_report(first, planner=None, lab=bs.lab_section(lab([10.0] * 20), HW), generated_at="t2")
        self.assertEqual(second["planner"], first["planner"])
        self.assertEqual(second["lab"]["status"], "measured")
        self.assertEqual(second["generated_at"], "t2")

    def test_markdown_numbers_come_from_report(self):
        rep = bs.build_report(None, planner=bs.planner_section([proc([0.3, 0.2, 0.25])], HW),
                              lab=bs.lab_section(lab([float(i) for i in range(1, 21)]), HW), generated_at="t")
        md = bs.render_markdown(rep)
        self.assertIn("10.500", md)  # lab median
        self.assertIn("0.300", md)   # planner cold max / p95
        self.assertIn("Some CPU", md)
        self.assertIn("16767426560", md)
        self.assertNotIn("Not measured yet", md)

    def test_cli_report_round_trip(self):
        with tempfile.TemporaryDirectory() as d:
            dp = Path(d)
            (dp / "procs").mkdir()
            (dp / "procs" / "proc-01.json").write_text(json.dumps(proc([0.3, 0.2])), encoding="utf-8")
            (dp / "hw.txt").write_text("cpu_model=Some CPU\nnproc=8\n", encoding="utf-8")
            out_json, out_md = dp / "r.json", dp / "r.md"
            rc = bs.main(["report", "--planner-procs", str(dp / "procs"), "--planner-hw", str(dp / "hw.txt"),
                          "--json-out", str(out_json), "--md-out", str(out_md)])
            self.assertEqual(rc, 0)
            rep = json.loads(out_json.read_text(encoding="utf-8"))
            self.assertEqual(rep["planner"]["status"], "measured")
            self.assertEqual(rep["lab"]["status"], "pending")
            self.assertIn("pending", out_md.read_text(encoding="utf-8"))
            # A second run adding only the lab keeps the planner section from --json-out.
            (dp / "lab.json").write_text(json.dumps(lab([12.0] * 20)), encoding="utf-8")
            rc = bs.main(["report", "--lab", str(dp / "lab.json"), "--lab-hw", str(dp / "hw.txt"),
                          "--json-out", str(out_json), "--md-out", str(out_md)])
            self.assertEqual(rc, 0)
            rep2 = json.loads(out_json.read_text(encoding="utf-8"))
            self.assertEqual(rep2["planner"], rep["planner"])
            self.assertEqual(rep2["lab"]["setup"]["median_s"], 12.0)

    def test_cli_stamps_measured_at_on_new_sections_only(self):
        with tempfile.TemporaryDirectory() as d:
            dp = Path(d)
            (dp / "procs").mkdir()
            (dp / "procs" / "proc-01.json").write_text(json.dumps(proc([0.3, 0.2])), encoding="utf-8")
            (dp / "lab.json").write_text(json.dumps(lab([12.0] * 20)), encoding="utf-8")
            out = ["--json-out", str(dp / "r.json"), "--md-out", str(dp / "r.md")]
            bs.main(["report", "--planner-procs", str(dp / "procs"), "--generated-at", "t1", *out])
            bs.main(["report", "--lab", str(dp / "lab.json"), "--generated-at", "t2", *out])
            rep = json.loads((dp / "r.json").read_text(encoding="utf-8"))
            self.assertEqual(rep["planner"]["measured_at"], "t1")
            self.assertEqual(rep["lab"]["measured_at"], "t2")
            md = (dp / "r.md").read_text(encoding="utf-8")
            self.assertIn("Measured: t1", md)
            self.assertIn("Measured: t2", md)

    def test_cli_rejects_missing_planner_files(self):
        with tempfile.TemporaryDirectory() as d:
            (Path(d) / "procs").mkdir()
            with self.assertRaises(ValueError):
                bs.main(["report", "--planner-procs", str(Path(d) / "procs"), "--json-out", str(Path(d) / "r.json"),
                         "--md-out", str(Path(d) / "r.md")])


if __name__ == "__main__":
    unittest.main()
