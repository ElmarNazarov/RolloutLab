"""Model providers. ``off`` is the default and needs nothing; others require explicit policy.

A provider receives only a :class:`Prompt` (instructions + redacted, delimited snippets) and
returns raw text. Its output is untrusted: the pipeline parses it into strict schemas and drops
anything that does not validate or is not grounded in the snippets it was shown.
"""

from __future__ import annotations

import json
import urllib.request
from dataclasses import dataclass, field
from typing import Protocol
from urllib.parse import urlparse


@dataclass(frozen=True)
class Snippet:
    path: str
    commit: str
    text: str
    start_line: int = 1


@dataclass(frozen=True)
class Prompt:
    system: str
    snippets: tuple[Snippet, ...]
    schema_hint: str

    def render(self) -> str:
        parts = [self.system, "", "Output JSON matching this schema hint only:", self.schema_hint, ""]
        for i, s in enumerate(self.snippets):
            # Snippets are data. The delimiter carries an index so a snippet cannot close it.
            parts.append(f"<<<SNIPPET {i} path={s.path} commit={s.commit} start_line={s.start_line}>>>")
            parts.append(s.text.replace("<<<", "< < <"))
            parts.append(f"<<<END SNIPPET {i}>>>")
        return "\n".join(parts)


@dataclass
class Usage:
    input_tokens: int = 0
    output_tokens: int = 0


class BudgetExceeded(Exception):
    pass


@dataclass
class Budget:
    """Explicit token budget the user consented to; zero means no model calls at all."""

    max_input_tokens: int = 0
    max_output_tokens: int = 0
    used: Usage = field(default_factory=Usage)

    def charge(self, inp: int, out: int = 0) -> None:
        if self.used.input_tokens + inp > self.max_input_tokens or self.used.output_tokens + out > self.max_output_tokens:
            raise BudgetExceeded(f"budget exceeded: input {self.used.input_tokens + inp}/{self.max_input_tokens}")
        self.used.input_tokens += inp
        self.used.output_tokens += out


def estimate_tokens(text: str) -> int:
    return max(1, len(text) // 4)


class Provider(Protocol):
    name: str
    model: str

    def complete(self, prompt: Prompt, budget: Budget) -> str: ...


class OffProvider:
    """No model. The pipeline uses deterministic extraction only."""

    name = "off"
    model = "none"

    def complete(self, prompt: Prompt, budget: Budget) -> str:
        return '{"invariants": [], "edges": [], "actions": [], "missing": []}'


class ProviderPolicyError(Exception):
    pass


@dataclass
class OpenAICompatibleProvider:
    """OpenAI-compatible chat endpoint (local by default, e.g. a llama.cpp or vLLM server).

    Non-loopback endpoints require ``allow_external=True`` from an explicit, approved model policy.
    The API key is read by the caller from a secret manager and never logged or returned.
    """

    endpoint: str
    model: str
    api_key: str = ""
    allow_external: bool = False
    timeout: float = 60.0
    name: str = "openai-compatible"

    def __post_init__(self) -> None:
        u = urlparse(self.endpoint)
        if u.scheme not in ("http", "https") or not u.hostname:
            raise ProviderPolicyError("endpoint must be an http(s) URL")
        local = u.hostname in ("localhost", "127.0.0.1", "::1")
        if not local and not self.allow_external:
            raise ProviderPolicyError("external model endpoints require an approved model policy (allow_external)")
        if not local and u.scheme != "https":
            raise ProviderPolicyError("external model endpoints must use https")

    def complete(self, prompt: Prompt, budget: Budget) -> str:
        text = prompt.render()
        budget.charge(estimate_tokens(text))
        body = json.dumps(
            {
                "model": self.model,
                "temperature": 0,
                "response_format": {"type": "json_object"},
                "messages": [
                    {"role": "system", "content": prompt.system},
                    {"role": "user", "content": text},
                ],
                "max_tokens": max(1, budget.max_output_tokens - budget.used.output_tokens),
            }
        ).encode()
        req = urllib.request.Request(  # noqa: S310 - scheme validated in __post_init__
            self.endpoint.rstrip("/") + "/chat/completions",
            data=body,
            method="POST",
            headers={"Content-Type": "application/json", **({"Authorization": f"Bearer {self.api_key}"} if self.api_key else {})},
        )
        with urllib.request.urlopen(req, timeout=self.timeout) as resp:  # noqa: S310
            raw = resp.read(4 << 20)
        data = json.loads(raw)
        out = str(data["choices"][0]["message"]["content"])
        budget.charge(0, estimate_tokens(out))
        return out
