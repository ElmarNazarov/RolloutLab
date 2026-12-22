package benchlab

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/rolloutlab/rolloutlab/internal/inventory"
	"github.com/rolloutlab/rolloutlab/internal/releases"
)

const repoRoot = "../.."

func mustGenerate(t *testing.T) []Case {
	t.Helper()
	cs, err := Generate()
	if err != nil {
		t.Fatal(err)
	}
	return cs
}

// Master §12 RolloutBench: >= 60 lab campaigns, >= 30 unsafe, >= 20 with a feasible alternative and
// >= 10 controls, disjoint primary labels, generated deterministically.
func TestCatalogSizeAndLabels(t *testing.T) {
	cs := mustGenerate(t)
	n := Counts(cs)
	if len(cs) < 60 || n[LabelUnsafe] < 30 || n[LabelAlternative] < 20 || n[LabelControl] < 10 {
		t.Fatalf("catalogue %d cases, labels %v", len(cs), n)
	}
	if n[LabelUnsafe]+n[LabelAlternative]+n[LabelControl] != len(cs) {
		t.Fatalf("labels are not disjoint and complete: %v", n)
	}
	again := mustGenerate(t)
	if !reflect.DeepEqual(cs, again) {
		t.Fatal("catalogue generation is not deterministic")
	}
	seen := map[string]bool{}
	for _, c := range cs {
		if seen[c.ID] {
			t.Fatalf("duplicate id %s", c.ID)
		}
		seen[c.ID] = true
	}
	t.Logf("%d cases: %v", len(cs), n)
}

// Every expected outcome is fixed by the label; alternatives and controls carry a safe reference order
// that differs from (alternative) or equals (control) the PR-author order.
func TestCatalogExpectations(t *testing.T) {
	for _, c := range mustGenerate(t) {
		e := c.Expected
		switch e.Label {
		case LabelUnsafe:
			if e.PRAuthor != "unsafe" || e.Campaign != ExpectNotTestedPass || e.ReferenceOrder != nil {
				t.Fatalf("%s: %+v", c.ID, e)
			}
		case LabelAlternative:
			if e.PRAuthor != "unsafe" || e.Campaign != ExpectTestedPass || len(e.ReferenceOrder) == 0 {
				t.Fatalf("%s: %+v", c.ID, e)
			}
			if !c.Base.OSS && slices.Equal(e.ReferenceOrder, c.Variant.PR) {
				t.Fatalf("%s: reference order equals the unsafe PR order", c.ID)
			}
		case LabelControl:
			if e.PRAuthor != "safe" || e.Campaign != ExpectTestedPass || !slices.Equal(e.ReferenceOrder, c.Variant.PR) {
				t.Fatalf("%s: %+v pr %v", c.ID, e, c.Variant.PR)
			}
		default:
			t.Fatalf("%s: label %q", c.ID, e.Label)
		}
		if !c.Base.OSS && len(c.Variant.PR) == 0 {
			t.Fatalf("%s: no PR-author order", c.ID)
		}
	}
}

// Master §12: every certified lab runtime, store and broker has planned positive (expected
// TESTED_PASS) and negative (PR-author order expected unsafe) campaigns.
func TestCatalogBackendCoverage(t *testing.T) {
	pos, neg := map[string]int{}, map[string]int{}
	for _, c := range mustGenerate(t) {
		for _, k := range CoverageOf(c.Base) {
			if c.Expected.Campaign == ExpectTestedPass {
				pos[k]++
			}
			if c.Expected.PRAuthor == "unsafe" {
				neg[k]++
			}
		}
	}
	for _, k := range CoverageKeys {
		if pos[k] == 0 || neg[k] == 0 {
			t.Fatalf("%s: %d positive, %d negative planned", k, pos[k], neg[k])
		}
	}
	// Lab-observable negatives (not only model-detected) on every backend too.
	obs := map[string]int{}
	for _, c := range mustGenerate(t) {
		if c.Expected.PRAuthor == "unsafe" && c.Expected.LabObservable {
			for _, k := range CoverageOf(c.Base) {
				obs[k]++
			}
		}
	}
	for _, k := range CoverageKeys {
		if obs[k] == 0 {
			t.Fatalf("%s has no lab-observable negative", k)
		}
	}
}

// The deploy actions of each warehouse-shaped base match the services of its release.
func TestBaseRollingMatchesRelease(t *testing.T) {
	for _, b := range Bases {
		if b.OSS {
			continue
		}
		reg, err := releases.LoadDir(filepath.Join(repoRoot, filepath.FromSlash(b.Source)))
		if err != nil {
			t.Fatal(err)
		}
		spec := reg.Releases["release.yaml"]
		if spec.Project != b.Project || spec.Runtime != b.Runtime {
			t.Fatalf("%s: release project %s runtime %s", b.ID, spec.Project, spec.Runtime)
		}
		var deploys []string
		for _, a := range spec.Candidates[0].Actions {
			if strings.HasPrefix(a, "deploy:") {
				deploys = append(deploys, a)
			}
		}
		if !slices.Equal(deploys, b.Rolling) {
			t.Fatalf("%s: rolling %v, release deploys %v", b.ID, b.Rolling, deploys)
		}
	}
}

// Every case (holdout included: loading is not tuning) materialises into a project that loads and
// inventories, with the PR-author order as its only supplied candidate; materialising twice gives the
// same input digest.
func TestMaterializeEveryCase(t *testing.T) {
	for i, c := range mustGenerate(t) {
		dir := filepath.Join(t.TempDir(), "p")
		d1, err := Materialize(c, repoRoot, dir)
		if err != nil {
			t.Fatal(err)
		}
		d2, err := Materialize(c, repoRoot, filepath.Join(t.TempDir(), "q"))
		if err != nil || d1 != d2 {
			t.Fatalf("%s: digest not deterministic %s %s %v", c.ID, d1, d2, err)
		}
		reg, err := releases.LoadDir(dir)
		if err != nil {
			t.Fatalf("%s: %v", c.ID, err)
		}
		spec, ok := reg.Releases["release.yaml"]
		if !ok {
			t.Fatalf("%s: release.yaml not loaded", c.ID)
		}
		if len(spec.Candidates) != 1 || spec.Candidates[0].ID != "pr-author" {
			t.Fatalf("%s: candidates %+v", c.ID, spec.Candidates)
		}
		if c.Variant.PR != nil && !slices.Equal(spec.Candidates[0].Actions, c.Variant.PR) {
			t.Fatalf("%s: pr-author %v, want %v", c.ID, spec.Candidates[0].Actions, c.Variant.PR)
		}
		for _, id := range c.Variant.Contracts {
			if _, ok := reg.Contracts[id]; !ok || !slices.Contains(spec.Contracts, id) {
				t.Fatalf("%s: contract %s missing", c.ID, id)
			}
		}
		approved := map[string]bool{}
		for id := range reg.Contracts {
			approved[id] = true
		}
		if _, err := inventory.Build(reg, spec, inventory.Options{ApprovedContracts: approved}); err != nil {
			t.Fatalf("%s: inventory: %v", c.ID, err)
		}
		compose, _ := os.ReadFile(filepath.Join(dir, "deploy", "compose.v2.yaml"))
		if c.Base.PG16 && !strings.Contains(string(compose), ImagePG16) {
			t.Fatalf("%s: PostgreSQL 16 not in topology", c.ID)
		}
		if c.Base.Cache != "" && !strings.Contains(string(compose), "rolloutlab.io/role: cache") {
			t.Fatalf("%s: cache not in topology", c.ID)
		}
		if reg.Project.Database != nil {
			want := map[string]string{"postgres-16": "16", "postgres-17": "17", "mysql-8": "8"}[c.Base.Store]
			if reg.Project.Database.Version != want {
				t.Fatalf("%s: database version %s, want %s", c.ID, reg.Project.Database.Version, want)
			}
		}
		if i == 0 {
			t.Logf("%s -> %s", c.ID, d1)
		}
	}
}
