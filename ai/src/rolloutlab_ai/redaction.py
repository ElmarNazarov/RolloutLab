"""Redaction applied to every snippet before it can reach a model provider (RL-NFR-13).

Redaction is conservative: when in doubt, redact. The function returns the redacted text and the
number of replacements so provenance can record that redaction happened (never what was removed).
"""

from __future__ import annotations

import re

_PATTERNS: list[tuple[str, re.Pattern[str]]] = [
    ("private-key", re.compile(r"-----BEGIN [A-Z ]*PRIVATE KEY-----.*?-----END [A-Z ]*PRIVATE KEY-----", re.DOTALL)),
    ("aws-access-key", re.compile(r"\b(AKIA|ASIA)[0-9A-Z]{16}\b")),
    ("github-token", re.compile(r"\b(gh[pousr]_[A-Za-z0-9]{20,255}|github_pat_[A-Za-z0-9_]{20,255})\b")),
    ("rolloutlab-token", re.compile(r"\brlt_[A-Za-z0-9_-]{16,}\b")),
    ("slack-token", re.compile(r"\bxox[abposr]-[A-Za-z0-9-]{10,}\b")),
    ("bearer", re.compile(r"(?i)\bbearer\s+[A-Za-z0-9._~+/-]{16,}=*")),
    ("jwt", re.compile(r"\beyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\b")),
    ("dsn-password", re.compile(r"(?i)\b([a-z][a-z0-9+.-]*://[^:/\s@]+:)([^@\s]+)(@)")),
    (
        "assignment-secret",
        re.compile(
            r"(?im)\b([A-Z0-9_]*(?:PASSWORD|PASSWD|SECRET|TOKEN|API_?KEY|PRIVATE_?KEY|CREDENTIALS?)[A-Z0-9_]*\s*[:=]\s*)"
            r"(['\"]?)([^'\"\s#]{4,})(\2)"
        ),
    ),
    ("email", re.compile(r"\b[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}\b")),
    ("card-number", re.compile(r"\b(?:\d[ -]?){13,19}\b")),
    ("ipv4", re.compile(r"\b(?:(?:25[0-5]|2[0-4]\d|1?\d?\d)\.){3}(?:25[0-5]|2[0-4]\d|1?\d?\d)\b")),
]

# Values that are known-safe placeholders in RolloutLab labs.
_ALLOW = {"rolloutlab-ephemeral", "127.0.0.1", "0.0.0.0"}  # noqa: S104 - literal allowlist, not a bind


def redact(text: str) -> tuple[str, int]:
    count = 0

    def sub(name: str, m: re.Match[str]) -> str:
        nonlocal count
        whole = m.group(0)
        if any(a in whole for a in _ALLOW) and name in ("assignment-secret", "dsn-password", "ipv4"):
            return whole
        count += 1
        if name == "dsn-password":
            return f"{m.group(1)}[REDACTED]{m.group(3)}"
        if name == "assignment-secret":
            return f"{m.group(1)}{m.group(2)}[REDACTED:{name}]{m.group(4)}"
        return f"[REDACTED:{name}]"

    for name, pat in _PATTERNS:

        def repl(m: re.Match[str], n: str = name) -> str:
            return sub(n, m)

        text = pat.sub(repl, text)
    return text, count
