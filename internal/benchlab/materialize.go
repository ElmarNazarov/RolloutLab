package benchlab

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"go.yaml.in/yaml/v3"
)

// Images the bases add or swap in (pinned tags; the harness pins their local digests at run time).
const (
	ImagePG16      = "postgres:16.10-bookworm"
	ImagePG17      = "postgres:17.6-bookworm"
	ImageRedis     = "redis:7.4-alpine"
	ImageMemcached = "memcached:1.6-alpine"
)

// Workload speed-up applied to every case, as in the repository's lab tests (fewer actions per step,
// higher rate cap); part of the benchmark definition, identical for every case and every arm.
var workloadSpeedUp = [][2]string{{"perStep: 12", "perStep: 6"}, {"maxRps: 50", "maxRps: 200"}}

// Materialize writes the case's project into dst (which must be empty or absent) and returns the
// input digest: SHA-256 over the sorted relative paths and contents of the materialised tree
// (line endings normalised to LF). Nothing in the tree is executed by the harness.
func Materialize(c Case, repoRoot, dst string) (string, error) {
	base, err := readBase(filepath.Join(repoRoot, filepath.FromSlash(c.Base.Source)))
	if err != nil {
		return "", fmt.Errorf("case %s: read base %s: %w", c.ID, c.Base.Source, err)
	}
	files := make(map[string][]byte, len(base))
	for p, b := range base {
		files[p] = b
	}
	if err := applyBase(c.Base, files); err != nil {
		return "", fmt.Errorf("case %s: %w", c.ID, err)
	}
	for p, s := range c.Variant.Files {
		files[p] = []byte(s)
	}
	if err := patchProject(c, files); err != nil {
		return "", fmt.Errorf("case %s: rolloutlab.yaml: %w", c.ID, err)
	}
	if err := patchRelease(c, files); err != nil {
		return "", fmt.Errorf("case %s: release.yaml: %w", c.ID, err)
	}
	for p, b := range files {
		if strings.HasPrefix(p, "workloads/") && strings.HasSuffix(p, ".yaml") {
			s := string(b)
			for _, r := range workloadSpeedUp {
				s = strings.ReplaceAll(s, r[0], r[1])
			}
			files[p] = []byte(s)
		}
	}
	for p, b := range files {
		out := filepath.Join(dst, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
			return "", err
		}
		if err := os.WriteFile(out, b, 0o644); err != nil {
			return "", err
		}
	}
	return TreeDigest(files), nil
}

var (
	baseMu    sync.Mutex
	baseCache = map[string]map[string][]byte{}
)

// readBase reads a base project tree once per process (the catalogue materialises each base many
// times; the copies must not differ within a run).
func readBase(src string) (map[string][]byte, error) {
	abs, err := filepath.Abs(src)
	if err != nil {
		return nil, err
	}
	baseMu.Lock()
	defer baseMu.Unlock()
	if m, ok := baseCache[abs]; ok {
		return m, nil
	}
	files := map[string][]byte{}
	err = filepath.WalkDir(abs, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(abs, p)
		if err != nil {
			return err
		}
		b, err := os.ReadFile(p)
		files[filepath.ToSlash(rel)] = b
		return err
	})
	if err != nil {
		return nil, err
	}
	baseCache[abs] = files
	return files, nil
}

// TreeDigest is the input digest of a file set.
func TreeDigest(files map[string][]byte) string {
	names := make([]string, 0, len(files))
	for p := range files {
		names = append(names, p)
	}
	sort.Strings(names)
	h := sha256.New()
	for _, p := range names {
		sum := sha256.Sum256([]byte(strings.ReplaceAll(string(files[p]), "\r\n", "\n")))
		fmt.Fprintf(h, "%s %s\n", p, hex.EncodeToString(sum[:]))
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil))
}

func replaceOnce(files map[string][]byte, p, old, new string) error {
	s, ok := files[p]
	if !ok {
		return fmt.Errorf("%s missing", p)
	}
	if !strings.Contains(string(s), old) {
		return fmt.Errorf("%s lacks %q", p, old)
	}
	files[p] = []byte(strings.ReplaceAll(string(s), old, new))
	return nil
}

// applyBase applies the base's own changes to the copied project: PostgreSQL 16 instead of 17,
// or a Redis/Memcached cache in both topologies.
func applyBase(b Base, files map[string][]byte) error {
	composes := []string{"deploy/compose.v1.yaml", "deploy/compose.v2.yaml"}
	if b.PG16 {
		if err := replaceOnce(files, "rolloutlab.yaml", "{ref: postgres-17, image: \""+ImagePG17+"\"}", "{ref: postgres-16, image: \""+ImagePG16+"\"}"); err != nil {
			return err
		}
		if err := replaceOnce(files, "rolloutlab.yaml", "version: \"17\"", "version: \"16\""); err != nil {
			return err
		}
		for _, f := range composes {
			if err := replaceOnce(files, f, "image: "+ImagePG17, "image: "+ImagePG16); err != nil {
				return err
			}
		}
	}
	if b.Cache != "" {
		img, ref := ImageRedis, "redis-7"
		if b.Cache == "memcached" {
			img, ref = ImageMemcached, "memcached-1"
		}
		svc := "  cache:\n    image: " + img + "\n    labels:\n      rolloutlab.io/role: cache\n      rolloutlab.io/owner: platform\n"
		for _, f := range composes {
			s := string(files[f])
			if s == "" {
				return fmt.Errorf("%s missing", f)
			}
			if !strings.HasSuffix(s, "\n") {
				s += "\n"
			}
			files[f] = []byte(s + svc)
		}
		if err := replaceOnce(files, "rolloutlab.yaml", "images:\n", "images:\n  - {ref: "+ref+", image: \""+img+"\"}\n"); err != nil {
			return err
		}
	}
	return nil
}

func yamlMap(files map[string][]byte, p string) (map[string]any, error) {
	b, ok := files[p]
	if !ok {
		return nil, fmt.Errorf("%s missing", p)
	}
	m := map[string]any{}
	if err := yaml.Unmarshal(b, &m); err != nil {
		return nil, err
	}
	return m, nil
}

func putYAML(files map[string][]byte, p, header string, m map[string]any) error {
	b, err := yaml.Marshal(m)
	if err != nil {
		return err
	}
	files[p] = append([]byte(header), b...)
	return nil
}

const generatedHeader = "# Generated by the RolloutBench lab harness (internal/benchlab) from the base project; do not edit.\n"

func patchProject(c Case, files map[string][]byte) error {
	if len(c.Variant.Recipes) == 0 {
		return nil
	}
	m, err := yamlMap(files, "rolloutlab.yaml")
	if err != nil {
		return err
	}
	recipes, _ := m["recipes"].([]any)
	for _, r := range c.Variant.Recipes {
		var v map[string]any
		if err := yaml.Unmarshal([]byte(r), &v); err != nil {
			return fmt.Errorf("recipe %q: %w", r, err)
		}
		recipes = append(recipes, v)
	}
	m["recipes"] = recipes
	return putYAML(files, "rolloutlab.yaml", generatedHeader, m)
}

func patchRelease(c Case, files map[string][]byte) error {
	v := c.Variant
	if v.PR == nil && v.Migrations == nil && len(v.Contracts) == 0 {
		return nil
	}
	m, err := yamlMap(files, "release.yaml")
	if err != nil {
		return err
	}
	if v.Migrations != nil {
		var ms []any
		for _, x := range v.Migrations {
			ms = append(ms, map[string]any{"id": x.ID, "phase": x.Phase, "approvedRecipeRef": x.Recipe})
		}
		m["migrations"] = ms
	}
	if v.PR != nil {
		m["candidates"] = []any{map[string]any{"id": "pr-author", "actions": v.PR}}
	}
	if len(v.Contracts) > 0 {
		cs, _ := m["contracts"].([]any)
		for _, id := range v.Contracts {
			cs = append(cs, id)
		}
		m["contracts"] = cs
	}
	return putYAML(files, "release.yaml", generatedHeader, m)
}
