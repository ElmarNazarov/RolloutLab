package releases

import (
	"fmt"
	"regexp"
	"sort"

	"go.yaml.in/yaml/v3"

	"github.com/rolloutlab/rolloutlab/internal/domain"
	"github.com/rolloutlab/rolloutlab/internal/policy"
)

type PinnedImage struct {
	Ref    string `json:"ref"`
	Image  string `json:"image"`
	Digest string `json:"digest"`
}

// Approvable is a digest-bound resource that may require reviewer approval.
type Approvable struct {
	Resource string `json:"resource"` // e.g. recipe:migration-01
	Class    string `json:"class"`    // releaseSpec|recipes|workload|invariants|contracts
	Digest   string `json:"digest"`
}

// Inputs are the immutable, digested inputs bound to a release (RL-FR-02).
type Inputs struct {
	ProjectDigest string                 `json:"projectDigest"`
	OldCommit     string                 `json:"oldCommit"`
	NewCommit     string                 `json:"newCommit"`
	Images        map[string]PinnedImage `json:"images"`
	Manifests     map[string]string      `json:"manifests"`
	Sources       map[string]string      `json:"sources"`
	Recipes       map[string]string      `json:"recipes"`
	Contracts     map[string]string      `json:"contracts"`
	Workload      string                 `json:"workload"`
	Invariants    map[string]string      `json:"invariants"`
	Policy        string                 `json:"policy"`
}

// MissingInput explains the minimal next information needed (scenario S7).
type MissingInput struct {
	Kind string `json:"kind"`
	Ref  string `json:"ref"`
	Need string `json:"need"`
}

// Resolved is a release bound to its inputs. Digest covers spec and every input digest.
type Resolved struct {
	Spec        ReleaseSpec    `json:"spec"`
	SpecDigest  string         `json:"specDigest"`
	Inputs      Inputs         `json:"inputs"`
	Approvables []Approvable   `json:"approvables"`
	Excluded    []MissingInput `json:"excluded,omitempty"`
	Digest      string         `json:"digest"`
}

var digestRe = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

func treeDigest(files []File) string {
	type e struct{ P, D string }
	var l []e
	for _, f := range files {
		l = append(l, e{f.Path, f.Digest})
	}
	sort.Slice(l, func(i, j int) bool { return l[i].P < l[j].P })
	d, _ := domain.Digest(l)
	return d
}

// composeImages extracts `image:` values per service from a compose file (no interpretation).
func composeImages(b []byte) (map[string]string, error) {
	var doc struct {
		Services map[string]struct {
			Image string `yaml:"image"`
		} `yaml:"services"`
	}
	if err := yaml.Unmarshal(b, &doc); err != nil {
		return nil, domain.Wrap(domain.CodeInvalidInput, err, "compose parse")
	}
	out := map[string]string{}
	for n, s := range doc.Services {
		out[n] = s.Image
	}
	return out, nil
}

// Resolve binds a spec to the registry. Missing inputs are returned (WAITING_INPUT), never guessed.
func Resolve(spec ReleaseSpec, reg *Registry) (*Resolved, []MissingInput, error) {
	var missing []MissingInput
	miss := func(kind, ref, need string) { missing = append(missing, MissingInput{kind, ref, need}) }
	if spec.Project != reg.Project.ID {
		return nil, nil, domain.E(domain.CodePolicyDenied, "release project %q does not match registry %q", spec.Project, reg.Project.ID)
	}
	// Unknown or cyclic migration dependencies are refused here, before any planning, with a
	// message naming the cycle instead of a bare planner INVALID_INPUT.
	if err := ValidateMigrationDeps(spec.Migrations); err != nil {
		return nil, nil, err
	}
	in := Inputs{
		ProjectDigest: reg.ProjectDigest, OldCommit: spec.Old.Commit, NewCommit: spec.New.Commit,
		Images: map[string]PinnedImage{}, Manifests: map[string]string{}, Sources: map[string]string{},
		Recipes: map[string]string{}, Contracts: map[string]string{}, Invariants: map[string]string{},
	}
	var apv []Approvable
	var excluded []MissingInput
	pin := func(ref string) {
		im, ok := reg.Images[ref]
		if !ok {
			miss("image", ref, "declare the image in rolloutlab.yaml images")
			return
		}
		if !digestRe.MatchString(im.Digest) {
			miss("image", ref, "pin an immutable sha256 digest (rolloutlab release pin)")
			return
		}
		in.Images[ref] = PinnedImage{Ref: ref, Image: im.Image, Digest: im.Digest}
	}
	pin(spec.Old.ImageDigestRef)
	pin(spec.New.ImageDigestRef)
	topo := reg.Project.Topology
	if spec.TopologyRef != "" && spec.TopologyRef != topo.ID {
		miss("topology", spec.TopologyRef, "no topology with this id in the registry")
	}
	if topo.Compose == nil && topo.Kubernetes == nil {
		miss("topology", topo.ID, "supply compose or kubernetes manifests for old and new revisions")
	}
	for _, m := range []*OldNew{topo.Compose, topo.Kubernetes} {
		if m == nil {
			continue
		}
		for _, p := range []string{m.Old, m.New} {
			f, err := reg.ReadFile(p)
			if err != nil {
				return nil, nil, err
			}
			in.Manifests[f.Path] = f.Digest
		}
	}
	if topo.Compose != nil {
		for _, p := range []string{topo.Compose.Old, topo.Compose.New} {
			cf, err := reg.ReadFile(p)
			if err != nil {
				return nil, nil, err
			}
			imgs, err := composeImages(cf.Data)
			if err != nil {
				return nil, nil, err
			}
			for svc, image := range imgs {
				found := false
				for _, d := range reg.Images {
					if d.Image == image {
						found = true
						pin(d.Ref)
					}
				}
				if !found && image != "" {
					miss("image", svc, fmt.Sprintf("image %q used by %s in %s is not declared/pinned", image, svc, p))
				}
			}
		}
	}
	if db := reg.Project.Database; db != nil {
		for _, p := range []string{db.Baseline, db.FixtureProfile} {
			if p != "" {
				f, err := reg.ReadFile(p)
				if err != nil {
					return nil, nil, err
				}
				in.Manifests[f.Path] = f.Digest
			}
		}
	}
	for _, svc := range spec.Services {
		sp, ok := topo.SourcePaths[svc]
		if !ok {
			miss("source", svc, "declare topology.sourcePaths for static field-usage analysis (or approved db contracts)")
			continue
		}
		for side, p := range map[string]string{"old": sp.Old, "new": sp.New} {
			files, err := reg.ReadTree(p)
			if err != nil {
				return nil, nil, err
			}
			in.Sources[svc+"@"+side] = treeDigest(files)
		}
	}
	for _, m := range spec.Migrations {
		rc, ok := reg.Recipes[m.ApprovedRecipeRef]
		if !ok {
			miss("recipe", m.ApprovedRecipeRef, "declare the migration recipe in rolloutlab.yaml recipes")
			continue
		}
		d, err := domain.Digest(rc)
		if err != nil {
			return nil, nil, err
		}
		for _, f := range []string{rc.File, rc.Reversible} {
			if f != "" {
				// Always look up through ReadFile so a non-canonical path can never yield an
				// empty digest that leaves the SQL outside the approval (RL-FR-27).
				rf, err := reg.ReadFile(f)
				if err != nil {
					return nil, nil, err
				}
				d, _ = domain.Digest([]string{d, rf.Digest})
			}
		}
		if ad, ok := reg.Adapted[rc.ID]; ok {
			// The recipe's meaning depends on the adapter: approval binds to the plugin digest too.
			d, _ = domain.Digest([]string{d, ad.PluginDigest})
		}
		if rc.Runner != "" {
			// The runner image is a release input like the service images: pinned, digested and
			// bound to the recipe approval (RL-FR-02, RL-FR-13).
			pin(rc.Runner)
			if im, ok := reg.Images[rc.Runner]; ok {
				d, _ = domain.Digest([]string{d, im.Digest})
			}
		}
		in.Recipes[rc.ID] = d
		apv = append(apv, Approvable{Resource: "recipe:" + rc.ID, Class: "recipes", Digest: d})
	}
	for _, id := range spec.Contracts {
		c, ok := reg.Contracts[id]
		if !ok {
			miss("contract", id, "add the contract file to rolloutlab.yaml contracts")
			continue
		}
		f, err := reg.ReadFile(reg.ContractPath[id])
		if err != nil {
			return nil, nil, err
		}
		d := f.Digest
		if c.Event != nil && c.Event.Corpus != "" {
			// The replayed corpus is part of the contract's meaning: approval binds to it (RL-FR-16).
			cf, err := reg.ReadFile(c.Event.Corpus)
			if err != nil {
				return nil, nil, err
			}
			d, _ = domain.Digest([]string{d, cf.Digest})
		}
		if im, ok := reg.Imported[id]; ok {
			// The contract's meaning depends on its source document and the importing plugin.
			d, _ = domain.Digest([]string{d, im.SourceDigest, im.PluginDigest})
		} else if c.Source != nil {
			miss("contract", id, "pin a contract-adapter plugin for source format "+c.Source.Format)
			continue
		}
		in.Contracts[id] = d
		apv = append(apv, Approvable{Resource: "contract:" + id, Class: "contracts", Digest: d})
	}
	if w, ok := reg.Workloads[spec.WorkloadRef]; ok {
		wf, err := reg.ReadFile(reg.WorkloadPath[w.ID])
		if err != nil {
			return nil, nil, err
		}
		in.Workload = wf.Digest
		apv = append(apv, Approvable{Resource: "workload:" + w.ID, Class: "workload", Digest: in.Workload})
	} else {
		miss("workload", spec.WorkloadRef, "add the workload file to rolloutlab.yaml workloads")
	}
	for _, id := range spec.Invariants {
		iv, ok := reg.Invariants[id]
		if !ok {
			miss("invariant", id, "add the invariant file to rolloutlab.yaml invariants")
			continue
		}
		ivf, err := reg.ReadFile(reg.InvariantPath[id])
		if err != nil {
			return nil, nil, err
		}
		d := ivf.Digest
		in.Invariants[id] = d
		apv = append(apv, Approvable{Resource: "invariant:" + id, Class: "invariants", Digest: d})
		if iv.Source.Kind == "ai-suggested" {
			excluded = append(excluded, MissingInput{"invariant", id, "AI-suggested invariant requires reviewer approval before it can affect a verdict"})
		}
	}
	if spec.PolicyRef == policy.Builtin().ID {
		if _, ok := reg.Policies[spec.PolicyRef]; !ok {
			d, _ := domain.Digest(policy.Builtin())
			in.Policy = d
		}
	}
	if p, ok := reg.Policies[spec.PolicyRef]; ok {
		pf, err := reg.ReadFile(reg.PolicyPath[p.ID])
		if err != nil {
			return nil, nil, err
		}
		in.Policy = pf.Digest
		// The registry policy is approvable (RL-FR-26): without an approval of this digest it
		// applies only with the builtin floors.
		apv = append(apv, Approvable{Resource: "policy:" + p.ID, Class: "policy", Digest: pf.Digest})
	} else if in.Policy == "" {
		miss("policy", spec.PolicyRef, "add the policy file to rolloutlab.yaml policies")
	}
	specDigest, err := domain.Digest(spec)
	if err != nil {
		return nil, nil, err
	}
	apv = append([]Approvable{{Resource: "release", Class: "releaseSpec", Digest: specDigest}}, apv...)
	res := &Resolved{Spec: spec, SpecDigest: specDigest, Inputs: in, Approvables: apv, Excluded: excluded}
	res.Digest, err = domain.Digest(struct {
		S string
		I Inputs
	}{specDigest, in})
	if err != nil {
		return nil, nil, err
	}
	sort.Slice(missing, func(i, j int) bool { return missing[i].Kind+missing[i].Ref < missing[j].Kind+missing[j].Ref })
	return res, missing, nil
}

// Drift compares stored inputs with a fresh resolution; any difference invalidates results (RL-T-02).
func Drift(stored, fresh *Resolved) []string {
	var d []string
	if stored.SpecDigest != fresh.SpecDigest {
		d = append(d, "release spec changed")
	}
	if stored.Inputs.ProjectDigest != fresh.Inputs.ProjectDigest {
		// rolloutlab.yaml carries topology, dependencies and database facts the planner uses.
		d = append(d, "project file changed")
	}
	cmp := func(kind string, a, b map[string]string) {
		for k, v := range a {
			if b[k] != v {
				d = append(d, fmt.Sprintf("%s %s digest changed", kind, k))
			}
		}
		for k := range b {
			if _, ok := a[k]; !ok {
				d = append(d, fmt.Sprintf("%s %s added", kind, k))
			}
		}
	}
	si, fi := map[string]string{}, map[string]string{}
	for k, v := range stored.Inputs.Images {
		si[k] = v.Digest
	}
	for k, v := range fresh.Inputs.Images {
		fi[k] = v.Digest
	}
	cmp("image", si, fi)
	cmp("manifest", stored.Inputs.Manifests, fresh.Inputs.Manifests)
	cmp("source", stored.Inputs.Sources, fresh.Inputs.Sources)
	cmp("recipe", stored.Inputs.Recipes, fresh.Inputs.Recipes)
	cmp("contract", stored.Inputs.Contracts, fresh.Inputs.Contracts)
	cmp("invariant", stored.Inputs.Invariants, fresh.Inputs.Invariants)
	if stored.Inputs.Workload != fresh.Inputs.Workload {
		d = append(d, "workload digest changed")
	}
	if stored.Inputs.Policy != fresh.Inputs.Policy {
		d = append(d, "policy digest changed")
	}
	if len(d) == 0 && stored.Digest != fresh.Digest {
		// Catch-all: the binding digest covers every input; any difference invalidates (RL-T-02).
		d = append(d, "release digest changed")
	}
	sort.Strings(d)
	return d
}
