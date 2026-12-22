package benchlab

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/rolloutlab/rolloutlab/internal/releases"
)

// ModelOnReason is recorded on the model-on arm. The campaign engine has no model-candidate path:
// AI output is optional, untrusted and never planned or executed by the engine (constitution §2),
// and the reference policies set ai.provider off. The arm is NOT_RUN, never a result.
const ModelOnReason = "no model provider configured: reference policies set ai.provider off and the campaign engine has no " +
	"model-suggestion path (AI output is optional and untrusted); the model-on arm is NOT_RUN at the same lab budget, not a result"

// Runner runs cases sequentially and resumably.
type Runner struct {
	RepoRoot string
	// OutDir holds cases/<id>.json.
	OutDir string
	// WorkDir is scratch space for materialised projects.
	WorkDir string
	Lab     Lab
	// LabMode is "docker" or "model" (recorded on every result; modes are never mixed).
	LabMode string
	// Replays is the number of reruns of each completed campaign.
	Replays int
	// SquawkDir holds raw squawk outputs (SquawkFile(id)); empty means the linter arm is NOT_RUN.
	SquawkDir string
	Log       func(format string, args ...any)
	Now       func() time.Time

	seenBase map[string]bool
}

func (r *Runner) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

func (r *Runner) logf(format string, args ...any) {
	if r.Log != nil {
		r.Log(format, args...)
	}
}

func stem(id string) string { return strings.TrimSuffix(FileName(id), ".json") }

// SquawkFile is the raw squawk output file of a case.
func SquawkFile(id string) string { return stem(id) + ".txt" }

// SQLFile is the exported SQL change of a case (input of the linter arm).
func SQLFile(id string) string { return stem(id) + ".sql" }

// CasesDir is where per-case results live.
func (r *Runner) CasesDir() string { return filepath.Join(r.OutDir, "cases") }

// Run executes the given cases of the catalogue. It returns early (after saving) when ctx ends.
func (r *Runner) Run(ctx context.Context, cat *Catalogue, cases []Case) error {
	if r.LabMode != "docker" && r.LabMode != "model" {
		return fmt.Errorf("lab mode %q (docker or model)", r.LabMode)
	}
	if r.seenBase == nil {
		r.seenBase = map[string]bool{}
	}
	for i, c := range cases {
		if err := ctx.Err(); err != nil {
			return err
		}
		r.logf("[%d/%d] %s (%s, holdout=%v)", i+1, len(cases), c.ID, c.Expected.Label, cat.Holdout[c.ID])
		if err := r.runCase(ctx, cat, c); err != nil {
			return err
		}
	}
	return nil
}

func (r *Runner) runCase(ctx context.Context, cat *Catalogue, c Case) error {
	dir := filepath.Join(r.WorkDir, stem(c.ID))
	if err := os.RemoveAll(dir); err != nil {
		return err
	}
	digest, err := Materialize(c, r.RepoRoot, dir)
	if err != nil {
		return err
	}
	def := DefinitionDigest(c)
	res, err := LoadResult(r.CasesDir(), c.ID)
	if err != nil {
		return err
	}
	if res != nil && res.LabMode != r.LabMode {
		return fmt.Errorf("%s: results directory holds lab mode %q results, this run is lab mode %q: use another -out", c.ID, res.LabMode, r.LabMode)
	}
	if res == nil || res.InputDigest != digest || res.DefinitionDigest != def || res.Benchmark != BenchmarkVersion {
		if res != nil {
			r.logf("  stale result (inputs or definition changed): rerunning")
		}
		res = &CaseResult{Benchmark: BenchmarkVersion, LabMode: r.LabMode, ID: c.ID, Family: c.Family, Label: c.Expected.Label,
			Holdout: cat.Holdout[c.ID], DefinitionDigest: def, InputDigest: digest, Expected: c.Expected}
	}
	res.Holdout = cat.Holdout[c.ID]
	res.ModelOn = ArmOutcome{Status: StatusNotRun, Reason: ModelOnReason}
	res.AIBudget = AIBudget{Provider: "off"}
	res.Linter = r.linter(c)
	save := func() error {
		res.UpdatedAt = r.now().UTC()
		return SaveResult(r.CasesDir(), res)
	}
	if res.Campaign == nil || res.Campaign.Status != StatusOK {
		start := r.now()
		out, err := r.Lab.Campaign(ctx, c, dir)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			out = &CampaignOutcome{Status: StatusError, Error: err.Error()}
		}
		out.Cold = !r.seenBase[c.Base.ID]
		r.seenBase[c.Base.ID] = true
		out.StartedAt = start.UTC()
		out.WallSeconds = r.now().Sub(start).Seconds()
		res.Campaign = out
		res.Replays = nil
		r.logf("  campaign: %s %s %s", out.Status, out.Verdict, out.Error)
		if err := save(); err != nil {
			return err
		}
	}
	// Failed replays are retried on resume; completed ones are kept.
	var kept []ReplayOutcome
	for _, rp := range res.Replays {
		if rp.Status == StatusOK {
			kept = append(kept, rp)
		}
	}
	res.Replays = kept
	for res.Campaign.Status == StatusOK && len(res.Replays) < r.Replays {
		start := r.now()
		rp, err := r.Lab.Replay(ctx, c, res.Campaign)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			rp = &ReplayOutcome{Status: StatusError, Error: err.Error()}
		}
		rp.StartedAt = start.UTC()
		rp.WallSeconds = r.now().Sub(start).Seconds()
		res.Replays = append(res.Replays, *rp)
		r.logf("  replay %d: %s %s matches=%v %s", len(res.Replays), rp.Status, rp.Verdict, rp.Matches, rp.Error)
		if err := save(); err != nil {
			return err
		}
		if rp.Status != StatusOK {
			break
		}
	}
	return save()
}

func (r *Runner) linter(c Case) ArmOutcome {
	if c.Base.Dialect == "mysql" {
		return ArmOutcome{Status: StatusNotRun, Tool: SquawkImage, Reason: "squawk lints PostgreSQL only"}
	}
	if r.SquawkDir == "" {
		return ArmOutcome{Status: StatusNotRun, Tool: SquawkImage, Reason: "no squawk outputs given"}
	}
	b, err := os.ReadFile(filepath.Join(r.SquawkDir, SquawkFile(c.ID)))
	if err != nil {
		return ArmOutcome{Status: StatusNotRun, Tool: SquawkImage, Reason: "no squawk output for this case (scripts/bench/lab.sh runs squawk before the campaigns)"}
	}
	return ParseSquawk(string(b))
}

// ExportSQL writes each PostgreSQL case's SQL migrations, in release order, to outDir/SQLFile(id)
// (the input of the linter arm). Backfill recipes carry no SQL text. It returns the number of files.
func ExportSQL(repoRoot, scratch, outDir string, cases []Case) (int, error) {
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return 0, err
	}
	n := 0
	for _, c := range cases {
		if c.Base.Dialect == "mysql" {
			continue
		}
		dir := filepath.Join(scratch, stem(c.ID))
		if _, err := Materialize(c, repoRoot, dir); err != nil {
			return n, err
		}
		reg, err := releases.LoadDir(dir)
		if err != nil {
			return n, fmt.Errorf("%s: %w", c.ID, err)
		}
		spec := reg.Releases["release.yaml"]
		var b strings.Builder
		for _, m := range spec.Migrations {
			for _, rc := range reg.Project.Recipes {
				if rc.ID != m.ApprovedRecipeRef || rc.Kind != "sql" || rc.File == "" {
					continue
				}
				sql, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(rc.File)))
				if err != nil {
					return n, err
				}
				fmt.Fprintf(&b, "-- rolloutbench migration %s (%s, %s)\n%s\n", m.ID, m.Phase, rc.File, strings.TrimRight(string(sql), "\n"))
			}
		}
		_ = os.RemoveAll(dir)
		if b.Len() == 0 {
			continue
		}
		if err := os.WriteFile(filepath.Join(outDir, SQLFile(c.ID)), []byte(b.String()), 0o644); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}

// SummaryOptions are run facts recorded in the summary.
type SummaryOptions struct {
	Replays int
	LabMode string
	// SetupSeconds is the cold setup time measured by scripts/bench/lab.sh (image builds and pulls).
	SetupSeconds float64
	GitCommit    string
}

// SummaryCase is one line of the published per-case table (holdout membership is disclosed in
// results, after the run; the manifest only commits to it).
type SummaryCase struct {
	ID       string `json:"id"`
	Label    Label  `json:"label"`
	Holdout  bool   `json:"holdout"`
	Status   string `json:"status"`
	Verdict  string `json:"verdict,omitempty"`
	PRModel  string `json:"prAuthorModel,omitempty"`
	PRLab    string `json:"prAuthorLab,omitempty"`
	Replay   string `json:"replay,omitempty"`
	Linter   string `json:"linter,omitempty"`
	Expected string `json:"expectedCampaign"`
	Matches  bool   `json:"asExpected"`
}

// Summary is the published results document.
type Summary struct {
	Benchmark    string     `json:"benchmark"`
	GeneratedAt  time.Time  `json:"generatedAt"`
	LabMode      string     `json:"labMode"`
	Note         string     `json:"note"`
	GitCommit    string     `json:"gitCommit,omitempty"`
	Host         Host       `json:"host"`
	SetupSeconds float64    `json:"coldSetupSeconds"`
	Replays      int        `json:"replaysPerCampaign"`
	AIBudget     AIBudget   `json:"aiBudget"`
	ModelOn      ArmOutcome `json:"modelOn"`
	Linter       string     `json:"linter"`
	Holdout      struct {
		Seed       int64  `json:"seed"`
		Size       int    `json:"size"`
		Commitment string `json:"commitment"`
	} `json:"holdout"`
	Metrics Metrics       `json:"metrics"`
	Cases   []SummaryCase `json:"cases"`
}

// WriteSummary computes the metrics over every catalogue case (cases not run stay in the
// denominators) and writes the summary JSON.
func WriteSummary(path string, cat *Catalogue, casesDir string, host Host, opt SummaryOptions) (*Summary, error) {
	rs := map[string]*CaseResult{}
	s := &Summary{Benchmark: BenchmarkVersion, GeneratedAt: time.Now().UTC(), LabMode: opt.LabMode, GitCommit: opt.GitCommit, Host: host,
		SetupSeconds: opt.SetupSeconds, Replays: opt.Replays, AIBudget: AIBudget{Provider: "off"},
		ModelOn: ArmOutcome{Status: StatusNotRun, Reason: ModelOnReason}, Linter: SquawkImage}
	s.Note = "Lab-level RolloutBench: evidence applies to the listed versions, workloads, fixtures, invariants and lab runtimes only."
	if opt.LabMode == "model" {
		s.Note = "MODEL-ONLY DRY RUN: no lab ran; these results are not lab evidence."
	}
	s.Holdout.Seed, s.Holdout.Size = HoldoutSeed, len(cat.HoldoutIDs)
	s.Holdout.Commitment = Commitment(HoldoutSeed, cat.HoldoutIDs, cat.Definition, cat.Input)
	for _, c := range cat.Cases {
		r, err := LoadResult(casesDir, c.ID)
		if err != nil {
			return nil, err
		}
		if r != nil && (r.LabMode != opt.LabMode || r.InputDigest != cat.Input[c.ID] && cat.Input[c.ID] != "") {
			r = nil // another mode or stale inputs: not a result of this benchmark run
		}
		sc := SummaryCase{ID: c.ID, Label: c.Expected.Label, Holdout: cat.Holdout[c.ID], Status: StatusNotRun, Expected: c.Expected.Campaign}
		if r != nil {
			rs[c.ID] = r
			if r.Campaign != nil {
				sc.Status, sc.Verdict = r.Campaign.Status, r.Campaign.Verdict
				if p := r.Campaign.PRAuthor; p != nil {
					sc.PRModel, sc.PRLab = p.Model, p.Lab
				}
			}
			if len(r.Replays) > 0 {
				sc.Replay = fmt.Sprintf("%s matches=%v", r.Replays[0].Status, r.Replays[0].Matches)
			}
			sc.Linter = r.Linter.Status
			if r.Linter.Status == StatusOK {
				sc.Linter = fmt.Sprintf("flagged=%v breaking=%v", r.Linter.Flagged, r.Linter.Breaking)
			}
			one := Compute([]Case{c}, nil, map[string]*CaseResult{c.ID: r}, Options{Replays: opt.Replays})
			sc.Matches = one.Labels[c.Expected.Label].AsExpected == 1
		}
		s.Cases = append(s.Cases, sc)
	}
	s.Metrics = Compute(cat.Cases, cat.Holdout, rs, Options{Replays: opt.Replays})
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	return s, os.WriteFile(path, append(b, '\n'), 0o644)
}
