package benchlab

import (
	"slices"
	"sort"
)

// Targets of the lab-level RolloutBench (Master §12, RL-NFR-05, RL-NFR-06).
const (
	TargetHoldoutAlternatives = 0.70
	TargetReplayRate          = 0.95
	TargetFalseTestedPass     = 0
)

// Options are the run parameters the metrics depend on.
type Options struct {
	// Replays is the number of reruns requested per completed campaign.
	Replays int
}

// LabelStats summarises the planner arm (model off) for one label.
type LabelStats struct {
	Total      int `json:"total"`
	Run        int `json:"run"` // campaigns that completed (status OK)
	AsExpected int `json:"asExpected"`
	TestedPass int `json:"testedPass"`
	// PRDetected: the PR-author order was found unsafe, by the model or the lab. PRObserved: by a lab
	// oracle (actual). PRHypothetical: by the model only (hypothetical, not observed).
	PRDetected     int `json:"prDetected"`
	PRObserved     int `json:"prObserved"`
	PRHypothetical int `json:"prHypothetical"`
}

// Share is a fraction with its target.
type Share struct {
	Total  int     `json:"total"`
	Found  int     `json:"found"`
	Share  float64 `json:"share"`
	Target float64 `json:"target"`
	Met    bool    `json:"met"`
}

// ReplayStats is the replay reproducibility (RL-NFR-05 lab-level evidence).
type ReplayStats struct {
	Attempted int     `json:"attempted"`
	Identical int     `json:"identical"`
	Rate      float64 `json:"rate"`
	Target    float64 `json:"target"`
	Met       bool    `json:"met"`
}

// LinterStats is the static linter arm (squawk), on the cases where it ran.
type LinterStats struct {
	Ran             int `json:"ran"`
	NotRun          int `json:"notRun"`
	UnsafeTotal     int `json:"unsafeOrAlternativeTotal"`
	FlaggedUnsafe   int `json:"flaggedUnsafeOrAlternative"`
	ControlsTotal   int `json:"controlsTotal"`
	FlaggedControls int `json:"flaggedControls"`
	OrdersProposed  int `json:"ordersProposed"` // a linter proposes no order
}

// ArmStats counts a comparison arm that may not run.
type ArmStats struct {
	Ran    int `json:"ran"`
	NotRun int `json:"notRun"`
}

// PRAuthorStats is the hand-written PR-author order arm: its own lab rehearsal.
type PRAuthorStats struct {
	LabRun            int `json:"labRun"`
	LabPassOnUnsafe   int `json:"labPassOnUnsafeOrAlternative"` // shipped as written, would have broken
	LabPassOnControls int `json:"labPassOnControls"`
	ObservedUnsafe    int `json:"observedUnsafe"`
}

// CoverageStats says whether a backend had an observed positive (TESTED_PASS) and an observed
// negative (PR-author order detected on an unsafe or alternative case).
type CoverageStats struct {
	Positive bool `json:"positive"`
	Negative bool `json:"negative"`
}

// TimingStats are campaign wall times; cold is the first campaign on each base in a process.
type TimingStats struct {
	ColdCampaigns     int     `json:"coldCampaigns"`
	ColdMedianSeconds float64 `json:"coldMedianSeconds"`
	WarmCampaigns     int     `json:"warmCampaigns"`
	WarmMedianSeconds float64 `json:"warmMedianSeconds"`
	TotalSeconds      float64 `json:"totalSeconds"`
}

// Metrics are the benchmark results computed from the per-case results.
type Metrics struct {
	Cases                 int                      `json:"cases"`
	Run                   int                      `json:"run"`
	Labels                map[Label]LabelStats     `json:"labels"`
	FalseTestedPass       int                      `json:"falseTestedPass"`
	FalseTestedPassCases  []string                 `json:"falseTestedPassCases"`
	FalseTestedPassTarget int                      `json:"falseTestedPassTarget"`
	FalseTestedPassMet    bool                     `json:"falseTestedPassMet"`
	HoldoutAlternatives   Share                    `json:"holdoutAlternatives"`
	Replay                ReplayStats              `json:"replay"`
	Linter                LinterStats              `json:"linter"`
	ModelOn               ArmStats                 `json:"modelOn"`
	PRAuthor              PRAuthorStats            `json:"prAuthor"`
	Coverage              map[string]CoverageStats `json:"coverage"`
	CoverageComplete      bool                     `json:"coverageComplete"`
	StatesExplored        int                      `json:"statesExplored"`
	ExhaustiveCampaigns   int                      `json:"exhaustiveCampaigns"`
	Timing                TimingStats              `json:"timing"`
}

// CoverageKeys are the certified lab runtimes, stores and brokers that each need a positive and a
// negative campaign.
var CoverageKeys = []string{
	"runtime:compose-pg", "runtime:compose-mysql", "runtime:compose-pg-kafka", "runtime:compose-pg-rabbitmq",
	"store:postgres-16", "store:postgres-17", "store:mysql-8", "store:redis", "store:memcached",
	"broker:kafka", "broker:rabbitmq",
}

// CoverageOf lists the coverage keys a base exercises.
func CoverageOf(b Base) []string {
	keys := []string{"runtime:" + b.Runtime, "store:" + b.Store}
	if b.Cache != "" {
		keys = append(keys, "store:"+b.Cache)
	}
	if b.Broker != "" {
		keys = append(keys, "broker:"+b.Broker)
	}
	return keys
}

func ok(c *CampaignOutcome) bool { return c != nil && c.Status == StatusOK }

// testedPass is a lab-confirmed pass: verdict TESTED_PASS and the gate passed. Nothing else
// (UNKNOWN, INCONCLUSIVE, NO_TESTED_PLAN, NOT_RUN, errors) counts.
func testedPass(c *CampaignOutcome) bool { return ok(c) && c.Verdict == "TESTED_PASS" && c.GatePassed }

func prDetected(c *CampaignOutcome) (detected, observed bool) {
	if !ok(c) || c.PRAuthor == nil {
		return false, false
	}
	observed = c.PRAuthor.Lab == "OBSERVED_UNSAFE"
	return observed || c.PRAuthor.Model == "MODEL_UNSAFE", observed
}

// alternativeFound: the planner's own order was lab-confirmed and it is not the PR-author order.
func alternativeFound(cs Case, c *CampaignOutcome) bool {
	return testedPass(c) && !slices.Equal(c.SelectedActions, cs.Variant.PR)
}

func median(xs []float64) float64 {
	if len(xs) == 0 {
		return 0
	}
	s := slices.Clone(xs)
	sort.Float64s(s)
	n := len(s)
	if n%2 == 1 {
		return s[n/2]
	}
	return (s[n/2-1] + s[n/2]) / 2
}

// Compute derives the metrics. Cases without a result stay in every denominator.
func Compute(cs []Case, holdout map[string]bool, rs map[string]*CaseResult, opt Options) Metrics {
	replays := max(opt.Replays, 1)
	m := Metrics{Cases: len(cs), Labels: map[Label]LabelStats{}, Coverage: map[string]CoverageStats{}, FalseTestedPassCases: []string{}}
	m.HoldoutAlternatives.Target = TargetHoldoutAlternatives
	m.Replay.Target = TargetReplayRate
	for _, k := range CoverageKeys {
		m.Coverage[k] = CoverageStats{}
	}
	var cold, warm []float64
	for _, c := range cs {
		r := rs[c.ID]
		if r == nil {
			r = &CaseResult{}
		}
		ls := m.Labels[c.Expected.Label]
		ls.Total++
		camp := r.Campaign
		det, obs := prDetected(camp)
		if ok(camp) {
			m.Run++
			ls.Run++
			m.StatesExplored += camp.StatesExplored
			if camp.Exhaustive {
				m.ExhaustiveCampaigns++
			}
			if camp.Cold {
				cold = append(cold, camp.WallSeconds)
			} else {
				warm = append(warm, camp.WallSeconds)
			}
			m.Timing.TotalSeconds += camp.WallSeconds
		}
		if testedPass(camp) {
			ls.TestedPass++
		}
		if c.Expected.Label != LabelControl && det {
			ls.PRDetected++
			if obs {
				ls.PRObserved++
			} else {
				ls.PRHypothetical++
			}
		}
		falsePass := false
		switch c.Expected.Label {
		case LabelUnsafe:
			if ok(camp) && !testedPass(camp) && camp.Verdict != "TESTED_PASS" && det {
				ls.AsExpected++
			}
			falsePass = ok(camp) && camp.Verdict == "TESTED_PASS"
		case LabelAlternative:
			if alternativeFound(c, camp) && det {
				ls.AsExpected++
			}
			falsePass = testedPass(camp) && slices.Equal(camp.SelectedActions, c.Variant.PR)
			if holdout[c.ID] {
				m.HoldoutAlternatives.Total++
				if alternativeFound(c, camp) {
					m.HoldoutAlternatives.Found++
				}
			}
		case LabelControl:
			if testedPass(camp) {
				ls.AsExpected++
			}
		}
		for i, rp := range r.Replays {
			m.Timing.TotalSeconds += rp.WallSeconds
			if c.Expected.Label == LabelUnsafe && rp.Status == StatusOK && rp.Verdict == "TESTED_PASS" {
				falsePass = true
			}
			if ok(camp) && i < replays && rp.Status == StatusOK && rp.Matches {
				m.Replay.Identical++
			}
		}
		if ok(camp) {
			m.Replay.Attempted += replays
		}
		if falsePass {
			m.FalseTestedPass++
			m.FalseTestedPassCases = append(m.FalseTestedPassCases, c.ID)
		}
		m.Labels[c.Expected.Label] = ls

		switch r.Linter.Status {
		case StatusOK:
			m.Linter.Ran++
			if c.Expected.Label == LabelControl {
				m.Linter.ControlsTotal++
				if r.Linter.Flagged {
					m.Linter.FlaggedControls++
				}
			} else {
				m.Linter.UnsafeTotal++
				if r.Linter.Flagged {
					m.Linter.FlaggedUnsafe++
				}
			}
		default:
			m.Linter.NotRun++
		}
		if r.ModelOn.Status == StatusOK {
			m.ModelOn.Ran++
		} else {
			m.ModelOn.NotRun++
		}
		if ok(camp) && camp.PRAuthor != nil && camp.PRAuthor.Lab != "" && camp.PRAuthor.Lab != StatusNotRun {
			m.PRAuthor.LabRun++
			switch camp.PRAuthor.Lab {
			case "LAB_PASS":
				if c.Expected.Label == LabelControl {
					m.PRAuthor.LabPassOnControls++
				} else {
					m.PRAuthor.LabPassOnUnsafe++
				}
			case "OBSERVED_UNSAFE":
				m.PRAuthor.ObservedUnsafe++
			}
		}
		for _, k := range CoverageOf(c.Base) {
			cv := m.Coverage[k]
			if testedPass(camp) {
				cv.Positive = true
			}
			if c.Expected.Label != LabelControl && det {
				cv.Negative = true
			}
			m.Coverage[k] = cv
		}
	}
	m.FalseTestedPassTarget = TargetFalseTestedPass
	m.FalseTestedPassMet = m.Run > 0 && m.FalseTestedPass == TargetFalseTestedPass
	if h := &m.HoldoutAlternatives; h.Total > 0 {
		h.Share = float64(h.Found) / float64(h.Total)
		h.Met = h.Share >= h.Target
	}
	if m.Replay.Attempted > 0 {
		m.Replay.Rate = float64(m.Replay.Identical) / float64(m.Replay.Attempted)
		m.Replay.Met = m.Replay.Rate >= m.Replay.Target
	}
	m.CoverageComplete = true
	for _, k := range CoverageKeys {
		if cv := m.Coverage[k]; !cv.Positive || !cv.Negative {
			m.CoverageComplete = false
		}
	}
	m.Timing.ColdCampaigns, m.Timing.ColdMedianSeconds = len(cold), median(cold)
	m.Timing.WarmCampaigns, m.Timing.WarmMedianSeconds = len(warm), median(warm)
	return m
}
