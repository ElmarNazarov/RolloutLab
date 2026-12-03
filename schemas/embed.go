// Package schemas embeds the versioned public JSON Schemas so every surface validates against
// exactly the same contract documents (SD-04).
package schemas

import "embed"

//go:embed */*.json
var FS embed.FS

// Names of the schema documents (path inside FS).
const (
	ReleaseSpec = "release/release-spec.v1.schema.json"
	Project     = "release/project.v1.schema.json"
	Contract    = "release/contract.v1.schema.json"
	Policy      = "release/policy.v1.schema.json"
	LabManifest = "release/lab-manifest.v1.schema.json"
	Workload    = "workload/workload.v1.schema.json"
	Invariant   = "invariant/invariant.v1.schema.json"
	IR          = "ir/ir.v1.schema.json"
	PlanResult  = "plan/plan-result.v1.schema.json"
	Plan        = "plan/plan.v1.schema.json"
	Result      = "result/campaign-result.v1.schema.json"
	Bundle      = "bundle/manifest.v1.schema.json"
	Fixture     = "fixture/fixture-profile.v1.schema.json"
	Plugin      = "plugin/plugin.v1.schema.json"
)
