package lab

import (
	"context"
	"crypto/tls"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestDockerLabHostMutualTLS (docker) starts docker:dind with TLS as a fake dedicated lab host and
// drives it through EngineConfig exactly as a team-profile worker does: tcp:// with mutual TLS,
// the server certificate verified against the dind CA, the client certificate presented. A client
// without a certificate is refused by the engine. RL-NFR-12, RL-NFR-20.
//
// Needs ROLLOUTLAB_TEST_DOCKER=1, a local Docker engine socket that may run a privileged container
// (only this test helper uses the local engine, through the Engine API, to create the fake lab
// host; no docker CLI is needed), the dind image present locally (ROLLOUTLAB_TEST_DIND_IMAGE,
// default docker:28-dind; CI pulls it) and a route to the dind container's bridge address (Linux
// host, or a test container on the default bridge, as in CI). Without the engine or the image the
// test skips and says which is missing; with ROLLOUTLAB_TEST_REQUIRE_LABHOST=1 (set in CI) a missing
// engine or image fails the test instead, so CI cannot pass by skipping it.
func TestDockerLabHostMutualTLS(t *testing.T) {
	if os.Getenv("ROLLOUTLAB_TEST_DOCKER") != "1" {
		t.Skip("set ROLLOUTLAB_TEST_DOCKER=1 with a docker engine to run")
	}
	image := os.Getenv("ROLLOUTLAB_TEST_DIND_IMAGE")
	if image == "" {
		image = "docker:28-dind"
	}
	skip := t.Skipf
	if os.Getenv("ROLLOUTLAB_TEST_REQUIRE_LABHOST") == "1" {
		skip = t.Fatalf
	}
	ctx := context.Background()
	local, err := NewDockerClient("")
	if err != nil {
		t.Fatal(err)
	}
	pctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	err = local.Ping(pctx)
	cancel()
	if err != nil {
		skip("no reachable local Docker engine at %s: %v", LocalSockets[0], err)
	}
	if _, err := local.ImageInspect(ctx, image); err != nil {
		skip("lab host image %s is not present locally (docker pull %s): %v", image, image, err)
	}
	var created struct {
		ID string `json:"Id"`
	}
	body := map[string]any{
		"Image":      image,
		"Env":        []string{"DOCKER_TLS_CERTDIR=/certs"},
		"Labels":     map[string]string{"io.rolloutlab.test": "labhost"},
		"HostConfig": map[string]any{"Privileged": true, "AutoRemove": true},
	}
	if err := local.do(ctx, http.MethodPost, "/containers/create", nil, body, &created); err != nil {
		t.Fatalf("create lab host: %v", err)
	}
	id := created.ID
	t.Cleanup(func() {
		_ = local.do(context.Background(), http.MethodDelete, "/containers/"+url.PathEscape(id), url.Values{"force": {"1"}}, nil, nil)
	})
	if err := local.ContainerStart(ctx, id); err != nil {
		t.Fatalf("start lab host: %v", err)
	}
	ci, err := local.ContainerInspect(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	ip := ""
	for _, n := range ci.NetworkSettings.Networks {
		if n.IPAddress != "" {
			ip = n.IPAddress
		}
	}
	if ip == "" {
		t.Fatal("lab host has no bridge address")
	}
	dir := t.TempDir()
	// copyCerts reads the client certificate set that dind writes at start-up (a fixed argv, no shell).
	copyCerts := func() bool {
		for _, f := range []string{"ca.pem", "cert.pem", "key.pem"} {
			r, err := local.Exec(ctx, id, []string{"cat", "/certs/client/" + f}, nil, nil)
			if err != nil || r.ExitCode != 0 || len(r.Stdout) == 0 {
				return false
			}
			if err := os.WriteFile(filepath.Join(dir, f), r.Stdout, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		return true
	}
	var dc *DockerClient
	deadline := time.Now().Add(90 * time.Second)
	for {
		if copyCerts() {
			c := EngineConfig{Profile: ProfileTeam, Host: "tcp://docker:2376", TLSVerify: true,
				CAFile: filepath.Join(dir, "ca.pem"), CertFile: filepath.Join(dir, "cert.pem"), KeyFile: filepath.Join(dir, "key.pem")}
			var err error
			if dc, err = c.Client(); err != nil {
				t.Fatal(err)
			}
			dc.dialAddr = ip + ":2376" // the dind server certificate names "docker"
			pctx, cancel := context.WithTimeout(ctx, 5*time.Second)
			err = dc.Ping(pctx)
			cancel()
			if err == nil {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("dind lab host did not accept an mTLS connection in 90 s")
		}
		time.Sleep(2 * time.Second)
	}
	info, err := dc.Info(ctx)
	if err != nil || info.ServerVersion == "" {
		t.Fatalf("info over mTLS: %v %+v", err, info)
	}
	if dc.Transport() != "tcp+mTLS docker:2376" {
		t.Fatalf("transport: %q", dc.Transport())
	}
	// Without a client certificate the engine refuses the connection (dockerd --tlsverify).
	anon := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}} //nolint:gosec // probing that the engine demands a client certificate
	if resp, err := anon.Get("https://" + ip + ":2376/version"); err == nil {
		resp.Body.Close()
		t.Fatalf("engine answered %d without a client certificate", resp.StatusCode)
	}
}
