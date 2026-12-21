package releases

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/rolloutlab/rolloutlab/internal/domain"
	"github.com/rolloutlab/rolloutlab/internal/policy"
	"github.com/rolloutlab/rolloutlab/schemas"
)

// Limits for reading untrusted project trees.
const (
	// MaxFileBytes limits a declared document (project, release, contract, recipe, ...) read by ReadFile.
	// Files under sourcePaths use SourceLimits instead (RL-FR-27).
	MaxFileBytes  = 4 << 20
	MaxTreeFiles  = 5000
	ProjectFileNm = "rolloutlab.yaml"
)

// Limits of the source tree reader. DefaultMaxSourceFileBytes is the hard cap for a file that is
// loaded, statically analysed and snapshotted; a larger file is digested by streaming and reported
// as an unknown. The ceilings bound what a server operator can configure.
const (
	DefaultMaxSourceFileBytes = 64 << 20
	DefaultMaxSourceTreeBytes = 256 << 20
	// DefaultMaxSourceReleaseBytes bounds the analysed source bytes of a whole release (every service,
	// old and new). It stays well below the signed bundle limits (internal/bundle) so a release within
	// it produces an importable bundle.
	DefaultMaxSourceReleaseBytes = 128 << 20
	MaxSourceFileCeiling         = 1 << 30
	MaxSourceTreeCeiling         = 4 << 30
	MaxSourceReleaseCeiling      = 4 << 30
)

// SourceLimits are the server-side byte limits for files and trees under sourcePaths. They come from
// the host configuration only, never from a project or an imported bundle.
type SourceLimits struct {
	// MaxFileBytes is the analysis hard cap per file: files up to and including it are analysed.
	MaxFileBytes int64
	// MaxTreeBytes bounds the sum of all file sizes of one tree; more is refused (RESOURCE_LIMIT).
	MaxTreeBytes int64
	// MaxReleaseBytes bounds the sum of the sizes of all distinct analysed (loaded) source files of one
	// loaded registry, so peak memory and the snapshot do not grow with services x versions x tree cap.
	// Oversized files are digested by streaming and do not count. More is refused (RESOURCE_LIMIT).
	MaxReleaseBytes int64
}

// DefaultSourceLimits returns the documented defaults (64 MiB per file, 256 MiB per tree).
func DefaultSourceLimits() SourceLimits {
	return SourceLimits{MaxFileBytes: DefaultMaxSourceFileBytes, MaxTreeBytes: DefaultMaxSourceTreeBytes,
		MaxReleaseBytes: DefaultMaxSourceReleaseBytes}
}

// Validate refuses non-positive limits, limits above the ceilings and a tree cap below the file cap.
func (l SourceLimits) Validate() error {
	switch {
	case l.MaxFileBytes <= 0 || l.MaxTreeBytes <= 0 || l.MaxReleaseBytes <= 0:
		return domain.E(domain.CodeInvalidInput, "source limits must be positive (file %d, tree %d, release %d)",
			l.MaxFileBytes, l.MaxTreeBytes, l.MaxReleaseBytes)
	case l.MaxFileBytes > MaxSourceFileCeiling:
		return domain.E(domain.CodeInvalidInput, "source file limit %d exceeds the ceiling %d", l.MaxFileBytes, int64(MaxSourceFileCeiling))
	case l.MaxTreeBytes > MaxSourceTreeCeiling:
		return domain.E(domain.CodeInvalidInput, "source tree limit %d exceeds the ceiling %d", l.MaxTreeBytes, int64(MaxSourceTreeCeiling))
	case l.MaxTreeBytes < l.MaxFileBytes:
		return domain.E(domain.CodeInvalidInput, "source tree limit %d is below the file limit %d", l.MaxTreeBytes, l.MaxFileBytes)
	case l.MaxReleaseBytes > MaxSourceReleaseCeiling:
		return domain.E(domain.CodeInvalidInput, "source release limit %d exceeds the ceiling %d", l.MaxReleaseBytes, int64(MaxSourceReleaseCeiling))
	case l.MaxReleaseBytes < l.MaxFileBytes:
		return domain.E(domain.CodeInvalidInput, "source release limit %d is below the file limit %d", l.MaxReleaseBytes, l.MaxFileBytes)
	}
	return nil
}

var (
	sourceLimitsMu sync.RWMutex
	sourceLimits   = DefaultSourceLimits()
)

// SetSourceLimits installs the host's source limits (boot). Invalid limits are refused and the active
// limits stay unchanged.
func SetSourceLimits(l SourceLimits) error {
	if err := l.Validate(); err != nil {
		return err
	}
	sourceLimitsMu.Lock()
	defer sourceLimitsMu.Unlock()
	sourceLimits = l
	return nil
}

// CurrentSourceLimits returns the active source limits.
func CurrentSourceLimits() SourceLimits {
	sourceLimitsMu.RLock()
	defer sourceLimitsMu.RUnlock()
	return sourceLimits
}

// File is a sandboxed, digested file read from a project directory.
type File struct {
	Path   string `json:"path"`
	Digest string `json:"digest"`
	Size   int64  `json:"size"`
	Data   []byte `json:"-"`
	// Oversized marks a tree entry whose bytes are not loaded, analyzed or snapshotted: a file
	// above SourceLimits.MaxFileBytes (digested by streaming, so changes still count as drift, RL-T-02) or an
	// entry that is not a regular file (see Excluded). Consumers must treat its content as unknown.
	Oversized bool `json:"oversized,omitempty"`
	// Excluded is set for a tree entry that is not a regular file (a symlink is never followed;
	// fifos, sockets and devices are never read). It says why the entry was not analysed; the
	// entry's Digest binds its type and, for a symlink, the link target, so the entry stays
	// covered by the tree digest (RL-T-02).
	Excluded string `json:"excluded,omitempty"`
}

// Registry is the loaded project: every referenced document validated and digested.
type Registry struct {
	Root          string                   `json:"-"`
	Project       ProjectFile              `json:"project"`
	ProjectDigest string                   `json:"projectDigest"`
	Files         map[string]File          `json:"files"`
	Images        map[string]ImageDecl     `json:"images"`
	Recipes       map[string]RecipeDecl    `json:"recipes"`
	Contracts     map[string]Contract      `json:"contracts"`
	ContractPath  map[string]string        `json:"contractPath"`
	Workloads     map[string]Workload      `json:"workloads"`
	WorkloadPath  map[string]string        `json:"workloadPath"`
	Invariants    map[string]Invariant     `json:"invariants"`
	InvariantPath map[string]string        `json:"invariantPath"`
	Policies      map[string]policy.Policy `json:"policies"`
	PolicyPath    map[string]string        `json:"policyPath"`
	Releases      map[string]ReleaseSpec   `json:"releases"`
	// Adapted holds the SQL view of recipes handled by pinned plugins (RL-FR-33), by recipe id.
	Adapted map[string]AdapterOutput `json:"adapted,omitempty"`
	// Imported records which plugin imported a contract's api/event from its source (RL-FR-33).
	Imported map[string]ImportedContract `json:"imported,omitempty"`

	// srcSizes and srcTotal account the analysed source bytes of this registry per distinct path, for
	// SourceLimits.MaxReleaseBytes.
	srcSizes map[string]int64
	srcTotal int64
}

// chargeSource accounts an analysed source file against the release-wide budget. Reading the same
// path again replaces its earlier charge, so repeated ReadTree calls over shared trees count once.
func (r *Registry) chargeSource(path string, size, budget int64) error {
	if r.srcSizes == nil {
		r.srcSizes = map[string]int64{}
	}
	total := r.srcTotal - r.srcSizes[path] + size
	if total > budget {
		return domain.E(domain.CodeResourceLimit, "analysed source files of the release exceed %d bytes (at %s)", budget, path)
	}
	r.srcSizes[path] = size
	r.srcTotal = total
	return nil
}

// SafeRel validates a repository-relative path (no absolute, no traversal, forward slashes).
func SafeRel(rel string) (string, error) {
	if rel == "" || strings.ContainsRune(rel, 0) || strings.Contains(rel, "\\") {
		return "", domain.E(domain.CodeInvalidInput, "invalid path %q", rel)
	}
	if path.IsAbs(rel) || filepath.IsAbs(rel) || (len(rel) > 1 && rel[1] == ':') {
		return "", domain.E(domain.CodeInvalidInput, "absolute path %q not allowed", rel)
	}
	c := path.Clean(rel)
	if c == ".." || strings.HasPrefix(c, "../") || strings.Contains(c, "/../") {
		return "", domain.E(domain.CodeInvalidInput, "path traversal %q not allowed", rel)
	}
	for _, seg := range strings.Split(rel, "/") {
		if seg == ".." {
			return "", domain.E(domain.CodeInvalidInput, "path traversal %q not allowed", rel)
		}
	}
	return c, nil
}

// resolve joins root and rel, rejecting any symlink component.
func (r *Registry) resolve(rel string) (string, error) {
	c, err := SafeRel(rel)
	if err != nil {
		return "", err
	}
	cur := r.Root
	for _, seg := range strings.Split(c, "/") {
		if seg == "." {
			continue
		}
		cur = filepath.Join(cur, seg)
		fi, err := os.Lstat(cur)
		if err != nil {
			return "", domain.Wrap(domain.CodeInvalidInput, err, "missing file %s", rel)
		}
		if fi.Mode()&fs.ModeSymlink != 0 {
			return "", domain.E(domain.CodeInvalidInput, "symlink %s not allowed", rel)
		}
	}
	return cur, nil
}

// ReadFile reads and digests a sandboxed file (cached).
func (r *Registry) ReadFile(rel string) (File, error) {
	c, err := SafeRel(rel)
	if err != nil {
		return File{}, err
	}
	if f, ok := r.Files[c]; ok {
		return f, nil
	}
	p, err := r.resolve(c)
	if err != nil {
		return File{}, err
	}
	fi, err := os.Stat(p)
	if err != nil {
		return File{}, err
	}
	if !fi.Mode().IsRegular() {
		return File{}, domain.E(domain.CodeInvalidInput, "%s is not a regular file", rel)
	}
	if fi.Size() > MaxFileBytes {
		return File{}, domain.E(domain.CodeResourceLimit, "%s exceeds %d bytes", rel, MaxFileBytes)
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return File{}, err
	}
	f := File{Path: c, Digest: domain.SHA256(b), Size: int64(len(b)), Data: b}
	r.Files[c] = f
	return f, nil
}

// ReadTree reads every regular file under rel (for static analysis), bounded, never following a
// symlink. Entries that are not regular files are returned as Excluded (unanalysed) entries.
func (r *Registry) ReadTree(rel string) ([]File, error) {
	c, err := SafeRel(rel)
	if err != nil {
		return nil, err
	}
	base, err := r.resolve(c)
	if err != nil {
		return nil, err
	}
	var out []File
	var total int64
	lim := CurrentSourceLimits()
	err = filepath.WalkDir(base, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name := d.Name()
		if d.IsDir() {
			if name == ".git" || name == "node_modules" || name == "__pycache__" || name == ".venv" {
				return filepath.SkipDir
			}
			return nil
		}
		if len(out) >= MaxTreeFiles {
			return domain.E(domain.CodeResourceLimit, "source tree %s exceeds %d files", rel, MaxTreeFiles)
		}
		if !d.Type().IsRegular() {
			// Never follow or read it, but never skip it silently either: record it as an
			// unanalysed entry whose digest binds its type (and link target), so turning a file
			// into a symlink or repointing a link is drift (RL-T-02).
			relp, _ := filepath.Rel(r.Root, p)
			relp = filepath.ToSlash(relp)
			f := File{Path: relp, Oversized: true}
			if d.Type()&fs.ModeSymlink != 0 {
				target, err := os.Readlink(p)
				if err != nil {
					return domain.Wrap(domain.CodeInvalidInput, err, "source tree %s: cannot read symlink %s", rel, relp)
				}
				f.Excluded = "symlink (not followed) to " + target
				f.Digest = domain.SHA256([]byte("rolloutlab-tree-entry\x00symlink\x00" + target))
			} else {
				f.Excluded = "not a regular file (" + d.Type().String() + "); not read"
				f.Digest = domain.SHA256([]byte("rolloutlab-tree-entry\x00special\x00" + d.Type().String()))
			}
			out = append(out, f)
			return nil
		}
		info, err := d.Info()
		if err != nil {
			// Never skip silently: an unreadable file would escape the source digest (RL-T-02).
			return domain.Wrap(domain.CodeInvalidInput, err, "source tree %s: cannot stat %s", rel, name)
		}
		total += info.Size()
		if total > lim.MaxTreeBytes {
			return domain.E(domain.CodeResourceLimit, "source tree %s exceeds %d bytes", rel, lim.MaxTreeBytes)
		}
		relp, _ := filepath.Rel(r.Root, p)
		relp = filepath.ToSlash(relp)
		if info.Size() > lim.MaxFileBytes {
			// Above the analysis cap, but still bound into the tree digest by a streaming hash.
			dg, n, err := streamDigest(p, lim.MaxTreeBytes)
			if err != nil {
				return err
			}
			out = append(out, File{Path: relp, Digest: dg, Size: n, Oversized: true})
			return nil
		}
		b, err := readBounded(p, lim.MaxFileBytes)
		if err != nil {
			return err
		}
		if b == nil {
			// The file grew past the cap after it was stat'ed: treat it like any other oversized file.
			dg, n, err := streamDigest(p, lim.MaxTreeBytes)
			if err != nil {
				return err
			}
			out = append(out, File{Path: relp, Digest: dg, Size: n, Oversized: true})
			return nil
		}
		if err := r.chargeSource(relp, int64(len(b)), lim.MaxReleaseBytes); err != nil {
			return err
		}
		f := File{Path: relp, Digest: domain.SHA256(b), Size: int64(len(b)), Data: b}
		r.Files[relp] = f
		out = append(out, f)
		return nil
	})
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out, err
}

// readBounded reads a file in one pass of at most limit bytes. It returns nil data when the file is
// larger than limit (for example because it grew after it was stat'ed); the caller then digests it
// by streaming instead of analysing it.
func readBounded(p string, limit int64) ([]byte, error) {
	f, err := os.Open(p)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > limit {
		return nil, nil
	}
	if b == nil {
		b = []byte{}
	}
	return b, nil
}

// streamDigest hashes a file without loading it into memory (sha256:<hex>, like domain.SHA256) and
// refuses a file larger than max bytes.
func streamDigest(p string, max int64) (string, int64, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(f, max+1))
	if err != nil {
		return "", 0, err
	}
	if n > max {
		return "", 0, domain.E(domain.CodeResourceLimit, "%s exceeds %d bytes", p, max)
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil)), n, nil
}

// canon replaces a non-empty repository-relative path with its canonical form (SafeRel), so that
// every later lookup in Files uses the same key ReadFile stored (RL-FR-02, RL-T-02).
func canon(p *string) error {
	if *p == "" {
		return nil
	}
	c, err := SafeRel(*p)
	if err != nil {
		return err
	}
	*p = c
	return nil
}

// canonicalizePaths rewrites every file path declared in rolloutlab.yaml to canonical form.
func (r *Registry) canonicalizePaths() error {
	pf := &r.Project
	var ps []*string
	for i := range pf.Recipes {
		ps = append(ps, &pf.Recipes[i].File, &pf.Recipes[i].Reversible)
	}
	for _, m := range []*OldNew{pf.Topology.Compose, pf.Topology.Kubernetes} {
		if m != nil {
			ps = append(ps, &m.Old, &m.New)
		}
	}
	for k, sp := range pf.Topology.SourcePaths {
		if err := canon(&sp.Old); err != nil {
			return err
		}
		if err := canon(&sp.New); err != nil {
			return err
		}
		pf.Topology.SourcePaths[k] = sp
	}
	if db := pf.Database; db != nil {
		ps = append(ps, &db.Baseline, &db.FixtureProfile)
	}
	for _, p := range ps {
		if err := canon(p); err != nil {
			return err
		}
	}
	return nil
}

func (r *Registry) expand(patterns []string) ([]string, error) {
	var out []string
	seen := map[string]bool{}
	for _, pat := range patterns {
		c, err := SafeRel(pat)
		if err != nil {
			return nil, err
		}
		if strings.ContainsAny(c, "*?[") {
			matches, err := filepath.Glob(filepath.Join(r.Root, filepath.FromSlash(c)))
			if err != nil {
				return nil, domain.Wrap(domain.CodeInvalidInput, err, "bad glob %s", pat)
			}
			sort.Strings(matches)
			for _, m := range matches {
				rel, _ := filepath.Rel(r.Root, m)
				rel = filepath.ToSlash(rel)
				if !seen[rel] {
					seen[rel] = true
					out = append(out, rel)
				}
			}
			continue
		}
		if !seen[c] {
			seen[c] = true
			out = append(out, c)
		}
	}
	return out, nil
}

// LockFileNm records immutable image pins written by `rolloutlab release pin`.
const LockFileNm = "rolloutlab.lock.json"

// Lock is the pin file document: image digests by ref and, per ref, the VOLUME paths of the pinned
// image (an empty list: inspected, none declared; no entry: not recorded).
type Lock struct {
	Images  map[string]string         `json:"images"`
	Volumes map[string][]PinnedVolume `json:"volumes,omitempty"`
}

// maxPinnedVolumes bounds the VOLUME paths recorded per image.
const maxPinnedVolumes = 64

// ValidVolumePath accepts a clean absolute path below / that is not under the kernel filesystems
// (VOLUME paths recorded with a pin, RL-FR-35).
func ValidVolumePath(p string) bool {
	if len(p) < 2 || len(p) > 255 || p[0] != '/' || path.Clean(p) != p || strings.ContainsAny(p, "\x00\n\r\t\\") {
		return false
	}
	for _, k := range []string{"/proc", "/sys", "/dev"} {
		if p == k || strings.HasPrefix(p, k+"/") {
			return false
		}
	}
	return true
}

// WriteLock writes pins to dir/rolloutlab.lock.json deterministically.
func WriteLock(dir string, l Lock) error {
	b, err := json.MarshalIndent(l, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, LockFileNm), append(b, '\n'), 0o644)
}

// LoadDir loads rolloutlab.yaml and every referenced document from dir.
func LoadDir(dir string) (*Registry, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	r := &Registry{
		Root: abs, Files: map[string]File{}, Images: map[string]ImageDecl{}, Recipes: map[string]RecipeDecl{},
		Contracts: map[string]Contract{}, ContractPath: map[string]string{}, Workloads: map[string]Workload{},
		WorkloadPath: map[string]string{}, Invariants: map[string]Invariant{}, InvariantPath: map[string]string{},
		Policies: map[string]policy.Policy{}, PolicyPath: map[string]string{}, Releases: map[string]ReleaseSpec{},
		Adapted: map[string]AdapterOutput{}, Imported: map[string]ImportedContract{},
	}
	pf, err := r.ReadFile(ProjectFileNm)
	if err != nil {
		return nil, err
	}
	if err := Decode(pf.Data, schemas.Project, &r.Project); err != nil {
		return nil, err
	}
	r.ProjectDigest = pf.Digest
	if err := r.canonicalizePaths(); err != nil {
		return nil, err
	}
	for _, im := range r.Project.Images {
		if _, dup := r.Images[im.Ref]; dup {
			return nil, domain.E(domain.CodeInvalidInput, "duplicate image ref %s", im.Ref)
		}
		r.Images[im.Ref] = im
	}
	if _, err := os.Stat(filepath.Join(abs, LockFileNm)); err == nil {
		lf, err := r.ReadFile(LockFileNm)
		if err != nil {
			return nil, err
		}
		var lock Lock
		dec := json.NewDecoder(bytes.NewReader(lf.Data))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&lock); err != nil {
			return nil, domain.Wrap(domain.CodeInvalidInput, err, "%s", LockFileNm)
		}
		for ref, d := range lock.Images {
			im, ok := r.Images[ref]
			if !ok || !digestRe.MatchString(d) {
				return nil, domain.E(domain.CodeInvalidInput, "%s: bad pin for %s", LockFileNm, ref)
			}
			if im.Digest != "" && im.Digest != d {
				return nil, domain.E(domain.CodeConflict, "%s: pin for %s differs from rolloutlab.yaml", LockFileNm, ref)
			}
			im.Digest = d
			r.Images[ref] = im
		}
		for ref, vols := range lock.Volumes {
			im, ok := r.Images[ref]
			if !ok || lock.Images[ref] == "" {
				return nil, domain.E(domain.CodeInvalidInput, "%s: volumes for %s, which has no pin in this file", LockFileNm, ref)
			}
			if len(vols) > maxPinnedVolumes {
				return nil, domain.E(domain.CodeResourceLimit, "%s: %s records more than %d volumes", LockFileNm, ref, maxPinnedVolumes)
			}
			seen := map[string]bool{}
			for _, v := range vols {
				if !ValidVolumePath(v.Path) || seen[v.Path] {
					return nil, domain.E(domain.CodeInvalidInput, "%s: volume %q of %s is not a clean absolute path (or repeats)", LockFileNm, v.Path, ref)
				}
				seen[v.Path] = true
			}
			im.Volumes = append([]PinnedVolume{}, vols...)
			im.VolumesPinned = true
			r.Images[ref] = im
		}
	}
	for _, rc := range r.Project.Recipes {
		if _, dup := r.Recipes[rc.ID]; dup {
			return nil, domain.E(domain.CodeInvalidInput, "duplicate recipe %s", rc.ID)
		}
		if (rc.Kind == "sql") && rc.File == "" {
			return nil, domain.E(domain.CodeInvalidInput, "recipe %s: sql recipe requires file", rc.ID)
		}
		if rc.Kind == "backfill" && rc.Backfill == nil {
			return nil, domain.E(domain.CodeInvalidInput, "recipe %s: backfill recipe requires backfill", rc.ID)
		}
		// Migration tools run in the lab from a pinned runner image with fixed argv (RL-FR-13).
		if rc.Kind == "alembic" || rc.Kind == "flyway" {
			if rc.File == "" || rc.Runner == "" {
				return nil, domain.E(domain.CodeInvalidInput, "recipe %s: %s recipe requires file and runner", rc.ID, rc.Kind)
			}
			if rc.Kind == "alembic" && rc.Revision == "" {
				return nil, domain.E(domain.CodeInvalidInput, "recipe %s: alembic recipe requires revision", rc.ID)
			}
		}
		// A Flyway undo script reverses exactly the version of its recipe's versioned file.
		if u, ok := ParseFlywayFile(rc.Reversible); ok && rc.Kind == "flyway" && u.Kind == FlywayUndo {
			if v, ok := ParseFlywayFile(rc.File); !ok || v.Kind != FlywayVersioned || v.Version != u.Version {
				return nil, domain.E(domain.CodeInvalidInput, "recipe %s: undo script %s does not undo the version of %s", rc.ID, rc.Reversible, rc.File)
			}
		}
		if rc.Runner != "" {
			if _, ok := r.Images[rc.Runner]; !ok {
				return nil, domain.E(domain.CodeInvalidInput, "recipe %s: runner %s is not a declared image ref", rc.ID, rc.Runner)
			}
		}
		for _, f := range []string{rc.File, rc.Reversible} {
			if f != "" {
				if _, err := r.ReadFile(f); err != nil {
					return nil, err
				}
			}
		}
		r.Recipes[rc.ID] = rc
	}
	if err := r.activatePlugins(); err != nil {
		return nil, err
	}
	load := func(patterns []string, schema string, each func(path string, f File) error) error {
		paths, err := r.expand(patterns)
		if err != nil {
			return err
		}
		for _, p := range paths {
			f, err := r.ReadFile(p)
			if err != nil {
				return err
			}
			if err := each(p, f); err != nil {
				return err
			}
		}
		return nil
	}
	if err := load(r.Project.Contracts, schemas.Contract, func(p string, f File) error {
		var c Contract
		if err := Decode(f.Data, schemas.Contract, &c); err != nil {
			return domain.Wrap(domain.CodeInvalidInput, err, "%s", p)
		}
		if _, dup := r.Contracts[c.ID]; dup {
			return domain.E(domain.CodeInvalidInput, "duplicate contract %s", c.ID)
		}
		if err := r.validateChannelContract(p, &c); err != nil {
			return err
		}
		r.Contracts[c.ID], r.ContractPath[c.ID] = c, p
		return nil
	}); err != nil {
		return nil, err
	}
	if err := r.importContracts(); err != nil {
		return nil, err
	}
	if err := load(r.Project.Workloads, schemas.Workload, func(p string, f File) error {
		var w Workload
		if err := Decode(f.Data, schemas.Workload, &w); err != nil {
			return domain.Wrap(domain.CodeInvalidInput, err, "%s", p)
		}
		r.Workloads[w.ID], r.WorkloadPath[w.ID] = w, p
		return nil
	}); err != nil {
		return nil, err
	}
	if err := load(r.Project.Invariants, schemas.Invariant, func(p string, f File) error {
		var iv Invariant
		if err := Decode(f.Data, schemas.Invariant, &iv); err != nil {
			return domain.Wrap(domain.CodeInvalidInput, err, "%s", p)
		}
		r.Invariants[iv.ID], r.InvariantPath[iv.ID] = iv, p
		return nil
	}); err != nil {
		return nil, err
	}
	if err := load(r.Project.Policies, schemas.Policy, func(p string, f File) error {
		var pol policy.Policy
		if err := Decode(f.Data, schemas.Policy, &pol); err != nil {
			return domain.Wrap(domain.CodeInvalidInput, err, "%s", p)
		}
		if err := pol.Validate(); err != nil {
			return err
		}
		r.Policies[pol.ID], r.PolicyPath[pol.ID] = pol, p
		return nil
	}); err != nil {
		return nil, err
	}
	if err := load(r.Project.Releases, schemas.ReleaseSpec, func(p string, f File) error {
		var rs ReleaseSpec
		if err := Decode(f.Data, schemas.ReleaseSpec, &rs); err != nil {
			return domain.Wrap(domain.CodeInvalidInput, err, "%s", p)
		}
		r.Releases[p] = rs
		return nil
	}); err != nil {
		return nil, err
	}
	for _, m := range []*OldNew{r.Project.Topology.Compose, r.Project.Topology.Kubernetes} {
		if m != nil {
			for _, p := range []string{m.Old, m.New} {
				if _, err := r.ReadFile(p); err != nil {
					return nil, err
				}
			}
		}
	}
	if db := r.Project.Database; db != nil {
		for _, p := range []string{db.Baseline, db.FixtureProfile} {
			if p != "" {
				if _, err := r.ReadFile(p); err != nil {
					return nil, err
				}
			}
		}
	}
	return r, nil
}
