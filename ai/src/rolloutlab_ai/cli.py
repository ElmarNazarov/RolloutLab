"""``rolloutlab-ai suggest --registry DIR [--provider off|openai-compatible] [--out DIR]``"""

from __future__ import annotations

import argparse
import os
import sys

from .provider import Budget, OffProvider, OpenAICompatibleProvider, Provider, ProviderPolicyError
from .suggestions import suggest, write_suggestions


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
    a = ap.parse_args(argv)
    provider: Provider = OffProvider()
    if a.provider == "openai-compatible":
        try:
            provider = OpenAICompatibleProvider(
                endpoint=a.endpoint, model=a.model, api_key=os.environ.get("ROLLOUTLAB_AI_API_KEY", ""), allow_external=a.allow_external
            )
        except ProviderPolicyError as e:
            print(f"error: {e}", file=sys.stderr)
            return 2
    ss = suggest(a.registry, provider, Budget(a.max_input_tokens, a.max_output_tokens))
    if a.out:
        for p in write_suggestions(ss, a.out):
            print(p, file=sys.stderr)
    print(ss.model_dump_json(indent=2))
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
