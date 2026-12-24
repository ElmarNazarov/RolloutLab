package lab

import (
	"context"
	"crypto/tls"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestDockerLabHostMutualTLS (docker) starts docker:dind with TLS as a fake dedicated lab host and
// drives it through EngineConfig exactly as a team-profile worker does: tcp:// with mutual TLS,
// the server certificate verified against the dind CA, the client certificate presented. A client
// without a certificate is refused by the engine. Needs ROLLOUTLAB_TEST_DOCKER=1, a Docker engine
// that may run a privileged container (only this test helper uses the local engine, to create the
// fake lab host) and a route to the dind container's bridge address (Linux host, or a test
// container on the default bridge). RL-NFR-12, RL-NFR-20.
func TestDockerLabHostMutualTLS(t *testing.T) {
	if os.Getenv("ROLLOUTLAB_TEST_DOCKER") != "1" {
		t.Skip("set ROLLOUTLAB_TEST_DOCKER=1 with a docker engine to run")
	}
	image := os.Getenv("ROLLOUTLAB_TEST_DIND_IMAGE")
	if image == "" {
		image = "docker:28-dind"
	}
	docker := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("docker", args...).CombinedOutput()
		if err != nil {
			t.Fatalf("docker %v: %v %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	id := docker("run", "-d", "--rm", "--privileged", "-e", "DOCKER_TLS_CERTDIR=/certs", "--label", "io.rolloutlab.test=labhost", image)
	t.Cleanup(func() { _ = exec.Command("docker", "rm", "-f", id).Run() })
	ip := docker("inspect", "-f", "{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}", id)
	dir := t.TempDir()
	var dc *DockerClient
	deadline := time.Now().Add(90 * time.Second)
	for {
		// dind writes its CA and client certificate at start-up, then starts dockerd on 2376.
		if exec.Command("docker", "cp", id+":/certs/client/.", dir).Run() == nil {
			if _, err := os.Stat(filepath.Join(dir, "key.pem")); err == nil {
				c := EngineConfig{Profile: ProfileTeam, Host: "tcp://docker:2376", TLSVerify: true,
					CAFile: filepath.Join(dir, "ca.pem"), CertFile: filepath.Join(dir, "cert.pem"), KeyFile: filepath.Join(dir, "key.pem")}
				var err error
				if dc, err = c.Client(); err != nil {
					t.Fatal(err)
				}
				dc.dialAddr = ip + ":2376" // the dind server certificate names "docker"
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				err = dc.Ping(ctx)
				cancel()
				if err == nil {
					break
				}
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("dind lab host did not accept an mTLS connection in 90 s")
		}
		time.Sleep(2 * time.Second)
	}
	info, err := dc.Info(context.Background())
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
