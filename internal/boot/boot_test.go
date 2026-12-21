package boot

import (
	"context"
	"crypto/ed25519"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/rolloutlab/rolloutlab/internal/bundle"
	"github.com/rolloutlab/rolloutlab/internal/domain"
	"github.com/rolloutlab/rolloutlab/internal/plugins"
	"github.com/rolloutlab/rolloutlab/internal/releases"
)

// RL-NFR-20, RL-FR-36, RL-NFR-09: when the metadata DSN is supplied
// through ROLLOUTLAB_DATABASE_URL_FILE but cannot be read (or is empty), startup fails loudly
// instead of silently falling back to the file-backed store.
func TestDatabaseURLFileUnreadableFailsLoudly(t *testing.T) {
	empty := filepath.Join(t.TempDir(), "empty-dsn")
	if err := os.WriteFile(empty, []byte("  \n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, f := range map[string]string{
		"missing": filepath.Join(t.TempDir(), "no-such-secret"),
		"empty":   empty,
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("ROLLOUTLAB_DATABASE_URL", "")
			t.Setenv("ROLLOUTLAB_DATABASE_URL_FILE", f)
			t.Setenv("ROLLOUTLAB_TRUSTED_KEYS", "")
			data := t.TempDir()
			p, err := Open(context.Background(), Config{DataDir: data, NoLab: true, PlannerPath: "/nonexistent"})
			if p != nil {
				_ = p.Close()
			}
			if err == nil || !strings.Contains(err.Error(), "ROLLOUTLAB_DATABASE_URL_FILE") {
				t.Fatalf("expected a loud DSN file error, got %v", err)
			}
			if _, serr := os.Stat(filepath.Join(data, "state.json")); serr == nil {
				t.Fatal("fell back to the file-backed store")
			}
		})
	}
}

// RL-FR-27: a truncated (64-bit) trusted key id is refused at
// startup rather than silently never matching.
func TestTruncatedTrustedKeyRefused(t *testing.T) {
	t.Setenv("ROLLOUTLAB_DATABASE_URL", "")
	t.Setenv("ROLLOUTLAB_DATABASE_URL_FILE", "")
	t.Setenv("ROLLOUTLAB_TRUSTED_KEYS", "ed25519:0123456789abcdef")
	p, err := Open(context.Background(), Config{DataDir: t.TempDir(), NoLab: true, PlannerPath: "/nonexistent"})
	if p != nil {
		_ = p.Close()
	}
	if err == nil || !strings.Contains(err.Error(), "fingerprint") {
		t.Fatalf("expected a trust-anchor error, got %v", err)
	}
}

// RL-NFR-09, RL-NFR-20: a failure after the metadata store is opened (here the signer step)
// releases the store, so the data-dir lock is not held until process exit and an in-process
// retry with a fixed configuration succeeds instead of reporting CONFLICT "in use by another
// rolloutlab process".
func TestOpenReleasesStoreLockOnLaterFailure(t *testing.T) {
	t.Setenv("ROLLOUTLAB_DATABASE_URL", "")
	t.Setenv("ROLLOUTLAB_DATABASE_URL_FILE", "")
	t.Setenv("ROLLOUTLAB_TRUSTED_KEYS", "")
	t.Setenv("ROLLOUTLAB_OIDC_ISSUER", "")
	data := t.TempDir()
	keyPath := filepath.Join(data, "signing.key")
	// A directory at the signing-key path makes LoadOrCreateSigner fail on every platform.
	if err := os.MkdirAll(keyPath, 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := Config{DataDir: data, NoLab: true, PlannerPath: "/nonexistent"}
	p, err := Open(context.Background(), cfg)
	if err == nil {
		_ = p.Close()
		t.Fatal("Open succeeded with a directory at the signing-key path")
	}
	if domain.CodeOf(err) == domain.CodeConflict {
		t.Fatalf("first Open: unexpected CONFLICT: %v", err)
	}
	if err := os.Remove(keyPath); err != nil {
		t.Fatal(err)
	}
	p, err = Open(context.Background(), cfg)
	if err != nil {
		t.Fatalf("retry after fixing the signing key: %v", err)
	}
	defer p.Close()
	if p.App.Log == nil {
		t.Fatal("App.Log must be a non-nil logger")
	}
}

// The host-worker lab error points to the doctor diagnosis.
func TestErrLabOutsideContainerPointsToDoctor(t *testing.T) {
	if !strings.Contains(ErrLabOutsideContainer.Error(), "rolloutlab doctor --require-lab") {
		t.Fatalf("message does not mention the doctor check: %v", ErrLabOutsideContainer)
	}
}

// RL-FR-27, RL-T-02: the source file and tree caps come from the server environment, are validated at
// startup and applied to the release reader; an invalid value refuses startup and changes nothing.
func TestSourceLimitsFromEnv(t *testing.T) {
	t.Cleanup(func() { _ = releases.SetSourceLimits(releases.DefaultSourceLimits()) })
	open := func(file, tree string) (*Plane, error) {
		t.Setenv("ROLLOUTLAB_DATABASE_URL", "")
		t.Setenv("ROLLOUTLAB_DATABASE_URL_FILE", "")
		t.Setenv("ROLLOUTLAB_MAX_SOURCE_FILE_BYTES", file)
		t.Setenv("ROLLOUTLAB_MAX_SOURCE_TREE_BYTES", tree)
		return Open(context.Background(), Config{DataDir: t.TempDir(), NoLab: true, PlannerPath: "/nonexistent"})
	}
	p, err := open("", "")
	if err != nil {
		t.Fatal(err)
	}
	_ = p.Close()
	if got := releases.CurrentSourceLimits(); got != releases.DefaultSourceLimits() {
		t.Fatalf("defaults not applied: %+v", got)
	}
	p, err = open("2097152", "8388608")
	if err != nil {
		t.Fatal(err)
	}
	_ = p.Close()
	if got := releases.CurrentSourceLimits(); got.MaxFileBytes != 2<<20 || got.MaxTreeBytes != 8<<20 {
		t.Fatalf("configured limits not applied: %+v", got)
	}
	for name, c := range map[string]struct{ file, tree, want string }{
		"not a number":  {"lots", "", "ROLLOUTLAB_MAX_SOURCE_FILE_BYTES"},
		"zero":          {"0", "", "ROLLOUTLAB_MAX_SOURCE_FILE_BYTES"},
		"tree garbage":  {"", "1e9", "ROLLOUTLAB_MAX_SOURCE_TREE_BYTES"},
		"above ceiling": {"2147483649", "", "source file limit"},
		"tree below":    {"4194304", "1048576", "source tree limit"},
	} {
		if p, err := open(c.file, c.tree); err == nil || !strings.Contains(err.Error(), c.want) {
			if p != nil {
				_ = p.Close()
			}
			t.Errorf("%s: expected a startup error mentioning %q, got %v", name, c.want, err)
		}
	}
	// The release-wide analysed-bytes budget has its own variable.
	t.Setenv("ROLLOUTLAB_MAX_SOURCE_RELEASE_BYTES", "3145728")
	p, err = open("2097152", "8388608")
	if err != nil {
		t.Fatal(err)
	}
	_ = p.Close()
	if got := releases.CurrentSourceLimits(); got.MaxReleaseBytes != 3<<20 {
		t.Fatalf("release limit not applied: %+v", got)
	}
	for name, v := range map[string]string{"garbage": "many", "zero": "0", "below file": "1048576"} {
		t.Setenv("ROLLOUTLAB_MAX_SOURCE_RELEASE_BYTES", v)
		if p, err := open("2097152", "8388608"); err == nil {
			_ = p.Close()
			t.Errorf("%s: invalid release limit %q accepted", name, v)
		}
	}
}

// RL-FR-27, RL-NFR-14: keys trusted through ROLLOUTLAB_TRUSTED_KEYS are also trusted by the engine
// when it retries or resumes a replay campaign, not only by import.
func TestEngineTrustsConfiguredKeys(t *testing.T) {
	pub, _, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	key := bundle.KeyID(pub)
	t.Setenv("ROLLOUTLAB_DATABASE_URL", "")
	t.Setenv("ROLLOUTLAB_DATABASE_URL_FILE", "")
	t.Setenv("ROLLOUTLAB_TRUSTED_KEYS", key)
	p, err := Open(context.Background(), Config{DataDir: t.TempDir(), NoLab: true, PlannerPath: "/nonexistent"})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	if p.Engine.TrustedKeys == nil || !slices.Contains(p.Engine.TrustedKeys(), key) {
		t.Fatalf("engine does not trust the configured key %s", key)
	}
	if !slices.Contains(p.App.TrustedKeys, key) {
		t.Fatalf("app does not trust the configured key %s", key)
	}
}

// RL-FR-01: a revoked (or expired) bootstrap admin token is replaced with a fresh one on the next
// start, so revoking it never locks the installation out; a valid one is reused.
func TestBootstrapTokenRotatesWhenRevoked(t *testing.T) {
	t.Setenv("ROLLOUTLAB_DATABASE_URL", "")
	t.Setenv("ROLLOUTLAB_DATABASE_URL_FILE", "")
	t.Setenv("ROLLOUTLAB_TRUSTED_KEYS", "")
	p, err := Open(context.Background(), Config{DataDir: t.TempDir(), NoLab: true, PlannerPath: "/nonexistent"})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	ctx := context.Background()
	first, created, err := p.BootstrapToken(ctx, "admin")
	if err != nil || !created {
		t.Fatalf("first start: %v %v", created, err)
	}
	again, created, err := p.BootstrapToken(ctx, "admin")
	if err != nil || created || again != first {
		t.Fatalf("a valid bootstrap token is reused: %v %v", created, err)
	}
	held, err := p.Auth.Authenticate(ctx, first)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Auth.Revoke(ctx, held.ID); err != nil {
		t.Fatal(err)
	}
	fresh, created, err := p.BootstrapToken(ctx, "admin")
	if err != nil || !created || fresh == first {
		t.Fatalf("a revoked bootstrap token is rotated: %v %v", created, err)
	}
	np, err := p.Auth.Authenticate(ctx, fresh)
	if err != nil || !np.Bootstrap {
		t.Fatalf("fresh bootstrap token: %+v %v", np, err)
	}
	if b, _ := os.ReadFile(filepath.Join(p.Cfg.DataDir, "bootstrap-token")); strings.TrimSpace(string(b)) != fresh {
		t.Fatal("the fresh token is stored in the data dir")
	}
	if domain.CodeOf(func() error { _, err := p.Auth.Authenticate(ctx, first); return err }()) != domain.CodeUnauthenticated {
		t.Fatal("the revoked token still authenticates")
	}
}

// RL-FR-33: a worker activates an installed runtime-adapter plugin only with a matching pin and an
// engine that answers on one of its local sockets; anything else fails instead of falling back.
func TestPluginRuntimeActivation(t *testing.T) {
	if _, _, err := ParseLabRuntime("rootless-docker-runtime@1.0.0/rootless"); err == nil {
		t.Fatal("spec without digest accepted")
	}
	data := t.TempDir()
	st := plugins.Open(data)
	e, _, err := st.Install("../../examples/plugins/rootless-docker-runtime", plugins.InstallOptions{By: "admin"})
	if err != nil {
		t.Fatal(err)
	}
	spec := e.Name + "@" + e.Version + "/rootless@" + e.Digest
	pin, kind, err := ParseLabRuntime(spec)
	if err != nil || kind != "rootless" || pin.Digest != e.Digest {
		t.Fatalf("parse: %+v %s %v", pin, kind, err)
	}
	ctx := context.Background()
	if _, err := pluginRuntime(ctx, st, e.Name+"@"+e.Version+"/rootless@sha256:"+strings.Repeat("0", 64), func(string) bool { return true }); domain.CodeOf(err) != domain.CodePolicyDenied {
		t.Fatalf("wrong digest: %v", err)
	}
	if _, err := pluginRuntime(ctx, st, spec, func(string) bool { return false }); domain.CodeOf(err) != domain.CodeUnsupported {
		t.Fatalf("no socket: %v", err)
	}
	// A fake engine on a unix socket stands in for the runtime.
	dir, err := os.MkdirTemp("", "rlsock")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	sock := filepath.Join(dir, "e.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Skip("unix sockets unavailable:", err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/version") {
			_, _ = w.Write([]byte(`{"ApiVersion":"1.47"}`))
			return
		}
		http.NotFound(w, r)
	})}
	go func() { _ = srv.Serve(ln) }()
	defer srv.Close()
	// A variant of the plugin (new version) declares the fake socket as its endpoint.
	alt := t.TempDir()
	b, _ := os.ReadFile("../../examples/plugins/rootless-docker-runtime/plugin.yaml")
	doc := strings.Replace(string(b), "version: 1.0.0", "version: 1.0.1", 1)
	doc = strings.Replace(doc, "unix:///var/run/docker.sock", "unix://"+sock, 1)
	_ = os.WriteFile(filepath.Join(alt, "plugin.yaml"), []byte(doc), 0o644)
	e2, _, err := st.Install(alt, plugins.InstallOptions{By: "admin"})
	if err != nil {
		t.Fatal(err)
	}
	rt, err := pluginRuntime(ctx, st, e2.Name+"@"+e2.Version+"/rootless@"+e2.Digest, func(p string) bool { return p == sock })
	if err != nil || rt == nil || rt.C == nil {
		t.Fatalf("activation: %v", err)
	}
}
