package benchlab

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// Master §12: the locked holdout has >= 18 cases, is stratified over change family and backend,
// uses a fixed recorded seed, covers every label and is disjoint from the development cases.
func TestHoldoutSelection(t *testing.T) {
	cs := mustGenerate(t)
	h := SelectHoldout(cs, HoldoutSeed)
	if len(h) < 18 {
		t.Fatalf("holdout %d < 18", len(h))
	}
	if !slices.Equal(h, SelectHoldout(cs, HoldoutSeed)) {
		t.Fatal("selection not deterministic")
	}
	if slices.Equal(h, SelectHoldout(cs, HoldoutSeed+1)) {
		t.Fatal("selection ignores the seed")
	}
	in := map[string]bool{}
	for _, id := range h {
		in[id] = true
	}
	labels, backends, perFamily, famSize := map[Label]int{}, map[string]bool{}, map[string]int{}, map[string]int{}
	for _, c := range cs {
		famSize[c.Family]++
		if in[c.ID] {
			labels[c.Expected.Label]++
			backends[c.Base.Backend()] = true
			perFamily[c.Family]++
		}
	}
	for _, l := range []Label{LabelUnsafe, LabelAlternative, LabelControl} {
		if labels[l] == 0 {
			t.Fatalf("holdout has no %s case: %v", l, labels)
		}
	}
	for f, n := range famSize {
		if n >= 2 && (perFamily[f] == 0 || perFamily[f] == n) {
			t.Fatalf("family %s (%d cases) has %d holdout cases: not stratified", f, n, perFamily[f])
		}
	}
	if len(backends) < 8 {
		t.Fatalf("holdout spans %d backends only", len(backends))
	}
	if labels[LabelAlternative] < 5 {
		t.Fatalf("holdout has %d alternatives: too few for the 70 %% share", labels[LabelAlternative])
	}
	t.Logf("holdout %d: %v over %d backends", len(h), labels, len(backends))
}

// The commitment binds ids, definitions and inputs: any change moves it.
func TestHoldoutCommitment(t *testing.T) {
	ids := []string{"b", "a"}
	def := map[string]string{"a": "d1", "b": "d2"}
	inp := map[string]string{"a": "i1", "b": "i2"}
	c0 := Commitment(1, ids, def, inp)
	if c0 != Commitment(1, []string{"a", "b"}, def, inp) || !strings.HasPrefix(c0, "sha256:") {
		t.Fatal("commitment depends on id order")
	}
	for _, mutate := range []func(){
		func() { def["a"] = "x" },
		func() { inp["b"] = "x" },
	} {
		mutate()
		if Commitment(1, ids, def, inp) == c0 {
			t.Fatal("commitment unchanged after a change")
		}
	}
	if Commitment(2, []string{"a", "b"}, map[string]string{"a": "d1", "b": "d2"}, map[string]string{"a": "i1", "b": "i2"}) == c0 {
		t.Fatal("commitment ignores the seed")
	}
}

// A tuning or development path can never use a holdout case: asking for one is refused, not
// filtered, and the default development set excludes the holdout.
func TestTuningRefusesHoldout(t *testing.T) {
	cs := mustGenerate(t)
	h := SelectHoldout(cs, HoldoutSeed)
	hm := map[string]bool{}
	for _, id := range h {
		hm[id] = true
	}
	dev, err := Tuning(cs, hm, nil)
	if err != nil || len(dev) != len(cs)-len(h) {
		t.Fatalf("dev %d err %v", len(dev), err)
	}
	for _, c := range dev {
		if hm[c.ID] {
			t.Fatalf("holdout case %s in the development set", c.ID)
		}
	}
	_, err = Tuning(cs, hm, []string{dev[0].ID, h[0]})
	var e *ErrHoldoutInTuning
	if !errors.As(err, &e) || len(e.IDs) != 1 || e.IDs[0] != h[0] {
		t.Fatalf("holdout id accepted: %v", err)
	}
	if got, err := Tuning(cs, hm, []string{dev[0].ID}); err != nil || len(got) != 1 {
		t.Fatalf("single dev case: %v %v", got, err)
	}
	if _, err := Tuning(cs, hm, []string{"no/such-case"}); err == nil {
		t.Fatal("unknown id accepted")
	}
}

// The committed manifest records every development case's expected outcome and the holdout
// commitment exactly as regenerated from the catalogue and its inputs; it does not list holdout ids.
func TestManifestMatchesCommitted(t *testing.T) {
	cat, err := LoadCatalogue(repoRoot, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(repoRoot, filepath.FromSlash(ManifestPath)))
	if err != nil {
		t.Fatal(err)
	}
	if err := VerifyManifest(cat, b); err != nil {
		t.Fatal(err)
	}
	for _, id := range cat.HoldoutIDs {
		if strings.Contains(string(b), "\""+id+"\"") {
			t.Fatalf("manifest discloses holdout case %s", id)
		}
	}
	m := BuildManifest(cat)
	if m.Holdout.Size < 18 || len(m.Development)+m.Holdout.Size != m.Total {
		t.Fatalf("manifest sizes %d + %d != %d", len(m.Development), m.Holdout.Size, m.Total)
	}
}
