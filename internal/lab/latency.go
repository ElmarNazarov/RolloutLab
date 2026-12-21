package lab

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/rolloutlab/rolloutlab/internal/domain"
	"github.com/rolloutlab/rolloutlab/internal/lab/proxy"
)

// Network latency faults (RL-FR-19, ADR 0007). A container declared with LatencyProxy starts behind
// a lab-owned delay proxy: the proxy holds the instance's in-lab aliases and forwards its declared
// port(s) to the instance's unique container name, so peers reach the instance through it. The
// proxy adds latency only while SetLatency has set one. It has no capability, a read-only root
// filesystem, a non-root user and only the internal lab network (RL-FR-11, RL-T-18); it has no
// control port: the latency is set by exec'ing the proxy binary with a fixed argv.

// RoleProxy labels lab-owned delay proxy containers. Proxies are not lab instances: they are
// reached through their target (Instance.Proxy).
const RoleProxy = "proxy"

// ProxyUser is the unprivileged user the proxy runs as.
const ProxyUser = "65534:65534"

// ProxyBinaryEnv names the lab proxy binary (default: rolloutlab-labproxy next to the executable).
const ProxyBinaryEnv = "ROLLOUTLAB_LABPROXY"

// maxProxyBinary bounds the binary read into the image build context.
const maxProxyBinary = 64 << 20

// proxyReadyTimeout bounds the wait for a started proxy to listen.
var proxyReadyTimeout = 20 * time.Second

// ProxyBinary returns the configured lab proxy binary path, or "" when none is installed.
func ProxyBinary() string {
	if v := os.Getenv(ProxyBinaryEnv); v != "" {
		return v
	}
	if exe, err := os.Executable(); err == nil {
		p := filepath.Join(filepath.Dir(exe), "rolloutlab-labproxy")
		if st, err := os.Stat(p); err == nil && st.Mode().IsRegular() {
			return p
		}
	}
	return ""
}

// proxyImageTag names the proxy image after the binary digest, so an image built once is reused
// and a changed binary gets a new image.
func proxyImageTag(bin []byte) string {
	s := sha256.Sum256(bin)
	return "rolloutlab-labproxy:" + hex.EncodeToString(s[:8])
}

// proxyDockerfile builds the proxy image from the binary alone: no base image, no build commands.
const proxyDockerfile = "FROM scratch\nCOPY labproxy /labproxy\nUSER " + ProxyUser + "\nENTRYPOINT [\"/labproxy\"]\n"

// proxyBuildContext is the tar build context of the proxy image. Only a Linux (ELF) executable is
// accepted.
func proxyBuildContext(bin []byte) ([]byte, error) {
	if !bytes.HasPrefix(bin, []byte("\x7fELF")) {
		return nil, domain.E(domain.CodeInvalidInput, "lab proxy binary is not a Linux executable")
	}
	var b bytes.Buffer
	tw := tar.NewWriter(&b)
	for _, f := range []struct {
		name string
		mode int64
		data []byte
	}{{"Dockerfile", 0o644, []byte(proxyDockerfile)}, {"labproxy", 0o755, bin}} {
		if err := tw.WriteHeader(&tar.Header{Name: f.name, Mode: f.mode, Size: int64(len(f.data)), Typeflag: tar.TypeReg}); err != nil {
			return nil, err
		}
		if _, err := tw.Write(f.data); err != nil {
			return nil, err
		}
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

// proxyImage returns the id of the proxy image, building it once from ProxyBinary.
func (d *DockerRuntime) proxyImage(ctx context.Context) (string, error) {
	d.proxyMu.Lock()
	defer d.proxyMu.Unlock()
	if d.proxyImg != "" {
		return d.proxyImg, nil
	}
	if d.ProxyBinary == "" {
		return "", domain.E(domain.CodeUnsupported, "lab proxy binary rolloutlab-labproxy not found (install it next to rolloutlab or set %s)", ProxyBinaryEnv)
	}
	f, err := os.Open(d.ProxyBinary)
	if err != nil {
		return "", domain.Wrap(domain.CodeUnsupported, err, "lab proxy binary")
	}
	defer f.Close()
	bin, err := io.ReadAll(io.LimitReader(f, maxProxyBinary+1))
	if err != nil {
		return "", domain.Wrap(domain.CodeUnsupported, err, "lab proxy binary")
	}
	if len(bin) > maxProxyBinary {
		return "", domain.E(domain.CodeResourceLimit, "lab proxy binary exceeds %d bytes", maxProxyBinary)
	}
	tag := proxyImageTag(bin)
	if ii, err := d.C.ImageInspect(ctx, tag); err == nil {
		d.proxyImg = ii.ID
		return ii.ID, nil
	}
	bctx, err := proxyBuildContext(bin)
	if err != nil {
		return "", err
	}
	if err := d.C.ImageBuild(ctx, tag, bctx); err != nil {
		return "", domain.Wrap(domain.CodeUnsupported, err, "build lab proxy image")
	}
	ii, err := d.C.ImageInspect(ctx, tag)
	if err != nil {
		return "", domain.Wrap(domain.CodeUnsupported, err, "lab proxy image")
	}
	d.proxyImg = ii.ID
	return ii.ID, nil
}

// ProxyStaller is implemented by runtimes that inject stall faults by holding traffic in the delay
// proxy in front of the target instead of pausing it (the kube lab, RL-FR-35).
type ProxyStaller interface {
	StallsThroughProxy() bool
}

// StallsThroughProxy reports whether rt (or the runtime it wraps, through Unwrap() Runtime) stalls
// targets in their delay proxy; such runtimes need a proxy in front of every stall target.
func StallsThroughProxy(rt Runtime) bool {
	for rt != nil {
		if p, ok := rt.(ProxyStaller); ok {
			return p.StallsThroughProxy()
		}
		u, ok := rt.(interface{ Unwrap() Runtime })
		if !ok {
			return false
		}
		rt = u.Unwrap()
	}
	return false
}

// needsProxy reports whether a manifest declares a latency proxy.
func needsProxy(m Manifest) bool {
	for _, c := range m.Containers {
		if c.LatencyProxy {
			return true
		}
	}
	return false
}

// proxyPorts are the ports a proxy forwards: the declared port and the broker admin port.
func proxyPorts(c ContainerDecl) []int {
	ports := []int{c.Port}
	if c.Engine == EngineRabbitMQ && c.Port != BrokerAdminPort {
		ports = append(ports, BrokerAdminPort)
	}
	return ports
}

// proxySpec is the container request of the delay proxy in front of target (the unique container
// name of the instance) holding the instance's aliases.
func proxySpec(l *Lab, c ContainerDecl, target string, aliases []string) ContainerSpec {
	cmd := []string{"serve"}
	for _, p := range proxyPorts(c) {
		cmd = append(cmd, "-route", fmt.Sprintf("%d=%s:%d", p, target, p))
	}
	return ContainerSpec{
		Name: target + "-lp", Image: l.ProxyImage, Cmd: cmd, Network: l.Network, Aliases: aliases,
		MemoryMB: 64, CPUs: 0.5, Tmpfs: map[string]int{"/run": 1}, ReadOnly: true, User: ProxyUser,
		Labels: labels(l.Manifest, l.LeaseEnd, map[string]string{LabelRole: RoleProxy, LabelService: c.Service, LabelVersion: c.Version}),
	}
}

// startProxy starts the delay proxy in front of target and waits until it listens. On failure
// nothing is left running.
func (d *DockerRuntime) startProxy(ctx context.Context, l *Lab, c ContainerDecl, target string, aliases []string) (*Instance, error) {
	spec := proxySpec(l, c, target, aliases)
	id, err := d.C.ContainerCreate(ctx, spec)
	if err != nil {
		return nil, err
	}
	px := &Instance{Name: spec.Name, ID: id, Role: RoleProxy, Service: c.Service, Version: c.Version, Host: spec.Name,
		Alias: aliases[0], Aliases: append([]string(nil), aliases...), Port: c.Port}
	fail := func(err error) (*Instance, error) {
		_ = d.C.ContainerRemove(context.WithoutCancel(ctx), id)
		return nil, err
	}
	if err := d.C.ContainerStart(ctx, id); err != nil {
		return fail(err)
	}
	argv := []string{"/labproxy", "ready"}
	for _, p := range proxyPorts(c) {
		argv = append(argv, "-port", strconv.Itoa(p))
	}
	deadline := time.Now().Add(proxyReadyTimeout)
	for {
		r, err := d.C.Exec(ctx, id, argv, nil, nil)
		if err == nil && r.ExitCode == 0 {
			return px, nil
		}
		if time.Now().After(deadline) {
			if err == nil {
				err = fmt.Errorf("exit %d: %s", r.ExitCode, tail(string(r.Stderr), 200))
			}
			return fail(fmt.Errorf("delay proxy %s not ready within %s: %v", spec.Name, proxyReadyTimeout, err))
		}
		select {
		case <-ctx.Done():
			return fail(ctx.Err())
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// removeProxy removes the delay proxy of a removed instance.
func (d *DockerRuntime) removeProxy(ctx context.Context, in *Instance) error {
	if in.Proxy == nil {
		return nil
	}
	return d.C.ContainerRemove(ctx, in.Proxy.ID)
}

// proxyAbsence explains why an instance has no delay proxy.
func proxyAbsence(l *Lab, in *Instance) string {
	switch {
	case in.ProxyError != "":
		return fmt.Sprintf("delay proxy for %s not inserted: %s", in.Name, in.ProxyError)
	case l.ProxyUnavailable != "":
		return fmt.Sprintf("delay proxy for %s unavailable: %s", in.Name, l.ProxyUnavailable)
	}
	return fmt.Sprintf("%s has no delay proxy (not declared as a delay or proxied stall target)", in.Name)
}

// SetLatency sets the latency the proxy in front of in adds per direction (0, 0 removes it). An
// instance without a proxy is UNSUPPORTED with the reason (RL-FR-19).
func (d *DockerRuntime) SetLatency(ctx context.Context, l *Lab, in *Instance, latencyMs, jitterMs int) error {
	if latencyMs < 0 || latencyMs > proxy.MaxMs || jitterMs < 0 || jitterMs > proxy.MaxMs {
		return domain.E(domain.CodeInvalidInput, "latency %d ms / jitter %d ms outside [0, %d]", latencyMs, jitterMs, proxy.MaxMs)
	}
	if in.Proxy == nil {
		return domain.E(domain.CodeUnsupported, "%s", proxyAbsence(l, in))
	}
	r, err := d.C.Exec(ctx, in.Proxy.ID, []string{"/labproxy", "set", "-latency-ms", strconv.Itoa(latencyMs), "-jitter-ms", strconv.Itoa(jitterMs)}, nil, nil)
	if err != nil {
		return err
	}
	if r.ExitCode != 0 {
		return domain.E(domain.CodeInternal, "set latency on %s: exit %d: %s", in.Proxy.Name, r.ExitCode, tail(string(r.Stderr), 200))
	}
	return nil
}
