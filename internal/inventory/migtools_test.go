package inventory

import (
	"slices"
	"strings"
	"testing"

	"github.com/rolloutlab/rolloutlab/internal/releases"
)

// RL-FR-13: Flyway versioned file names carry the version the runner targets.
func TestFlywayVersion(t *testing.T) {
	for in, want := range map[string]string{
		"db/V2__add_status.sql": "2", "V2_1__x.sql": "2.1", "sql/V10.3.1__Add-Index.sql": "10.3.1",
	} {
		if got, ok := FlywayVersion(in); !ok || got != want {
			t.Fatalf("%s: got %q %v, want %q", in, got, ok, want)
		}
	}
	for _, in := range []string{"R__view.sql", "U2__undo.sql", "V2_add.sql", "V__x.sql", "V2__x.txt", "beforeMigrate.sql", "V2__.sql"} {
		if _, ok := FlywayVersion(in); ok {
			t.Fatalf("%s accepted as a versioned migration", in)
		}
	}
}

const alembicExpand = `"""expand orders

Revision ID: 3f2a
Revises: 1b0c
"""
from alembic import op
import sqlalchemy as sa

# revision identifiers, used by Alembic.
revision: str = "3f2a"
down_revision: Union[str, None] = '1b0c'  # previous
branch_labels = None
depends_on = None


def upgrade() -> None:
    """Upgrade schema."""
    op.add_column("orders", sa.Column("shipping_status", sa.Text(), nullable=False,
                                      server_default="new"))
    op.add_column('orders', sa.Column('note', sa.String(length=40)))
    op.create_table(
        "shipments",
        sa.Column("id", sa.BigInteger(), primary_key=True, autoincrement=True),
        sa.Column("order_id", sa.BigInteger(), nullable=False),
        sa.ForeignKeyConstraint(["order_id"], ["orders.id"]),
    )
    op.alter_column("orders", "sku", new_column_name="item_sku", existing_type=sa.Text(), nullable=True)
    op.create_index("ix_orders_status", "orders", ["status"], postgresql_concurrently=True)
    op.execute(sa.text("UPDATE orders SET note = 'x' WHERE id < 0"))


def downgrade() -> None:
    op.drop_index("ix_orders_status", table_name="orders")
    op.drop_table("shipments")
    op.drop_column("orders", "shipping_status")
`

// RL-FR-04, RL-FR-13: Alembic op.* calls are interpreted statically and give the same effects as
// the equivalent SQL; the downgrade is parsed for destructive effects.
func TestParseAlembicOps(t *testing.T) {
	a := ParseAlembic(alembicExpand)
	if len(a.Problems) != 0 || a.Revision != "3f2a" || a.DownRevision != "1b0c" {
		t.Fatalf("identifiers: %+v", a)
	}
	if len(a.UpUnparsed) != 0 {
		t.Fatalf("upgrade not fully interpreted: %v", a.UpUnparsed)
	}
	s := NewSchema()
	ApplyDDL(s, "CREATE TABLE orders (id bigserial PRIMARY KEY, sku text NOT NULL, status text);")
	eff := ApplyDDL(s, a.UpSQL)
	// NOT NULL with a server default is not a notnull hazard (same rule as the sql kind).
	if slices.Contains(eff.Adds, "notnull:orders.shipping_status") {
		t.Fatalf("defaulted NOT NULL reported as hazard: %v", eff.Adds)
	}
	for _, want := range []string{"col:orders.shipping_status", "col:orders.note",
		"table:shipments", "notnull:shipments.order_id", "col:orders.item_sku"} {
		if !slices.Contains(eff.Adds, want) {
			t.Fatalf("adds missing %s: %v (sql %s)", want, eff.Adds, a.UpSQL)
		}
	}
	if !slices.Contains(eff.Removes, "col:orders.sku") || slices.Contains(eff.Adds, "notnull:orders.item_sku") {
		t.Fatalf("rename/nullable: removes %v adds %v", eff.Removes, eff.Adds)
	}
	if eff.Transactional {
		t.Fatal("postgresql_concurrently index must make the step non-transactional")
	}
	if len(eff.Unparsed) != 0 || len(eff.DataChanges) != 1 {
		t.Fatalf("unparsed %v data %v", eff.Unparsed, eff.DataChanges)
	}
	if a.DownOps != 3 || len(a.DownUnparsed) != 0 || !a.Reversible() {
		t.Fatalf("downgrade: ops %d unparsed %v", a.DownOps, a.DownUnparsed)
	}
	d := DestructiveEffects(a.DownSQL)
	if !slices.Contains(d, "orders.shipping_status") || !slices.Contains(d, "table shipments") {
		t.Fatalf("destructive effects of downgrade: %v", d)
	}
}

// RL-FR-13: merge revisions (several down revisions), branch labels and depends_on are literal
// revision graphs the lab runs: every revision the step starts from is listed once.
func TestParseAlembicGraphs(t *testing.T) {
	merge := "revision: str = 'm1'\ndown_revision: Union[str, Sequence[str], None] = ('a1', \"b1\")\n" +
		"branch_labels: Union[str, Sequence[str], None] = ('feature',)\ndepends_on: Union[str, Sequence[str], None] = 'd1'\n\n" +
		"def upgrade():\n    op.drop_column('orders', 'status')\n\ndef downgrade():\n    op.add_column('orders', sa.Column('status', sa.Text()))\n"
	a := ParseAlembic(merge)
	if len(a.Problems) != 0 || a.Revision != "m1" || !slices.Equal(a.DownRevisions, []string{"a1", "b1"}) ||
		!slices.Equal(a.BranchLabels, []string{"feature"}) || !slices.Equal(a.DependsOn, []string{"d1"}) || a.DownRevision != "" {
		t.Fatalf("merge: %+v", a)
	}
	if got := a.StartRevisions(); !slices.Equal(got, []string{"a1", "b1", "d1"}) {
		t.Fatalf("start revisions %v", got)
	}
	branch := "revision = 'f1'\ndown_revision = None\nbranch_labels = 'feature'\ndepends_on = ['a1', 'c2', 'a1']\n\ndef upgrade():\n    op.drop_table('x')\n"
	b := ParseAlembic(branch)
	if len(b.Problems) != 0 || len(b.DownRevisions) != 0 || !slices.Equal(b.BranchLabels, []string{"feature"}) || !slices.Equal(b.StartRevisions(), []string{"a1", "c2"}) {
		t.Fatalf("branch: %+v", b)
	}
	single := ParseAlembic("revision = 'c3'\ndown_revision = 'b2'\n\ndef upgrade():\n    op.drop_table('x')\n")
	if single.DownRevision != "b2" || !slices.Equal(single.DownRevisions, []string{"b2"}) || !slices.Equal(single.StartRevisions(), []string{"b2"}) {
		t.Fatalf("single: %+v", single)
	}
}

// RL-T-03, SD-05: shapes the lab cannot interpret statically or run are UNKNOWN, never harmless.
func TestParseAlembicUnknownShapes(t *testing.T) {
	for _, src := range []string{
		"revision = 'm1'\ndown_revision = previous()\n\ndef upgrade():\n    op.drop_table('x')\n",
		"revision = ('m1', 'm2')\ndown_revision = 'a'\n\ndef upgrade():\n    op.drop_table('x')\n",
		"revision = 'm1'\ndown_revision = 'a'\ndepends_on = DEPS\n\ndef upgrade():\n    op.drop_table('x')\n",
		"revision = 'm1'\ndown_revision = ('a', 'a b')\n\ndef upgrade():\n    op.drop_table('x')\n",
		"revision = 'm1'\ndown_revision = 'a'\nbranch_labels = ('a',)\n\ndef upgrade():\n    op.drop_table('x')\n",
		"revision = 'm1'\ndown_revision = ('m1',)\n\ndef upgrade():\n    op.drop_table('x')\n",
	} {
		if a := ParseAlembic(src); len(a.Problems) == 0 {
			t.Fatalf("accepted %q: %+v", src, a)
		}
	}
	if a := ParseAlembic("down_revision = None\n\ndef upgrade():\n    op.drop_table('x')\n"); len(a.Problems) == 0 {
		t.Fatal("missing revision accepted")
	}
	dynamic := `revision = "d1"
down_revision = "c0"

def upgrade():
    table = "orders"
    op.drop_column(table, "status")
    with op.batch_alter_table("orders") as b:
        b.drop_column("x")
    if is_postgres():
        op.execute("DROP TABLE legacy")
    op.execute(f"DROP TABLE {name}")
    op.add_column("orders", sa.Column("c", sa.Text(), nullable=flag))
    op.alter_column("orders", "qty", type_=sa.BigInteger())
    op.create_foreign_key("fk", "a", "b", ["x"], ["y"])
    op.drop_column("public.orders", "x")
    op.drop_column("orders", "x", schema="billing")

def downgrade():
    op.add_column("orders", sa.Column("status", sa.Text()))
    run_python_cleanup()
`
	a := ParseAlembic(dynamic)
	if len(a.Problems) != 0 {
		t.Fatalf("problems: %v", a.Problems)
	}
	// A statement inside an if or with block is interpreted on its own; the block header is not,
	// so the step stays UNKNOWN even where a nested line parses.
	for _, want := range []string{"table = ", "op.drop_column(table", "with op.batch_alter_table", "if is_postgres", "f\"DROP", "nullable=flag",
		"type_", "create_foreign_key", "public.orders", "billing"} {
		found := false
		for _, u := range a.UpUnparsed {
			if strings.Contains(u, want) {
				found = true
			}
		}
		if !found {
			t.Fatalf("statement %q not reported as unparsed: %v", want, a.UpUnparsed)
		}
	}
	if a.Reversible() || len(a.DownUnparsed) != 1 {
		t.Fatalf("partially interpreted downgrade must not count as reversible: %+v", a)
	}
	if empty := ParseAlembic("revision = 'e'\ndown_revision = None\n\ndef upgrade():\n    pass\n"); len(empty.UpUnparsed) != 1 {
		t.Fatalf("empty upgrade must be reported: %v", empty.UpUnparsed)
	}
}

// RL-FR-04, RL-FR-13, RL-T-03: inventory reads flyway and alembic recipes with the trusted
// parsers; uninterpretable parts surface as UNKNOWN; on MySQL no step is transactional.
func TestInventoryMigrationTools(t *testing.T) {
	load := func() (*releases.Registry, releases.ReleaseSpec) {
		reg, err := releases.LoadDir("../../examples/warehouse")
		if err != nil {
			t.Fatal(err)
		}
		return reg, reg.Releases["release.yaml"]
	}
	unknownFor := func(inv *Inventory, subject, part string) bool {
		for _, u := range inv.Unknowns {
			if u.Subject == subject && strings.Contains(u.Reason, part) {
				return true
			}
		}
		return false
	}
	effect := func(inv *Inventory, id string) MigrationEffect {
		for _, m := range inv.Migrations {
			if m.ID == id {
				return m
			}
		}
		t.Fatalf("no migration %s", id)
		return MigrationEffect{}
	}

	// Flyway: the contract migration as a versioned Flyway file.
	reg, spec := load()
	rc := reg.Recipes["migration-03"]
	data := reg.Files[rc.File].Data
	reg.Files["migrations/V3__contract.sql"] = releases.File{Path: "migrations/V3__contract.sql", Data: data}
	rc.Kind, rc.File, rc.Runner = "flyway", "migrations/V3__contract.sql", "flyway"
	reg.Recipes["migration-03"] = rc
	inv, err := Build(reg, spec, Options{})
	if err != nil {
		t.Fatal(err)
	}
	m := effect(inv, "remove_old_status")
	if !slices.Contains(m.Removes, "col:orders.status") || !strings.Contains(m.Source, "flyway") || !m.Transactional {
		t.Fatalf("flyway effect: %+v", m)
	}
	reg, spec = load()
	rc = reg.Recipes["migration-03"]
	reg.Files["migrations/contract.sql"] = releases.File{Path: "migrations/contract.sql", Data: data}
	rc.Kind, rc.File = "flyway", "migrations/contract.sql"
	reg.Recipes["migration-03"] = rc
	if inv, _ = Build(reg, spec, Options{}); !unknownFor(inv, "migration:remove_old_status", "not a versioned or repeatable migration") {
		t.Fatalf("bad flyway name not reported: %+v", inv.Unknowns)
	}
	// Repeatable migrations are analysed like versioned ones; an undo script is not a forward step.
	for file, unknownWant := range map[string]bool{"migrations/R__contract.sql": false, "migrations/U3__contract.sql": true} {
		reg, spec = load()
		rc = reg.Recipes["migration-03"]
		reg.Files[file] = releases.File{Path: file, Data: data}
		rc.Kind, rc.File = "flyway", file
		reg.Recipes["migration-03"] = rc
		if inv, err = Build(reg, spec, Options{}); err != nil {
			t.Fatal(err)
		}
		if m = effect(inv, "remove_old_status"); !slices.Contains(m.Removes, "col:orders.status") {
			t.Fatalf("%s effect: %+v", file, m)
		}
		if got := unknownFor(inv, "migration:remove_old_status", "flyway file"); got != unknownWant {
			t.Fatalf("%s: unknown reported %v: %+v", file, got, inv.Unknowns)
		}
	}

	// Alembic: drop_column with a downgrade that restores it.
	script := "revision = 'c3'\ndown_revision = 'b2'\n\ndef upgrade():\n    op.drop_column('orders', 'status')\n\n" +
		"def downgrade():\n    op.add_column('orders', sa.Column('status', sa.Text()))\n"
	for _, tc := range []struct {
		revision string
		mismatch bool
	}{{"c3", false}, {"zz", true}} {
		reg, spec = load()
		rc = reg.Recipes["migration-03"]
		reg.Files["alembic/versions/c3_contract.py"] = releases.File{Path: "alembic/versions/c3_contract.py", Data: []byte(script)}
		rc.Kind, rc.File, rc.Reversible, rc.Revision, rc.Runner = "alembic", "alembic/versions/c3_contract.py", "", tc.revision, "alembic"
		reg.Recipes["migration-03"] = rc
		if inv, err = Build(reg, spec, Options{}); err != nil {
			t.Fatal(err)
		}
		m = effect(inv, "remove_old_status")
		if !slices.Contains(m.Removes, "col:orders.status") || !m.Reversible || !strings.Contains(m.Source, "alembic") {
			t.Fatalf("alembic effect: %+v", m)
		}
		if got := unknownFor(inv, "migration:remove_old_status", "does not match script revision"); got != tc.mismatch {
			t.Fatalf("revision %s: mismatch reported %v", tc.revision, got)
		}
	}

	// MySQL: DDL commits implicitly, so even a "transactional" SQL step is not.
	reg, spec = load()
	reg.Project.Database.Engine = "mysql"
	if inv, err = Build(reg, spec, Options{}); err != nil {
		t.Fatal(err)
	}
	if m = effect(inv, "remove_old_status"); m.Transactional {
		t.Fatalf("mysql DDL marked transactional: %+v", m)
	}
}

// RL-FR-11, RL-NFR-16: database engine and version come from the image reference.
func TestDatabaseImage(t *testing.T) {
	for in, want := range map[string][2]string{
		"postgres:16.10-bookworm":                   {"postgres", "16.10"},
		"docker.io/library/postgres:17.6@sha256:ab": {"postgres", "17.6"},
		"mysql:8.4.6":                               {"mysql", "8.4.6"},
		"registry.local:5000/mysql:8.0-oracle":      {"mysql", "8.0"},
		"postgres:latest":                           {"postgres", ""},
		"postgres@sha256:abc":                       {"postgres", ""},
		"mariadb:11.4":                              {"mariadb", "11.4"},
		"redis:7":                                   {"", ""},
	} {
		e, v := DatabaseImage(in)
		if e != want[0] || v != want[1] {
			t.Fatalf("%s: got %s %s, want %v", in, e, v, want)
		}
	}
	if Major("16.10") != "16" || Major("8") != "8" || Major("") != "" {
		t.Fatal("major")
	}
}
