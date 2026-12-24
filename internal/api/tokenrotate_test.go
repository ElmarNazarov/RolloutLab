package api

import "testing"

// RL-FR-01: POST /v1/projects/{p}/tokens/{principal}/rotate issues a new token; without a grace
// window the old token is refused at once; developers cannot rotate.
func TestTokenRotationAPI(t *testing.T) {
	e := setup(t)
	resp, m := e.do(t, "owner", "POST", "/v1/projects", map[string]any{"id": "demo-order", "name": "Demo", "registryPath": "../../examples/warehouse"})
	expect(t, resp, m, 201)
	resp, m = e.do(t, "owner", "PUT", "/v1/projects/demo-order/members/dev@example.test", map[string]any{"role": "developer"})
	expect(t, resp, m, 200)
	resp, m = e.do(t, "owner", "POST", "/v1/projects/demo-order/tokens", map[string]any{"name": "ci", "scopes": []string{"read"}})
	expect(t, resp, m, 201)
	e.tokens["ci"] = m["token"].(string)
	prn := m["principal"].(map[string]any)["id"].(string)
	resp, m = e.do(t, "ci", "GET", "/v1/projects/demo-order/releases", nil)
	expect(t, resp, m, 200)

	resp, m = e.do(t, "dev", "POST", "/v1/projects/demo-order/tokens/"+prn+"/rotate", map[string]any{"graceSeconds": 0})
	expect(t, resp, m, 403)
	resp, m = e.do(t, "owner", "POST", "/v1/projects/demo-order/tokens/"+prn+"/rotate", map[string]any{"graceSeconds": 999999999})
	expect(t, resp, m, 422)
	resp, m = e.do(t, "owner", "POST", "/v1/projects/demo-order/tokens/"+prn+"/rotate", map[string]any{"graceSeconds": 0})
	expect(t, resp, m, 201)
	newTok := m["token"].(string)
	if newTok == "" || newTok == e.tokens["ci"] {
		t.Fatalf("rotation must return a new token: %v", m)
	}
	resp, m = e.do(t, "ci", "GET", "/v1/projects/demo-order/releases", nil)
	expect(t, resp, m, 401)
	e.tokens["ci2"] = newTok
	resp, m = e.do(t, "ci2", "GET", "/v1/projects/demo-order/releases", nil)
	expect(t, resp, m, 200)
	resp, m = e.do(t, "owner", "POST", "/v1/projects/demo-order/tokens/"+prn+"/rotate", nil)
	expect(t, resp, m, 409)
}
