package api

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/rolloutlab/rolloutlab/internal/app"
	"github.com/rolloutlab/rolloutlab/internal/auth"
	"github.com/rolloutlab/rolloutlab/internal/bundle"
	"github.com/rolloutlab/rolloutlab/internal/campaign"
	"github.com/rolloutlab/rolloutlab/internal/compiler"
	"github.com/rolloutlab/rolloutlab/internal/storage"
)

// TestMetadataReadLoad is the RL-NFR-07 load test: 50 concurrent clients read campaign metadata
// (project, campaign list, campaign, gate, candidates, coverage, result, audit) for a fixed time and
// the p95 latency must stay at or below 500 ms. Artifact transfer (bundle download) is measured
// separately and not part of the target. It runs on PostgreSQL when ROLLOUTLAB_TEST_PG_DSN is set
// (the persistent profile), else on the file store. Gated by ROLLOUTLAB_TEST_LOAD=1.
func TestMetadataReadLoad(t *testing.T) {
	if os.Getenv("ROLLOUTLAB_TEST_LOAD") != "1" {
		t.Skip("set ROLLOUTLAB_TEST_LOAD=1")
	}
	bin, err := compiler.FindPlanner()
	if err != nil {
		t.Skip("planner binary not built")
	}
	ctx := context.Background()
	var st storage.Store
	profile := "file store"
	if dsn := os.Getenv("ROLLOUTLAB_TEST_PG_DSN"); dsn != "" {
		if err := storage.Migrate(ctx, dsn); err != nil {
			t.Fatal(err)
		}
		pg, err := storage.NewPGStore(ctx, dsn)
		if err != nil {
			t.Fatal(err)
		}
		st, profile = pg, "PostgreSQL"
	} else {
		st, _ = storage.NewMemStore(filepath.Join(t.TempDir(), "state.json"))
	}
	defer st.Close()
	cas, _ := storage.NewFSCAS(t.TempDir())
	signer, _ := bundle.LoadOrCreateSigner(filepath.Join(t.TempDir(), "k"))
	eng := &campaign.Engine{Store: st, CAS: cas, Planner: &compiler.Planner{Binary: bin, Timeout: time.Minute}, Signer: signer, Worker: "w", WorkDir: t.TempDir(), Version: "test"}
	as := &auth.Service{Store: st}
	a := &app.App{Auth: as, Engine: eng, Store: st, RegistryRoots: []string{"../../examples"}, Version: "test"}
	s := &Server{App: a, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), SSEPoll: time.Second}
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()
	e := &env{srv: srv, eng: eng, app: a, tokens: map[string]string{}}
	project := "demo-order"
	for _, u := range []string{"owner", "reviewer"} {
		tok, _, err := as.CreatePrincipal(ctx, auth.Principal{Kind: "user", Subject: u + "-" + project + "@example.test", Name: u}, time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		e.tokens[u] = tok
	}
	resp, m := e.do(t, "owner", "POST", "/v1/projects", map[string]any{"id": project, "name": "Load", "registryPath": "../../examples/warehouse"})
	expect(t, resp, m, 201)
	resp, m = e.do(t, "owner", "PUT", "/v1/projects/"+project+"/members/reviewer-"+project+"@example.test", map[string]any{"role": "reviewer"})
	expect(t, resp, m, 200)
	resp, m = e.do(t, "owner", "POST", "/v1/projects/"+project+"/releases", map[string]any{"specFile": "release.yaml"})
	expect(t, resp, m, 201)
	rel := m["id"].(string)
	// A handful of finished campaigns so list, result and gate reads have real documents.
	var cids []string
	for i := 0; i < 5; i++ {
		resp, m = e.do(t, "owner", "POST", "/v1/projects/"+project+"/releases/"+rel+"/campaigns", map[string]any{"mode": "model"}, "Idempotency-Key", fmt.Sprintf("load-%d", i))
		expect(t, resp, m, 201)
		cid := m["id"].(string)
		pending, _ := m["pendingApproval"].([]any)
		for _, p := range pending {
			pm := p.(map[string]any)
			resp, m = e.do(t, "reviewer", "POST", "/v1/projects/"+project+"/campaigns/"+cid+"/approvals", map[string]any{"resource": pm["resource"], "digest": pm["digest"]})
			expect(t, resp, m, 200)
		}
		if _, err := eng.RunToCompletion(ctx, project, cid); err != nil {
			t.Fatal(err)
		}
		cids = append(cids, cid)
	}
	paths := []string{"", "/campaigns", "/audit"}
	for _, c := range cids {
		for _, suffix := range []string{"", "/gate", "/candidates", "/coverage", "/results"} {
			paths = append(paths, "/campaigns/"+c+suffix)
		}
	}

	const clients = 50
	dur := 20 * time.Second
	if d, err := time.ParseDuration(os.Getenv("ROLLOUTLAB_LOAD_DURATION")); err == nil && d > 0 {
		dur = d
	}
	client := &http.Client{Transport: &http.Transport{MaxIdleConnsPerHost: clients, MaxConnsPerHost: clients}, Timeout: 10 * time.Second}
	var mu sync.Mutex
	var lat []time.Duration
	errs := 0
	deadline := time.Now().Add(dur)
	var wg sync.WaitGroup
	for w := 0; w < clients; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			tok := e.tokens[[]string{"owner", "reviewer"}[w%2]]
			var local []time.Duration
			bad := 0
			for i := w; time.Now().Before(deadline); i++ {
				req, _ := http.NewRequest("GET", srv.URL+"/v1/projects/"+project+paths[i%len(paths)], nil)
				req.Header.Set("Authorization", "Bearer "+tok)
				t0 := time.Now()
				r, err := client.Do(req)
				if err == nil {
					_, _ = io.Copy(io.Discard, r.Body)
					r.Body.Close()
				}
				local = append(local, time.Since(t0))
				if err != nil || r.StatusCode != 200 {
					bad++
				}
			}
			mu.Lock()
			lat = append(lat, local...)
			errs += bad
			mu.Unlock()
		}(w)
	}
	wg.Wait()
	slices.Sort(lat)
	pct := func(p float64) time.Duration { return lat[min(len(lat)-1, int(float64(len(lat))*p))] }
	p50, p95, p99 := pct(0.50), pct(0.95), pct(0.99)
	rps := float64(len(lat)) / dur.Seconds()
	t.Logf("RL-NFR-07 load: %s, %d clients, %s, %d requests (%.0f req/s), errors %d, p50 %s, p95 %s, p99 %s, max %s",
		profile, clients, dur, len(lat), rps, errs, p50, p95, p99, lat[len(lat)-1])
	if out := os.Getenv("ROLLOUTLAB_LOAD_REPORT"); out != "" {
		_ = os.WriteFile(out, []byte(fmt.Sprintf("profile=%s clients=%d duration=%s requests=%d rps=%.0f errors=%d p50=%s p95=%s p99=%s max=%s\n",
			profile, clients, dur, len(lat), rps, errs, p50, p95, p99, lat[len(lat)-1])), 0o644)
	}
	if errs > 0 {
		t.Fatalf("%d failed requests", errs)
	}
	if p95 > 500*time.Millisecond {
		t.Fatalf("p95 %s exceeds 500ms", p95)
	}
}
