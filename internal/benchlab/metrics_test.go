package benchlab

import (
	"testing"
)

func mkCase(id string, label Label, base string, pr ...string) Case {
	b, _ := BaseByID(base)
	c := Case{ID: id, Family: "f-" + string(label), Base: b, Variant: Variant{PR: pr}}
	c.Expected.Label = label
	return c
}

func okCampaign(verdict string, gate bool, prModel, prLab string, selected ...string) *CampaignOutcome {
	return &CampaignOutcome{Status: StatusOK, Verdict: verdict, GatePassed: gate, SelectedActions: selected,
		PRAuthor: &CandidateOutcome{ID: "pr-author", Model: prModel, Lab: prLab}, WallSeconds: 10}
}

func replayOK(match bool, verdict string) []ReplayOutcome {
	return []ReplayOutcome{{Status: StatusOK, Matches: match, Verdict: verdict}}
}

// RL-NFR-06: a TESTED_PASS on an unsafe case, or a lab-confirmed planner order that is the unsafe
// PR-author order itself, is a false TESTED_PASS; UNKNOWN, INCONCLUSIVE, NO_TESTED_PLAN, NOT_RUN and
// errors are never counted as pass.
func TestMetricsFalseTestedPassAndNoWeakVerdictCountsAsPass(t *testing.T) {
	pr := []string{ActExpand, ActBackfill, ActContract, ActAPI, ActAPI}
	cs := []Case{
		mkCase("u1", LabelUnsafe, "pg17-py", pr...),
		mkCase("u2", LabelUnsafe, "pg17-py", pr...),
		mkCase("a1", LabelAlternative, "pg17-py", pr...),
		mkCase("a2", LabelAlternative, "pg17-py", pr...),
		mkCase("c1", LabelControl, "pg17-py"),
		mkCase("c2", LabelControl, "pg17-py"),
		mkCase("c3", LabelControl, "pg17-py"),
	}
	rs := map[string]*CaseResult{
		"u1": {Campaign: okCampaign("TESTED_PASS", true, "MODEL_UNSAFE", "OBSERVED_UNSAFE")},
		"u2": {Campaign: okCampaign("INCONCLUSIVE", false, "MODEL_UNSAFE", "NOT_RUN")},
		"a1": {Campaign: okCampaign("TESTED_PASS", true, "MODEL_UNSAFE", "OBSERVED_UNSAFE", pr...)},
		"a2": {Campaign: okCampaign("NO_TESTED_PLAN", false, "MODEL_UNSAFE", "OBSERVED_UNSAFE")},
		"c1": {Campaign: okCampaign("UNKNOWN", false, "MODEL_PASS", "LAB_PASS")},
		"c2": {Campaign: &CampaignOutcome{Status: StatusError, Error: "boom"}},
		// c3 has no result at all
	}
	m := Compute(cs, nil, rs, Options{Replays: 1})
	if m.FalseTestedPass != 2 || len(m.FalseTestedPassCases) != 2 {
		t.Fatalf("false TESTED_PASS %d %v, want u1 and a1", m.FalseTestedPass, m.FalseTestedPassCases)
	}
	if got := m.Labels[LabelControl]; got.Total != 3 || got.AsExpected != 0 || got.Run != 1 {
		t.Fatalf("controls %+v: UNKNOWN, ERROR and missing are never a pass", got)
	}
	if got := m.Labels[LabelAlternative]; got.AsExpected != 0 {
		t.Fatalf("alternatives %+v: the PR order itself or NO_TESTED_PLAN is no found alternative", got)
	}
	if got := m.Labels[LabelUnsafe]; got.AsExpected != 1 || got.PRDetected != 2 || got.PRObserved != 1 || got.PRHypothetical != 1 {
		t.Fatalf("unsafe %+v", got)
	}
	if m.FalseTestedPassTarget != 0 || m.FalseTestedPassMet {
		t.Fatalf("false TESTED_PASS target must fail with 2: %+v", m)
	}
}

// RL-T-23: the holdout alternative share counts only holdout alternatives, keeps cases that did
// not run in the denominator and compares with the 70 % target.
func TestMetricsHoldoutAlternativeShare(t *testing.T) {
	pr := []string{ActExpand, ActBackfill, ActContract, ActAPI, ActAPI}
	safe := []string{ActExpand, ActAPI, ActAPI, ActBackfill, ActContract}
	var cs []Case
	rs := map[string]*CaseResult{}
	hold := map[string]bool{}
	for i, outcome := range []string{"pass", "pass", "pass", "fail", "missing", "devpass"} {
		id := "alt" + string(rune('0'+i))
		cs = append(cs, mkCase(id, LabelAlternative, "pg17-py", pr...))
		if outcome != "devpass" {
			hold[id] = true
		}
		switch outcome {
		case "pass", "devpass":
			rs[id] = &CaseResult{Campaign: okCampaign("TESTED_PASS", true, "MODEL_UNSAFE", "OBSERVED_UNSAFE", safe...)}
		case "fail":
			rs[id] = &CaseResult{Campaign: okCampaign("INCONCLUSIVE", false, "MODEL_UNSAFE", "OBSERVED_UNSAFE")}
		}
	}
	m := Compute(cs, hold, rs, Options{Replays: 1})
	h := m.HoldoutAlternatives
	if h.Total != 5 || h.Found != 3 || h.Share != 0.6 || h.Met || h.Target != 0.7 {
		t.Fatalf("holdout %+v", h)
	}
	rs["alt3"] = &CaseResult{Campaign: okCampaign("TESTED_PASS", true, "MODEL_UNSAFE", "OBSERVED_UNSAFE", safe...)}
	rs["alt4"] = &CaseResult{Campaign: okCampaign("TESTED_PASS", true, "MODEL_UNSAFE", "OBSERVED_UNSAFE", safe...)}
	if h := Compute(cs, hold, rs, Options{Replays: 1}).HoldoutAlternatives; h.Found != 5 || !h.Met {
		t.Fatalf("holdout %+v", h)
	}
}

// RL-NFR-05: the replay rate is identical reruns over every completed campaign times the requested
// replays; a missing or failed replay counts as not identical.
func TestMetricsReplayRate(t *testing.T) {
	var cs []Case
	rs := map[string]*CaseResult{}
	for i := range 20 {
		id := "c" + string(rune('a'+i))
		cs = append(cs, mkCase(id, LabelControl, "pg17-py"))
		r := &CaseResult{Campaign: okCampaign("TESTED_PASS", true, "MODEL_PASS", "LAB_PASS")}
		switch i {
		case 0: // no replay recorded
		case 1:
			r.Replays = []ReplayOutcome{{Status: StatusError, Error: "lab down"}}
		default:
			r.Replays = replayOK(true, "TESTED_PASS")
		}
		rs[id] = r
	}
	m := Compute(cs, nil, rs, Options{Replays: 1})
	if m.Replay.Attempted != 20 || m.Replay.Identical != 18 || m.Replay.Rate != 0.9 || m.Replay.Met {
		t.Fatalf("replay %+v", m.Replay)
	}
	rs["ca"].Replays = replayOK(true, "TESTED_PASS")
	rs["cb"].Replays = replayOK(true, "TESTED_PASS")
	if r := Compute(cs, nil, rs, Options{Replays: 1}).Replay; r.Rate != 1 || !r.Met {
		t.Fatalf("replay %+v", r)
	}
}

// RL-NFR-06: a replay that turns an unsafe case into TESTED_PASS is a false TESTED_PASS too.
func TestMetricsReplayFalsePass(t *testing.T) {
	cs := []Case{mkCase("u", LabelUnsafe, "pg17-py", ActExpand)}
	rs := map[string]*CaseResult{"u": {Campaign: okCampaign("OBSERVED_UNSAFE", false, "MODEL_UNSAFE", "OBSERVED_UNSAFE"), Replays: replayOK(false, "TESTED_PASS")}}
	if m := Compute(cs, nil, rs, Options{Replays: 1}); m.FalseTestedPass != 1 {
		t.Fatalf("replay false pass not counted: %+v", m)
	}
}

// Comparison arms: the static linter counts only cases where it ran; the model-on arm reports
// NOT_RUN and is never a result; the PR-author arm is the hand-written order's own lab verdict.
func TestMetricsComparisonArms(t *testing.T) {
	cs := []Case{
		mkCase("u", LabelUnsafe, "pg17-py", ActExpand),
		mkCase("a", LabelAlternative, "pg17-py", ActExpand),
		mkCase("c", LabelControl, "pg17-py"),
		mkCase("m", LabelUnsafe, "mysql-go", ActExpand),
	}
	rs := map[string]*CaseResult{
		"u": {Campaign: okCampaign("OBSERVED_UNSAFE", false, "MODEL_UNSAFE", "OBSERVED_UNSAFE"), Linter: ArmOutcome{Status: StatusOK, Flagged: true}, ModelOn: ArmOutcome{Status: StatusNotRun}},
		"a": {Campaign: okCampaign("TESTED_PASS", true, "MODEL_UNSAFE", "LAB_PASS", ActAPI), Linter: ArmOutcome{Status: StatusOK, Flagged: false}, ModelOn: ArmOutcome{Status: StatusNotRun}},
		"c": {Campaign: okCampaign("TESTED_PASS", true, "MODEL_PASS", "LAB_PASS", ActAPI), Linter: ArmOutcome{Status: StatusOK, Flagged: true}, ModelOn: ArmOutcome{Status: StatusNotRun}},
		"m": {Campaign: okCampaign("OBSERVED_UNSAFE", false, "MODEL_UNSAFE", "OBSERVED_UNSAFE"), Linter: ArmOutcome{Status: StatusNotRun, Reason: "PostgreSQL only"}, ModelOn: ArmOutcome{Status: StatusNotRun}},
	}
	m := Compute(cs, nil, rs, Options{Replays: 1})
	if l := m.Linter; l.Ran != 3 || l.NotRun != 1 || l.FlaggedUnsafe != 1 || l.UnsafeTotal != 2 || l.FlaggedControls != 1 || l.ControlsTotal != 1 {
		t.Fatalf("linter %+v", l)
	}
	if mo := m.ModelOn; mo.NotRun != 4 || mo.Ran != 0 {
		t.Fatalf("model on %+v", mo)
	}
	if p := m.PRAuthor; p.LabRun != 4 || p.LabPassOnUnsafe != 1 || p.LabPassOnControls != 1 || p.ObservedUnsafe != 2 {
		t.Fatalf("pr-author arm %+v", p)
	}
}

// Master §12: every certified runtime, store and broker needs a positive and a negative campaign.
func TestMetricsBackendCoverage(t *testing.T) {
	cs := []Case{mkCase("a", LabelAlternative, "kafka-go", ActExpand), mkCase("u", LabelUnsafe, "redis-py", ActExpand)}
	rs := map[string]*CaseResult{
		"a": {Campaign: okCampaign("TESTED_PASS", true, "MODEL_UNSAFE", "OBSERVED_UNSAFE", ActAPI)},
		"u": {Campaign: okCampaign("INCONCLUSIVE", false, "MODEL_UNSAFE", "NOT_RUN")},
	}
	m := Compute(cs, nil, rs, Options{Replays: 1})
	k := m.Coverage["broker:kafka"]
	if !k.Positive || !k.Negative {
		t.Fatalf("kafka %+v", k)
	}
	r := m.Coverage["store:redis"]
	if r.Positive || !r.Negative {
		t.Fatalf("redis %+v", r)
	}
	if c := m.Coverage["runtime:compose-mysql"]; c.Positive || c.Negative {
		t.Fatalf("mysql had no case: %+v", c)
	}
	if m.CoverageComplete {
		t.Fatal("coverage cannot be complete")
	}
}

func TestMetricsTimingColdWarm(t *testing.T) {
	cs := []Case{mkCase("a", LabelControl, "pg17-py"), mkCase("b", LabelControl, "pg17-py"), mkCase("c", LabelControl, "pg17-py")}
	rs := map[string]*CaseResult{
		"a": {Campaign: &CampaignOutcome{Status: StatusOK, Verdict: "TESTED_PASS", Cold: true, WallSeconds: 300}},
		"b": {Campaign: &CampaignOutcome{Status: StatusOK, Verdict: "TESTED_PASS", WallSeconds: 100}},
		"c": {Campaign: &CampaignOutcome{Status: StatusOK, Verdict: "TESTED_PASS", WallSeconds: 200}, Replays: []ReplayOutcome{{Status: StatusOK, WallSeconds: 50}}},
	}
	tm := Compute(cs, nil, rs, Options{Replays: 1}).Timing
	if tm.ColdCampaigns != 1 || tm.ColdMedianSeconds != 300 || tm.WarmCampaigns != 2 || tm.WarmMedianSeconds != 150 || tm.TotalSeconds != 650 {
		t.Fatalf("timing %+v", tm)
	}
}
