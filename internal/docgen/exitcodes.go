package docgen

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/rolloutlab/rolloutlab/internal/cli"
	"github.com/rolloutlab/rolloutlab/internal/domain"
	"github.com/rolloutlab/rolloutlab/internal/policy"
)

// exitMeanings explains each Exit* constant of internal/cli (§17.1).
var exitMeanings = map[string]string{
	"ExitOK":           "The operation completed as expected. For `plan`, `rehearse`, `replay` and `gate` it means a tested pass under the policy (`TESTED_PASS`); it is never a universal safety claim.",
	"ExitPolicy":       "Policy, validation or block: invalid input, policy denied, approval required (a campaign left in `WAITING_APPROVAL` or `WAITING_INPUT`), conflict, not found, unauthenticated, invalid or untrusted evidence.",
	"ExitUnsafe":       "A known failing condition in the tested or modelled scope: `MODEL_UNSAFE`, `OBSERVED_UNSAFE` or an `UNSAFE` recovery.",
	"ExitInconclusive": "Incomplete, inconclusive, untested or unsupported: `INCONCLUSIVE`, `MODEL_ONLY`, `NO_TESTED_PLAN`, `UNSUPPORTED`, an `UNKNOWN` or untested recovery checkpoint, a resource limit, no recorded gate decision.",
	"ExitInfra":        "Infrastructure error: `INFRA_ERROR`, a failed campaign, a campaign that ended without a result, no reachable lab runtime with `doctor --require-lab`, an internal error.",
	"ExitCancelled":    "Cancelled by a signal (Ctrl-C) or `--timeout`: a local campaign is cancelled and its lab containers and networks are removed.",
}

// verdictMeanings explains each domain.Verdict, as the campaign engine assigns it.
var verdictMeanings = map[string]string{
	"PENDING":         "The campaign has no verdict yet.",
	"MODEL_UNSAFE":    "The model shows a violation. As a campaign verdict: the planner found no order that keeps every invariant within its bounds (`NO_MODEL_PLAN`). As a candidate's model verdict: the model found a counterexample for that order.",
	"OBSERVED_UNSAFE": "A candidate's lab verdict: the lab oracle observed an invariant violation (a step or infrastructure error is not an observation). The pull-request order observed unsafe is the detected negative control. In a bundle or a stored gate it blocks with exit 3.",
	"TESTED_PASS":     "A model candidate passed in the model (`MODEL_CHECKED`, no unknown coverage) and in its repeated lab runs, nothing outside the model and the lab was left unverified, and the negative control was detected. It covers only the tested versions, workload, data and lab runtime.",
	"INCONCLUSIVE":    "The evidence is not sufficient: invalid planner input, no candidate ran in the lab, a lab pass that cannot become `TESTED_PASS` (unknown model coverage, unmodelled components, negative control not detected), a cancelled or budget-exhausted campaign, a campaign that failed with a typed error, or recovery trials. Never a pass; the gaps are listed.",
	"UNSUPPORTED":     "The campaign was refused before it ran (state `POLICY_DENIED`): the policy does not allow the runtime or the release needs something the lab does not support.",
	"MODEL_ONLY":      "Checked in the model only; no lab ran (`plan`, `--no-lab`, or no reachable lab). Never a pass.",
	"NO_TESTED_PLAN":  "Every model candidate that ran in the lab was observed unsafe: no candidate earned a tested pass.",
	"INFRA_ERROR":     "Lab infrastructure failed and nothing was observed unsafe, the campaign failed with an internal error, or its worker lease was lost. Nothing was verified; `rolloutlab retry` runs it again.",
}

// otherVerdicts are verdict strings that are not domain.Verdict constants; each must still appear as
// a string literal in the named file.
var otherVerdicts = []struct{ Value, Kind, File, Meaning string }{
	{"MODEL_PASS", "candidate model verdict", "internal/campaign/pipeline.go", "The order keeps every invariant in the bounded model."},
	{"MODEL_UNKNOWN", "candidate model coverage", "internal/campaign/pipeline.go", "The order depends on facts the inventory marks `UNKNOWN`; a lab pass of it cannot become `TESTED_PASS`."},
	{"LAB_PASS", "candidate lab verdict", "internal/campaign/pipeline.go", "Every lab run of the candidate passed the oracle. It becomes `TESTED_PASS` only under the conditions above; recovery trials report `LAB_PASS`, never `TESTED_PASS`."},
	{"NOT_RUN", "candidate lab verdict, negative control", "internal/campaign/pipeline.go", "The candidate (or the negative control) did not run in the lab, for example in a model-only campaign or beyond the lab budget. In RolloutBench an arm that did not run. Never a result and never a pass."},
}

// recoveryMeanings explains each domain.RecoveryVerdict.
var recoveryMeanings = map[string]string{
	"ROLLBACK_TESTED":                   "Rolling back from this checkpoint (old version, and the reverse migration where one is declared) was tested and the invariants held.",
	"FORWARD_TESTED":                    "Rolling forward from this checkpoint was tested and the invariants held.",
	"RESTORE_TESTED_WITH_DECLARED_LOSS": "Restoring from a backup was tested; the data lost stayed within the declared loss.",
	"UNSAFE":                            "A recovery experiment at this checkpoint failed.",
	"UNKNOWN":                           "Recovery at this checkpoint was not tested or could not be decided. Never a pass.",
}

// gateOutcomes explains the outcomes a gate decision can record; each must appear as a string
// literal in the non-test code of internal/.
var gateOutcomes = []struct{ Outcome, Meaning string }{
	{"TESTED_PASS", "A tested pass that satisfies the policy, including its recovery requirements. The only passing outcome."},
	{"INVALID_EVIDENCE", "The bundle signature is not valid or not trusted, or the evidence is not bound to the release under review (`--expect-spec-digest`, `--project`)."},
	{"INVALID_POLICY", "The policy itself is not valid."},
	{"MODEL_UNSAFE", "The verdict is `MODEL_UNSAFE`."},
	{"OBSERVED_UNSAFE", "The verdict is `OBSERVED_UNSAFE`."},
	{"RECOVERY_UNSAFE", "A recovery experiment at a required checkpoint failed."},
	{"INFRA_ERROR", "Lab infrastructure error; nothing was verified."},
	{"RECOVERY_UNKNOWN", "A required recovery checkpoint is `UNKNOWN`."},
	{"RECOVERY_NOT_TESTED", "The policy requires a passing rollback experiment and there is none (and no approved forward-only exception)."},
	{"RESTORE_NOT_TESTED", "The policy requires a restore experiment and there is none."},
	{"NO_GATE_DECISION", "No complete gate decision was recorded (for example a bundle without `result.json`); nothing is treated as passed."},
	{"RECOVERY_TRIALS_ONLY", "The campaign is an on-demand recovery trial; the rollout gate is decided by the original campaign."},
	{"CAMPAIGN_NOT_PASSED", "A stored passing gate, but the campaign is not `COMPLETED` with `TESTED_PASS`; the exit code then follows the campaign: `POLICY_DENIED` 2, failed or `INFRA_ERROR` 5, otherwise 4."},
}

// ExitCodes renders the exit codes, verdicts, recovery verdicts and gate outcomes.
func ExitCodes(root string) (string, error) {
	exits, err := constsMatching(filepath.Join(root, "internal/cli/cli.go"), "", "Exit")
	if err != nil {
		return "", err
	}
	verdicts, err := consts(filepath.Join(root, "internal/domain/domain.go"), "Verdict")
	if err != nil {
		return "", err
	}
	recov, err := consts(filepath.Join(root, "internal/domain/domain.go"), "RecoveryVerdict")
	if err != nil {
		return "", err
	}
	codes, err := consts(filepath.Join(root, "internal/domain/domain.go"), "Code")
	if err != nil {
		return "", err
	}
	if err := covered("exit code", exits, exitMeanings, func(c constInfo) string { return c.Name }); err != nil {
		return "", err
	}
	if err := covered("verdict", verdicts, verdictMeanings, func(c constInfo) string { return c.Value }); err != nil {
		return "", err
	}
	if err := covered("recovery verdict", recov, recoveryMeanings, func(c constInfo) string { return c.Value }); err != nil {
		return "", err
	}
	for _, o := range otherVerdicts {
		if !hasLiteral(filepath.Join(root, o.File), o.Value) {
			return "", fmt.Errorf("verdict %s is no longer a literal in %s", o.Value, o.File)
		}
	}
	src, err := internalSource(root)
	if err != nil {
		return "", err
	}
	for _, g := range gateOutcomes {
		if !strings.Contains(src, strconv.Quote(g.Outcome)) && !isVerdict(verdicts, g.Outcome) {
			return "", fmt.Errorf("gate outcome %s is no longer produced by internal/", g.Outcome)
		}
	}
	pol := policy.Builtin()
	var b strings.Builder
	b.WriteString(header("internal/cli, internal/domain and internal/policy"))
	b.WriteString("# Exit codes and verdicts\n\n")
	b.WriteString("RolloutLab never says \"safe\". A verdict covers only the versions, workload, data and lab runtime\n")
	b.WriteString("that were tested, and `UNKNOWN`, `INCONCLUSIVE`, `MODEL_ONLY` and `NO_TESTED_PLAN` are never\n")
	b.WriteString("reported as a pass. CI integration is described in [CI integration](../guides/ci-integration.md).\n\n")
	b.WriteString("## Exit codes\n\n| Code | Constant | Meaning |\n|---|---|---|\n")
	for _, e := range exits {
		fmt.Fprintf(&b, "| %s | `%s` | %s |\n", e.Value, e.Name, cell(exitMeanings[e.Name]))
	}
	b.WriteString("\nErrors map to exit codes by their stable code (`cli.CodeFor`):\n\n| Error code | Exit code |\n|---|---|\n")
	for _, c := range codes {
		fmt.Fprintf(&b, "| `%s` | %d |\n", c.Value, cli.CodeFor(domain.E(domain.Code(c.Value), "x")))
	}
	b.WriteString("\n## Campaign verdicts\n\n")
	b.WriteString("The strict gate column is what `policy.Decide` returns for the verdict under the builtin policy\n")
	b.WriteString("with a valid, in-scope signature and every required recovery experiment passed; `plan`,\n")
	b.WriteString("`rehearse`, `replay` and `gate` exit with that code.\n\n")
	b.WriteString("| Verdict | Meaning | Strict gate |\n|---|---|---|\n")
	allRecovery := []domain.RecoveryVerdict{domain.RecoveryRollbackTested, domain.RecoveryForwardTested, domain.RecoveryRestoreTestedWithLoss}
	for _, v := range verdicts {
		d := pol.Decide(policy.GateInput{Verdict: domain.Verdict(v.Value), Recovery: allRecovery, SignatureValid: true, ScopeMatches: true})
		fmt.Fprintf(&b, "| `%s` | %s | `%s`, exit %d |\n", v.Value, cell(verdictMeanings[v.Value]), d.Outcome, d.ExitCode)
	}
	b.WriteString("\n## Candidate verdicts\n\n| Value | Kind | Meaning |\n|---|---|---|\n")
	for _, o := range otherVerdicts {
		fmt.Fprintf(&b, "| `%s` | %s | %s |\n", o.Value, o.Kind, cell(o.Meaning))
	}
	b.WriteString("\n## Recovery verdicts\n\n")
	b.WriteString("`recover-check` and `recovery-trials` exit 3 for `UNSAFE`, 4 for `UNKNOWN` or an untested\n")
	b.WriteString("checkpoint and 0 otherwise. The gate column is the strict gate of a `TESTED_PASS` candidate whose\n")
	b.WriteString("only recorded recovery verdict is this one, under the builtin policy (which requires a tested\n")
	b.WriteString("rollback).\n\n")
	b.WriteString("| Verdict | Meaning | Strict gate |\n|---|---|---|\n")
	for _, r := range recov {
		d := pol.Decide(policy.GateInput{Verdict: domain.VerdictTestedPass, Recovery: []domain.RecoveryVerdict{domain.RecoveryVerdict(r.Value)}, SignatureValid: true, ScopeMatches: true})
		fmt.Fprintf(&b, "| `%s` | %s | `%s`, exit %d |\n", r.Value, cell(recoveryMeanings[r.Value]), d.Outcome, d.ExitCode)
	}
	b.WriteString("\n## Gate outcomes\n\n")
	b.WriteString("A gate decision records an outcome and an exit code. In advisory mode the outcome is prefixed\n")
	b.WriteString("`ADVISORY_` and the recorded exit code is 0, but it never reports a pass: every surface that mirrors\n")
	b.WriteString("a gate (CLI, MCP, operator) reads it strictly with the code below (`policy.OutcomeExit`). Any\n")
	b.WriteString("other verdict as an outcome (`INCONCLUSIVE`, `MODEL_ONLY`, `NO_TESTED_PLAN`, `UNSUPPORTED`,\n")
	b.WriteString("`PENDING`) exits 4.\n\n")
	b.WriteString("| Outcome | Meaning | Strict exit |\n|---|---|---|\n")
	for _, g := range gateOutcomes {
		fmt.Fprintf(&b, "| `%s` | %s | %d |\n", g.Outcome, cell(g.Meaning), policy.OutcomeExit(g.Outcome))
	}
	return b.String(), nil
}

func isVerdict(vs []constInfo, s string) bool {
	for _, v := range vs {
		if v.Value == s {
			return true
		}
	}
	return false
}

func covered(kind string, cs []constInfo, meanings map[string]string, key func(constInfo) string) error {
	seen := map[string]bool{}
	for _, c := range cs {
		k := key(c)
		seen[k] = true
		if meanings[k] == "" {
			return fmt.Errorf("%s %s has no meaning in internal/docgen", kind, k)
		}
	}
	for k := range meanings {
		if !seen[k] {
			return fmt.Errorf("%s %s is documented but no longer declared", kind, k)
		}
	}
	return nil
}

// internalSource concatenates the non-test Go code of internal/ (without docgen).
func internalSource(root string) (string, error) {
	var b strings.Builder
	err := filepath.WalkDir(filepath.Join(root, "internal"), func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && d.Name() == "docgen" {
			return filepath.SkipDir
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		data, err := os.ReadFile(path)
		b.Write(data)
		return err
	})
	return b.String(), err
}
