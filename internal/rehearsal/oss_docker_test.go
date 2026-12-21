package rehearsal

import (
	"context"
	"testing"
	"time"

	"github.com/rolloutlab/rolloutlab/internal/oracle"
)

// RolloutBench OSS scenarios at rehearsal level (benchmarks/oss, harness images from
// benchmarks/oss/build-images.sh): the orders a team would naturally pick are run against real
// containers, so "unsafe" and "no rolling order" are observed, not only modelled.

// ossEnv prepares a lab rehearsal of a scenario under benchmarks/oss.
func ossEnv(t *testing.T, dir string) *Env {
	t.Helper()
	return projectEnv(t, "../../benchmarks/oss/"+dir, "scenario image missing (benchmarks/oss/build-images.sh): ")
}

// ossRun runs one order and logs its first failure.
func ossRun(t *testing.T, env *Env, name string, actions []string) *Trace {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	tr := env.Run(ctx, actions, RunOptions{LabID: labID("t-oss-" + name + "-"), StopOnFail: true})
	if cp, r, ok := tr.FirstFailure(); ok {
		t.Logf("%s: first failure after %d steps (%s): %s %s", name, cp.AfterSteps, cp.Phase, r.Invariant, r.Detail)
	}
	return tr
}

// RL-T-08, RL-T-11, RL-NFR-06: umami v2.10.2 -> v2.11.0. The upstream order (the v2.11.0 container
// runs the whole 05_add_visit_id migration, then the replicas roll) fails while v2.10.2 replicas
// still insert page views without visit_id; expand, roll, backfill, SET NOT NULL passes.
func TestDockerOSSUmamiRehearsal(t *testing.T) {
	env := ossEnv(t, "umami-visit-id")
	best := []string{"migrate:add_visit_id", "deploy:api", "deploy:api", "migrate:backfill_visit_id", "migrate:visit_id_not_null"}
	if tr := ossRun(t, env, "umami-best", best); tr.Status() != oracle.Pass {
		logCheckpoints(t, tr)
		t.Fatalf("best order: %s infra=%s failure=%s", tr.Status(), tr.InfraError, tr.Failure)
	}
	if tr := ossRun(t, env, "umami-pr", env.Spec.Candidates[0].Actions); tr.Status() != oracle.Fail {
		t.Fatalf("upstream order: %s infra=%s", tr.Status(), tr.InfraError)
	}
}

// RL-T-08, RL-NFR-06: miniflux API keys as SHA-256 digests. Both natural orders fail: migrating
// first breaks the old replicas (api_keys.token is dropped under them), rolling first breaks the
// new replicas (they insert no token while api_keys.token is still NOT NULL). With these statements
// there is no rolling order; the model reports CODE_CHANGE_REQUIRED.
func TestDockerOSSMinifluxRehearsal(t *testing.T) {
	env := ossEnv(t, "miniflux-api-key-hash")
	if tr := ossRun(t, env, "miniflux-pr", env.Spec.Candidates[0].Actions); tr.Status() != oracle.Fail {
		t.Fatalf("migrate-first order: %s infra=%s", tr.Status(), tr.InfraError)
	}
	rollFirst := []string{"deploy:api", "deploy:api", "migrate:add_token_hash", "migrate:backfill_token_hash", "migrate:token_hash_not_null", "migrate:drop_token"}
	if tr := ossRun(t, env, "miniflux-roll", rollFirst); tr.Status() != oracle.Fail {
		t.Fatalf("roll-first order: %s infra=%s", tr.Status(), tr.InfraError)
	}
}

// RL-T-08, RL-NFR-06: supabase auth identities.id -> provider_id. Migrating first breaks the
// v2.115.1 replicas (they insert the provider subject into the new uuid id and leave provider_id
// NULL); rolling first breaks v2.116.0 (provider_id does not exist yet).
func TestDockerOSSSupabaseAuthRehearsal(t *testing.T) {
	env := ossEnv(t, "supabase-auth-identity-pk")
	if tr := ossRun(t, env, "auth-pr", env.Spec.Candidates[0].Actions); tr.Status() != oracle.Fail {
		t.Fatalf("migrate-first order: %s infra=%s", tr.Status(), tr.InfraError)
	}
	if tr := ossRun(t, env, "auth-roll", []string{"deploy:api", "deploy:api", "migrate:identities_provider_id"}); tr.Status() != oracle.Fail {
		t.Fatalf("roll-first order: %s infra=%s", tr.Status(), tr.InfraError)
	}
}
