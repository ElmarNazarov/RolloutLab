package releases

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/rolloutlab/rolloutlab/internal/domain"
)

// RL-FR-13, RL-FR-02: alembic and flyway recipes need a file and a declared runner image (alembic
// also its revision); the runner image is pinned and bound to the recipe approval digest.
func TestMigrationToolRecipes(t *testing.T) {
	const recipe03 = "{id: migration-03, kind: sql, file: migrations/003_contract.sql, transactional: true, reversible: migrations/003_contract_down.sql}"
	const flywayImg = "  - {ref: postgres-17, image: \"postgres:17.6-bookworm\"}"
	setup := func(t *testing.T, recipe string, extraImage bool) string {
		dir := t.TempDir()
		copyTree(t, example, dir)
		if err := os.WriteFile(filepath.Join(dir, "migrations", "V3__contract.sql"), []byte("ALTER TABLE orders DROP COLUMN status;\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		pairs := []string{recipe03, recipe}
		if extraImage {
			pairs = append(pairs, flywayImg, flywayImg+"\n  - {ref: flyway, image: \"flyway/flyway:11.14.1\"}")
		}
		rewriteProject(t, dir, pairs...)
		return dir
	}
	for name, tc := range map[string]struct {
		recipe string
		image  bool
	}{
		"flyway without runner":    {"{id: migration-03, kind: flyway, file: migrations/V3__contract.sql}", true},
		"alembic without revision": {"{id: migration-03, kind: alembic, file: migrations/V3__contract.sql, runner: flyway}", true},
		"undeclared runner":        {"{id: migration-03, kind: flyway, file: migrations/V3__contract.sql, runner: ghost}", true},
		"flyway without file":      {"{id: migration-03, kind: flyway, runner: flyway}", true},
	} {
		if _, err := LoadDir(setup(t, tc.recipe, tc.image)); domain.CodeOf(err) != domain.CodeInvalidInput {
			t.Errorf("%s: want INVALID_INPUT, got %v", name, err)
		}
	}
	dir := setup(t, "{id: migration-03, kind: flyway, file: migrations/V3__contract.sql, runner: flyway}", true)
	reg, err := LoadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	spec := reg.Releases["release.yaml"]
	res, missing, err := Resolve(spec, reg)
	if err != nil {
		t.Fatal(err)
	}
	pinned := false
	for _, m := range missing {
		if m.Kind == "image" && m.Ref == "flyway" {
			pinned = true
		}
	}
	if !pinned {
		t.Fatalf("unpinned runner image not reported missing: %+v", missing)
	}
	before := res.Inputs.Recipes["migration-03"]
	im := reg.Images["flyway"]
	im.Digest = "sha256:" + "c0ffee00c0ffee00c0ffee00c0ffee00c0ffee00c0ffee00c0ffee00c0ffee00"
	reg.Images["flyway"] = im
	res2, _, err := Resolve(spec, reg)
	if err != nil {
		t.Fatal(err)
	}
	if res2.Inputs.Recipes["migration-03"] == before || res2.Inputs.Images["flyway"].Digest != im.Digest {
		t.Fatal("runner digest not bound to the recipe approval")
	}
}

// RL-FR-13: Flyway file names are classified as versioned, undo (same version as the forward file)
// and repeatable; anything else is not a Flyway SQL migration.
func TestParseFlywayFile(t *testing.T) {
	for in, want := range map[string]FlywayFile{
		"db/V2_1__add.sql":     {Kind: FlywayVersioned, Version: "2.1", Script: "V2_1__add.sql"},
		"db/U2_1__add.sql":     {Kind: FlywayUndo, Version: "2.1", Script: "U2_1__add.sql"},
		"R__orders_view.sql":   {Kind: FlywayRepeatable, Script: "R__orders_view.sql"},
		"sql/V10.3__Index.sql": {Kind: FlywayVersioned, Version: "10.3", Script: "V10.3__Index.sql"},
	} {
		if got, ok := ParseFlywayFile(in); !ok || got != want {
			t.Errorf("%s: got %+v %v, want %+v", in, got, ok, want)
		}
	}
	for _, in := range []string{"", "R2__x.sql", "U__x.sql", "V__x.sql", "V2_x.sql", "beforeMigrate.sql", "V2__x.txt", "X2__x.sql", "V2__.sql"} {
		if f, ok := ParseFlywayFile(in); ok {
			t.Errorf("%s accepted as %+v", in, f)
		}
	}
}

// RL-FR-13: a flyway recipe may declare its U-prefixed undo script as the reverse step, but only
// the undo of the very version it migrates; repeatable recipes load.
func TestFlywayUndoAndRepeatableRecipes(t *testing.T) {
	const recipe03 = "{id: migration-03, kind: sql, file: migrations/003_contract.sql, transactional: true, reversible: migrations/003_contract_down.sql}"
	const imgs = "  - {ref: postgres-17, image: \"postgres:17.6-bookworm\"}"
	setup := func(t *testing.T, recipe string) string {
		dir := t.TempDir()
		copyTree(t, example, dir)
		for name, body := range map[string]string{
			"V3__contract.sql": "ALTER TABLE orders DROP COLUMN status;\n", "U3__contract.sql": "ALTER TABLE orders ADD COLUMN status text;\n",
			"U4__other.sql": "SELECT 1;\n", "R__orders_view.sql": "CREATE OR REPLACE VIEW orders_v AS SELECT id FROM orders;\n",
		} {
			if err := os.WriteFile(filepath.Join(dir, "migrations", name), []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		rewriteProject(t, dir, recipe03, recipe, imgs, imgs+"\n  - {ref: flyway, image: \"flyway/flyway:11.14.1\"}")
		return dir
	}
	for name, recipe := range map[string]string{
		"undo of another version": "{id: migration-03, kind: flyway, file: migrations/V3__contract.sql, runner: flyway, reversible: migrations/U4__other.sql}",
		"undo of a repeatable":    "{id: migration-03, kind: flyway, file: migrations/R__orders_view.sql, runner: flyway, reversible: migrations/U3__contract.sql}",
	} {
		if _, err := LoadDir(setup(t, recipe)); domain.CodeOf(err) != domain.CodeInvalidInput {
			t.Errorf("%s: want INVALID_INPUT, got %v", name, err)
		}
	}
	for _, recipe := range []string{
		"{id: migration-03, kind: flyway, file: migrations/V3__contract.sql, runner: flyway, reversible: migrations/U3__contract.sql}",
		"{id: migration-03, kind: flyway, file: migrations/R__orders_view.sql, runner: flyway}",
	} {
		if _, err := LoadDir(setup(t, recipe)); err != nil {
			t.Errorf("%s: %v", recipe, err)
		}
	}
}
