package campaign

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/rolloutlab/rolloutlab/internal/bundle"
	"github.com/rolloutlab/rolloutlab/internal/domain"
	"github.com/rolloutlab/rolloutlab/internal/releases"
	"github.com/rolloutlab/rolloutlab/internal/storage"
)

// Release input files whose names fall outside the bundle entry alphabet (e.g. "src/@types/x.ts",
// "docs/my notes.md") are stored under inputsEncodedPrefix with a numeric name, and inputsMapFile (a
// signed bundle entry like any other) maps each such entry back to its original path.
const (
	inputsEncodedPrefix = "inputs-x/"
	inputsMapFile       = "inputs-map.json"
)

// bundleEntryRe mirrors the bundle entry-name rule (internal/bundle validPath).
var bundleEntryRe = regexp.MustCompile(`^[A-Za-z0-9._/-]{1,256}$`)

func bundleEntryOK(p string) bool {
	return bundleEntryRe.MatchString(p) && !strings.Contains(p, "..") && !strings.HasPrefix(p, "/") && path.Clean(p) == p
}

// extractInputs writes a verified bundle's inputs (plain and encoded) into dir. Data only: nothing is
// executed and every path is re-checked against traversal.
func extractInputs(rep *bundle.Report, dir string) error {
	if err := bundle.ExtractInputs(rep, dir); err != nil {
		return err
	}
	raw, ok := rep.Files[inputsMapFile]
	if !ok {
		return nil
	}
	var mp map[string]string
	if err := json.Unmarshal(raw, &mp); err != nil {
		return domain.E(domain.CodeInvalidInput, "bundle %s is invalid: %v", inputsMapFile, err)
	}
	root := filepath.Clean(dir) + string(os.PathSeparator)
	for entry, p := range mp {
		b, ok := rep.Files[entry]
		if !strings.HasPrefix(entry, inputsEncodedPrefix) || !ok {
			return domain.E(domain.CodeInvalidInput, "bundle %s names unknown entry %q", inputsMapFile, entry)
		}
		rp, err := releases.SafeRel(p)
		if err != nil {
			return err
		}
		dst := filepath.Join(dir, filepath.FromSlash(rp))
		if !strings.HasPrefix(dst, root) {
			return domain.E(domain.CodeInvalidInput, "path escapes replay dir: %s", p)
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(dst, b, 0o644); err != nil { // never executable
			return err
		}
	}
	return nil
}

// bundleKey makes packaging idempotent per campaign: one bundle record per campaign (RL-NFR-09).
func bundleKey(campaignID string) string { return "campaign:" + campaignID }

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
	// Revoked, when set, says why this bundle no longer represents its campaign (e.g. the campaign's final
	// verdict differs from the signed one). Revoked bundles are not served (RL-FR-26).
	Revoked string `json:"revoked,omitempty"`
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
	// A retried attempt (lease expiry after the bundle was stored) reuses the campaign's bundle instead
	// of signing a second one.
	if done, err := r.reuseBundle(ctx); done || err != nil {
		return err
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
	encoded := map[string]string{}
	for i, p := range paths {
		b, err := storage.ReadAll(ctx, r.e.CAS, r.rel.Snapshot[p])
		if err != nil {
			return err
		}
		if bundleEntryOK("inputs/" + p) {
			files["inputs/"+p] = b
			continue
		}
		entry := fmt.Sprintf("%s%06d", inputsEncodedPrefix, i)
		files[entry] = b
		encoded[entry] = p
	}
	if len(encoded) > 0 {
		mj, err := json.MarshalIndent(encoded, "", "  ")
		if err != nil {
			return err
		}
		files[inputsMapFile] = mj
	}
	files["README.md"] = []byte(readme(r, candID))
	m := bundle.Manifest{Project: r.c.Project, CampaignID: r.c.ID, CandidateID: candID, ReleaseSpecDigest: r.rel.Resolved.SpecDigest,
		IRDigest: r.plan.IRDigest, Verdict: string(r.res.Verdict), Recovery: recov,
		Scope: map[string]any{"release": r.c.Release, "releaseDigest": r.rel.Resolved.Digest, "specFile": r.rel.SpecFile, "runtime": r.spec.Runtime,
			"workload": r.spec.WorkloadRef, "invariants": r.spec.Invariants, "seed": r.spec.Seed, "policy": r.pol.ID},
		Environment: r.environment(),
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
	rec.Parent, rec.Hash, rec.Key = r.c.ID, d, bundleKey(r.c.ID)
	// Fence the store: a worker that lost its lease must not leave a signed bundle with its verdict
	// under this campaign's bundle key (RL-FR-26, RL-NFR-10).
	cur, _, err := r.e.Get(ctx, r.c.Project, r.c.ID)
	if err != nil {
		return err
	}
	if err := r.fence.check(cur); err != nil {
		return err
	}
	if err := r.e.Store.Put(ctx, rec); err != nil {
		if storage.IsConflict(err) {
			if done, rerr := r.reuseBundle(ctx); done || rerr != nil {
				return rerr
			}
		}
		return err
	}
	if r.e.testHookBundleStored != nil {
		r.e.testHookBundleStored()
	}
	c, err := r.e.mutateF(ctx, r.c.Project, r.c.ID, r.fence, func(x *Campaign) error { x.BundleID = br.ID; return nil })
	if err != nil {
		if errors.Is(err, errLeaseLost) {
			// The lease was lost between the store and the link: the bundle represents no attempt that
			// still owns the campaign. Revoke it and announce nothing.
			_ = r.e.revokeBundle(context.WithoutCancel(ctx), r.c.Project, br.ID, fmt.Sprintf("stored by attempt %d of campaign %s after it lost its lease", r.fence.attempt, r.c.ID))
		}
		return err
	}
	r.c = c
	r.e.event(ctx, r.c, "bundle", map[string]any{"bundle": br.ID, "digest": d})
	return nil
}

// reuseBundle links an already stored bundle of this campaign. It refuses one that records another
// verdict: two signed bundles with different verdicts must never exist for one campaign.
func (r *run) reuseBundle(ctx context.Context) (bool, error) {
	rec, err := r.e.Store.GetByKey(ctx, storage.KindBundle, r.c.Project, bundleKey(r.c.ID))
	if err != nil {
		if storage.IsNotFound(err) {
			return false, nil
		}
		return false, err
	}
	var br BundleRecord
	if err := rec.Decode(&br); err != nil {
		return false, err
	}
	if br.Revoked != "" {
		// A revoked bundle is never linked again, and a second bundle is never signed for the campaign.
		return true, domain.E(domain.CodeConflict, "bundle %s of this campaign was revoked (%s); not signing a second bundle", br.ID, br.Revoked)
	}
	if br.Manifest.Verdict != string(r.res.Verdict) {
		// The earlier attempt's bundle does not represent this campaign's verdict: unlink and revoke it so
		// export never hands out a bundle whose verdict differs from the campaign's.
		r.unlinkBundle(ctx, br.ID, fmt.Sprintf("campaign %s was decided %s on a later attempt", r.c.ID, r.res.Verdict))
		return true, domain.E(domain.CodeConflict, "bundle %s already records verdict %s for this campaign; not signing a second bundle with %s (bundle revoked)",
			br.ID, br.Manifest.Verdict, r.res.Verdict)
	}
	c, err := r.e.mutateF(ctx, r.c.Project, r.c.ID, r.fence, func(x *Campaign) error { x.BundleID = br.ID; return nil })
	if err != nil {
		return true, err
	}
	r.c = c
	return true, nil
}

// unlinkBundle clears the campaign's bundle link (fenced to this run) and marks the bundle revoked.
func (r *run) unlinkBundle(ctx context.Context, id, reason string) {
	c, err := r.e.mutateF(ctx, r.c.Project, r.c.ID, r.fence, func(x *Campaign) error {
		if x.BundleID == id {
			x.BundleID = ""
		}
		return nil
	})
	if err != nil {
		return
	}
	r.c = c
	_ = r.e.revokeBundle(ctx, r.c.Project, id, reason)
}

// revokeUnlinkedBundle revokes the bundle stored for a terminal campaign (bundleKey) unless it is the
// bundle linked to a COMPLETED campaign: a bundle of a crashed or interrupted attempt must not outlive
// the campaign's final, different ending (RL-FR-26).
func (e *Engine) revokeUnlinkedBundle(ctx context.Context, c *Campaign) {
	if !c.State.Terminal() {
		return
	}
	rec, err := e.Store.GetByKey(ctx, storage.KindBundle, c.Project, bundleKey(c.ID))
	if err != nil {
		return
	}
	if c.State == domain.StateCompleted && rec.ID == c.BundleID {
		return
	}
	_ = e.revokeBundle(ctx, c.Project, rec.ID, fmt.Sprintf("campaign %s ended %s with verdict %s; this bundle does not represent it", c.ID, c.State, c.Verdict))
}

// revokeBundle marks a stored bundle record revoked.
func (e *Engine) revokeBundle(ctx context.Context, project, id, reason string) error {
	for i := 0; i < 20; i++ {
		rec, err := e.Store.Get(ctx, storage.KindBundle, project, id)
		if err != nil {
			return err
		}
		var br BundleRecord
		if err := rec.Decode(&br); err != nil {
			return err
		}
		if br.Revoked != "" {
			return nil
		}
		br.Revoked = reason
		nr, err := storage.NewRecord(storage.KindBundle, project, id, br)
		if err != nil {
			return err
		}
		nr.Parent, nr.Hash, nr.Key, nr.Status, nr.CreatedAt = rec.Parent, rec.Hash, rec.Key, "revoked", rec.CreatedAt
		if _, err := e.Store.Update(ctx, nr, rec.Version); err != nil {
			if storage.IsConflict(err) {
				continue
			}
			return err
		}
		return nil
	}
	return storage.ErrConflict
}

// environment records the runtime that actually executed (not just the requested profile).
func (r *run) environment() map[string]string {
	if r.env == nil || r.labRuntime == "" {
		return map[string]string{"runtime": "none", "requestedRuntime": r.spec.Runtime, "lab": "not executed (model only)"}
	}
	return map[string]string{"runtime": r.spec.Runtime, "labRuntime": r.labRuntime}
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
	if br.Revoked != "" {
		// The reason is also a structured field, so REST problems, MCP tools and stored replay all show it
		// explicitly (RL-FR-26, RL-FR-27).
		de := domain.E(domain.CodeConflict, "bundle %s is revoked: %s", br.ID, br.Revoked)
		de.Fields = map[string]string{"revoked": br.Revoked}
		return nil, nil, de
	}
	// Only the bundle its campaign links is served: a bundle unlinked by a requeue (the campaign runs
	// again) or never linked (lost lease) does not represent the campaign (RL-FR-26).
	if c, _, err := e.Get(ctx, project, br.Campaign); err != nil || c.BundleID != br.ID {
		return nil, nil, domain.E(domain.CodeConflict, "bundle %s is not the current bundle of campaign %s", br.ID, br.Campaign)
	}
	b, err := storage.ReadAll(ctx, e.CAS, br.Digest)
	return &br, b, err
}
