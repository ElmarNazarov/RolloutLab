"""§17.3, RL-NFR-13: the AI provider key is read from ROLLOUTLAB_AI_API_KEY_FILE (a mounted secret)
before ROLLOUTLAB_AI_API_KEY; an unreadable file fails without echoing any secret."""

from __future__ import annotations

from pathlib import Path

import pytest

from rolloutlab_ai.cli import SecretFileError, main, secret_from_env


def test_secret_file_preferred_over_env(tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> None:
    f = tmp_path / "key"
    f.write_text("from-file\n", encoding="utf-8")
    monkeypatch.setenv("ROLLOUTLAB_AI_API_KEY", "from-env")
    monkeypatch.setenv("ROLLOUTLAB_AI_API_KEY_FILE", str(f))
    assert secret_from_env("ROLLOUTLAB_AI_API_KEY") == "from-file"
    monkeypatch.delenv("ROLLOUTLAB_AI_API_KEY_FILE")
    assert secret_from_env("ROLLOUTLAB_AI_API_KEY") == "from-env"


def test_unreadable_secret_file_fails_without_value(tmp_path: Path, monkeypatch: pytest.MonkeyPatch, capsys: pytest.CaptureFixture[str]) -> None:
    monkeypatch.setenv("ROLLOUTLAB_AI_API_KEY", "canary-value")
    monkeypatch.setenv("ROLLOUTLAB_AI_API_KEY_FILE", str(tmp_path / "missing"))
    with pytest.raises(SecretFileError) as e:
        secret_from_env("ROLLOUTLAB_AI_API_KEY")
    assert "canary-value" not in str(e.value)
    code = main(["suggest", "--registry", str(tmp_path), "--provider", "openai-compatible"])
    assert code == 2
    err = capsys.readouterr().err
    assert "ROLLOUTLAB_AI_API_KEY_FILE" in err and "canary-value" not in err
