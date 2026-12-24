package lab

import (
	"net/http"
	"testing"
)

// plainTestClient talks plain HTTP to an httptest fake engine. Production code has no plain tcp
// path (NewDockerClient refuses it; EngineConfig requires mutual TLS).
func plainTestClient(t *testing.T, url string) *DockerClient {
	t.Helper()
	return &DockerClient{http: &http.Client{Transport: &http.Transport{}}, base: url + "/" + APIVersion, transport: "test"}
}

func TestNewDockerClientRefusesPlainTCP(t *testing.T) {
	for _, h := range []string{"tcp://127.0.0.1:2375", "http://127.0.0.1:2375"} {
		if _, err := NewDockerClient(h); err == nil {
			t.Fatalf("%s must be refused", h)
		}
	}
	if c, err := NewDockerClient(""); err != nil || c.Transport() != "unix:///var/run/docker.sock" {
		t.Fatalf("default socket: %v %v", c, err)
	}
}
