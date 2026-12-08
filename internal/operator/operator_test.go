package operator

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// RL-FR-35, RL-T-29: CR → campaign with idempotency by UID, digest binding, status mirroring;
// only the namespaced rehearsalruns resource is touched.
func TestReconcile(t *testing.T) {
	var mu sync.Mutex
	runs := []Run{}
	add := func(name, uid, digest string) {
		var r Run
		r.Metadata.Name, r.Metadata.Namespace, r.Metadata.UID = name, "rl", uid
		r.Spec = RunSpec{Project: "demo", ReleaseID: "rel_1", SpecDigest: digest}
		runs = append(runs, r)
	}
	add("good", "uid-1", "sha256:aa")
	add("drift", "uid-2", "sha256:bb")
	kube := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if !strings.HasPrefix(r.URL.Path, "/apis/rolloutlab.io/v1alpha1/namespaces/rl/rehearsalruns") {
			t.Errorf("operator touched %s", r.URL.Path)
		}
		switch r.Method {
		case "GET":
			_ = json.NewEncoder(w).Encode(map[string]any{"items": runs})
		case "PATCH":
			name := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/apis/rolloutlab.io/v1alpha1/namespaces/rl/rehearsalruns/"), "/status")
			var p struct{ Status RunStatus }
			b, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(b, &p)
			for i := range runs {
				if runs[i].Metadata.Name == name {
					runs[i].Status = p.Status
				}
			}
		}
	}))
	defer kube.Close()
	state := "QUEUED"
	starts := map[string]int{}
	rl := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/releases/rel_1"):
			_, _ = w.Write([]byte(`{"resolved":{"specDigest":"sha256:aa"}}`))
		case r.Method == "POST":
			starts[r.Header.Get("Idempotency-Key")]++
			_, _ = w.Write([]byte(`{"id":"cmp_1","state":"QUEUED","verdict":"PENDING"}`))
		case r.Method == "GET":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "cmp_1", "state": state, "verdict": map[bool]string{true: "TESTED_PASS", false: "PENDING"}[state == "COMPLETED"],
				"resultDigest": "sha256:ev", "summary": map[string]any{"gate": map[string]any{"passed": state == "COMPLETED", "exitCode": 0, "mode": "strict", "outcome": "TESTED_PASS"}}})
		}
	}))
	defer rl.Close()
	o := &Operator{Kube: &Kube{Base: kube.URL, Namespace: "rl", Token: func() string { return "t" }, HTTP: kube.Client()},
		RL: &RolloutLab{Base: rl.URL, Token: "svc", HTTP: rl.Client()}, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Now: time.Now}
	ctx := context.Background()
	for i := 0; i < 2; i++ {
		if err := o.Reconcile(ctx); err != nil {
			t.Fatal(err)
		}
	}
	state = "COMPLETED"
	_ = o.Reconcile(ctx)
	mu.Lock()
	defer mu.Unlock()
	if runs[0].Status.Phase != "Completed" || runs[0].Status.Verdict != "TESTED_PASS" || runs[0].Status.EvidenceDigest != "sha256:ev" || !runs[0].Status.GatePassed {
		t.Fatalf("good: %+v", runs[0].Status)
	}
	if runs[1].Status.Phase != "Rejected" {
		t.Fatalf("drift: %+v", runs[1].Status)
	}
	if starts["k8s:uid-1"] != 1 || len(starts) != 1 {
		t.Fatalf("starts %v", starts)
	}
}

func TestInClusterOnly(t *testing.T) {
	t.Setenv("KUBERNETES_SERVICE_HOST", "")
	if _, err := InCluster(); err == nil {
		t.Fatal("operator must refuse to run outside a cluster")
	}
}

// RL-FR-35, RL-T-09, RL-FR-22: a campaign without a complete stored passing gate, or whose passing gate
// is not backed by state COMPLETED and verdict TESTED_PASS, is never mirrored as exit 0. The exit code
// comes from policy.CampaignGate (shared with mcpserver and cli): an incomplete stored gate fails closed
// (4), a blocking stored gate keeps its strict code (advisory outcomes mapped), and otherwise
// POLICY_DENIED gives 2, FAILED or INFRA_ERROR gives 5, anything else 4. GatePassed stays false.
func TestReconcileNoGateDecisionNeverExitsZero(t *testing.T) {
	cases := []struct {
		name, body string
		want       int
	}{
		{"completed-summary-null", `{"id":"cmp_1","state":"COMPLETED","verdict":"TESTED_PASS","summary":null}`, 4},
		{"completed-no-summary", `{"id":"cmp_1","state":"COMPLETED","verdict":"INCONCLUSIVE"}`, 4},
		{"completed-incomplete-gate", `{"id":"cmp_1","state":"COMPLETED","verdict":"TESTED_PASS","summary":{"gate":{"passed":true,"exitCode":0}}}`, 4},
		{"completed-gate-mode-only", `{"id":"cmp_1","state":"COMPLETED","verdict":"TESTED_PASS","summary":{"gate":{"passed":true,"exitCode":0,"mode":"strict"}}}`, 4},
		{"policy-denied-no-summary", `{"id":"cmp_1","state":"POLICY_DENIED","verdict":"INCONCLUSIVE","summary":null}`, 2},
		{"failed-no-summary", `{"id":"cmp_1","state":"FAILED","verdict":"INCONCLUSIVE"}`, 5},
		{"infra-error-no-summary", `{"id":"cmp_1","state":"COMPLETED","verdict":"INFRA_ERROR"}`, 5},
		{"running-no-summary", `{"id":"cmp_1","state":"REHEARSING","verdict":"PENDING"}`, 4},
		{"complete-blocking-gate", `{"id":"cmp_1","state":"COMPLETED","verdict":"NO_TESTED_PLAN","summary":{"gate":{"passed":false,"exitCode":0,"mode":"strict","outcome":"NO_TESTED_PLAN"}}}`, 4},
		// A passing gate left over from an interrupted attempt, or read before the campaign completed, never passes.
		{"failed-stale-pass", `{"id":"cmp_1","state":"FAILED","verdict":"INFRA_ERROR","summary":{"gate":{"passed":true,"exitCode":0,"mode":"strict","outcome":"TESTED_PASS"}}}`, 5},
		{"cancelled-stale-pass", `{"id":"cmp_1","state":"CANCELLED","verdict":"INCONCLUSIVE","summary":{"gate":{"passed":true,"exitCode":0,"mode":"strict","outcome":"TESTED_PASS"}}}`, 4},
		{"packaging-pass", `{"id":"cmp_1","state":"PACKAGING","verdict":"PENDING","summary":{"gate":{"passed":true,"exitCode":0,"mode":"strict","outcome":"TESTED_PASS"}}}`, 4},
		// A stored advisory decision maps to the strict code of its outcome, like the CLI gate and MCP.
		{"advisory-observed-unsafe", `{"id":"cmp_1","state":"COMPLETED","verdict":"OBSERVED_UNSAFE","summary":{"gate":{"passed":false,"exitCode":0,"mode":"advisory","outcome":"ADVISORY_OBSERVED_UNSAFE"}}}`, 3},
		{"advisory-infra", `{"id":"cmp_1","state":"FAILED","verdict":"INFRA_ERROR","summary":{"gate":{"passed":false,"exitCode":0,"mode":"advisory","outcome":"ADVISORY_INFRA_ERROR"}}}`, 5},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rl := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(tc.body))
			}))
			defer rl.Close()
			o := &Operator{RL: &RolloutLab{Base: rl.URL, Token: "svc", HTTP: rl.Client()}, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Now: time.Now}
			var run Run
			run.Spec = RunSpec{Project: "demo", ReleaseID: "rel_1", SpecDigest: "sha256:aa"}
			run.Status = RunStatus{Phase: "Running", CampaignID: "cmp_1"}
			st := o.reconcileOne(context.Background(), run)
			if st.GatePassed || st.GateExitCode == 0 || st.GateExitCode != tc.want {
				t.Fatalf("gatePassed=%v exit=%d, want blocking exit %d", st.GatePassed, st.GateExitCode, tc.want)
			}
			// Advisory keeps exit 0 but never reports a pass.
			run.Spec.Policy = "advisory"
			st = o.reconcileOne(context.Background(), run)
			if st.GatePassed || st.GateExitCode != 0 {
				t.Fatalf("advisory: gatePassed=%v exit=%d", st.GatePassed, st.GateExitCode)
			}
		})
	}
}

// RL-FR-35: an advisory RehearsalRun always reports gateExitCode 0, and gatePassed is true only for a
// COMPLETED campaign with a complete passing gate; a strict run of the same campaign reports exit 0 too.
func TestAdvisoryPassMirrored(t *testing.T) {
	body := `{"id":"cmp_1","state":"COMPLETED","verdict":"TESTED_PASS","summary":{"gate":{"passed":true,"exitCode":0,"mode":"strict","outcome":"TESTED_PASS"}}}`
	rl := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(body)) }))
	defer rl.Close()
	o := &Operator{RL: &RolloutLab{Base: rl.URL, Token: "svc", HTTP: rl.Client()}, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Now: time.Now}
	for _, pol := range []string{"strict", "advisory"} {
		var run Run
		run.Spec = RunSpec{Project: "demo", ReleaseID: "rel_1", SpecDigest: "sha256:aa", Policy: pol}
		run.Status = RunStatus{Phase: "Running", CampaignID: "cmp_1"}
		st := o.reconcileOne(context.Background(), run)
		if !st.GatePassed || st.GateExitCode != 0 {
			t.Fatalf("%s: gatePassed=%v exit=%d", pol, st.GatePassed, st.GateExitCode)
		}
	}
}
