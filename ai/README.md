# rolloutlab-ai

Optional AI assistance for RolloutLab. **Provider is `off` by default**: a deterministic extractor
reads SQL migrations and source text inside the registry and proposes typed, source-grounded
hypotheses. Nothing here approves anything, decides a verdict, or produces executable commands.

```bash
pip install -e ai[dev]
rolloutlab-ai suggest --registry examples/warehouse --out /tmp/suggestions
```

* Suggestions are `unapproved`; Invariant YAML is written with `source.kind: ai-suggested` and the
  control plane excludes it until a reviewer approves it.
* Every snippet is redacted (keys, tokens, DSN passwords, e-mails, card numbers, IPs) before any
  provider sees it; provenance records the prompt digest and redaction count, not the content.
* Model output is untrusted: strict Pydantic schemas (`extra=forbid`), typed predicates only,
  evidence must point into a snippet that was shown, shell-like text is rejected.
* A model is called only with `--provider openai-compatible` and a consented token budget;
  non-loopback endpoints also need `--allow-external` from an approved model policy and HTTPS.
