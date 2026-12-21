package lab

import (
	"testing"

	"github.com/rolloutlab/rolloutlab/internal/inventory"
	"github.com/rolloutlab/rolloutlab/internal/releases"
)

// RL-FR-15, RL-FR-11: the lab container of a gRPC-only service carries its protocol, so readiness
// probes grpc.health.v1 instead of an HTTP path; the manifest schema accepts only http or grpc.
func TestBuildManifestCarriesProtocol(t *testing.T) {
	reg, err := releases.LoadDir("../../examples/warehouse")
	if err != nil {
		t.Fatal(err)
	}
	inv, err := inventory.Build(reg, reg.Releases["release.yaml"], inventory.Options{})
	if err != nil {
		t.Fatal(err)
	}
	inv.Services[0].Protocol, inv.Services[0].Health = "grpc", ""
	imgs := map[string]string{}
	for _, im := range reg.Project.Images {
		imgs[im.Image] = fakeDigest
	}
	m, _, err := Build("lab-test-1", "demo-order", inv, imgs, 600)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, c := range m.Containers {
		if c.Service == inv.Services[0].Name {
			if c.Protocol != "grpc" {
				t.Fatalf("%s protocol %q", c.Name, c.Protocol)
			}
			n++
		}
	}
	if n == 0 {
		t.Fatal("no container of the service")
	}
	m.Containers[len(m.Containers)-1].Protocol = "thrift"
	if err := m.Validate(); err == nil {
		t.Fatal("unknown protocol accepted")
	}
}
