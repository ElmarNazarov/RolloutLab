"""§13 model-call alerts: the AI helper's textfile metrics count calls by outcome and report the
consented budget; nothing from prompts or outputs reaches a metric."""

from __future__ import annotations

import shutil
from pathlib import Path

import pytest

from rolloutlab_ai.cli import main
from rolloutlab_ai.metrics import CallStats, MeteredProvider, render, write_textfile
from rolloutlab_ai.provider import Budget, BudgetExceeded, Prompt

EXAMPLE = Path(__file__).resolve().parents[2] / "examples" / "warehouse"
PROMPT = Prompt(system="s", snippets=(), schema_hint="{}")


class Fixed:
    name = "openai-compatible"
    model = "local"

    def __init__(self, behaviour: str) -> None:
        self.behaviour = behaviour

    def complete(self, prompt: Prompt, budget: Budget) -> str:
        if self.behaviour == "budget":
            raise BudgetExceeded("budget exceeded: input 9/1")
        if self.behaviour == "error":
            raise OSError("connection refused")
        budget.charge(3, 2)
        return "{}"


def test_metered_provider_counts_outcomes() -> None:
    stats = CallStats()
    budget = Budget(10, 10)
    assert MeteredProvider(Fixed("ok"), stats).complete(PROMPT, budget) == "{}"
    with pytest.raises(BudgetExceeded):
        MeteredProvider(Fixed("budget"), stats).complete(PROMPT, budget)
    with pytest.raises(OSError):
        MeteredProvider(Fixed("error"), stats).complete(PROMPT, budget)
    assert (stats.ok, stats.budget_exceeded, stats.error) == (1, 1, 1)
    text = render("openai-compatible", stats, budget, now=1.0)
    assert 'rolloutlab_model_calls_total{provider="openai-compatible",outcome="budget_exceeded"} 1' in text
    assert 'rolloutlab_model_tokens_used{direction="input"} 3' in text
    assert 'rolloutlab_model_token_budget{direction="output"} 10' in text
    assert "rolloutlab_model_budget_exhausted 1" in text
    assert "connection refused" not in text


def test_write_textfile_is_atomic(tmp_path: Path) -> None:
    out = tmp_path / "rolloutlab_ai.prom"
    write_textfile(out, "a 1\n")
    write_textfile(out, "a 2\n")
    assert out.read_text() == "a 2\n"
    assert [p.name for p in tmp_path.iterdir()] == ["rolloutlab_ai.prom"]


def test_cli_writes_metrics_file(tmp_path: Path, capsys: pytest.CaptureFixture[str]) -> None:
    reg = tmp_path / "wh"
    shutil.copytree(EXAMPLE, reg)
    out = tmp_path / "ai.prom"
    assert main(["suggest", "--registry", str(reg), "--metrics-file", str(out)]) == 0
    capsys.readouterr()
    text = out.read_text()
    assert 'rolloutlab_model_calls_total{provider="off",outcome="ok"} 0' in text
    assert 'rolloutlab_model_token_budget{direction="input"} 0' in text
    assert "rolloutlab_model_budget_exhausted 0" in text
