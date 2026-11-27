package campaign

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/rolloutlab/rolloutlab/internal/bundle"
	"github.com/rolloutlab/rolloutlab/internal/domain"
	"github.com/rolloutlab/rolloutlab/internal/storage"
)

// BundleRecord is the stored metadata of a bundle (plan_bundles).
type BundleRecord struct {
	ID        string          `json:"id"`
	Campaign  string          `json:"campaign"`
	Candidate string          `json:"candidate"`
	Digest    string          `json:"digest"`
	Size      int             `json:"size"`
	KeyID     string          `json:"keyId"`
	Manifest  bundle.Manifest `json:"manifest"`
	CreatedAt time.Time       `json:"createdAt"`
}

// PlanDoc is plan.yaml: the human-reviewable plan with guards and recovery boundary.
type PlanDoc struct {
	APIVersion            string           `yaml:"apiVersion"`
	Kind                  string           `yaml:"kind"`
	Candidate             string           `yaml:"candidate"`
	Verdict               string           `yaml:"verdict"`
	Statement             string           `yaml:"statement"`
	FirstIrreversibleStep *int             `yaml:"firstIrreversibleStep,omitempty"`
	ModelRecoveryBoundary *int             `yaml:"modelRecoveryBoundary,omitempty"`
	Steps                 []PlanStep       `yaml:"steps"`
	Recovery              []map[string]any `yaml:"recovery,omitempty"`
	Untested              []string         `yaml:"untested,omitempty"`
}

type PlanStep struct {
	N                 int      `yaml:"n"`
	Action            string   `yaml:"action"`
	Guards            []string `yaml:"guards,omitempty"`
	ModelRollbackSafe bool     `yaml:"modelRollbackSafe"`
	AfterBarrier      bool     `yaml:"afterBarrier"`
}

func (r *run) bundleCandidate() *CandidateResult {
	if r.res.SelectedCandidate != nil {
		return r.cand(*r.res.SelectedCandidate)
	}
	for i := range r.res.Candidates {
		if r.res.Candidates[i].Origin == "model" {
			return &r.res.Candidates[i]
		}
	}
	if len(r.res.Candidates) > 0 {
		return &r.res.Candidates[0]
	}
	return nil
}

func (r *run) packageBundle(ctx context.Context) error {
	if r.e.Signer == nil {
		return domain.E(domain.CodeUnsupported, "no signing key configured")
	}
	cr := r.bundleCandidate()
	candID := "none"
	files := map[string][]byte{}
	pd := PlanDoc{APIVersion: "rolloutlab.io/v1", Kind: "RolloutPlan", Verdict: string(r.res.Verdict), Statement: r.res.Coverage.Statement, Untested: r.res.Coverage.Untested}
	var recov []bundle.RecoveryRef
	if cr != nil {
		candID = cr.ID
		pd.Candidate, pd.FirstIrreversibleStep, pd.ModelRecoveryBoundary = cr.ID, cr.FirstIrreversibleIdx, cr.ModelRecoveryBoundary
		for i, a := range cr.Actions {
			st := PlanStep{N: i + 1, Action: a}
			if i < len(cr.Steps) {
				st.ModelRollbackSafe, st.AfterBarrier = cr.Steps[i].ModelRollbackSafe, cr.Steps[i].AfterBarrier
				for _, g := range cr.Steps[i].Guards {
					st.Guards = append(st.Guards, g.Kind+": "+g.Reason)
				}
			}
			pd.Steps = append(pd.Steps, st)
		}
		for _, rv := range cr.Recovery {
			recov = append(recov, bundle.RecoveryRef{Checkpoint: rv.AfterSteps, Action: rv.Method, Verdict: string(rv.Verdict), LostAcknowledgedWrites: len(rv.DeclaredLoss)})
			pd.Recovery = append(pd.Recovery, map[string]any{"afterSteps": rv.AfterSteps, "verdict": rv.Verdict, "method": rv.Method, "declaredLoss": len(rv.DeclaredLoss)})
		}
		for _, run := range cr.Runs {
			if run.TraceRef == "" {
				continue
			}
			b, err := storage.ReadAll(ctx, r.e.CAS, run.TraceRef)
			if err != nil {
				return err
			}
			files[fmt.Sprintf("evidence/%s-%s.json", run.Purpose, run.Lab)] = b
		}
	}
	y, err := yaml.Marshal(pd)
	if err != nil {
		return err
	}
	files["plan.yaml"] = y
	if b, err := storage.ReadAll(ctx, r.e.CAS, r.c.PlanDigest); err == nil {
		files["plan-result.json"] = b
	}
	resJSON, _ := json.MarshalIndent(r.res, "", "  ")
	files["result.json"] = resJSON
	irJSON, _ := json.MarshalIndent(r.ir, "", "  ")
	files["ir.json"] = irJSON
	invJSON, _ := json.MarshalIndent(r.inv, "", "  ")
	files["inventory.json"] = invJSON
	cxJSON, _ := json.MarshalIndent(r.res.Counterexamples, "", "  ")
	files["counterexamples.json"] = cxJSON
	locks, _ := json.MarshalIndent(map[string]any{"images": r.rel.Images, "release": r.rel.Resolved.Inputs}, "", "  ")
	files["locks/inputs.json"] = locks
	paths := make([]string, 0, len(r.rel.Snapshot))
	for p := range r.rel.Snapshot {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	for _, p := range paths {
		b, err := storage.ReadAll(ctx, r.e.CAS, r.rel.Snapshot[p])
		if err != nil {
			return err
		}
		files["inputs/"+p] = b
	}
	files["README.md"] = []byte(readme(r, candID))
	m := bundle.Manifest{Project: r.c.Project, CampaignID: r.c.ID, CandidateID: candID, ReleaseSpecDigest: r.rel.Resolved.SpecDigest,
		IRDigest: r.plan.IRDigest, Verdict: string(r.res.Verdict), Recovery: recov,
		Scope: map[string]any{"release": r.c.Release, "releaseDigest": r.rel.Resolved.Digest, "specFile": r.rel.SpecFile, "runtime": r.spec.Runtime,
			"workload": r.spec.WorkloadRef, "invariants": r.spec.Invariants, "seed": r.spec.Seed, "policy": r.pol.ID},
		Environment: map[string]string{"runtime": r.spec.Runtime},
		Engine:      map[string]string{"planner": r.plan.EngineVersion, "controlPlane": r.e.Version},
		ExpiresAt:   domain.Now().Add(time.Duration(max(r.pol.Retention.EvidenceDays, 30)) * 24 * time.Hour).Format(time.RFC3339)}
	zipb, man, err := bundle.Build(m, files, r.e.Signer)
	if err != nil {
		return err
	}
	d, err := storage.PutBytes(ctx, r.e.CAS, zipb)
	if err != nil {
		return err
	}
	br := BundleRecord{ID: man.BundleID, Campaign: r.c.ID, Candidate: candID, Digest: d, Size: len(zipb), KeyID: bundle.KeyID(r.e.Signer.Pub), Manifest: *man, CreatedAt: domain.Now()}
	rec, err := storage.NewRecord(storage.KindBundle, r.c.Project, br.ID, br)
	if err != nil {
		return err
	}
	rec.Parent, rec.Hash = r.c.ID, d
	if err := r.e.Store.Put(ctx, rec); err != nil {
		return err
	}
	c, err := r.e.mutate(ctx, r.c.Project, r.c.ID, func(x *Campaign) error { x.BundleID = br.ID; return nil })
	if err == nil {
		r.c = c
	}
	r.e.event(ctx, r.c, "bundle", map[string]any{"bundle": br.ID, "digest": d})
	return err
}

func readme(r *run, cand string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Rollout Plan Bundle\n\nProject `%s`, campaign `%s`, candidate `%s`.\n\n", r.c.Project, r.c.ID, cand)
	fmt.Fprintf(&b, "**Verdict: %s** (gate: %s, exit %d)\n\n", r.res.Verdict, r.res.Gate.Outcome, r.res.Gate.ExitCode)
	b.WriteString(r.res.Coverage.Statement + "\n\n")
	b.WriteString("Contents: `plan.yaml` (steps, guards, recovery), `result.json`, `plan-result.json` (model, state graph, counterexamples), `ir.json`, `inventory.json`, `evidence/` (lab traces), `inputs/` (exact release inputs), `locks/`.\n\n")
	b.WriteString("Verify with `rolloutlab inspect bundle.zip`; replay without any model with `rolloutlab replay bundle.zip`. Nothing in this bundle is executed on import; replays use the approved recipes re-validated from `inputs/`.\n")
	if len(r.res.Coverage.Untested) > 0 {
		b.WriteString("\n## Not tested\n\n")
		for _, u := range r.res.Coverage.Untested {
			b.WriteString("- " + u + "\n")
		}
	}
	return b.String()
}

// Bundle returns the bundle record and bytes.
func (e *Engine) Bundle(ctx context.Context, project, id string) (*BundleRecord, []byte, error) {
	rec, err := e.Store.Get(ctx, storage.KindBundle, project, id)
	if err != nil {
		return nil, nil, err
	}
	var br BundleRecord
	if err := rec.Decode(&br); err != nil {
		return nil, nil, err
	}
	b, err := storage.ReadAll(ctx, e.CAS, br.Digest)
	return &br, b, err
}
