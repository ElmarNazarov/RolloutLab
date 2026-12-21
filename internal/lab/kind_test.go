package lab

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// Kind lab tests run only from scripts/dev/kind-e2e.sh against a disposable kind cluster
// (context kind-rolloutlab-*, loopback API server; ValidateKubeContext). They need:
//
//	ROLLOUTLAB_TEST_KIND=1, KUBECONFIG, ROLLOUTLAB_KIND_CONTEXT, ROLLOUTLAB_KIND_POSTGRES_IMAGE and
//	ROLLOUTLAB_KIND_FLYWAY_IMAGE (the postgres and flyway image IDs on the kind nodes, sha256:...).
func kindRuntime(t *testing.T) *KubeRuntime {
	t.Helper()
	if os.Getenv("ROLLOUTLAB_TEST_KIND") != "1" {
		t.Skip("set ROLLOUTLAB_TEST_KIND=1 with a kind lab cluster (scripts/dev/kind-e2e.sh)")
	}
	k, err := NewKubeRuntimeFromKubeconfig(os.Getenv("KUBECONFIG"), os.Getenv("ROLLOUTLAB_KIND_CONTEXT"), KubeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// RL-FR-35, RL-FR-11: a real API server admits every rendered lab object (namespace with
// restricted Pod Security enforced, policies, quota, pods, services) and rejects a pod that
// violates restricted, so enforcement is really on.
func TestKindAdmitsRestrictedLabObjects(t *testing.T) {
	k := kindRuntime(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	m := warehouseManifest(t)
	m.LabID = "kind-admission-" + time.Now().Format("150405")
	objs, err := KubeObjects(m, map[string]int{"api-old": 2, "api-new": 1})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := k.create(ctx, objs[0]); err != nil {
		t.Fatal(err)
	}
	ns := KubeNamespace(m.LabID)
	t.Cleanup(func() { _ = k.Down(context.Background(), &Lab{ID: m.LabID, Network: ns}) })
	dry := metav1.CreateOptions{DryRun: []string{metav1.DryRunAll}}
	for _, o := range objs[1:] {
		if err := k.createWith(ctx, o, dry); err != nil {
			t.Errorf("%v %v refused: %v", o["kind"], o["metadata"].(obj)["name"], err)
		}
	}
	root := int64(0)
	priv := true
	bad := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "privileged", Namespace: ns},
		Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "main", Image: m.Containers[0].Image,
			SecurityContext: &corev1.SecurityContext{Privileged: &priv, RunAsUser: &root}}}}}
	_, err = k.Client.CoreV1().Pods(ns).Create(ctx, bad, dry)
	if !apierrors.IsForbidden(err) || !strings.Contains(err.Error(), "PodSecurity") {
		t.Fatalf("privileged pod not refused by restricted Pod Security: %v", err)
	}
}

// RL-FR-35, RL-FR-11: the kube lab starts PostgreSQL as its configured non-root user on a
// read-only root filesystem, probes it through pods/exec, partitions and heals it and tears the
// namespace down.
func TestKindLabLifecycle(t *testing.T) {
	k := kindRuntime(t)
	img := os.Getenv("ROLLOUTLAB_KIND_POSTGRES_IMAGE")
	if !digestImage(img) {
		t.Fatalf("ROLLOUTLAB_KIND_POSTGRES_IMAGE %q is not an image ID", img)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	m := Manifest{APIVersion: ManifestVersion, LabID: "kind-life-" + time.Now().Format("150405"), Project: "kind", LeaseSeconds: 900}
	m.Network.Internal = true
	m.Containers = []ContainerDecl{{Name: DBHost, Image: img, ImageRef: "postgres:17.6-bookworm", Role: "database", MemoryMB: 1024, CPUs: 1,
		Port: 5432, Tmpfs: []string{"/tmp"}, Command: []string{"postgres", "-c", "fsync=off"},
		Env: map[string]string{"POSTGRES_USER": DBUser, "POSTGRES_PASSWORD": LabSecretValue, "POSTGRES_DB": DBName}}}
	l, err := k.Up(ctx, m)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = k.Down(context.Background(), l) }()
	db := l.ByRole("database")
	r, err := k.Exec(ctx, l, db, []string{"psql", "-h", "127.0.0.1", "-U", DBUser, "-d", DBName, "-tAc", "select current_user"}, nil)
	if err != nil || r.ExitCode != 0 || strings.TrimSpace(string(r.Stdout)) != DBUser {
		t.Fatalf("query: %v %+v", err, r)
	}
	id, err := k.Exec(ctx, l, db, []string{"id", "-u"}, nil)
	if err != nil || strings.TrimSpace(string(id.Stdout)) != "999" {
		t.Fatalf("database runs as %q (%v), want the configured uid 999", id.Stdout, err)
	}
	w, err := k.Exec(ctx, l, db, []string{"touch", "/etc/rolloutlab-probe"}, nil)
	if err != nil || w.ExitCode == 0 {
		t.Fatalf("root filesystem is writable: %v %+v", err, w)
	}
	if err := k.Partition(ctx, l, db); err != nil {
		t.Fatal(err)
	}
	if err := k.Heal(ctx, l, db); err != nil {
		t.Fatal(err)
	}
	if err := k.Down(ctx, l); err != nil {
		t.Fatal(err)
	}
}

// RL-FR-13, RL-FR-35: Flyway runs against the kube lab's PostgreSQL in a restricted runner pod
// admitted by the real API server: a migration applies, a broken one is a failed step, the runner
// reaches nothing but the lab database (a job aimed at the cluster API name fails), and no runner
// pod or policy is left. Needs ROLLOUTLAB_KIND_FLYWAY_IMAGE (the flyway image ID on the kind nodes).
func TestKindMigrationRunner(t *testing.T) {
	k := kindRuntime(t)
	pg, fw := os.Getenv("ROLLOUTLAB_KIND_POSTGRES_IMAGE"), os.Getenv("ROLLOUTLAB_KIND_FLYWAY_IMAGE")
	if !digestImage(pg) || !digestImage(fw) {
		t.Fatalf("ROLLOUTLAB_KIND_POSTGRES_IMAGE %q and ROLLOUTLAB_KIND_FLYWAY_IMAGE %q must be image IDs", pg, fw)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
	defer cancel()
	m := Manifest{APIVersion: ManifestVersion, LabID: "kind-mig-" + time.Now().Format("150405"), Project: "kind", LeaseSeconds: 900}
	m.Network.Internal = true
	m.Containers = []ContainerDecl{{Name: DBHost, Image: pg, ImageRef: "postgres:17.6-bookworm", Role: "database", Engine: EnginePostgres, MemoryMB: 1024, CPUs: 1,
		Port: 5432, Tmpfs: []string{"/tmp"}, Command: []string{"postgres", "-c", "fsync=off"},
		Env: map[string]string{"POSTGRES_USER": DBUser, "POSTGRES_PASSWORD": LabSecretValue, "POSTGRES_DB": DBName}}}
	l, err := k.Up(ctx, m)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = k.Down(context.Background(), l) }()
	db := l.ByRole("database")
	if r, err := k.Exec(ctx, l, db, []string{"psql", "-h", "127.0.0.1", "-U", DBUser, "-d", DBName, "-c", "CREATE TABLE orders (id bigint PRIMARY KEY)"}, nil); err != nil || r.ExitCode != 0 {
		t.Fatalf("seed: %v %+v", err, r)
	}
	job := func(host, file, sql, version string) ToolJob {
		return ToolJob{Tool: ToolFlyway, Image: fw, Env: FlywayEnv(), Files: map[string][]byte{"sql/" + file: []byte(sql)}, Steps: FlywaySteps(EnginePostgres, host, version)}
	}
	res, err := k.RunTool(ctx, l, job(db.Host, "V1__add.sql", "ALTER TABLE orders ADD COLUMN status text;\n", "1"))
	if err != nil || !res.OK {
		t.Fatalf("flyway in the kube lab: %v %+v", err, res)
	}
	r, err := k.Exec(ctx, l, db, []string{"psql", "-h", "127.0.0.1", "-U", DBUser, "-d", DBName, "-tAc", "SELECT count(*) FROM information_schema.columns WHERE table_name = 'orders' AND column_name = 'status'"}, nil)
	if err != nil || strings.TrimSpace(string(r.Stdout)) != "1" {
		t.Fatalf("migration not applied: %v %+v", err, r)
	}
	if res, err = k.RunTool(ctx, l, job(db.Host, "V2__broken.sql", "ALTER TABLE orders DROP COLUMN no_such_column;\n", "2")); err != nil || res.OK {
		t.Fatalf("broken migration: %v %+v", err, res)
	}
	if res, err = k.RunTool(ctx, l, job("kubernetes.default.svc", "V3__x.sql", "SELECT 1;\n", "3")); err != nil || res.OK {
		t.Fatalf("runner reached a host other than the lab database: %v %+v", err, res)
	}
	pods, _ := k.Client.CoreV1().Pods(l.Network).List(ctx, metav1.ListOptions{LabelSelector: LabelRole + "=migration"})
	pols, _ := k.Client.NetworkingV1().NetworkPolicies(l.Network).List(ctx, metav1.ListOptions{LabelSelector: LabelRole + "=migration"})
	if len(pods.Items) != 0 || len(pols.Items) != 0 {
		t.Fatalf("runner leftovers: %d pods, %d policies", len(pods.Items), len(pols.Items))
	}
}
