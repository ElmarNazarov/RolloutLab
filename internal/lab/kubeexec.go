package lab

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/util/httpstream"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	"k8s.io/client-go/tools/remotecommand"
	utilexec "k8s.io/client-go/util/exec"

	"github.com/rolloutlab/rolloutlab/internal/domain"
)

// restExecutor runs a fixed argv in a pod through the pods/exec subresource (WebSocket, falling
// back to SPDY). Output is capped at MaxExecOutput like the Docker lab (RL-FR-35).
type restExecutor struct {
	cfg    *rest.Config
	client kubernetes.Interface
}

type cappedBuffer struct {
	bytes.Buffer
	over bool
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	if b.Len()+len(p) > MaxExecOutput {
		b.over = true
		return 0, errors.New("exec output exceeds the lab cap")
	}
	return b.Buffer.Write(p)
}

func (e *restExecutor) Exec(ctx context.Context, namespace, pod, container string, argv []string, stdin []byte) (*ExecResult, error) {
	req := e.client.CoreV1().RESTClient().Post().Resource("pods").Namespace(namespace).Name(pod).SubResource("exec").
		VersionedParams(&corev1.PodExecOptions{Container: container, Command: argv, Stdin: stdin != nil, Stdout: true, Stderr: true}, scheme.ParameterCodec)
	ws, err := remotecommand.NewWebSocketExecutor(e.cfg, "GET", req.URL().String())
	if err != nil {
		return nil, err
	}
	spdy, err := remotecommand.NewSPDYExecutor(e.cfg, "POST", req.URL())
	if err != nil {
		return nil, err
	}
	ex, err := remotecommand.NewFallbackExecutor(ws, spdy, func(err error) bool {
		return httpstream.IsUpgradeFailure(err) || httpstream.IsHTTPSProxyError(err)
	})
	if err != nil {
		return nil, err
	}
	var out, errb cappedBuffer
	opts := remotecommand.StreamOptions{Stdout: &out, Stderr: &errb}
	if stdin != nil {
		opts.Stdin = io.NopCloser(bytes.NewReader(stdin))
	}
	err = ex.StreamWithContext(ctx, opts)
	if out.over || errb.over {
		return nil, domain.E(domain.CodeResourceLimit, "exec output of %s exceeds %d bytes", pod, MaxExecOutput)
	}
	if err != nil {
		var ee utilexec.ExitError
		if errors.As(err, &ee) && ee.Exited() {
			return &ExecResult{ExitCode: ee.ExitStatus(), Stdout: out.Bytes(), Stderr: errb.Bytes()}, nil
		}
		return nil, err
	}
	return &ExecResult{ExitCode: 0, Stdout: out.Bytes(), Stderr: errb.Bytes()}, nil
}

func newKubeRuntime(cfg *rest.Config, o KubeOptions) (*KubeRuntime, error) {
	c, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return nil, err
	}
	return &KubeRuntime{Client: c, Executor: &restExecutor{cfg: cfg, client: c}, Opts: o}, nil
}

// NewKubeRuntimeInCluster builds the Kubernetes lab of a worker pod from its service account
// (Helm worker.labMode: kube). Its RBAC and admission policy confine it to lab namespaces.
func NewKubeRuntimeInCluster(o KubeOptions) (*KubeRuntime, error) {
	cfg, err := rest.InClusterConfig()
	if err != nil {
		return nil, domain.Wrap(domain.CodeInternal, err, "kube lab: in-cluster configuration")
	}
	return newKubeRuntime(cfg, o)
}

// NewKubeRuntimeFromKubeconfig builds a Kubernetes lab against a local kind lab cluster only: the
// context must be kind-rolloutlab[-name] with a loopback API server (ValidateKubeContext).
func NewKubeRuntimeFromKubeconfig(path, context string, o KubeOptions) (*KubeRuntime, error) {
	rules := clientcmd.NewDefaultClientConfigLoadingRules()
	if path != "" {
		rules.ExplicitPath = path
	} else if p := os.Getenv("KUBECONFIG"); p != "" {
		rules.ExplicitPath = p
	}
	cc := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(rules, &clientcmd.ConfigOverrides{CurrentContext: context})
	raw, err := cc.RawConfig()
	if err != nil {
		return nil, domain.Wrap(domain.CodeInternal, err, "kubeconfig")
	}
	name := context
	if name == "" {
		name = raw.CurrentContext
	}
	cfg, err := cc.ClientConfig()
	if err != nil {
		return nil, domain.Wrap(domain.CodeInternal, err, "kubeconfig")
	}
	if err := ValidateKubeContext(name, cfg.Host); err != nil {
		return nil, err
	}
	return newKubeRuntime(cfg, o)
}
