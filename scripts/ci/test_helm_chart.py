"""Assertions on the rendered Helm chart (technical specification 17.4 cluster profile: pod disruptions,
topology spread, graceful shutdown, load shedding; RL-NFR-08, RL-NFR-10). Render first with
scripts/ci/helm-render.sh (pinned Helm image); RENDER_DIR overrides target/helm. Needs PyYAML.
"""

import os
import unittest
from pathlib import Path

import yaml

ROOT = Path(__file__).resolve().parents[2]
RENDER = Path(os.environ.get("RENDER_DIR", ROOT / "target" / "helm"))


def case(name: str) -> list[dict]:
    exit_code = (RENDER / f"{name}.exit").read_text().strip()
    if exit_code != "0":
        raise AssertionError(f"{name} failed to render: {(RENDER / f'{name}.err').read_text()}")
    return [d for d in yaml.safe_load_all((RENDER / f"{name}.yaml").read_text(encoding="utf-8")) if d]


def find(docs: list[dict], kind: str, name: str) -> dict | None:
    return next((d for d in docs if d.get("kind") == kind and d["metadata"]["name"] == name), None)


def pod(docs: list[dict], name: str) -> dict:
    d = find(docs, "Deployment", name)
    assert d is not None, f"Deployment {name} missing"
    return d["spec"]["template"]["spec"]


def env(spec: dict) -> dict[str, str]:
    return {e["name"]: e.get("value") for e in spec["containers"][0].get("env", [])}


class DisruptionTest(unittest.TestCase):
    def test_single_replica_install_has_only_the_control_plane_budget(self) -> None:
        docs = case("default")
        self.assertIsNotNone(find(docs, "PodDisruptionBudget", "rolloutlab-api"))
        self.assertIsNone(find(docs, "PodDisruptionBudget", "rolloutlab-worker"))
        self.assertIsNone(find(docs, "PodDisruptionBudget", "rolloutlab-web"))

    def test_scaled_components_get_budgets_that_evict_one_at_a_time(self) -> None:
        docs = case("scaled")
        for name in ["rolloutlab-worker", "rolloutlab-web"]:
            pdb = find(docs, "PodDisruptionBudget", name)
            self.assertIsNotNone(pdb, name)
            assert pdb is not None
            self.assertEqual(pdb["spec"]["maxUnavailable"], 1)
            self.assertEqual(pdb["spec"]["selector"]["matchLabels"]["app.kubernetes.io/name"], name)
        self.assertEqual(find(docs, "Deployment", "rolloutlab-worker")["spec"]["replicas"], 3)  # type: ignore[index]
        self.assertEqual(find(docs, "Deployment", "rolloutlab-web")["spec"]["replicas"], 2)  # type: ignore[index]

    def test_replicas_spread_over_nodes_by_default(self) -> None:
        docs = case("default")
        for name in ["rolloutlab-api", "rolloutlab-worker", "rolloutlab-web"]:
            tsc = pod(docs, name).get("topologySpreadConstraints")
            self.assertTrue(tsc, name)
            self.assertEqual(tsc[0]["topologyKey"], "kubernetes.io/hostname")
            self.assertEqual(tsc[0]["whenUnsatisfiable"], "ScheduleAnyway")
            self.assertEqual(tsc[0]["labelSelector"]["matchLabels"]["app.kubernetes.io/name"], name)
        plain = case("plain")
        for name in ["rolloutlab-api", "rolloutlab-worker"]:
            self.assertNotIn("topologySpreadConstraints", pod(plain, name))


class GracefulShutdownTest(unittest.TestCase):
    def test_grace_periods_and_prestop(self) -> None:
        docs = case("default")
        api, worker, web = (pod(docs, n) for n in ["rolloutlab-api", "rolloutlab-worker", "rolloutlab-web"])
        # The API drains for up to 20 s after the 5 s preStop pause: the grace period must cover both.
        self.assertGreaterEqual(api["terminationGracePeriodSeconds"], 25)
        self.assertGreaterEqual(worker["terminationGracePeriodSeconds"], 60)
        for spec in (api, web):
            self.assertEqual(spec["containers"][0]["lifecycle"]["preStop"], {"sleep": {"seconds": 5}})
        self.assertNotIn("lifecycle", worker["containers"][0])
        self.assertNotIn("lifecycle", pod(case("plain"), "rolloutlab-api")["containers"][0])


class LoadSheddingTest(unittest.TestCase):
    def test_limits_reach_the_api_environment_only_when_set(self) -> None:
        self.assertNotIn("ROLLOUTLAB_MAX_INFLIGHT_REQUESTS", env(pod(case("default"), "rolloutlab-api")))
        self.assertNotIn("ROLLOUTLAB_REQUEST_BODY_TIMEOUT_SECONDS", env(pod(case("default"), "rolloutlab-api")))
        api = env(pod(case("scaled"), "rolloutlab-api"))
        self.assertEqual(api["ROLLOUTLAB_MAX_INFLIGHT_REQUESTS"], "128")
        self.assertEqual(api["ROLLOUTLAB_MAX_QUEUED_GLOBAL"], "150")
        self.assertEqual(api["ROLLOUTLAB_REQUEST_BODY_TIMEOUT_SECONDS"], "300")

    def test_out_of_range_limits_refuse_to_render(self) -> None:
        for name in ["bad-inflight-zero", "bad-global-text", "bad-global-high", "bad-body-timeout-high"]:
            self.assertNotEqual((RENDER / f"{name}.exit").read_text().strip(), "0", name)
            self.assertIn("loadShedding.", (RENDER / f"{name}.err").read_text(), name)

    def test_shed_alert_ships_in_the_prometheus_rule(self) -> None:
        rule = find(case("metrics"), "PrometheusRule", "rolloutlab")
        self.assertIsNotNone(rule)
        assert rule is not None
        alerts = {r.get("alert") for g in rule["spec"]["groups"] for r in g["rules"]}
        self.assertIn("RolloutLabRequestsShed", alerts)


if __name__ == "__main__":
    unittest.main()
