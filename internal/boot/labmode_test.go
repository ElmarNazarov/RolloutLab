package boot

import (
	"context"
	"errors"
	"strings"
	"testing"

	"k8s.io/client-go/kubernetes/fake"

	"github.com/rolloutlab/rolloutlab/internal/lab"
)

// RL-FR-35: ROLLOUTLAB_LAB_MODE=kube makes the worker drive labs in its own cluster with the
// server-side options; a kube lab that cannot be built fails Open instead of silently running
// model-only, and an unknown mode is refused.
func TestLabModeKube(t *testing.T) {
	t.Setenv("ROLLOUTLAB_DATABASE_URL", "")
	t.Setenv("ROLLOUTLAB_DATABASE_URL_FILE", "")
	t.Setenv("ROLLOUTLAB_TRUSTED_KEYS", "")
	t.Setenv("ROLLOUTLAB_LAB_RUNTIME", "")
	t.Setenv("ROLLOUTLAB_LAB_MODE", "kube")
	t.Setenv("ROLLOUTLAB_KUBE_WORKER_NAMESPACE", "rolloutlab")
	t.Setenv("ROLLOUTLAB_KUBE_IMAGE_USERS", "postgres=70:70")
	prev := newKubeLab
	t.Cleanup(func() { newKubeLab = prev })
	var got lab.KubeOptions
	newKubeLab = func(o lab.KubeOptions) (*lab.KubeRuntime, error) {
		got = o
		return &lab.KubeRuntime{Client: fake.NewSimpleClientset(), Opts: o}, nil
	}
	p, err := Open(context.Background(), Config{DataDir: t.TempDir(), PlannerPath: "/nonexistent"})
	if p == nil {
		t.Fatal(err)
	}
	rt, lerr := p.labRuntime()
	ok, detail := p.LabStatus()
	reaper := p.LabReaper()
	appRuntime := p.App.LabRuntime
	_ = p.Close()
	if appRuntime != "kube" {
		t.Fatalf("worker pools report runtime %q", appRuntime)
	}
	if lerr != nil || rt.Name() != "kube" || !ok || !strings.Contains(detail, "rolloutlab") {
		t.Fatalf("kube lab not active: %v %v %s", lerr, ok, detail)
	}
	if reaper == nil || got.WorkerNamespace != "rolloutlab" || got.ImageUsers["postgres"] != (lab.KubeIDs{UID: 70, GID: 70}) {
		t.Fatalf("options %+v reaper %v", got, reaper)
	}

	newKubeLab = func(lab.KubeOptions) (*lab.KubeRuntime, error) { return nil, errors.New("not in a cluster") }
	if p, err := Open(context.Background(), Config{DataDir: t.TempDir(), PlannerPath: "/nonexistent"}); err == nil || !strings.Contains(err.Error(), "not in a cluster") {
		if p != nil {
			_ = p.Close()
		}
		t.Fatalf("unavailable kube lab must fail Open, got %v", err)
	}
	t.Setenv("ROLLOUTLAB_KUBE_IMAGE_USERS", "postgres=0:0")
	if p, err := Open(context.Background(), Config{DataDir: t.TempDir(), PlannerPath: "/nonexistent"}); err == nil {
		_ = p.Close()
		t.Fatal("root image user accepted")
	}
	t.Setenv("ROLLOUTLAB_KUBE_IMAGE_USERS", "")
	t.Setenv("ROLLOUTLAB_LAB_MODE", "cluster")
	if p, err := Open(context.Background(), Config{DataDir: t.TempDir(), PlannerPath: "/nonexistent"}); err == nil {
		_ = p.Close()
		t.Fatal("unknown lab mode accepted")
	}
	t.Setenv("ROLLOUTLAB_LAB_MODE", "kube")
	p, err = Open(context.Background(), Config{DataDir: t.TempDir(), NoLab: true, PlannerPath: "/nonexistent"})
	if p == nil {
		t.Fatal(err)
	}
	defer p.Close()
	if p.Kube != nil || p.LabReaper() != nil {
		t.Fatal("--no-lab must win over the lab mode")
	}
}
