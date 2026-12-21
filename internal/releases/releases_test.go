package releases

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rolloutlab/rolloutlab/internal/domain"
	"github.com/rolloutlab/rolloutlab/schemas"
)

const example = "../../examples/warehouse"

func TestLoadWarehouseExample(t *testing.T) {
	reg, err := LoadDir(example)
	if err != nil {
		t.Fatal(err)
	}
	if reg.Project.ID != "demo-order" || len(reg.Contracts) != 2 || len(reg.Invariants) != 5 || len(reg.Releases) != 2 {
		t.Fatalf("unexpected registry: %d contracts %d invariants %d releases", len(reg.Contracts), len(reg.Invariants), len(reg.Releases))
	}
	spec := reg.Releases["release.yaml"]
	res, missing, err := Resolve(spec, reg)
	if err != nil {
		t.Fatal(err)
	}
	// App images are not pinned in the committed example: resolution must ask, not guess (S7).
	need := map[string]bool{}
	for _, m := range missing {
		need[m.Ref] = true
	}
	if !need["api-v1"] || !need["api-v2"] {
		t.Fatalf("unpinned images must be reported missing: %+v", missing)
	}
	if res.Digest == "" || len(res.Approvables) < 5 {
		t.Fatalf("resolved: %+v", res)
	}
}

// RL-T-02: any input digest mutation after creation is detected as drift.
func TestDriftDetected(t *testing.T) {
	dir := t.TempDir()
	copyTree(t, example, dir)
	reg, _ := LoadDir(dir)
	a, _, err := Resolve(reg.Releases["release.yaml"], reg)
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "migrations", "003_contract.sql")
	if err := os.WriteFile(p, []byte("ALTER TABLE orders DROP COLUMN sku;\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	reg2, _ := LoadDir(dir)
	b, _, _ := Resolve(reg2.Releases["release.yaml"], reg2)
	d := Drift(a, b)
	if len(d) == 0 || !strings.Contains(strings.Join(d, ";"), "recipe migration-03") {
		t.Fatalf("drift not detected: %v", d)
	}
	if a.Digest == b.Digest {
		t.Fatal("binding digest unchanged")
	}
}

func TestRejectsHostileInput(t *testing.T) {
	for _, rel := range []string{"../etc/passwd", "/etc/passwd", "a/../../b", "C:/x", "a\\b"} {
		if _, err := SafeRel(rel); err == nil {
			t.Fatalf("%s accepted", rel)
		}
	}
	var spec ReleaseSpec
	bad := []string{
		"apiVersion: rolloutlab.io/v1\nproject: x\n",                  // missing fields
		"apiVersion: rolloutlab.io/v1\nproject: x\nunknownField: 1\n", // unknown field
		"a: &a [*a, *a]\n",       // alias recursion
		"---\na: 1\n---\nb: 2\n", // multi doc
	}
	for _, b := range bad {
		if err := Decode([]byte(b), schemas.ReleaseSpec, &spec); err == nil {
			t.Fatalf("accepted: %q", b)
		}
	}
	big := make([]byte, MaxDocBytes+1)
	if err := Decode(big, schemas.ReleaseSpec, &spec); err == nil {
		t.Fatal("oversized document accepted")
	}
}

func TestSymlinkRejected(t *testing.T) {
	dir := t.TempDir()
	copyTree(t, example, dir)
	target := filepath.Join(dir, "db", "baseline.sql")
	_ = os.Remove(target)
	if err := os.Symlink("/etc/hostname", target); err != nil {
		t.Skip("symlinks unsupported")
	}
	if _, err := LoadDir(dir); err == nil {
		t.Fatal("symlink accepted")
	}
}

func copyTree(t *testing.T, src, dst string) {
	t.Helper()
	err := filepath.Walk(src, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		out := filepath.Join(dst, rel)
		if info.IsDir() {
			return os.MkdirAll(out, 0o755)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(out, b, 0o644)
	})
	if err != nil {
		t.Fatal(err)
	}
}

// rewriteProject applies string replacements to the copied rolloutlab.yaml.
func rewriteProject(t *testing.T, dir string, pairs ...string) {
	t.Helper()
	p := filepath.Join(dir, ProjectFileNm)
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	for i := 0; i+1 < len(pairs); i += 2 {
		if !strings.Contains(s, pairs[i]) {
			t.Fatalf("project file lacks %q", pairs[i])
		}
		s = strings.ReplaceAll(s, pairs[i], pairs[i+1])
	}
	if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
		t.Fatal(err)
	}
}

// RL-FR-02, RL-T-02, RL-FR-27: a non-canonical path such as
// `./migrations/003.sql` must still bind the recipe digest to the file contents, and compose
// images referenced through `./deploy/...` must still be checked for pins.
func TestNonCanonicalPathsStillBindDigests(t *testing.T) {
	dir := t.TempDir()
	copyTree(t, example, dir)
	rewriteProject(t, dir,
		"file: migrations/003_contract.sql", "file: ./migrations//003_contract.sql",
		"reversible: migrations/003_contract_down.sql", "reversible: migrations/./003_contract_down.sql",
		"old: deploy/compose.v1.yaml", "old: ./deploy/compose.v1.yaml",
		"new: deploy/compose.v2.yaml", "new: ./deploy/compose.v2.yaml",
		"baseline: db/baseline.sql", "baseline: ./db/baseline.sql")
	reg, err := LoadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	rc := reg.Recipes["migration-03"]
	if rc.File != "migrations/003_contract.sql" || rc.Reversible != "migrations/003_contract_down.sql" {
		t.Fatalf("recipe paths not canonicalized: %+v", rc)
	}
	if reg.Project.Database.Baseline != "db/baseline.sql" || reg.Project.Topology.Compose.Old != "deploy/compose.v1.yaml" {
		t.Fatalf("project paths not canonicalized: %+v %+v", reg.Project.Database, reg.Project.Topology.Compose)
	}
	if len(reg.Files[rc.File].Data) == 0 || len(reg.Files[reg.Project.Database.Baseline].Data) == 0 {
		t.Fatal("canonical keys do not resolve to file contents")
	}
	a, missing, err := Resolve(reg.Releases["release.yaml"], reg)
	if err != nil {
		t.Fatal(err)
	}
	if a.Inputs.Manifests["db/baseline.sql"] == "" {
		t.Fatalf("baseline digest empty: %v", a.Inputs.Manifests)
	}
	// postgres-17 is referenced only from the compose files: it is reported unpinned only if
	// the ./-prefixed compose files were actually parsed.
	composeChecked := false
	for _, m := range missing {
		if m.Kind == "image" && m.Ref == "postgres-17" {
			composeChecked = true
		}
	}
	if !composeChecked {
		t.Fatalf("compose images behind ./ path were not checked: %+v", missing)
	}
	if err := os.WriteFile(filepath.Join(dir, "migrations", "003_contract.sql"), []byte("DROP TABLE orders;\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	reg2, err := LoadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	b, _, err := Resolve(reg2.Releases["release.yaml"], reg2)
	if err != nil {
		t.Fatal(err)
	}
	if a.Inputs.Recipes["migration-03"] == b.Inputs.Recipes["migration-03"] {
		t.Fatal("recipe digest did not change when the ./-referenced SQL changed")
	}
}

// RL-T-02, RL-FR-02: a change to rolloutlab.yaml that touches no
// individually digested input (here: a database version) still invalidates the release.
func TestDriftDetectsProjectOnlyChange(t *testing.T) {
	dir := t.TempDir()
	copyTree(t, example, dir)
	reg, err := LoadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	a, _, err := Resolve(reg.Releases["release.yaml"], reg)
	if err != nil {
		t.Fatal(err)
	}
	rewriteProject(t, dir, `version: "17"`, `version: "16"`)
	reg2, err := LoadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	b, _, err := Resolve(reg2.Releases["release.yaml"], reg2)
	if err != nil {
		t.Fatal(err)
	}
	d := Drift(a, b)
	if !strings.Contains(strings.Join(d, ";"), "project file changed") {
		t.Fatalf("project-only change not reported as drift: %v", d)
	}
	// Catch-all: any binding digest difference is drift even if no field comparison caught it.
	c := *a
	c.Digest = "sha256:" + strings.Repeat("0", 64)
	if d := Drift(a, &c); len(d) == 0 {
		t.Fatal("differing release digest not reported as drift")
	}
}

// RL-T-02, RL-FR-02, RL-FR-27: a source file above the analysis cap is never
// silently skipped: it is either refused or still covered by the tree digest.
func TestOversizedSourceFileIsNotSilentlySkipped(t *testing.T) {
	setLimits(t, SourceLimits{MaxFileBytes: 1 << 20, MaxTreeBytes: 64 << 20, MaxReleaseBytes: 64 << 20})
	dir := t.TempDir()
	copyTree(t, example, dir)
	big := filepath.Join(dir, "app", "v2", "generated.bin")
	data := make([]byte, 1<<20+1)
	if err := os.WriteFile(big, data, 0o644); err != nil {
		t.Fatal(err)
	}
	reg, err := LoadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	a, _, errA := Resolve(reg.Releases["release.yaml"], reg)
	if errA != nil {
		if domain.CodeOf(errA) != domain.CodeResourceLimit {
			t.Fatalf("unexpected error resolving a tree with an oversized file: %v", errA)
		}
		return // refusing the tree with a resource-limit error is an acceptable, loud outcome
	}
	data[len(data)-1] = 1
	if err := os.WriteFile(big, data, 0o644); err != nil {
		t.Fatal(err)
	}
	reg2, err := LoadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	b, _, err := Resolve(reg2.Releases["release.yaml"], reg2)
	if err != nil {
		t.Fatal(err)
	}
	if a.Inputs.Sources["api@new"] == b.Inputs.Sources["api@new"] {
		t.Fatal("change to an oversized source file is invisible to the source digest")
	}
}

// RL-FR-07: an explicit `dependsOn: []` ("no dependencies") must survive a
// JSON round-trip (bundle, replay); an absent dependsOn ("after the previous migration") stays nil.
func TestMigrationDependsOnEmptySurvivesJSONRoundTrip(t *testing.T) {
	empty := []string{}
	in := ReleaseSpec{APIVersion: "rolloutlab.io/v1", Project: "p", Migrations: []MigrationRef{
		{ID: "a", Phase: "expand", ApprovedRecipeRef: "r1"},
		{ID: "b", Phase: "expand", ApprovedRecipeRef: "r2", DependsOn: &empty},
	}}
	b, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"dependsOn":[]`) {
		t.Fatalf("explicit empty dependsOn not serialized: %s", b)
	}
	var out ReleaseSpec
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	if out.Migrations[0].DependsOn != nil {
		t.Fatalf("absent dependsOn became %v", *out.Migrations[0].DependsOn)
	}
	if d := out.Migrations[1].DependsOn; d == nil || len(*d) != 0 {
		t.Fatalf("explicit empty dependsOn lost: %v", d)
	}
}

func deps(ids ...string) *[]string { return &ids }

// RL-FR-07: a migration dependency cycle is rejected before the planner runs,
// naming the cycle, the same way crates/ir validate() does.
func TestMigrationDependencyCycleRejected(t *testing.T) {
	for _, ms := range [][]MigrationRef{
		{{ID: "a", DependsOn: deps("b")}, {ID: "b", DependsOn: deps("a")}},
		// implicit edge: b (no dependsOn) runs after a, and a explicitly depends on b
		{{ID: "a", DependsOn: deps("b")}, {ID: "b"}},
		{{ID: "a", DependsOn: deps("a")}},
	} {
		err := ValidateMigrationDeps(ms)
		if domain.CodeOf(err) != domain.CodeInvalidInput || !strings.Contains(err.Error(), "migration dependency cycle: a -> ") {
			t.Fatalf("%+v: want INVALID_INPUT cycle error, got %v", ms, err)
		}
	}
	err := ValidateMigrationDeps([]MigrationRef{{ID: "a", DependsOn: deps("b")}, {ID: "b", DependsOn: deps("a")}})
	if !strings.Contains(err.Error(), "migration dependency cycle: a -> b -> a") {
		t.Fatalf("cycle not named: %v", err)
	}
	// Acyclic graphs (explicit and implicit edges) are accepted.
	if err := ValidateMigrationDeps([]MigrationRef{{ID: "a"}, {ID: "b"}, {ID: "c", DependsOn: deps("a")}, {ID: "d", DependsOn: deps()}}); err != nil {
		t.Fatal(err)
	}
	// Resolve refuses it too, before any planning.
	reg, err := LoadDir(example)
	if err != nil {
		t.Fatal(err)
	}
	spec := reg.Releases["release.yaml"]
	spec.Migrations = append([]MigrationRef(nil), spec.Migrations...)
	spec.Migrations[0].DependsOn = deps(spec.Migrations[1].ID)
	spec.Migrations[1].DependsOn = deps(spec.Migrations[0].ID)
	if _, _, err := Resolve(spec, reg); domain.CodeOf(err) != domain.CodeInvalidInput || !strings.Contains(err.Error(), "migration dependency cycle") {
		t.Fatalf("Resolve: want cycle error, got %v", err)
	}
}

func TestMigrationDependsOnUnknownRejected(t *testing.T) {
	err := ValidateMigrationDeps([]MigrationRef{{ID: "a"}, {ID: "b", DependsOn: deps("ghost")}})
	if domain.CodeOf(err) != domain.CodeInvalidInput || !strings.Contains(err.Error(), "migration b depends on unknown ghost") {
		t.Fatalf("want unknown-dependency error, got %v", err)
	}
	err = ValidateMigrationDeps([]MigrationRef{{ID: "a"}, {ID: "a"}})
	if domain.CodeOf(err) != domain.CodeInvalidInput || !strings.Contains(err.Error(), "duplicate migration a") {
		t.Fatalf("want duplicate error, got %v", err)
	}
	reg, err := LoadDir(example)
	if err != nil {
		t.Fatal(err)
	}
	spec := reg.Releases["release.yaml"]
	spec.Migrations = append([]MigrationRef(nil), spec.Migrations...)
	spec.Migrations[2].DependsOn = deps("ghost")
	if _, _, err := Resolve(spec, reg); domain.CodeOf(err) != domain.CodeInvalidInput || !strings.Contains(err.Error(), "depends on unknown ghost") {
		t.Fatalf("Resolve: want unknown-dependency error, got %v", err)
	}
}
