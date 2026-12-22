"""RL-FR-32, RL-NFR-13, RL-NFR-17: the deterministic (provider-off) extractor reads only files inside the
registry, never follows symlinks, reports what it could not read as missing input instead of guessing,
and turns SQL migrations into typed, unapproved, evidence-backed hypotheses."""

from __future__ import annotations

import os
from pathlib import Path
from typing import Any

import pytest
import yaml

from rolloutlab_ai.extraction import MAX_FILE_BYTES, Registry, RegistryError, extract


def make_registry(root: Path, files: dict[str, str], **project: Any) -> Path:
    root.mkdir(parents=True, exist_ok=True)
    doc: dict[str, Any] = {"apiVersion": "rolloutlab.io/v1", "kind": "Project", "id": "demo"}
    doc.update(project)
    (root / "rolloutlab.yaml").write_text(yaml.safe_dump(doc), encoding="utf-8")
    for rel, text in files.items():
        p = root / rel
        p.parent.mkdir(parents=True, exist_ok=True)
        p.write_text(text, encoding="utf-8")
    return root


def sql_recipe(*files: str) -> list[dict[str, Any]]:
    return [{"id": f"m{i}", "kind": "sql", "file": f} for i, f in enumerate(files)]


def test_registry_must_be_a_project(tmp_path: Path) -> None:
    for doc in ("kind: Release\nid: x\n", "- just\n- a list\n"):
        (tmp_path / "rolloutlab.yaml").write_text(doc, encoding="utf-8")
        with pytest.raises(RegistryError, match="not a Project"):
            Registry.load(tmp_path)


def test_registry_without_manifest_is_an_error(tmp_path: Path) -> None:
    with pytest.raises(RegistryError, match="unreadable or too large"):
        Registry.load(tmp_path)


def test_migration_path_escaping_the_registry_is_missing_input_not_read(tmp_path: Path) -> None:
    (tmp_path / "outside.sql").write_text("ALTER TABLE secrets ADD COLUMN leaked text;", encoding="utf-8")
    reg = make_registry(tmp_path / "reg", {}, recipes=sql_recipe("../outside.sql"))
    ex = extract(Registry.load(reg))
    assert [(m.kind, m.ref) for m in ex.missing] == [("migration", "../outside.sql")]
    assert "escapes registry" in ex.missing[0].need
    assert ex.snippets == [] and ex.invariants == []


def test_symlinked_migration_is_not_followed(tmp_path: Path) -> None:
    reg = make_registry(tmp_path / "reg", {"real.sql": "ALTER TABLE orders ADD COLUMN sku text;"}, recipes=sql_recipe("link.sql"))
    os.symlink(reg / "real.sql", reg / "link.sql")
    ex = extract(Registry.load(reg))
    assert [m.ref for m in ex.missing] == ["link.sql"]
    assert "symlinks are not followed" in ex.missing[0].need
    assert ex.snippets == [] and ex.invariants == []


def test_migration_under_a_symlinked_directory_is_not_followed(tmp_path: Path) -> None:
    reg = make_registry(tmp_path / "reg", {"real/m.sql": "ALTER TABLE orders ADD COLUMN sku text;"}, recipes=sql_recipe("alias/m.sql"))
    os.symlink(reg / "real", reg / "alias", target_is_directory=True)
    ex = extract(Registry.load(reg))
    assert [m.ref for m in ex.missing] == ["alias/m.sql"] and "symlinks are not followed" in ex.missing[0].need


def test_symlink_pointing_outside_the_registry_is_rejected(tmp_path: Path) -> None:
    (tmp_path / "host.sql").write_text("ALTER TABLE t ADD COLUMN c text;", encoding="utf-8")
    reg = make_registry(tmp_path / "reg", {}, recipes=sql_recipe("link.sql"))
    os.symlink(tmp_path / "host.sql", reg / "link.sql")
    ex = extract(Registry.load(reg))
    assert [m.kind for m in ex.missing] == ["migration"] and ex.snippets == []


def test_oversized_or_directory_migration_is_missing_input(tmp_path: Path) -> None:
    files = {"big.sql": "-- x\n" * (MAX_FILE_BYTES // 4), "dir/keep.txt": ""}
    reg = make_registry(tmp_path / "reg", files, recipes=sql_recipe("big.sql", "dir"))
    ex = extract(Registry.load(reg))
    assert sorted(m.ref for m in ex.missing) == ["big.sql", "dir"]
    assert all("unreadable or too large" in m.need for m in ex.missing)


def test_non_sql_recipes_and_recipes_without_file_are_ignored(tmp_path: Path) -> None:
    recipes = [{"id": "b", "kind": "backfill"}, {"id": "s", "kind": "sql"}, {"id": "ok", "kind": "sql", "file": "a.sql"}]
    reg = make_registry(tmp_path / "reg", {"a.sql": "SELECT 1;"}, recipes=recipes)
    assert Registry.load(reg).sql_recipes() == [("ok", "a.sql")]
    assert Registry.load(make_registry(tmp_path / "empty", {}, recipes=None)).sql_recipes() == []


SQL = """ALTER TABLE orders ADD COLUMN shipping_status text;
ALTER TABLE orders ADD CONSTRAINT orders_sku_check CHECK (sku <> '');
ALTER TABLE orders DROP CONSTRAINT orders_old_check;
ALTER TABLE orders DROP COLUMN IF EXISTS legacy_flag;
CREATE UNIQUE INDEX IF NOT EXISTS orders_sku_uq ON orders (sku, region);
CREATE UNIQUE INDEX orders_lower_email ON orders (lower(email));
ALTER TABLE order_lines ADD CONSTRAINT fk_order FOREIGN KEY (order_id) REFERENCES orders (id);
"""


def test_sql_migrations_become_typed_unapproved_hypotheses_with_evidence(tmp_path: Path) -> None:
    reg = make_registry(tmp_path / "reg", {"migrations/001.sql": SQL}, recipes=sql_recipe("migrations/001.sql"))
    ex = extract(Registry.load(reg))
    by_id = {i.id: i for i in ex.invariants}
    # ADD CONSTRAINT is not a new column; a function index is not a plain unique column list.
    assert set(by_id) == {
        "suggested-not-null-orders-shipping_status",
        "suggested-unique-orders-sku-region",
        "suggested-no-orphans-order_lines-order_id",
    }
    nn = by_id["suggested-not-null-orders-shipping_status"]
    assert nn.expect.notNull is not None and nn.confidence == "medium" and nn.phases == ["final"]
    assert nn.evidence[0].ref() == "migrations/001.sql@worktree:1"
    uq = by_id["suggested-unique-orders-sku-region"]
    assert uq.expect.unique is not None and uq.expect.unique.columns == ["sku", "region"]
    assert uq.evidence[0].line == 5
    fk = by_id["suggested-no-orphans-order_lines-order_id"].expect.noOrphans
    assert fk is not None and (fk.table, fk.column, fk.refTable, fk.refColumn) == ("order_lines", "order_id", "orders", "id")
    assert all(i.status == "unapproved" for i in ex.invariants)
    assert all(i.observation() == "sqlReadOnly" for i in ex.invariants)
    assert [s.path for s in ex.snippets] == ["migrations/001.sql"]


def test_code_readers_and_writers_of_changed_columns_become_edges(tmp_path: Path) -> None:
    files = {
        "m.sql": "ALTER TABLE orders ADD COLUMN shipping_status text;\nALTER TABLE orders DROP COLUMN legacy_flag;\n",
        "app/v1/api.py": "def get(o):\n    return o.legacy_flag\n",
        "app/v1/unrelated.go": "package main // nothing interesting\n",
        "app/v1/notes.md": "legacy_flag is documented here but markdown is not code\n",
        "app/v2/api.py": "q = 'UPDATE orders SET shipping_status = %s'\n",
    }
    reg = make_registry(
        tmp_path / "reg",
        files,
        recipes=sql_recipe("m.sql"),
        topology={"sourcePaths": {"api": {"old": "app/v1", "new": "app/v2"}, "worker": {"old": "app/v1"}}},
    )
    ex = extract(Registry.load(reg))
    edges = {(e.consumer, e.resource, e.access) for e in ex.edges}
    assert edges == {
        ("api@old", "column:orders.legacy_flag", "read"),
        ("api@new", "column:orders.shipping_status", "write"),
        ("worker@old", "column:orders.legacy_flag", "read"),
    }
    assert all(e.status == "unapproved" for e in ex.edges)
    shown = [s.path for s in ex.snippets]
    assert "app/v1/unrelated.go" not in shown and "app/v1/notes.md" not in shown
    assert ex.missing == []


def test_source_dir_escaping_the_registry_is_missing_source(tmp_path: Path) -> None:
    (tmp_path / "elsewhere").mkdir()
    reg = make_registry(
        tmp_path / "reg",
        {"m.sql": "ALTER TABLE t ADD COLUMN c text;"},
        recipes=sql_recipe("m.sql"),
        topology={"sourcePaths": {"api": {"old": "../elsewhere"}}},
    )
    ex = extract(Registry.load(reg))
    assert [(m.kind, m.ref) for m in ex.missing] == [("source", "api@old")]
    assert ex.edges == []


def test_unpinned_images_are_missing_unless_digest_or_lock_pins_them(tmp_path: Path) -> None:
    images = [
        {"ref": "pinned-inline", "image": "a:1", "digest": "sha256:" + "0" * 64},
        {"ref": "pinned-in-lock", "image": "b:1"},
        {"ref": "unpinned", "image": "c:1"},
    ]
    reg = make_registry(tmp_path / "reg", {"rolloutlab.lock.json": '{"images": {"pinned-in-lock": "sha256:1"}}'}, images=images)
    assert [m.ref for m in extract(Registry.load(reg)).missing] == ["unpinned"]
    (reg / "rolloutlab.lock.json").unlink()
    assert [m.ref for m in extract(Registry.load(reg)).missing] == ["pinned-in-lock", "unpinned"]
