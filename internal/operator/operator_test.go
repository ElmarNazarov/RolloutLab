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
				"resultDigest": "sha256:ev", "summary": map[string]any{"gate": map[string]any{"passed": state == "COMPLETED", "exitCode": 0}}})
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
