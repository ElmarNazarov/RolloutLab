package lab

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rolloutlab/rolloutlab/internal/domain"
)

func proxyLab() *Lab {
	m := Manifest{APIVersion: ManifestVersion, LabID: "lp1", Project: "test", LeaseSeconds: 60}
	m.Network.Internal = true
	return &Lab{ID: "lp1", Network: "rl-lp1", Manifest: m, Instances: map[string]*Instance{}, LeaseEnd: time.Unix(2000000000, 0), ProxyImage: "sha256:" + strings.Repeat("b", 64)}
}

// RL-FR-11, RL-T-18: the delay proxy is a lab-owned container with no capabilities, a read-only root
// filesystem, a non-root user, only the internal lab network, no host mounts and no published ports;
// it holds the target's aliases and forwards the declared ports (and the broker admin port) to the
// target's unique container name.
func TestProxyContainerSpecHardening(t *testing.T) {
	l := proxyLab()
	for _, tc := range []struct {
		decl  ContainerDecl
		route []string
	}{
		{ContainerDecl{Name: "redis", Role: "cache", Port: 6379, Engine: EngineRedis}, []string{"6379=rl-lp1-redis:6379"}},
		{ContainerDecl{Name: "queue", Role: "broker", Port: 5672, Engine: EngineRabbitMQ}, []string{"5672=rl-lp1-queue:5672", "15672=rl-lp1-queue:15672"}},
	} {
		s := proxySpec(l, tc.decl, "rl-lp1-"+tc.decl.Name, []string{tc.decl.Name})
		var routes []string
		for i := 0; i+1 < len(s.Cmd); i++ {
			if s.Cmd[i] == "-route" {
				routes = append(routes, s.Cmd[i+1])
			}
		}
		if s.Cmd[0] != "serve" || strings.Join(routes, ",") != strings.Join(tc.route, ",") {
			t.Fatalf("%s: cmd %v", tc.decl.Name, s.Cmd)
		}
		if len(s.CapAdd) != 0 || !s.ReadOnly || s.User != ProxyUser || s.Network != l.Network || s.Image != l.ProxyImage {
			t.Fatalf("%s: proxy spec not hardened: %+v", tc.decl.Name, s)
		}
		if len(s.Aliases) != 1 || s.Aliases[0] != tc.decl.Name || s.Labels[LabelRole] != RoleProxy || s.Labels[LabelLab] != "lp1" {
			t.Fatalf("%s: aliases %v labels %v", tc.decl.Name, s.Aliases, s.Labels)
		}
		if _, ok := s.Tmpfs["/run"]; !ok || len(s.Tmpfs) > 2 {
			t.Fatalf("%s: tmpfs %v", tc.decl.Name, s.Tmpfs)
		}
		body := createBody(s)
		host := body["HostConfig"].(map[string]any)
		if host["Privileged"] != false || host["ReadonlyRootfs"] != true || len(host["Binds"].([]string)) != 0 || host["PublishAllPorts"] != false {
			t.Fatalf("%s: host config %v", tc.decl.Name, host)
		}
		if d := host["CapDrop"].([]string); len(d) != 1 || d[0] != "ALL" {
			t.Fatalf("%s: capdrop %v", tc.decl.Name, d)
		}
		if body["User"] != ProxyUser {
			t.Fatalf("%s: user %v", tc.decl.Name, body["User"])
		}
	}
}

// RL-FR-19, RL-FR-11: the proxy image is built from the lab proxy binary only (FROM scratch, non-root
// user), its tag follows the binary digest so a cached image is reused, and a file that is not a
// Linux executable is refused.
func TestProxyImageContext(t *testing.T) {
	bin := append([]byte("\x7fELF"), bytes.Repeat([]byte{1}, 100)...)
	ctxTar, err := proxyBuildContext(bin)
	if err != nil {
		t.Fatal(err)
	}
	files := map[string][]byte{}
	modes := map[string]int64{}
	tr := tar.NewReader(bytes.NewReader(ctxTar))
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(tr)
		files[h.Name], modes[h.Name] = b, h.Mode
	}
	if len(files) != 2 || !bytes.Equal(files["labproxy"], bin) || modes["labproxy"]&0o111 == 0 {
		t.Fatalf("context files %v", modes)
	}
	df := string(files["Dockerfile"])
	for _, want := range []string{"FROM scratch", "COPY labproxy /labproxy", "USER " + ProxyUser, `ENTRYPOINT ["/labproxy"]`} {
		if !strings.Contains(df, want) {
			t.Fatalf("Dockerfile lacks %q:\n%s", want, df)
		}
	}
	if strings.Contains(df, "RUN") {
		t.Fatalf("proxy image must not run build commands:\n%s", df)
	}
	tag := proxyImageTag(bin)
	if !strings.HasPrefix(tag, "rolloutlab-labproxy:") || tag != proxyImageTag(append([]byte(nil), bin...)) || tag == proxyImageTag(append(bin, 2)) {
		t.Fatalf("tag %s", tag)
	}
	for _, bad := range [][]byte{nil, []byte("#!/bin/sh\necho"), []byte("MZ\x90\x00")} {
		if _, err := proxyBuildContext(bad); err == nil {
			t.Fatalf("non-ELF %q accepted", bad)
		}
	}
	rt := &DockerRuntime{}
	if _, err := rt.proxyImage(context.Background()); err == nil || !strings.Contains(err.Error(), ProxyBinaryEnv) {
		t.Fatalf("missing binary must name %s: %v", ProxyBinaryEnv, err)
	}
}

// RL-FR-19, RL-FR-11: a latency proxy needs a declared port and a long-running role.
func TestValidateLatencyProxyNeedsPort(t *testing.T) {
	ok := upManifest("v1")
	ok.Containers[0].LatencyProxy = true
	if err := ok.Validate(); err != nil {
		t.Fatalf("database with port: %v", err)
	}
	noPort := upManifest("v2")
	noPort.Containers = append(noPort.Containers, ContainerDecl{Name: "side", Image: fakeDigest, Role: "cache", LatencyProxy: true})
	if err := noPort.Validate(); err == nil || !strings.Contains(err.Error(), "port") {
		t.Fatalf("latencyProxy without port accepted: %v", err)
	}
	mig := upManifest("v3")
	mig.Containers = append(mig.Containers, ContainerDecl{Name: "mig", Image: fakeDigest, Role: "migration", Port: 1, LatencyProxy: true})
	if err := mig.Validate(); err == nil {
		t.Fatal("latencyProxy on a migration accepted")
	}
}

// RL-FR-19: a latency is never set on an instance without a proxy; the error is UNSUPPORTED and
// carries the reason, and out-of-range values are refused.
func TestSetLatencyWithoutProxyUnsupported(t *testing.T) {
	ctx := context.Background()
	rt := &DockerRuntime{}
	l := proxyLab()
	in := &Instance{Name: "rl-lp1-api-old-0"}
	for _, tc := range []struct {
		prep func()
		want string
	}{
		{func() {}, "no delay proxy"},
		{func() { l.ProxyUnavailable = "binary missing" }, "binary missing"},
		{func() { in.ProxyError = "proxy exited" }, "proxy exited"},
	} {
		tc.prep()
		err := rt.SetLatency(ctx, l, in, 100, 0)
		if domain.CodeOf(err) != domain.CodeUnsupported || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("want UNSUPPORTED with %q: %v", tc.want, err)
		}
	}
	in.Proxy = &Instance{Name: "p", ID: "p"}
	for _, v := range [][2]int{{-1, 0}, {60001, 0}, {1, -1}, {1, 60001}} {
		if err := rt.SetLatency(ctx, l, in, v[0], v[1]); domain.CodeOf(err) != domain.CodeInvalidInput {
			t.Fatalf("latency %v accepted: %v", v, err)
		}
	}
}

// proxyEngine is a fake Docker Engine recording the calls of a proxied target's lifecycle.
type proxyEngine struct {
	mu        sync.Mutex
	calls     []string
	creates   map[string]map[string]any
	execArgv  [][]string
	execOn    []string
	readyFail bool
}

func (f *proxyEngine) rec(s string) {
	f.mu.Lock()
	f.calls = append(f.calls, s)
	f.mu.Unlock()
}

func (f *proxyEngine) handler(t *testing.T) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		switch {
		case strings.Contains(p, "/images/"):
			_, _ = w.Write([]byte(`{"Id":"` + fakeDigest + `","Config":{}}`))
		case strings.HasSuffix(p, "/containers/create"):
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			name := r.URL.Query().Get("name")
			f.mu.Lock()
			f.creates[name] = body
			f.mu.Unlock()
			f.rec("create " + name)
			_, _ = w.Write([]byte(`{"Id":"id-` + name + `"}`))
		case strings.HasSuffix(p, "/start") && !strings.Contains(p, "/exec/"):
			f.rec("start " + strings.TrimSuffix(strings.TrimPrefix(p[strings.Index(p, "/containers/"):], "/containers/"), "/start"))
			w.WriteHeader(http.StatusNoContent)
		case strings.HasSuffix(p, "/json") && strings.Contains(p, "/containers/"):
			_, _ = w.Write([]byte(`{"State":{"Running":true}}`))
		case strings.HasSuffix(p, "/exec") && r.Method == http.MethodPost:
			var body struct{ Cmd []string }
			_ = json.NewDecoder(r.Body).Decode(&body)
			id := strings.TrimSuffix(strings.TrimPrefix(p[strings.Index(p, "/containers/"):], "/containers/"), "/exec")
			f.mu.Lock()
			f.execArgv = append(f.execArgv, body.Cmd)
			f.execOn = append(f.execOn, id)
			f.mu.Unlock()
			if len(body.Cmd) > 1 && body.Cmd[1] == "ready" && f.readyFail {
				_, _ = w.Write([]byte(`{"Id":"fail"}`))
				return
			}
			_, _ = w.Write([]byte(`{"Id":"ok"}`))
		case strings.Contains(p, "/exec/") && strings.HasSuffix(p, "/start"):
			hj := w.(http.Hijacker)
			_, _ = io.Copy(io.Discard, r.Body)
			conn, bw, _ := hj.Hijack()
			defer conn.Close()
			_, _ = bw.WriteString("HTTP/1.1 101 UPGRADED\r\nConnection: Upgrade\r\nUpgrade: tcp\r\n\r\n")
			_ = bw.Flush()
		case strings.Contains(p, "/exec/fail/json"):
			_, _ = w.Write([]byte(`{"Running":false,"ExitCode":1}`))
		case strings.Contains(p, "/exec/") && strings.HasSuffix(p, "/json"):
			_, _ = w.Write([]byte(`{"Running":false,"ExitCode":0}`))
		case strings.HasSuffix(p, "/connect"), strings.HasSuffix(p, "/disconnect"):
			var body struct {
				Container      string
				EndpointConfig struct{ Aliases []string }
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			op := p[strings.LastIndex(p, "/")+1:]
			if op == "connect" {
				f.rec(op + " " + body.Container + " " + strings.Join(body.EndpointConfig.Aliases, "|"))
			} else {
				f.rec(op + " " + body.Container)
			}
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodDelete:
			f.rec("remove " + strings.TrimPrefix(p[strings.Index(p, "/containers/"):], "/containers/"))
			w.WriteHeader(http.StatusNoContent)
		case strings.HasSuffix(p, "/kill"):
			f.rec("kill " + strings.TrimSuffix(strings.TrimPrefix(p[strings.Index(p, "/containers/"):], "/containers/"), "/kill"))
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusNoContent)
		}
	})
}

func proxyRuntime(t *testing.T, f *proxyEngine) *DockerRuntime {
	f.creates = map[string]map[string]any{}
	srv := httptest.NewServer(f.handler(t))
	t.Cleanup(srv.Close)
	c, err := NewDockerClient("tcp://" + strings.TrimPrefix(srv.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	return &DockerRuntime{C: c}
}

func aliasesOf(body map[string]any, network string) []string {
	nc := body["NetworkingConfig"].(map[string]any)["EndpointsConfig"].(map[string]any)[network].(map[string]any)
	var out []string
	if a, ok := nc["Aliases"].([]any); ok {
		for _, x := range a {
			out = append(out, x.(string))
		}
	}
	return out
}

// RL-FR-19: a proxied target starts behind its proxy (the proxy holds the aliases, the target none),
// latency is set by exec of the proxy binary on the proxy only, a partition cuts both and healing
// gives the aliases back to the proxy, and killing the target removes its proxy. When the proxy
// cannot be started the target runs unproxied with its aliases and the reason is kept.
func TestProxiedTargetLifecycle(t *testing.T) {
	ctx := context.Background()
	f := &proxyEngine{}
	rt := proxyRuntime(t, f)
	l := proxyLab()
	decl := ContainerDecl{Name: "api-old", Image: fakeDigest, Role: "service", Service: "api", Version: "old", Port: 8000, LatencyProxy: true}
	l.Manifest.Containers = []ContainerDecl{decl}
	in, err := rt.StartReplica(ctx, l, "api-old", 0)
	if err != nil {
		t.Fatal(err)
	}
	if in.Proxy == nil || in.Proxy.Host != "rl-lp1-api-old-0-lp" || in.Proxy.Role != RoleProxy {
		t.Fatalf("proxy %+v", in.Proxy)
	}
	px, tg := f.creates["rl-lp1-api-old-0-lp"], f.creates["rl-lp1-api-old-0"]
	if got := strings.Join(aliasesOf(px, l.Network), ","); got != "api-old-0,api-old,api" {
		t.Fatalf("proxy aliases %s", got)
	}
	if got := aliasesOf(tg, l.Network); len(got) != 0 {
		t.Fatalf("proxied target keeps aliases %v", got)
	}
	if strings.Join(in.Aliases, ",") != "api-old-0,api-old,api" {
		t.Fatalf("logical aliases %v", in.Aliases)
	}
	if l.Instances[in.Proxy.Name] != nil {
		t.Fatal("the proxy is not a lab instance (ByAlias, Replicas)")
	}
	if err := rt.SetLatency(ctx, l, in, 200, 10); err != nil {
		t.Fatal(err)
	}
	last := f.execArgv[len(f.execArgv)-1]
	if strings.Join(last, " ") != "/labproxy set -latency-ms 200 -jitter-ms 10" || f.execOn[len(f.execOn)-1] != in.Proxy.ID {
		t.Fatalf("latency exec %v on %s", last, f.execOn[len(f.execOn)-1])
	}
	f.calls = nil
	if err := rt.Partition(ctx, l, in); err != nil {
		t.Fatal(err)
	}
	if err := rt.Heal(ctx, l, in); err != nil {
		t.Fatal(err)
	}
	want := "disconnect " + in.Proxy.ID + ";disconnect " + in.ID + ";connect " + in.ID + " ;connect " + in.Proxy.ID + " api-old-0|api-old|api"
	if got := strings.Join(f.calls, ";"); got != want {
		t.Fatalf("partition/heal\n got %s\nwant %s", got, want)
	}
	f.calls = nil
	if err := rt.Kill(ctx, l, in); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(f.calls, ";"); !strings.Contains(got, "remove "+in.ID) || !strings.Contains(got, "remove "+in.Proxy.ID) {
		t.Fatalf("kill must remove target and proxy: %s", got)
	}

	// Proxy not ready: the target runs with its own aliases, the reason is kept, no latency is set.
	f2 := &proxyEngine{readyFail: true}
	rt2 := proxyRuntime(t, f2)
	l2 := proxyLab()
	l2.Manifest.Containers = []ContainerDecl{decl}
	defer func(d time.Duration) { proxyReadyTimeout = d }(proxyReadyTimeout)
	proxyReadyTimeout = 300 * time.Millisecond
	in2, err := rt2.StartReplica(ctx, l2, "api-old", 0)
	if err != nil {
		t.Fatal(err)
	}
	if in2.Proxy != nil || in2.ProxyError == "" {
		t.Fatalf("failed proxy: %+v", in2)
	}
	if got := strings.Join(aliasesOf(f2.creates["rl-lp1-api-old-0"], l2.Network), ","); got != "api-old-0,api-old,api" {
		t.Fatalf("unproxied target aliases %s", got)
	}
	if !strings.Contains(strings.Join(f2.calls, ";"), "remove id-rl-lp1-api-old-0-lp") {
		t.Fatalf("failed proxy container must be removed: %v", f2.calls)
	}
	if err := rt2.SetLatency(ctx, l2, in2, 100, 0); domain.CodeOf(err) != domain.CodeUnsupported {
		t.Fatalf("latency without proxy: %v", err)
	}
}
