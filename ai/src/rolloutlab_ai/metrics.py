"""Prometheus textfile metrics for model calls and the consented token budget (§13 alerts on model calls).

The helper is a short-lived command, so it does not serve HTTP: ``rolloutlab-ai suggest --metrics-file``
writes one snapshot in the Prometheus text format, atomically, for a node_exporter textfile
collector (or any scraper of files). Labels are bounded: the provider kind and a fixed outcome set.
No prompt, snippet, model output, endpoint or key ever reaches a metric.
"""

from __future__ import annotations

import os
import tempfile
import time
from dataclasses import dataclass
from pathlib import Path

from .provider import Budget, BudgetExceeded, Prompt, Provider

OUTCOMES = ("ok", "budget_exceeded", "error")


@dataclass
class CallStats:
    ok: int = 0
    budget_exceeded: int = 0
    error: int = 0


class MeteredProvider:
    """Wraps a provider and counts its calls by outcome; behaviour is otherwise unchanged."""

    def __init__(self, inner: Provider, stats: CallStats) -> None:
        self.inner = inner
        self.stats = stats
        self.name = inner.name
        self.model = inner.model

    def complete(self, prompt: Prompt, budget: Budget) -> str:
        try:
            out = self.inner.complete(prompt, budget)
        except BudgetExceeded:
            self.stats.budget_exceeded += 1
            raise
        except Exception:
            self.stats.error += 1
            raise
        self.stats.ok += 1
        return out


def render(provider: str, stats: CallStats, budget: Budget, now: float | None = None) -> str:
    """Prometheus text exposition of one run."""
    ts = time.time() if now is None else now
    lines = [
        "# HELP rolloutlab_model_calls_total Model calls of the AI suggestion helper by outcome.",
        "# TYPE rolloutlab_model_calls_total counter",
    ]
    for outcome in OUTCOMES:
        lines.append(f'rolloutlab_model_calls_total{{provider="{provider}",outcome="{outcome}"}} {getattr(stats, outcome)}')
    lines += [
        "# HELP rolloutlab_model_tokens_used Estimated tokens charged against the consented budget in the last run.",
        "# TYPE rolloutlab_model_tokens_used gauge",
        f'rolloutlab_model_tokens_used{{direction="input"}} {budget.used.input_tokens}',
        f'rolloutlab_model_tokens_used{{direction="output"}} {budget.used.output_tokens}',
        "# HELP rolloutlab_model_token_budget Consented token budget of the last run (0 = no model calls allowed).",
        "# TYPE rolloutlab_model_token_budget gauge",
        f'rolloutlab_model_token_budget{{direction="input"}} {budget.max_input_tokens}',
        f'rolloutlab_model_token_budget{{direction="output"}} {budget.max_output_tokens}',
        "# HELP rolloutlab_model_budget_exhausted 1 when the last run skipped a model call because the budget was exhausted.",
        "# TYPE rolloutlab_model_budget_exhausted gauge",
        f"rolloutlab_model_budget_exhausted {1 if stats.budget_exceeded else 0}",
        "# HELP rolloutlab_model_last_run_timestamp_seconds When the AI suggestion helper last finished.",
        "# TYPE rolloutlab_model_last_run_timestamp_seconds gauge",
        f"rolloutlab_model_last_run_timestamp_seconds {ts:.3f}",
    ]
    return "\n".join(lines) + "\n"


def write_textfile(path: str | Path, text: str) -> None:
    """Write atomically (temp file in the same directory, then rename) so a scraper never reads half a file."""
    p = Path(path)
    fd, tmp = tempfile.mkstemp(prefix=".rolloutlab-ai-", suffix=".prom.tmp", dir=p.parent)
    try:
        with os.fdopen(fd, "w", encoding="utf-8") as f:
            f.write(text)
        os.chmod(tmp, 0o644)
        os.replace(tmp, p)
    except BaseException:
        Path(tmp).unlink(missing_ok=True)
        raise
