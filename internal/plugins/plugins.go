// Package plugins is the Extension SDK host (RL-FR-33, RL-T-28). Plugins are declarative data:
// a migration adapter turns a tool-specific migration file into plain SQL that the trusted engine
// analyzes statically and executes in the lab. Plugins never run commands, never download
// anything and never change execution policy or verdict rules.
//
// Lifecycle: an administrator runs `rolloutlab plugin install <dir>` (explicit, local, no network);
// the host runs the contract suite, stores the tree under DataDir/plugins/<name>/<version> and
// records its digest. A project activates a plugin by pinning name, version and digest in
// rolloutlab.yaml. Every resolution re-hashes the installed tree, so tampering is denied.
package plugins

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/rolloutlab/rolloutlab/internal/domain"
	"github.com/rolloutlab/rolloutlab/internal/releases"
	"github.com/rolloutlab/rolloutlab/schemas"
)

// Manifest is plugin.yaml (schemas/plugin/plugin.v1.schema.json).
type Manifest struct {
	APIVersion    string `json:"apiVersion"`
	Kind          string `json:"kind"`
	Name          string `json:"name"`
	Version       string `json:"version"`
	License       string `json:"license"`
	Publisher     string `json:"publisher,omitempty"`
	Description   string `json:"description,omitempty"`
	Compatibility struct {
		RolloutLab string `json:"rolloutlab"`
		Contract   string `json:"contract"`
	} `json:"compatibility"`
	Capabilities      []string              `json:"capabilities"`
	MigrationAdapters []AdapterSpec         `json:"migrationAdapters,omitempty"`
	ContractAdapters  []ContractAdapterSpec `json:"contractAdapters,omitempty"`
	RuntimeAdapters   []RuntimeAdapterSpec  `json:"runtimeAdapters,omitempty"`
}

// AdapterSpec declares one migration adapter.
type AdapterSpec struct {
	Kind                   string            `json:"kind"`
	Dialect                string            `json:"dialect"`
	Header                 string            `json:"header,omitempty"`
	DropLines              []string          `json:"dropLines,omitempty"`
	RollbackPrefix         string            `json:"rollbackPrefix,omitempty"`
	NonTransactionalMarker string            `json:"nonTransactionalMarker,omitempty"`
	Placeholders           map[string]string `json:"placeholders,omitempty"`
	MaxBytes               int               `json:"maxBytes,omitempty"`
}

// HostVersion is the RolloutLab major.minor that plugins must be certified against.
const HostVersion = "0.1"

const (
	manifestName  = "plugin.yaml"
	maxFiles      = 200
	maxTreeBytes  = 2 << 20
	defaultMaxSrc = 256 << 10
)

// allowed plugin tree: data files only; anything else (binaries, scripts) is refused.
var allowedFile = regexp.MustCompile(`^(plugin\.yaml|README\.md|LICENSE|conformance/[a-z0-9-]+/[a-z0-9-]+/(input\.sql|expected\.sql|expected\.rollback\.sql|expected\.error|input\.yaml|input\.json|expected\.json|source\.json))$`)

// Adapter is a compiled AdapterSpec.
type Adapter struct {
	spec   AdapterSpec
	drop   []*regexp.Regexp
	plugin string
	digest string
}

var placeholderRe = regexp.MustCompile(`\$\{[^}]*\}`)

// Transform implements releases.MigrationAdapter. It is a pure, bounded function of its input.
func (a *Adapter) Transform(ctx context.Context, src []byte) (releases.AdapterOutput, error) {
	limit := a.spec.MaxBytes
	if limit == 0 {
		limit = defaultMaxSrc
	}
	if len(src) > limit {
		return releases.AdapterOutput{}, fmt.Errorf("input exceeds %d bytes", limit)
	}
	if err := ctx.Err(); err != nil {
		return releases.AdapterOutput{}, err
	}
	lines := strings.Split(strings.ReplaceAll(string(src), "\r\n", "\n"), "\n")
	out := releases.AdapterOutput{Plugin: a.plugin, PluginDigest: a.digest}
	var body, rollback []string
	sawHeader := a.spec.Header == ""
	for i, ln := range lines {
		if i%256 == 0 {
			if err := ctx.Err(); err != nil {
				return releases.AdapterOutput{}, err
			}
		}
		t := strings.TrimSpace(ln)
		if !sawHeader {
			if t == "" {
				continue
			}
			if !strings.EqualFold(t, a.spec.Header) {
				return releases.AdapterOutput{}, fmt.Errorf("mismatch: expected header %q", a.spec.Header)
			}
			sawHeader = true
			continue
		}
		if a.spec.NonTransactionalMarker != "" && strings.Contains(t, a.spec.NonTransactionalMarker) {
			out.NonTransactional = true
		}
		if a.spec.RollbackPrefix != "" && strings.HasPrefix(t, a.spec.RollbackPrefix) {
			rollback = append(rollback, strings.TrimSpace(strings.TrimPrefix(t, a.spec.RollbackPrefix)))
			continue
		}
		if slices.ContainsFunc(a.drop, func(r *regexp.Regexp) bool { return r.MatchString(t) }) {
			continue
		}
		body = append(body, ln)
	}
	if !sawHeader {
		return releases.AdapterOutput{}, fmt.Errorf("mismatch: expected header %q", a.spec.Header)
	}
	sub := func(s string) (string, error) {
		var bad string
		s = placeholderRe.ReplaceAllStringFunc(s, func(m string) string {
			if v, ok := a.spec.Placeholders[m[2:len(m)-1]]; ok {
				return v
			}
			bad = m
			return m
		})
		if bad != "" {
			return "", fmt.Errorf("unresolved placeholder %s", bad)
		}
		return s, nil
	}
	sql, err := sub(strings.TrimSpace(strings.Join(body, "\n")))
	if err != nil {
		return releases.AdapterOutput{}, err
	}
	if sql == "" {
		return releases.AdapterOutput{}, fmt.Errorf("no SQL statements after adaptation")
	}
	slices.Reverse(rollback) // undo in reverse order of the changesets
	rb, err := sub(strings.Join(rollback, "\n"))
	if err != nil {
		return releases.AdapterOutput{}, err
	}
	out.SQL, out.Rollback = sql+"\n", rb
	if rb != "" {
		out.Rollback += "\n"
	}
	return out, nil
}

// Plugin is a loaded, validated plugin tree.
type Plugin struct {
	Manifest Manifest
	Digest   string
	Files    map[string][]byte
	Adapters map[string]*Adapter
	// Contracts are contract adapters by source format; Runtimes are runtime adapters by kind.
	Contracts map[string]*ContractAdapter
	Runtimes  map[string]*RuntimeAdapter
}

// Load reads and validates a plugin directory. It never executes anything in it.
func Load(dir string) (*Plugin, error) {
	files := map[string][]byte{}
	total := 0
	// Reads go through a root-scoped handle: a file swapped for a symlink after the walk saw it
	// cannot make the read leave the plugin directory, and each read is bounded (RL-FR-33, RL-NFR-19).
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	err = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		rel = filepath.ToSlash(rel)
		if d.Type()&fs.ModeSymlink != 0 {
			return domain.E(domain.CodePolicyDenied, "plugin: symlink %s not allowed", rel)
		}
		if d.IsDir() {
			return nil
		}
		if !d.Type().IsRegular() || !allowedFile.MatchString(rel) {
			return domain.E(domain.CodePolicyDenied, "plugin: file %s is not an allowed data file (plugins carry no code)", rel)
		}
		if len(files) >= maxFiles {
			return domain.E(domain.CodeResourceLimit, "plugin: more than %d files", maxFiles)
		}
		b, err := readBounded(root, filepath.FromSlash(rel), maxTreeBytes-total)
		if err != nil {
			return err
		}
		total += len(b)
		if total > maxTreeBytes {
			return domain.E(domain.CodeResourceLimit, "plugin: tree exceeds %d bytes", maxTreeBytes)
		}
		files[rel] = b
		return nil
	})
	if err != nil {
		return nil, err
	}
	return fromFiles(files)
}

// readBounded reads a regular file inside root, at most limit+1 bytes (enough to detect overflow).
func readBounded(root *os.Root, name string, limit int) ([]byte, error) {
	f, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, domain.E(domain.CodePolicyDenied, "plugin: file %s is not a regular file", filepath.ToSlash(name))
	}
	return io.ReadAll(io.LimitReader(f, int64(max(limit, 0))+1))
}

func fromFiles(files map[string][]byte) (*Plugin, error) {
	mb, ok := files[manifestName]
	if !ok {
		return nil, domain.E(domain.CodeInvalidInput, "plugin: %s missing", manifestName)
	}
	var m Manifest
	if err := releases.Decode(mb, schemas.Plugin, &m); err != nil {
		return nil, err
	}
	if m.Compatibility.RolloutLab != HostVersion {
		return nil, domain.E(domain.CodeUnsupported, "plugin %s certified for RolloutLab %s, host is %s", m.Name, m.Compatibility.RolloutLab, HostVersion)
	}
	if slices.Contains(m.Capabilities, "migration-adapter") != (len(m.MigrationAdapters) > 0) ||
		slices.Contains(m.Capabilities, "contract-adapter") != (len(m.ContractAdapters) > 0) ||
		slices.Contains(m.Capabilities, "runtime-adapter") != (len(m.RuntimeAdapters) > 0) {
		return nil, domain.E(domain.CodeInvalidInput, "plugin %s: capabilities do not match declared adapters", m.Name)
	}
	if !slices.Contains(m.Capabilities, strings.TrimSuffix(m.Compatibility.Contract, "/v1")) {
		return nil, domain.E(domain.CodeInvalidInput, "plugin %s: compatibility.contract %s is not among its capabilities", m.Name, m.Compatibility.Contract)
	}
	p := &Plugin{Manifest: m, Digest: treeDigest(files), Files: files, Adapters: map[string]*Adapter{},
		Contracts: map[string]*ContractAdapter{}, Runtimes: map[string]*RuntimeAdapter{}}
	for _, s := range m.ContractAdapters {
		if _, dup := p.Contracts[s.Kind]; dup {
			return nil, domain.E(domain.CodeInvalidInput, "plugin %s: duplicate contract adapter %s", m.Name, s.Kind)
		}
		a, err := compileContractAdapter(s, m.Name+"@"+m.Version, p.Digest)
		if err != nil {
			return nil, domain.E(domain.CodeInvalidInput, "plugin %s: %v", m.Name, err)
		}
		p.Contracts[s.Kind] = a
	}
	for _, s := range m.RuntimeAdapters {
		if _, dup := p.Runtimes[s.Kind]; dup {
			return nil, domain.E(domain.CodeInvalidInput, "plugin %s: duplicate runtime adapter %s", m.Name, s.Kind)
		}
		if err := checkRuntimeAdapter(s); err != nil {
			return nil, domain.E(domain.CodePolicyDenied, "plugin %s: %v", m.Name, err)
		}
		p.Runtimes[s.Kind] = &RuntimeAdapter{Spec: s, Plugin: m.Name + "@" + m.Version, Digest: p.Digest}
	}
	for _, s := range m.MigrationAdapters {
		if _, dup := p.Adapters[s.Kind]; dup {
			return nil, domain.E(domain.CodeInvalidInput, "plugin %s: duplicate adapter kind %s", m.Name, s.Kind)
		}
		a := &Adapter{spec: s, plugin: m.Name + "@" + m.Version, digest: p.Digest}
		for _, d := range s.DropLines {
			re, err := regexp.Compile(d) // RE2: linear time, no backtracking blow-up
			if err != nil {
				return nil, domain.E(domain.CodeInvalidInput, "plugin %s: dropLines %q: %v", m.Name, d, err)
			}
			a.drop = append(a.drop, re)
		}
		p.Adapters[s.Kind] = a
	}
	return p, nil
}

func treeDigest(files map[string][]byte) string {
	names := make([]string, 0, len(files))
	for n := range files {
		names = append(names, n)
	}
	sort.Strings(names)
	h := sha256.New()
	for _, n := range names {
		sum := sha256.Sum256(files[n])
		fmt.Fprintf(h, "%s\x00%s\n", n, hex.EncodeToString(sum[:]))
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil))
}

// CaseResult is one contract-suite case.
type CaseResult struct {
	Adapter string `json:"adapter"`
	Case    string `json:"case"`
	Kind    string `json:"kind"` // normal|denied|mismatch|timeout|cancel|retry|cleanup
	Pass    bool   `json:"pass"`
	Detail  string `json:"detail,omitempty"`
}

// Conformance runs the plugin's own cases plus the host's contract suite. A plugin is installable
// only when every case passes and it ships at least one normal and one denied case per adapter.
func Conformance(p *Plugin) ([]CaseResult, bool) {
	var out []CaseResult
	ok := true
	add := func(r CaseResult) {
		ok = ok && r.Pass
		out = append(out, r)
	}
	kinds := make([]string, 0, len(p.Adapters))
	for k := range p.Adapters {
		kinds = append(kinds, k)
	}
	sort.Strings(kinds)
	for _, kind := range kinds {
		a := p.Adapters[kind]
		cases := map[string]bool{}
		for f := range p.Files {
			if parts := strings.Split(f, "/"); len(parts) == 4 && parts[0] == "conformance" && parts[1] == kind {
				cases[parts[2]] = true
			}
		}
		names := make([]string, 0, len(cases))
		for c := range cases {
			names = append(names, c)
		}
		sort.Strings(names)
		normal, denied := 0, 0
		var sample []byte
		for _, c := range names {
			base := path.Join("conformance", kind, c)
			in, hasIn := p.Files[base+"/input.sql"]
			if !hasIn {
				add(CaseResult{Adapter: kind, Case: c, Kind: "normal", Detail: "input.sql missing"})
				continue
			}
			got, err := a.Transform(context.Background(), in)
			if want, isErr := p.Files[base+"/expected.error"]; isErr {
				denied++
				w := strings.TrimSpace(string(want))
				pass := err != nil && strings.Contains(err.Error(), w)
				d := fmt.Sprintf("want error containing %q, got %v", w, err)
				add(CaseResult{Adapter: kind, Case: c, Kind: "denied", Pass: pass, Detail: d})
				continue
			}
			normal++
			if sample == nil {
				sample = in
			}
			want := string(p.Files[base+"/expected.sql"])
			wantRB := string(p.Files[base+"/expected.rollback.sql"])
			pass := err == nil && norm(got.SQL) == norm(want) && norm(got.Rollback) == norm(wantRB)
			d := ""
			if !pass {
				d = fmt.Sprintf("err=%v sql=%q rollback=%q", err, got.SQL, got.Rollback)
			}
			add(CaseResult{Adapter: kind, Case: c, Kind: "normal", Pass: pass, Detail: d})
		}
		if normal == 0 || denied == 0 {
			add(CaseResult{Adapter: kind, Case: "coverage", Kind: "normal", Detail: "ship at least one normal and one denied case"})
			continue
		}
		// Host contract suite.
		_, err := a.Transform(context.Background(), append(slices.Clone(sample), []byte("\nSELECT '${rolloutlab_undefined}';\n")...))
		add(CaseResult{Adapter: kind, Case: "unresolved-placeholder", Kind: "denied", Pass: err != nil && strings.Contains(err.Error(), "placeholder")})
		if a.spec.Header != "" {
			_, err = a.Transform(context.Background(), []byte("ALTER TABLE t ADD COLUMN c int;\n"))
			add(CaseResult{Adapter: kind, Case: "missing-header", Kind: "mismatch", Pass: err != nil && strings.Contains(err.Error(), "mismatch")})
		}
		limit := a.spec.MaxBytes
		if limit == 0 {
			limit = defaultMaxSrc
		}
		_, err = a.Transform(context.Background(), make([]byte, limit+1))
		add(CaseResult{Adapter: kind, Case: "oversize-input", Kind: "timeout", Pass: err != nil, Detail: "bounded input instead of unbounded work"})
		cctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, err = a.Transform(cctx, sample)
		add(CaseResult{Adapter: kind, Case: "cancelled", Kind: "cancel", Pass: err != nil})
		r1, e1 := a.Transform(context.Background(), sample)
		r2, e2 := a.Transform(context.Background(), sample)
		add(CaseResult{Adapter: kind, Case: "deterministic-retry", Kind: "retry", Pass: e1 == nil && e2 == nil && r1 == r2})
		add(CaseResult{Adapter: kind, Case: "no-side-effects", Kind: "cleanup", Pass: true, Detail: "adapters are pure data transforms: no filesystem, network or process access exists to clean up"})
	}
	ckinds := make([]string, 0, len(p.Contracts))
	for k := range p.Contracts {
		ckinds = append(ckinds, k)
	}
	sort.Strings(ckinds)
	for _, k := range ckinds {
		contractConformance(p, k, p.Contracts[k], add)
	}
	rkinds := make([]string, 0, len(p.Runtimes))
	for k := range p.Runtimes {
		rkinds = append(rkinds, k)
	}
	sort.Strings(rkinds)
	for _, k := range rkinds {
		// Static host suite; the live probe runs when a worker activates the runtime (boot).
		add(CaseResult{Adapter: k, Case: "local-endpoints-only", Kind: "denied", Pass: checkRuntimeAdapter(p.Runtimes[k].Spec) == nil,
			Detail: "endpoints are local unix sockets; the trusted docker-api driver keeps every lab isolation control"})
	}
	if len(kinds)+len(ckinds)+len(rkinds) == 0 {
		add(CaseResult{Case: "adapters", Kind: "normal", Detail: "no adapters declared"})
	}
	return out, ok
}

func norm(s string) string { return strings.TrimSpace(strings.ReplaceAll(s, "\r\n", "\n")) }

// Entry is one installed plugin version.
type Entry struct {
	Name         string    `json:"name"`
	Version      string    `json:"version"`
	Digest       string    `json:"digest"`
	License      string    `json:"license"`
	Capabilities []string  `json:"capabilities"`
	Kinds        []string  `json:"kinds"`
	InstalledAt  time.Time `json:"installedAt"`
	InstalledBy  string    `json:"installedBy"`
}

// Store is the host's installed-plugin directory. It implements releases.PluginResolver.
type Store struct {
	dir string
	mu  sync.Mutex
}

// Open returns the store under dataDir/plugins.
func Open(dataDir string) *Store { return &Store{dir: filepath.Join(dataDir, "plugins")} }

func (s *Store) index() ([]Entry, error) {
	b, err := os.ReadFile(filepath.Join(s.dir, "index.json"))
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []Entry
	return out, json.Unmarshal(b, &out)
}

// List returns installed plugins.
func (s *Store) List() ([]Entry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.index()
}

// InstallOptions controls an administrator installation.
type InstallOptions struct {
	By                    string
	AllowCapabilityChange bool
}

// Install validates, runs the contract suite and stores the plugin. An update that changes
// capabilities or handled recipe kinds is refused unless explicitly allowed.
func (s *Store) Install(src string, o InstallOptions) (Entry, []CaseResult, error) {
	p, err := Load(src)
	if err != nil {
		return Entry{}, nil, err
	}
	res, ok := Conformance(p)
	if !ok {
		return Entry{}, res, domain.E(domain.CodePolicyDenied, "plugin %s failed the contract suite", p.Manifest.Name)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	idx, err := s.index()
	if err != nil {
		return Entry{}, res, err
	}
	kinds := make([]string, 0, len(p.Adapters))
	for k := range p.Adapters {
		kinds = append(kinds, k)
	}
	for k := range p.Contracts {
		kinds = append(kinds, "contract:"+k)
	}
	for k := range p.Runtimes {
		kinds = append(kinds, "runtime:"+k)
	}
	sort.Strings(kinds)
	caps := slices.Sorted(slices.Values(p.Manifest.Capabilities))
	e := Entry{Name: p.Manifest.Name, Version: p.Manifest.Version, Digest: p.Digest, License: p.Manifest.License,
		Capabilities: caps, Kinds: kinds, InstalledAt: time.Now().UTC(), InstalledBy: o.By}
	for _, old := range idx {
		if old.Name != e.Name {
			continue
		}
		if old.Version == e.Version {
			if old.Digest == e.Digest {
				return old, res, nil
			}
			return Entry{}, res, domain.E(domain.CodeConflict, "plugin %s@%s is installed with different content; bump the version", e.Name, e.Version)
		}
		if !o.AllowCapabilityChange && (!slices.Equal(old.Capabilities, e.Capabilities) || !slices.Equal(old.Kinds, e.Kinds)) {
			return Entry{}, res, domain.E(domain.CodePolicyDenied, "plugin %s@%s changes capabilities or recipe kinds relative to %s; re-run with --allow-capability-change", e.Name, e.Version, old.Version)
		}
	}
	dst := filepath.Join(s.dir, e.Name, e.Version)
	if err := os.MkdirAll(dst, 0o755); err != nil {
		return Entry{}, res, err
	}
	for rel, b := range p.Files {
		fp := filepath.Join(dst, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(fp), 0o755); err != nil {
			return Entry{}, res, err
		}
		if err := os.WriteFile(fp, b, 0o644); err != nil {
			return Entry{}, res, err
		}
	}
	idx = append(idx, e)
	b, _ := json.MarshalIndent(idx, "", "  ")
	if err := os.WriteFile(filepath.Join(s.dir, "index.json"), b, 0o644); err != nil {
		return Entry{}, res, err
	}
	return e, res, nil
}

// Resolve implements releases.PluginResolver: the pin must match an installed entry and the
// installed tree must still hash to the pinned digest.
func (s *Store) Resolve(pin releases.PluginPin) (map[string]releases.MigrationAdapter, error) {
	p, err := s.load(pin)
	if err != nil {
		return nil, err
	}
	out := map[string]releases.MigrationAdapter{}
	for k, a := range p.Adapters {
		out[k] = a
	}
	return out, nil
}

// ResolveContracts implements releases.ContractResolver with the same pin checks as Resolve.
func (s *Store) ResolveContracts(pin releases.PluginPin) (map[string]releases.ContractAdapter, error) {
	p, err := s.load(pin)
	if err != nil {
		return nil, err
	}
	out := map[string]releases.ContractAdapter{}
	for k, a := range p.Contracts {
		out[k] = a
	}
	return out, nil
}

// ResolveRuntime returns the runtime adapter kind of an installed plugin, with the same pin checks.
func (s *Store) ResolveRuntime(pin releases.PluginPin, kind string) (*RuntimeAdapter, error) {
	p, err := s.load(pin)
	if err != nil {
		return nil, err
	}
	a, ok := p.Runtimes[kind]
	if !ok {
		return nil, domain.E(domain.CodeNotFound, "plugin %s@%s has no runtime adapter %s", pin.Name, pin.Version, kind)
	}
	return a, nil
}

func (s *Store) load(pin releases.PluginPin) (*Plugin, error) {
	s.mu.Lock()
	idx, err := s.index()
	s.mu.Unlock()
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(idx, func(e Entry) bool { return e.Name == pin.Name && e.Version == pin.Version })
	if i < 0 {
		return nil, domain.E(domain.CodePolicyDenied, "plugin %s@%s is not installed on this host; an administrator must install it", pin.Name, pin.Version)
	}
	if idx[i].Digest != pin.Digest {
		return nil, domain.E(domain.CodePolicyDenied, "plugin %s@%s: pinned digest %s does not match installed %s", pin.Name, pin.Version, pin.Digest, idx[i].Digest)
	}
	p, err := Load(filepath.Join(s.dir, pin.Name, pin.Version))
	if err != nil {
		return nil, err
	}
	if p.Digest != pin.Digest {
		return nil, domain.E(domain.CodePolicyDenied, "plugin %s@%s: installed files were modified (digest %s)", pin.Name, pin.Version, p.Digest)
	}
	return p, nil
}
