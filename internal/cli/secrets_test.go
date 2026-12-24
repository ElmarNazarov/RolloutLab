package cli

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rolloutlab/rolloutlab/internal/boot"
	"github.com/rolloutlab/rolloutlab/internal/bundle"
)

// RL-FR-27 (§17.3 rotate secrets): keys rotate retires the signing key and creates a new one; a
// bundle signed before the rotation is still trusted by inspect, keys list shows both keys, and
// with a secret-manager key (ROLLOUTLAB_SIGNING_KEY_FILE) rotate refuses and points to the manager.
func TestKeysRotateAndList(t *testing.T) {
	t.Setenv("ROLLOUTLAB_DATABASE_URL", "")
	t.Setenv("ROLLOUTLAB_DATABASE_URL_FILE", "")
	t.Setenv("ROLLOUTLAB_SIGNING_KEY_FILE", "")
	data := t.TempDir()
	old, err := bundle.LoadOrCreateSigner(filepath.Join(data, "signing.key"))
	if err != nil {
		t.Fatal(err)
	}
	m := bundle.Manifest{Project: "p", CampaignID: "c", CandidateID: "cand-01", ReleaseSpecDigest: "sha256:" + strings.Repeat("a", 64),
		IRDigest: "sha256:" + strings.Repeat("b", 64), Verdict: "MODEL_ONLY", Engine: map[string]string{"planner": "t"}}
	zb, _, err := bundle.Build(m, map[string][]byte{"plan.yaml": []byte("steps: []\n")}, old)
	if err != nil {
		t.Fatal(err)
	}
	bpath := filepath.Join(t.TempDir(), "b.zip")
	if err := os.WriteFile(bpath, zb, 0o600); err != nil {
		t.Fatal(err)
	}
	code, out := run(t, data, "-o", "json", "keys", "rotate")
	if code != 0 {
		t.Fatalf("keys rotate %d %s", code, out)
	}
	var rot struct{ Retired, Active string }
	if err := json.Unmarshal([]byte(out), &rot); err != nil || rot.Retired != bundle.KeyID(old.Pub) || rot.Active == rot.Retired {
		t.Fatalf("rotate output: %v %s", err, out)
	}
	if strings.Contains(out, "PRIVATE") || strings.Contains(out, string(old.Priv.Seed())) {
		t.Fatal("rotate must not print key material")
	}
	if code, out := run(t, data, "-o", "json", "inspect", bpath); code != 0 || !strings.Contains(out, `"trusted": true`) {
		t.Fatalf("a bundle of the retired key must stay trusted: %d %s", code, out)
	}
	code, out = run(t, data, "-o", "json", "keys", "list")
	if code != 0 || !strings.Contains(out, rot.Active) || !strings.Contains(out, rot.Retired) || !strings.Contains(out, `"retired"`) {
		t.Fatalf("keys list %d %s", code, out)
	}
	t.Setenv("ROLLOUTLAB_SIGNING_KEY_FILE", filepath.Join(data, "signing.key"))
	if code, out := run(t, data, "keys", "rotate"); code != ExitPolicy {
		t.Fatalf("rotate with a mounted key must exit 2: %d %s", code, out)
	}
	if code, _ := run(t, data, "keys", "frobnicate"); code != ExitPolicy {
		t.Fatal("unknown keys subcommand must exit 2")
	}
}

// RL-FR-01: token rotate issues a new token locally; with --grace the old one keeps working.
func TestTokenRotateLocal(t *testing.T) {
	t.Setenv("ROLLOUTLAB_DATABASE_URL", "")
	t.Setenv("ROLLOUTLAB_DATABASE_URL_FILE", "")
	data := t.TempDir()
	p, err := boot.Open(context.Background(), boot.Config{DataDir: data, NoLab: true})
	if p == nil {
		t.Fatal(err)
	}
	if err := p.EnsureLocalProject(context.Background(), "wh", t.TempDir()); err != nil {
		t.Fatal(err)
	}
	p.Close()
	_, out := run(t, data, "-o", "json", "--project", "wh", "token", "create", "--name", "ci")
	var created struct {
		Token     string
		Principal struct{ ID string }
	}
	if err := json.Unmarshal([]byte(out), &created); err != nil {
		t.Fatal(err, out)
	}
	code, out := run(t, data, "-o", "json", "--project", "wh", "token", "rotate", created.Principal.ID, "--grace", "1h")
	var rotated struct {
		Token        string
		Rotated      string
		GraceSeconds int
	}
	if code != 0 || json.Unmarshal([]byte(out), &rotated) != nil || rotated.Token == "" || rotated.Token == created.Token || rotated.GraceSeconds != 3600 {
		t.Fatalf("token rotate %d %s", code, out)
	}
	p, _ = boot.Open(context.Background(), boot.Config{DataDir: data, NoLab: true})
	defer p.Close()
	if _, err := p.Auth.Authenticate(context.Background(), created.Token); err != nil {
		t.Fatalf("old token inside the grace window: %v", err)
	}
	if code, _ := run(t, data, "--project", "wh", "token", "rotate"); code != ExitPolicy {
		t.Fatal("rotate without a principal must exit 2")
	}
}

// §17.3: the remote API token is read from --token-file or ROLLOUTLAB_TOKEN_FILE (never needed on
// the command line); a named but missing file fails instead of sending no token; token rotate
// goes through POST .../tokens/{id}/rotate.
func TestRemoteTokenFromFileAndRotate(t *testing.T) {
	var gotPath, gotAuth string
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotAuth = r.Method+" "+r.URL.Path, r.Header.Get("Authorization")
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(201)
		_, _ = w.Write([]byte(`{"token":"rlt_new","principal":{"id":"sp2"}}`))
	}))
	defer srv.Close()
	tf := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tf, []byte("rlt_from_file\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ROLLOUTLAB_TOKEN", "rlt_env")
	t.Setenv("ROLLOUTLAB_TOKEN_FILE", tf)
	code, out := run(t, t.TempDir(), "--server", srv.URL, "--project", "wh", "token", "rotate", "sp1", "--grace", "30m")
	if code != 0 || !strings.Contains(out, "rlt_new") || !strings.Contains(out, "30m0s") {
		t.Fatalf("remote rotate %d %s", code, out)
	}
	if gotPath != "POST /v1/projects/wh/tokens/sp1/rotate" || gotAuth != "Bearer rlt_from_file" || gotBody["graceSeconds"] != float64(1800) {
		t.Fatalf("request %s %q %v", gotPath, gotAuth, gotBody)
	}
	t.Setenv("ROLLOUTLAB_TOKEN_FILE", filepath.Join(t.TempDir(), "missing"))
	if code, out := run(t, t.TempDir(), "--server", srv.URL, "--project", "wh", "token", "list"); code != ExitPolicy {
		t.Fatalf("a missing token file must fail with 2: %d %s", code, out)
	}
	// --token-file wins over the environment.
	tf2 := filepath.Join(t.TempDir(), "token2")
	_ = os.WriteFile(tf2, []byte("rlt_flag_file"), 0o600)
	_, _ = run(t, t.TempDir(), "--server", srv.URL, "--token-file", tf2, "--project", "wh", "token", "rotate", "sp1")
	if gotAuth != "Bearer rlt_flag_file" {
		t.Fatalf("--token-file must be used: %q", gotAuth)
	}
}
