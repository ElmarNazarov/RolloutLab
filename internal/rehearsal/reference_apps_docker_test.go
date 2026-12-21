package rehearsal

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/rolloutlab/rolloutlab/internal/inventory"
	"github.com/rolloutlab/rolloutlab/internal/lab"
	"github.com/rolloutlab/rolloutlab/internal/oracle"
	"github.com/rolloutlab/rolloutlab/internal/releases"
	"github.com/rolloutlab/rolloutlab/internal/workload"
)

// referenceEnv prepares a lab rehearsal of a reference project under examples/ (built images from
// `just reference-images`). The release's contracts count as approved, as after review.
func referenceEnv(t *testing.T, dir string) *Env {
	t.Helper()
	return projectEnv(t, "../../examples/"+dir, "reference image missing (just reference-images): ")
}

// projectEnv prepares a lab rehearsal of the project in dir (release.yaml) with locally built
// images; missingImage prefixes the skip message when one is absent.
func projectEnv(t *testing.T, dir, missingImage string) *Env {
	t.Helper()
	if os.Getenv("ROLLOUTLAB_TEST_DOCKER") != "1" {
		t.Skip("set ROLLOUTLAB_TEST_DOCKER=1 with a docker socket to run lab rehearsals")
	}
	rt, err := lab.NewDockerRuntime()
	if err != nil {
		t.Fatal(err)
	}
	reg, err := releases.LoadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	spec := reg.Releases["release.yaml"]
	approved := map[string]bool{}
	for _, id := range spec.Contracts {
		approved[id] = true
	}
	inv, err := inventory.Build(reg, spec, inventory.Options{ApprovedContracts: approved})
	if err != nil {
		t.Fatal(err)
	}
	imgs := map[string]string{}
	for _, im := range reg.Project.Images {
		ii, err := rt.C.ImageInspect(context.Background(), im.Image)
		if err != nil {
			t.Skip(missingImage, err)
		}
		imgs[im.Image] = ii.ID
	}
	env, excluded, _, err := NewEnv(EnvInput{Registry: reg, Spec: spec, Inventory: inv, Runtime: rt, Images: imgs, LeaseSeconds: 900})
	if err != nil {
		t.Fatal(err)
	}
	if len(excluded) != 0 {
		t.Fatalf("excluded: %v", excluded)
	}
	env.Workload.Schedule.PerStep = 6
	env.Workload.Schedule.MaxRPS = 0
	return env
}

func logCheckpoints(t *testing.T, tr *Trace) {
	t.Helper()
	for _, c := range tr.Checkpoints {
		t.Logf("cp %d %s: %+v", c.AfterSteps, c.Phase, c.Results)
	}
}

// RL-FR-12, RL-T-11, RL-T-12: the NestJS reference app rehearses the warehouse release like the
// FastAPI one: the expand / roll / backfill / contract order passes in the lab with old and new
// replicas serving traffic, and the pull request's migrate-first order is observed unsafe.
func TestDockerNestJSReferenceRehearsal(t *testing.T) {
	env := referenceEnv(t, "warehouse-nestjs")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	tr := env.Run(ctx, best, RunOptions{LabID: labID("t-nest-best-")})
	if st := tr.Status(); st != oracle.Pass {
		logCheckpoints(t, tr)
		t.Fatalf("best plan: %s infra=%s failure=%s", st, tr.InfraError, tr.Failure)
	}
	pr := env.Run(ctx, env.Spec.Candidates[0].Actions, RunOptions{LabID: labID("t-nest-pr-"), StopOnFail: true})
	if st := pr.Status(); st != oracle.Fail {
		t.Fatalf("pr-author order: %s infra=%s", st, pr.InfraError)
	}
}

// goBest rolls the API and the worker before the backfill, so no old writer of orders.status is
// left when the backfill completes and the contract migration drops the column. Every project with
// a worker (Go RabbitMQ, Go Kafka, NestJS) is planned to this order.
var goBest = []string{"migrate:expand_orders", "deploy:api", "deploy:api", "deploy:worker", "migrate:populate_shipping_status", "migrate:remove_old_status"}

// RL-FR-12, RL-FR-16, RL-T-11, RL-T-12: the Go net/http reference app and its RabbitMQ worker
// rehearse the warehouse release in a compose-pg-rabbitmq lab: OrderCreated.v1 events (with
// duplicates, which the contract allows) are consumed by old and new workers while old and new API
// replicas serve traffic; the planned order passes and the pull request's order is observed unsafe.
func TestDockerGoReferenceRehearsal(t *testing.T) {
	env := referenceEnv(t, "warehouse-go")
	if rt := env.Runtime.(*lab.DockerRuntime); rt.Self == "" {
		t.Skip("must run inside a container attached to lab networks")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	tr := env.Run(ctx, goBest, RunOptions{LabID: labID("t-go-best-")})
	if st := tr.Status(); st != oracle.Pass {
		logCheckpoints(t, tr)
		t.Fatalf("best plan: %s infra=%s failure=%s", st, tr.InfraError, tr.Failure)
	}
	published := 0
	for _, o := range tr.Outcomes {
		if o.Kind == "publish" {
			if o.Class != workload.OK {
				t.Fatalf("publish outcome %+v", o)
			}
			published++
		}
	}
	if published == 0 {
		t.Fatal("no OrderCreated.v1 event was published to the worker")
	}
	pr := env.Run(ctx, env.Spec.Candidates[0].Actions, RunOptions{LabID: labID("t-go-pr-"), StopOnFail: true})
	if st := pr.Status(); st != oracle.Fail {
		t.Fatalf("pr-author order: %s infra=%s", st, pr.InfraError)
	}
	cp, r, _ := pr.FirstFailure()
	t.Logf("pr-author first failure after %d steps: %s %s", cp.AfterSteps, r.Invariant, r.Detail)
}

// RL-FR-12, RL-FR-16, RL-T-11, RL-T-12: the Go Kafka variant rehearses the same release in a
// compose-pg-kafka lab: OrderCreated.v1 events (JSON, keyed by order id, duplicates allowed) are
// produced to a three-partition topic and consumed by the old and new worker in one consumer group
// that commits offsets only after the write. The planned order passes with every window's lag back
// at zero (events-consumed-v1), and the pull request's migrate-first order is observed unsafe.
func TestDockerGoKafkaReferenceRehearsal(t *testing.T) {
	env := referenceEnv(t, "warehouse-go-kafka")
	if rt := env.Runtime.(*lab.DockerRuntime); rt.Self == "" {
		t.Skip("must run inside a container attached to lab networks")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	tr := env.Run(ctx, goBest, RunOptions{LabID: labID("t-gokafka-best-")})
	if st := tr.Status(); st != oracle.Pass {
		logCheckpoints(t, tr)
		t.Fatalf("best plan: %s infra=%s failure=%s", st, tr.InfraError, tr.Failure)
	}
	published := 0
	for _, o := range tr.Outcomes {
		if o.Kind == "publish" {
			if o.Class != workload.OK {
				t.Fatalf("publish outcome %+v", o)
			}
			published++
		}
	}
	if published == 0 {
		t.Fatal("no OrderCreated.v1 event was produced to the worker's topic")
	}
	lagChecked := 0
	for _, c := range tr.Checkpoints {
		for _, r := range c.Results {
			if r.Invariant == "events-consumed-v1" {
				if r.Status != oracle.Pass {
					t.Fatalf("cp %d: %+v", c.AfterSteps, r)
				}
				lagChecked++
			}
		}
	}
	if lagChecked == 0 {
		t.Fatal("consumer-group lag was never judged")
	}
	pr := env.Run(ctx, env.Spec.Candidates[0].Actions, RunOptions{LabID: labID("t-gokafka-pr-"), StopOnFail: true})
	if st := pr.Status(); st != oracle.Fail {
		t.Fatalf("pr-author order: %s infra=%s", st, pr.InfraError)
	}
	cp, r, _ := pr.FirstFailure()
	t.Logf("pr-author first failure after %d steps: %s %s", cp.AfterSteps, r.Invariant, r.Detail)
}

// RL-FR-12, RL-FR-16, RL-T-11, RL-T-12: the NestJS worker project rehearses the warehouse release in
// a compose-pg-rabbitmq lab: OrderCreated.v1 events (duplicates allowed) are consumed by the old and
// new NestJS worker (amqplib, manual acks, readiness on 8081) while old and new NestJS API replicas
// serve traffic; the planned order passes and the pull request's order is observed unsafe.
func TestDockerNestJSWorkerRehearsal(t *testing.T) {
	env := referenceEnv(t, "warehouse-nestjs-worker")
	if rt := env.Runtime.(*lab.DockerRuntime); rt.Self == "" {
		t.Skip("must run inside a container attached to lab networks")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	tr := env.Run(ctx, goBest, RunOptions{LabID: labID("t-nestw-best-")})
	if st := tr.Status(); st != oracle.Pass {
		logCheckpoints(t, tr)
		t.Fatalf("best plan: %s infra=%s failure=%s", st, tr.InfraError, tr.Failure)
	}
	published := 0
	for _, o := range tr.Outcomes {
		if o.Kind == "publish" {
			if o.Class != workload.OK {
				t.Fatalf("publish outcome %+v", o)
			}
			published++
		}
	}
	if published == 0 {
		t.Fatal("no OrderCreated.v1 event was published to the NestJS worker")
	}
	pr := env.Run(ctx, env.Spec.Candidates[0].Actions, RunOptions{LabID: labID("t-nestw-pr-"), StopOnFail: true})
	if st := pr.Status(); st != oracle.Fail {
		t.Fatalf("pr-author order: %s infra=%s", st, pr.InfraError)
	}
	cp, r, _ := pr.FirstFailure()
	t.Logf("pr-author first failure after %d steps: %s %s", cp.AfterSteps, r.Invariant, r.Detail)
}
