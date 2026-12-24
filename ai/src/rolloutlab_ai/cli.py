"""``rolloutlab-ai suggest --registry DIR [--provider off|openai-compatible] [--out DIR]``"""

from __future__ import annotations

import argparse
import os
import sys

from .metrics import CallStats, MeteredProvider, render, write_textfile
from .provider import Budget, OffProvider, OpenAICompatibleProvider, Provider, ProviderPolicyError
from .suggestions import suggest, write_suggestions


class SecretFileError(RuntimeError):
    """A secret named by NAME_FILE cannot be read (the message names the file, never the value)."""


def secret_from_env(name: str) -> str:
    """Return NAME_FILE's content (a mounted secret, preferred) or NAME (§17.3: secrets come from a
    secret manager, not from command-line arguments). A named but unreadable file is an error."""
    path = os.environ.get(name + "_FILE", "").strip()
    if path:
        try:
            with open(path, encoding="utf-8") as f:
                return f.read().strip()
        except OSError as e:
            raise SecretFileError(f"{name}_FILE {path} cannot be read ({e.strerror})") from None
    return os.environ.get(name, "")


def main(argv: list[str] | None = None) -> int:
    ap = argparse.ArgumentParser(prog="rolloutlab-ai", description=__doc__)
    sub = ap.add_subparsers(dest="cmd", required=True)
    s = sub.add_parser("suggest", help="propose unapproved invariants/edges/actions from a registry")
    s.add_argument("--registry", required=True)
    s.add_argument("--provider", choices=["off", "openai-compatible"], default="off")
    s.add_argument("--endpoint", default=os.environ.get("ROLLOUTLAB_AI_ENDPOINT", "http://127.0.0.1:8000/v1"))
    s.add_argument("--model", default=os.environ.get("ROLLOUTLAB_AI_MODEL", "local"))
    s.add_argument("--allow-external", action="store_true", help="approved model policy allows a non-local endpoint")
    s.add_argument("--max-input-tokens", type=int, default=0, help="consented budget; 0 = no model calls")
    s.add_argument("--max-output-tokens", type=int, default=0)
    s.add_argument("--out", help="write suggestions.json and ai-suggested invariant YAML here (never into the registry)")
    s.add_argument("--metrics-file", help="write Prometheus textfile metrics (model calls, token budget) here, atomically")
    a = ap.parse_args(argv)
    provider: Provider = OffProvider()
    if a.provider == "openai-compatible":
        try:
            provider = OpenAICompatibleProvider(
                endpoint=a.endpoint, model=a.model, api_key=secret_from_env("ROLLOUTLAB_AI_API_KEY"), allow_external=a.allow_external
            )
        except (ProviderPolicyError, SecretFileError) as e:
            print(f"error: {e}", file=sys.stderr)
            return 2
    stats = CallStats()
    budget = Budget(a.max_input_tokens, a.max_output_tokens)
    ss = suggest(a.registry, MeteredProvider(provider, stats), budget)
    if a.metrics_file:
        write_textfile(a.metrics_file, render(provider.name, stats, budget))
    if a.out:
        for p in write_suggestions(ss, a.out):
            print(p, file=sys.stderr)
    print(ss.model_dump_json(indent=2))
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
