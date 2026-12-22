package benchlab

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
)

// BenchmarkVersion names the catalogue, families, expectations and holdout procedure. Any change
// to them is a new version (failed cases are never dropped from a denominator within a version).
const BenchmarkVersion = "rolloutbench-lab-v1"

// ManifestPath is the committed manifest, relative to the repository root.
const ManifestPath = "benchmarks/lab/manifest.json"

// ManifestCase is a development case as recorded before any run.
type ManifestCase struct {
	ID               string   `json:"id"`
	Family           string   `json:"family"`
	Change           string   `json:"change"`
	Base             string   `json:"base"`
	Backend          string   `json:"backend"`
	Why              string   `json:"why"`
	PR               []string `json:"prAuthorOrder,omitempty"`
	Expected         Expected `json:"expected"`
	DefinitionDigest string   `json:"definitionDigest"`
	InputDigest      string   `json:"inputDigest"`
}

// Manifest is benchmarks/lab/manifest.json: the expected outcomes of every development case and a
// commitment to the holdout (its ids are not listed).
type Manifest struct {
	Benchmark string        `json:"benchmark"`
	Counts    map[Label]int `json:"counts"`
	Total     int           `json:"total"`
	Holdout   struct {
		Seed       int64         `json:"seed"`
		Procedure  string        `json:"procedure"`
		Size       int           `json:"size"`
		ByLabel    map[Label]int `json:"byLabel"`
		Commitment string        `json:"commitment"`
	} `json:"holdout"`
	Development []ManifestCase `json:"development"`
}

// Catalogue is the generated catalogue with digests and holdout membership.
type Catalogue struct {
	Cases      []Case
	Holdout    map[string]bool
	HoldoutIDs []string
	Definition map[string]string
	Input      map[string]string
}

// LoadCatalogue generates the catalogue, materialises every case into a scratch directory to
// compute its input digest, and selects the holdout.
func LoadCatalogue(repoRoot, scratch string) (*Catalogue, error) {
	cs, err := Generate()
	if err != nil {
		return nil, err
	}
	cat := &Catalogue{Cases: cs, Holdout: map[string]bool{}, Definition: map[string]string{}, Input: map[string]string{}}
	for i, c := range cs {
		dir := filepath.Join(scratch, fmt.Sprintf("c%03d", i))
		d, err := Materialize(c, repoRoot, dir)
		if err != nil {
			return nil, err
		}
		_ = os.RemoveAll(dir)
		cat.Input[c.ID] = d
		cat.Definition[c.ID] = DefinitionDigest(c)
	}
	cat.HoldoutIDs = SelectHoldout(cs, HoldoutSeed)
	for _, id := range cat.HoldoutIDs {
		cat.Holdout[id] = true
	}
	return cat, nil
}

// BuildManifest renders the manifest of a catalogue.
func BuildManifest(cat *Catalogue) Manifest {
	m := Manifest{Benchmark: BenchmarkVersion, Counts: Counts(cat.Cases), Total: len(cat.Cases)}
	m.Holdout.Seed = HoldoutSeed
	m.Holdout.Procedure = HoldoutProcedure
	m.Holdout.Size = len(cat.HoldoutIDs)
	m.Holdout.ByLabel = map[Label]int{}
	m.Holdout.Commitment = Commitment(HoldoutSeed, cat.HoldoutIDs, cat.Definition, cat.Input)
	for _, c := range cat.Cases {
		if cat.Holdout[c.ID] {
			m.Holdout.ByLabel[c.Expected.Label]++
			continue
		}
		m.Development = append(m.Development, ManifestCase{ID: c.ID, Family: c.Family, Change: c.Change, Base: c.Base.ID,
			Backend: c.Base.Backend(), Why: c.Why, PR: c.Variant.PR, Expected: c.Expected,
			DefinitionDigest: cat.Definition[c.ID], InputDigest: cat.Input[c.ID]})
	}
	sort.Slice(m.Development, func(i, j int) bool { return m.Development[i].ID < m.Development[j].ID })
	return m
}

// MarshalManifest is the canonical file form (indented JSON, trailing newline).
func MarshalManifest(m Manifest) ([]byte, error) {
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

// VerifyManifest checks that the committed manifest equals the regenerated one, so expected
// outcomes and the holdout commitment cannot drift silently from the catalogue and its inputs.
func VerifyManifest(cat *Catalogue, committed []byte) error {
	want, err := MarshalManifest(BuildManifest(cat))
	if err != nil {
		return err
	}
	if string(want) != string(committed) {
		return fmt.Errorf("%s does not match the catalogue (a changed case, expectation or input is a new benchmark version; regenerate with -write-manifest and review the diff)", ManifestPath)
	}
	return nil
}
