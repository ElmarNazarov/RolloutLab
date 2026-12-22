package lab

import (
	"context"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/rolloutlab/rolloutlab/internal/domain"
	"github.com/rolloutlab/rolloutlab/internal/releases"
)

// kindImage returns the image ID in env, failing the test unless it names content by digest.
func kindImage(t *testing.T, env string) string {
	t.Helper()
	img := os.Getenv(env)
	if !digestImage(img) {
		t.Fatalf("%s %q is not an image ID", env, img)
	}
	return img
}

// Kind lab tests run only from scripts/dev/kind-e2e.sh against a disposable kind cluster
// (context kind-rolloutlab-*, loopback API server; ValidateKubeContext). They need:
//
//	ROLLOUTLAB_TEST_KIND=1, KUBECONFIG, ROLLOUTLAB_KIND_CONTEXT, ROLLOUTLAB_KIND_POSTGRES_IMAGE and
//	ROLLOUTLAB_KIND_FLYWAY_IMAGE (the postgres and flyway image IDs on the kind nodes, sha256:...);
//	TestKindLabFaultsKafkaMemcached also ROLLOUTLAB_KIND_KAFKA_IMAGE, ROLLOUTLAB_KIND_MEMCACHED_IMAGE
//	(image IDs on the nodes) and ROLLOUTLAB_KIND_PROXY_IMAGE (the RolloutLab image holding the delay
//	proxy); TestKindPinnedImageVolumes ROLLOUTLAB_KIND_VOLUME_IMAGE (an image ID with VOLUMEs and a
//	numeric non-root USER) and ROLLOUTLAB_KIND_VOLUME_PATHS (its VOLUME paths as read from the node's
//	image metadata, comma-separated).
//
// With ROLLOUTLAB_KIND_LAB_NODE_SELECTOR and ROLLOUTLAB_KIND_LAB_TOLERATIONS (the dedicated lab node of
// deploy/kind/kind-config.yaml) every kind test runs with dedicated sandbox nodes required, so all
// their lab pods must land on the lab node; TestKindDedicatedLabNodes needs them.
func kindRuntime(t *testing.T) *KubeRuntime {
	t.Helper()
	if os.Getenv("ROLLOUTLAB_TEST_KIND") != "1" {
		t.Skip("set ROLLOUTLAB_TEST_KIND=1 with a kind lab cluster (scripts/dev/kind-e2e.sh)")
	}
	o := KubeOptions{}
	if s := os.Getenv("ROLLOUTLAB_KIND_LAB_NODE_SELECTOR"); s != "" {
		var err error
		if o.NodeSelector, err = parseLabels("ROLLOUTLAB_KIND_LAB_NODE_SELECTOR", s); err != nil {
			t.Fatal(err)
		}
		if o.Tolerations, err = ParseTolerations(os.Getenv("ROLLOUTLAB_KIND_LAB_TOLERATIONS")); err != nil {
			t.Fatal(err)
		}
		o.RequireDedicatedNodes = true
	}
	k, err := NewKubeRuntimeFromKubeconfig(os.Getenv("KUBECONFIG"), os.Getenv("ROLLOUTLAB_KIND_CONTEXT"), o)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// RL-FR-35, RL-NFR-12, RL-T-29 (section 11: a namespace alone is not a security boundary): on the
// multi-node kind cluster every lab pod runs on the dedicated lab node and none on the control plane
// or the general worker; a lab whose node selector matches no node, and one whose labelled nodes are
// not tainted for the lab, are refused before any namespace is created; the lab node carries a
// fresh kubelet heartbeat, so a healthy lab is not reported lost.
func TestKindDedicatedLabNodes(t *testing.T) {
	k := kindRuntime(t)
	if !k.Opts.RequireDedicatedNodes {
		t.Fatal("set ROLLOUTLAB_KIND_LAB_NODE_SELECTOR and ROLLOUTLAB_KIND_LAB_TOLERATIONS (scripts/dev/kind-e2e.sh)")
	}
	img := kindImage(t, "ROLLOUTLAB_KIND_POSTGRES_IMAGE")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	m := Manifest{APIVersion: ManifestVersion, LabID: "kind-nodes-" + time.Now().Format("150405"), Project: "kind", LeaseSeconds: 900}
	m.Network.Internal = true
	m.Containers = []ContainerDecl{{Name: DBHost, Image: img, ImageRef: "postgres:17.6-bookworm", Role: "database", MemoryMB: 1024, CPUs: 1,
		Port: 5432, Tmpfs: []string{"/tmp"}, Command: []string{"postgres", "-c", "fsync=off"},
		Env: map[string]string{"POSTGRES_USER": DBUser, "POSTGRES_PASSWORD": LabSecretValue, "POSTGRES_DB": DBName}}}
	l, err := k.Up(ctx, m)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = k.Down(context.Background(), l) }()
	pods, err := k.Client.CoreV1().Pods(l.Network).List(ctx, metav1.ListOptions{})
	if err != nil || len(pods.Items) == 0 {
		t.Fatalf("lab pods: %v (%d)", err, len(pods.Items))
	}
	for _, p := range pods.Items {
		n, err := k.Client.CoreV1().Nodes().Get(ctx, p.Spec.NodeName, metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if !k.Opts.dedicatedNode(n) {
			t.Errorf("lab pod %s runs on %s (labels %v, taints %v), not a dedicated lab node", p.Name, n.Name, n.Labels, n.Spec.Taints)
		}
		t.Logf("lab pod %s on dedicated lab node %s", p.Name, n.Name)
	}
	if err := k.LabLost(ctx, l, true); err != nil {
		t.Fatalf("healthy lab reported lost: %v", err)
	}

	missing := *k
	missing.Opts.NodeSelector = map[string]string{"rolloutlab.io/lab-missing": "true"}
	m2 := m
	m2.LabID = m.LabID + "-x"
	if _, err := missing.Up(ctx, m2); domain.CodeOf(err) != domain.CodeUnsupported || !strings.Contains(err.Error(), "no node carries the lab node labels") {
		t.Fatalf("no lab node: %v", err)
	}
	untainted := *k
	untainted.Opts.Tolerations = []KubeToleration{{Key: "rolloutlab.io/other", Operator: "Exists", Effect: "NoSchedule"}}
	if _, err := untainted.Up(ctx, m2); domain.CodeOf(err) != domain.CodeUnsupported || !strings.Contains(err.Error(), "no NoSchedule/NoExecute taint the lab tolerates") {
		t.Fatalf("labelled node without a lab taint: %v", err)
	}
	if _, err := k.Client.CoreV1().Namespaces().Get(ctx, KubeNamespace(m2.LabID), metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Fatalf("a refused lab created its namespace: %v", err)
	}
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

// memcachedVersion sends "version" and "quit" to the memcached service from inside the memcached pod
// (busybox nc, fixed argv, the commands on stdin), so the request crosses the lab network and the
// delay proxy pod that holds the service's selector labels. The service is addressed by its
// namespace-qualified name: the bare name "memcached" is the pod's own hostname, which the kubelet
// maps to the pod's IP in /etc/hosts, so it would bypass the proxy. It returns the reply and how
// long the exec took.
func memcachedVersion(ctx context.Context, k *KubeRuntime, l *Lab, in *Instance, extra ...string) (string, time.Duration, error) {
	argv := append(append([]string{"nc"}, extra...), "memcached."+l.Network+".svc", strconv.Itoa(MemcachedPort))
	start := time.Now()
	r, err := k.Exec(ctx, l, in, argv, []byte("version\r\nquit\r\n"))
	took := time.Since(start)
	if err != nil {
		return "", took, err
	}
	return string(r.Stdout), took, nil
}

// RL-FR-35, RL-FR-16, RL-FR-17, RL-FR-19: on a real cluster the kube lab runs an apache/kafka
// broker and Memcached as restricted lab infrastructure (the broker answers its readiness probe and
// stores and serves a record), puts Memcached behind a delay proxy pod, adds latency to every chunk
// crossing it, stalls all traffic through it (mode stall) and releases it, partitions it (the
// cluster enforces the lab network policies) and heals it, then tears down.
func TestKindLabFaultsKafkaMemcached(t *testing.T) {
	k := kindRuntime(t)
	kafkaImg, mcImg := kindImage(t, "ROLLOUTLAB_KIND_KAFKA_IMAGE"), kindImage(t, "ROLLOUTLAB_KIND_MEMCACHED_IMAGE")
	k.Opts.ProxyImage = os.Getenv("ROLLOUTLAB_KIND_PROXY_IMAGE")
	if k.Opts.ProxyImage == "" {
		t.Fatal("ROLLOUTLAB_KIND_PROXY_IMAGE is required")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	m := Manifest{APIVersion: ManifestVersion, LabID: "kind-faults-" + time.Now().Format("150405"), Project: "kind", LeaseSeconds: 1200}
	m.Network.Internal = true
	m.Containers = []ContainerDecl{
		{Name: "kafka", Image: kafkaImg, ImageRef: "apache/kafka:3.9.0", Role: "broker", Engine: EngineKafka, Port: KafkaPort,
			MemoryMB: 1536, CPUs: 1, Env: kafkaEnv("kafka"), Tmpfs: append(append([]string{}, kafkaWritable...), kafkaNativeDir)},
		{Name: "memcached", Image: mcImg, ImageRef: "memcached:1.6-alpine", Role: "cache", Engine: EngineMemcached, Port: MemcachedPort,
			MemoryMB: 128, CPUs: 0.5, LatencyProxy: true},
	}
	l, err := k.Up(ctx, m)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = k.Down(context.Background(), l) }()

	// Kafka: the readiness probe answered during Up; the broker runs as its own non-root user and
	// stores and serves a record (fixed argv; the record on stdin).
	kafka := l.ByAlias("kafka")
	if kafka == nil {
		t.Fatal("no kafka instance")
	}
	if id, err := k.Exec(ctx, l, kafka, []string{"id", "-u"}, nil); err != nil || strings.TrimSpace(string(id.Stdout)) != strconv.FormatInt(kafkaIDs.UID, 10) {
		t.Fatalf("kafka runs as %q (%v)", id.Stdout, err)
	}
	heap := append([]string{"env"}, engineExecEnv(EngineKafka)...)
	bootstrap := "localhost:" + strconv.Itoa(KafkaPort)
	kexec := func(stdin string, argv ...string) string {
		t.Helper()
		r, err := k.Exec(ctx, l, kafka, append(append([]string{}, heap...), argv...), []byte(stdin))
		if err != nil || r.ExitCode != 0 {
			t.Fatalf("%v: %v %s %s", argv, err, r.Stdout, r.Stderr)
		}
		return string(r.Stdout)
	}
	kexec("", "/opt/kafka/bin/kafka-topics.sh", "--bootstrap-server", bootstrap, "--create", "--topic", "kind-lab", "--partitions", "1", "--replication-factor", "1")
	kexec("kind-lab-record\n", "/opt/kafka/bin/kafka-console-producer.sh", "--bootstrap-server", bootstrap, "--topic", "kind-lab")
	if out := kexec("", "/opt/kafka/bin/kafka-console-consumer.sh", "--bootstrap-server", bootstrap, "--topic", "kind-lab", "--from-beginning",
		"--max-messages", "1", "--timeout-ms", "60000"); !strings.Contains(out, "kind-lab-record") {
		t.Fatalf("consumed %q", out)
	}

	// Memcached behind its delay proxy pod: the proxy holds the in-lab name.
	mc := l.ByAlias("memcached")
	if mc == nil || mc.Proxy == nil || mc.ProxyError != "" {
		t.Fatalf("memcached not proxied: %+v", mc)
	}
	var base time.Duration
	deadline := time.Now().Add(time.Minute)
	for {
		out, took, err := memcachedVersion(ctx, k, l, mc)
		if err == nil && strings.Contains(out, "VERSION") {
			base = took
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("memcached never answered through its proxy: %q %v", out, err)
		}
		time.Sleep(time.Second)
	}
	// Delay: 1500 ms per direction, so one request/response adds at least 3 s; 2 s is asserted to
	// leave room for exec timing noise.
	if err := k.SetLatency(ctx, l, mc, 1500, 0); err != nil {
		t.Fatal(err)
	}
	out, took, err := memcachedVersion(ctx, k, l, mc)
	if err != nil || !strings.Contains(out, "VERSION") || took < base+2*time.Second {
		t.Fatalf("with 1500 ms latency: %q in %s (baseline %s), %v", out, took, base, err)
	}
	if err := k.SetLatency(ctx, l, mc, 0, 0); err != nil {
		t.Fatal(err)
	}
	// Stall: nothing comes back while the proxy holds the traffic (nc gives up after 3 s idle);
	// after the release the name answers again.
	if err := k.Freeze(ctx, l, mc); err != nil {
		t.Fatal(err)
	}
	out, took, err = memcachedVersion(ctx, k, l, mc, "-w", "3")
	if strings.Contains(out, "VERSION") || took < 3*time.Second {
		t.Fatalf("during the stall: %q in %s (%v)", out, took, err)
	}
	if err := k.Thaw(ctx, l, mc); err != nil {
		t.Fatal(err)
	}
	if out, _, err := memcachedVersion(ctx, k, l, mc); err != nil || !strings.Contains(out, "VERSION") {
		t.Fatalf("after the release: %q %v", out, err)
	}
	// Partition: the cluster's network policy enforcement cuts the pod and its proxy from the lab
	// network (default deny, no DNS); healing reconnects them. Policies apply asynchronously, so
	// each state is awaited for a bounded time.
	if err := k.Partition(ctx, l, mc); err != nil {
		t.Fatal(err)
	}
	awaitReply := func(want bool, what string) {
		t.Helper()
		deadline := time.Now().Add(45 * time.Second)
		for {
			out, _, _ := memcachedVersion(ctx, k, l, mc, "-w", "3")
			if strings.Contains(out, "VERSION") == want {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s: reply %q", what, out)
			}
			time.Sleep(time.Second)
		}
	}
	awaitReply(false, "partitioned memcached still answers: network policies are not enforced")
	if err := k.Heal(ctx, l, mc); err != nil {
		t.Fatal(err)
	}
	awaitReply(true, "healed memcached does not answer")
	if err := k.Down(ctx, l); err != nil {
		t.Fatal(err)
	}
}

// RL-FR-35, RL-FR-11: VOLUME paths read from the node's image metadata and recorded with the pin are
// writable size-capped directories in the kube lab, while the root filesystem stays read-only.
func TestKindPinnedImageVolumes(t *testing.T) {
	k := kindRuntime(t)
	img := kindImage(t, "ROLLOUTLAB_KIND_VOLUME_IMAGE")
	var vols []releases.PinnedVolume
	for _, p := range strings.Split(os.Getenv("ROLLOUTLAB_KIND_VOLUME_PATHS"), ",") {
		if p = strings.TrimSpace(p); p != "" {
			vols = append(vols, releases.PinnedVolume{Path: p})
		}
	}
	if len(vols) == 0 {
		t.Fatal("ROLLOUTLAB_KIND_VOLUME_PATHS is empty: the volume image declares no VOLUME")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	m := Manifest{APIVersion: ManifestVersion, LabID: "kind-vol-" + time.Now().Format("150405"), Project: "kind", LeaseSeconds: 900}
	m.Network.Internal = true
	m.Containers = []ContainerDecl{{Name: "volapp", Image: img, ImageRef: "rolloutlab-kind/volume-app:e2e", Role: "service", Service: "volapp",
		Version: FixedVersion, MemoryMB: 128, CPUs: 0.5, Command: []string{"sleep", "3600"}, ImageVolumes: vols, ImageVolumesPinned: true}}
	l, err := k.Up(ctx, m)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = k.Down(context.Background(), l) }()
	in := l.ByAlias("volapp")
	if in == nil {
		t.Fatal("no volapp instance")
	}
	for _, v := range vols {
		if r, err := k.Exec(ctx, l, in, []string{"touch", v.Path + "/rolloutlab-probe"}, nil); err != nil || r.ExitCode != 0 {
			t.Fatalf("VOLUME %s not writable: %v %+v", v.Path, err, r)
		}
	}
	if r, err := k.Exec(ctx, l, in, []string{"touch", "/etc/rolloutlab-probe"}, nil); err != nil || r.ExitCode == 0 {
		t.Fatalf("root filesystem is writable: %v %+v", err, r)
	}
}
