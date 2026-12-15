package plugins

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rolloutlab/rolloutlab/internal/domain"
	"github.com/rolloutlab/rolloutlab/internal/releases"
)

const contractRef = "../../examples/plugins/openapi-asyncapi-contracts"
const runtimeRef = "../../examples/plugins/rootless-docker-runtime"

// RL-FR-33, RL-T-28: the reference contract-adapter plugin passes its own cases and the host suite
// (oversize, cancellation, deterministic retry, foreign document, purity).
func TestContractAdapterConformance(t *testing.T) {
	p, err := Load(contractRef)
	if err != nil {
		t.Fatal(err)
	}
	res, ok := Conformance(p)
	if !ok {
		t.Fatalf("conformance failed: %+v", res)
	}
	kinds := map[string]bool{}
	for _, r := range res {
		kinds[r.Adapter+"/"+r.Kind] = true
	}
	for _, k := range []string{"openapi3/normal", "openapi3/denied", "openapi3/timeout", "openapi3/cancel", "openapi3/retry", "openapi3/mismatch",
		"asyncapi2/normal", "asyncapi2/denied", "asyncapi2/retry"} {
		if !kinds[k] {
			t.Errorf("suite misses %s", k)
		}
	}
}

// RL-FR-33: hostile or inconsistent contract and runtime adapters are refused at load time.
func TestHostileContractAndRuntimeAdapters(t *testing.T) {
	base := `apiVersion: rolloutlab.io/plugin/v1
kind: Plugin
name: x
version: 1.0.0
license: MIT
`
	cases := map[string]string{
		"remote engine": base + `compatibility: {rolloutlab: "0.1", contract: runtime-adapter/v1}
capabilities: [runtime-adapter]
runtimeAdapters: [{kind: r, driver: docker-api, endpoints: ["unix:///run/../etc/x.sock"]}]
`,
		"capability mismatch": base + `compatibility: {rolloutlab: "0.1", contract: contract-adapter/v1}
capabilities: [contract-adapter, runtime-adapter]
contractAdapters: [{kind: oa, contractKind: api, api: {paths: paths, methods: [get], responses: responses, successStatus: "^2", rejectStatus: "^4"}}]
`,
		"contract not a capability": base + `compatibility: {rolloutlab: "0.1", contract: runtime-adapter/v1}
capabilities: [contract-adapter]
contractAdapters: [{kind: oa, contractKind: api, api: {paths: paths, methods: [get], responses: responses, successStatus: "^2", rejectStatus: "^4"}}]
`,
		"event adapter with api mapping": base + `compatibility: {rolloutlab: "0.1", contract: contract-adapter/v1}
capabilities: [contract-adapter]
contractAdapters: [{kind: ev, contractKind: event, api: {paths: paths, methods: [get], responses: responses, successStatus: "^2", rejectStatus: "^4"}}]
`,
	}
	for name, doc := range cases {
		if _, err := fromFiles(map[string][]byte{"plugin.yaml": []byte(doc)}); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	for _, e := range []string{"tcp://10.0.0.1:2375", "unix://host/var/run/docker.sock", "unix:///run/*/*/x.sock", "unix:///run/us*r/x.sock", "unix:///run/x.sock?a=1"} {
		if localEndpoint(e) == nil {
			t.Errorf("endpoint %s accepted", e)
		}
	}
	if err := localEndpoint("unix:///run/user/*/podman/podman.sock"); err != nil {
		t.Fatal(err)
	}
}

// RL-FR-33: a contract with a foreign source document stays an unresolved input until a pinned
// contract adapter imports it; then its routes come from the document and its approval digest
// binds the source file and the plugin digest.
func TestContractImportInProject(t *testing.T) {
	data := t.TempDir()
	st := Open(data)
	e, _, err := st.Install(contractRef, InstallOptions{By: "admin"})
	if err != nil {
		t.Fatal(err)
	}
	proj := t.TempDir()
	copyDir(t, "../../examples/warehouse", proj)
	src, _ := os.ReadFile(filepath.Join(contractRef, "conformance/openapi3/orders/input.yaml"))
	_ = os.WriteFile(filepath.Join(proj, "contracts/orders-v2.openapi.yaml"), src, 0o644)
	_ = os.WriteFile(filepath.Join(proj, "contracts/orders-api-v2.yaml"), []byte(`apiVersion: rolloutlab.io/v1
kind: Contract
id: orders-api-v2
contractKind: api
owner: team-orders
version: "2"
service: api
serviceVersion: v2
source: {format: openapi3, file: contracts/orders-v2.openapi.yaml}
provenance: {kind: declared, reference: contracts/orders-v2.openapi.yaml}
`), 0o644)
	// The glob contracts/*.yaml must not pick up the OpenAPI document itself as a contract.
	pf := filepath.Join(proj, "rolloutlab.yaml")
	b, _ := os.ReadFile(pf)
	base := strings.Replace(string(b), "contracts: [contracts/*.yaml]", "contracts: [contracts/orders-api-v1.yaml, contracts/orders-api-v2.yaml]", 1)
	if base == string(b) {
		t.Fatal("fixture: contracts line not found")
	}
	pinned := base + "plugins:\n  - {name: " + e.Name + ", version: " + e.Version + ", digest: \"" + e.Digest + "\"}\n"
	releases.SetPluginResolver(st)
	defer releases.SetPluginResolver(nil)

	_ = os.WriteFile(pf, []byte(base), 0o644)
	reg, err := releases.LoadDir(proj)
	if err != nil {
		t.Fatal(err)
	}
	if reg.Contracts["orders-api-v2"].API != nil {
		t.Fatal("unimported contract must have no routes")
	}
	_, missing, err := releases.Resolve(reg.Releases["release.yaml"], reg)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, m := range missing {
		found = found || strings.Contains(m.Ref+m.Need, "orders-api-v2")
	}
	if !found {
		t.Fatalf("unimported contract must be a missing input: %+v", missing)
	}

	_ = os.WriteFile(pf, []byte(pinned), 0o644)
	reg, err = releases.LoadDir(proj)
	if err != nil {
		t.Fatal(err)
	}
	api := reg.Contracts["orders-api-v2"].API
	if api == nil || len(api.Routes) != 2 || api.Routes[0].Path != "/orders" || strings.Join(api.Routes[0].RequiredFields, ",") != "qty,sku" {
		t.Fatalf("imported api: %+v", api)
	}
	if im := reg.Imported["orders-api-v2"]; im.PluginDigest != e.Digest || im.SourceDigest == "" {
		t.Fatalf("import record: %+v", im)
	}
	res, missing, err := releases.Resolve(reg.Releases["release.yaml"], reg)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range missing {
		if m.Kind == "contract" {
			t.Fatalf("imported contract still missing: %+v", m)
		}
	}
	if res.Inputs.Contracts["orders-api-v2"] == reg.Files["contracts/orders-api-v2.yaml"].Digest {
		t.Fatal("contract digest must bind the source document and the plugin")
	}
}

// RL-FR-33: a runtime adapter picks the first existing local socket; none existing is UNSUPPORTED.
func TestRuntimeAdapterEndpoint(t *testing.T) {
	p, err := Load(runtimeRef)
	if err != nil {
		t.Fatal(err)
	}
	if res, ok := Conformance(p); !ok {
		t.Fatalf("conformance: %+v", res)
	}
	a := p.Runtimes["rootless"]
	ep, err := a.Endpoint(func(s string) bool { return s == "/var/run/docker.sock" })
	if err != nil || ep != "unix:///var/run/docker.sock" {
		t.Fatalf("endpoint %q %v", ep, err)
	}
	if _, err := a.Endpoint(func(string) bool { return false }); domain.CodeOf(err) != domain.CodeUnsupported {
		t.Fatalf("no endpoint: %v", err)
	}
}
