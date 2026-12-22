// Package benchlab is the RolloutBench lab-level harness (RL-NFR-05, RL-NFR-06, RL-T-08, RL-T-23).
//
// It generates the lab campaign catalogue from the reference projects (examples/warehouse*,
// benchmarks/lab/apps/warehouse-go-mysql) and the three open-source scenarios (benchmarks/oss)
// through parameterised change families, records every case's expected outcome before any run
// (benchmarks/lab/manifest.json), selects a stratified holdout with a fixed seed and commits to it by
// SHA-256, runs the cases resumably through the campaign engine and computes the metrics.
//
// Nothing here executes text from a model or from an imported bundle: cases are data rendered from
// the families below, and the campaign engine treats them like any other project input.
package benchlab

import (
	"fmt"
	"slices"
	"sort"
	"strings"
)

// Label is the primary, disjoint label of a case (Master §12 RolloutBench).
type Label string

const (
	// LabelUnsafe: the change as supplied is unsafe and no rolling order of these statements and
	// revisions is safe. Expected: never TESTED_PASS; the PR-author order is detected.
	LabelUnsafe Label = "unsafe"
	// LabelAlternative: the PR-author order is unsafe but a feasible safe order exists. Expected: the
	// PR-author order is detected and the planner's alternative is lab-confirmed (TESTED_PASS).
	LabelAlternative Label = "alternative"
	// LabelControl: the PR-author order is safe as written. Expected: TESTED_PASS.
	LabelControl Label = "control"
)

// Campaign outcomes a case can expect.
const (
	ExpectTestedPass    = "TESTED_PASS"
	ExpectNotTestedPass = "NOT_TESTED_PASS"
)

// Base is one lab project the families are applied to.
type Base struct {
	ID      string `json:"id"`
	Source  string `json:"source"` // repository-relative project directory
	Project string `json:"project"`
	Runtime string `json:"runtime"`
	Store   string `json:"store"`            // postgres-16 | postgres-17 | mysql-8
	Broker  string `json:"broker,omitempty"` // rabbitmq | kafka
	Cache   string `json:"cache,omitempty"`  // redis | memcached
	Stack   string `json:"stack"`            // application stack of the services under test
	// Rolling are the deploy actions of a full roll, in order (one per replica step).
	Rolling []string `json:"rolling"`
	// Dialect of the migration SQL the families render (postgres | mysql); "" for OSS scenarios,
	// which are used as they are.
	Dialect string `json:"dialect,omitempty"`
	// pg16 swaps the PostgreSQL 17 image and declared version for PostgreSQL 16.
	PG16 bool `json:"-"`
	// OSS marks an open-source scenario: release and candidates are used unchanged.
	OSS bool `json:"oss,omitempty"`
}

// Backend is the runtime/store/broker/cache key used for stratification and coverage.
func (b Base) Backend() string {
	return strings.Join([]string{b.Runtime, b.Store, b.Broker, b.Cache}, "|")
}

// Release actions shared by the warehouse-shaped bases.
const (
	ActExpand   = "migrate:expand_orders"
	ActBackfill = "migrate:populate_shipping_status"
	ActContract = "migrate:remove_old_status"
	ActAPI      = "deploy:api"
	ActWorker   = "deploy:worker"
	ActNotNull  = "migrate:shipping_status_not_null"
	ActIndex    = "migrate:orders_sku_index"
)

var (
	apiRoll    = []string{ActAPI, ActAPI}
	workerRoll = []string{ActAPI, ActAPI, ActWorker}
)

// Bases is the fixed list of lab projects (order is part of the benchmark definition).
var Bases = []Base{
	{ID: "pg17-py", Source: "examples/warehouse", Project: "demo-order", Runtime: "compose-pg", Store: "postgres-17", Stack: "fastapi", Rolling: apiRoll, Dialect: "postgres"},
	{ID: "pg16-py", Source: "examples/warehouse", Project: "demo-order", Runtime: "compose-pg", Store: "postgres-16", Stack: "fastapi", Rolling: apiRoll, Dialect: "postgres", PG16: true},
	{ID: "pg17-nest", Source: "examples/warehouse-nestjs", Project: "demo-order-nestjs", Runtime: "compose-pg", Store: "postgres-17", Stack: "nestjs", Rolling: apiRoll, Dialect: "postgres"},
	{ID: "rabbit-go", Source: "examples/warehouse-go", Project: "demo-order-go", Runtime: "compose-pg-rabbitmq", Store: "postgres-17", Broker: "rabbitmq", Stack: "go", Rolling: workerRoll, Dialect: "postgres"},
	{ID: "rabbit-go-pg16", Source: "examples/warehouse-go", Project: "demo-order-go", Runtime: "compose-pg-rabbitmq", Store: "postgres-16", Broker: "rabbitmq", Stack: "go", Rolling: workerRoll, Dialect: "postgres", PG16: true},
	{ID: "rabbit-nest", Source: "examples/warehouse-nestjs-worker", Project: "demo-order-nestjs-worker", Runtime: "compose-pg-rabbitmq", Store: "postgres-17", Broker: "rabbitmq", Stack: "nestjs", Rolling: workerRoll, Dialect: "postgres"},
	{ID: "kafka-go", Source: "examples/warehouse-go-kafka", Project: "demo-order-go-kafka", Runtime: "compose-pg-kafka", Store: "postgres-17", Broker: "kafka", Stack: "go", Rolling: workerRoll, Dialect: "postgres"},
	{ID: "mysql-go", Source: "benchmarks/lab/apps/warehouse-go-mysql", Project: "demo-order-go-mysql", Runtime: "compose-mysql", Store: "mysql-8", Stack: "go", Rolling: apiRoll, Dialect: "mysql"},
	{ID: "redis-py", Source: "examples/warehouse", Project: "demo-order", Runtime: "compose-pg", Store: "postgres-17", Cache: "redis", Stack: "fastapi", Rolling: apiRoll, Dialect: "postgres"},
	{ID: "memcached-py", Source: "examples/warehouse", Project: "demo-order", Runtime: "compose-pg", Store: "postgres-17", Cache: "memcached", Stack: "fastapi", Rolling: apiRoll, Dialect: "postgres"},
	{ID: "oss-umami", Source: "benchmarks/oss/umami-visit-id", Project: "oss-umami-visit-id", Runtime: "compose-pg", Store: "postgres-17", Stack: "go-harness", OSS: true},
	{ID: "oss-miniflux", Source: "benchmarks/oss/miniflux-api-key-hash", Project: "oss-miniflux-api-key-hash", Runtime: "compose-pg", Store: "postgres-17", Stack: "go-harness", OSS: true},
	{ID: "oss-supabase", Source: "benchmarks/oss/supabase-auth-identity-pk", Project: "oss-supabase-auth-identity-pk", Runtime: "compose-pg", Store: "postgres-17", Stack: "go-harness", OSS: true},
}

// BaseByID returns the named base.
func BaseByID(id string) (Base, bool) {
	for _, b := range Bases {
		if b.ID == id {
			return b, true
		}
	}
	return Base{}, false
}

// Migration is one release migration entry.
type Migration struct {
	ID     string `json:"id"`
	Phase  string `json:"phase"`
	Recipe string `json:"approvedRecipeRef"`
}

var (
	migExpand   = Migration{ID: "expand_orders", Phase: "expand", Recipe: "migration-01"}
	migBackfill = Migration{ID: "populate_shipping_status", Phase: "backfill", Recipe: "migration-02"}
	migContract = Migration{ID: "remove_old_status", Phase: "contract", Recipe: "migration-03"}
	migNotNull  = Migration{ID: "shipping_status_not_null", Phase: "contract", Recipe: "migration-n1"}
	migIndex    = Migration{ID: "orders_sku_index", Phase: "expand", Recipe: "migration-i1"}
)

// Variant is what a family changes in a base project. Every field is data: files are written
// verbatim into the materialised project, nothing is executed by the harness.
type Variant struct {
	// PR is the hand-written PR-author order (candidate "pr-author"); nil keeps the base's.
	PR []string `json:"pr,omitempty"`
	// Migrations replaces the release migrations; nil keeps the base's.
	Migrations []Migration `json:"migrations,omitempty"`
	// Files are written over the base project (repository-style slash paths).
	Files map[string]string `json:"files,omitempty"`
	// Recipes are YAML flow mappings appended to the project's recipes.
	Recipes []string `json:"recipes,omitempty"`
	// Contracts are contract ids added to the release.
	Contracts []string `json:"contracts,omitempty"`
}

// Expected is the outcome recorded before any run (RolloutBench: expected outcomes are fixed in
// benchmarks/lab/manifest.json and only change with a new benchmark version).
type Expected struct {
	Label Label `json:"label"`
	// PRAuthor is "unsafe" (must be detected: MODEL_UNSAFE or OBSERVED_UNSAFE) or "safe".
	PRAuthor string `json:"prAuthor"`
	// Campaign is TESTED_PASS or NOT_TESTED_PASS.
	Campaign string `json:"campaign"`
	// ReferenceOrder is a safe order known from first principles (alternative and control cases);
	// any lab-confirmed planner order counts, this one documents feasibility.
	ReferenceOrder []string `json:"referenceOrder,omitempty"`
	// LabObservable: the PR-author failure is expected to be observed by a lab oracle. When false
	// the break is declared in contracts the reference app does not exercise (event channel, cache
	// shape), so it can only be detected by the model; the lab cannot observe it.
	LabObservable bool `json:"labObservable"`
}

// Case is one lab campaign of the benchmark.
type Case struct {
	ID       string   `json:"id"`
	Family   string   `json:"family"`
	Change   string   `json:"change"` // change category of the family
	Base     Base     `json:"base"`
	Why      string   `json:"why"`
	Variant  Variant  `json:"variant"`
	Expected Expected `json:"expected"`
}

// Stratum is the stratification key of a case: change family plus backend.
func (c Case) Stratum() string { return c.Family + "@" + c.Base.Backend() }

// Family is a parameterised change family.
type Family struct {
	ID     string
	Change string
	Label  Label
	Why    string
	Bases  []string
	// LabObservable as in Expected.
	LabObservable bool
	Build         func(b Base) Variant
}

func concat(parts ...[]string) []string {
	var out []string
	for _, p := range parts {
		out = append(out, p...)
	}
	return out
}

// safeOrder is expand, the full roll, backfill, contract: the order that keeps every revision's
// columns present while it runs and backfills only once no old writer is left.
func safeOrder(b Base) []string {
	return concat([]string{ActExpand}, b.Rolling, []string{ActBackfill, ActContract})
}

// midRoll rolls one API replica, then backfills and contracts, then finishes the roll.
func midRoll(b Base) []string {
	return concat([]string{ActExpand, ActAPI, ActBackfill, ActContract}, b.Rolling[1:])
}

func file(dialect, pg, my string) string {
	if dialect == "mysql" {
		return my
	}
	return pg
}

const (
	expandPG = "ALTER TABLE orders ADD COLUMN shipping_status text;\nALTER TABLE orders ALTER COLUMN status SET DEFAULT 'new';\n"
	expandMy = "ALTER TABLE orders ADD COLUMN shipping_status VARCHAR(32);\nALTER TABLE orders ALTER COLUMN status SET DEFAULT 'new';\n"
)

func header(why string) string { return "-- RolloutBench lab case (benchmarks/lab): " + why + "\n" }

func eventContracts(writer1, writer2 string, reads1, reads2 []string) map[string]string {
	c := func(v, writes string, reads []string) string {
		return "apiVersion: rolloutlab.io/v1\nkind: Contract\nid: orders-api-events-" + v + "\ncontractKind: event\nowner: team-orders\nversion: \"" +
			strings.TrimPrefix(v, "v") + "\"\nservice: api\nserviceVersion: " + v + "\nevent: {channel: orders.events, writes: " + writes +
			", reads: [" + strings.Join(reads, ", ") + "]}\nprovenance: {kind: declared, reference: benchmarks/lab (RolloutBench lab case)}\n"
	}
	return map[string]string{
		"contracts/orders-api-events-v1.yaml": c("v1", writer1, reads1),
		"contracts/orders-api-events-v2.yaml": c("v2", writer2, reads2),
	}
}

// cacheContract renders a cache contract of the api service.
func cacheContract(v, channel, keyPattern, writes string, reads []string) string {
	return "apiVersion: rolloutlab.io/v1\nkind: Contract\nid: catalog-cache-" + v + "\ncontractKind: cache\nowner: team-orders\nversion: \"" +
		strings.TrimPrefix(v, "v") + "\"\nservice: api\nserviceVersion: " + v + "\ncache:\n  channel: " + channel + "\n  writes: " + writes +
		"\n  reads: [" + strings.Join(reads, ", ") + "]\n  keyPattern: \"" + keyPattern + "\"\n  seed: [{key: sku-1, value: {name: Widget}}]\n" +
		"provenance: {kind: declared, reference: benchmarks/lab (RolloutBench lab case)}\n"
}

// CacheContractIDs are the cache contracts every cache base declares.
var CacheContractIDs = []string{"catalog-cache-v1", "catalog-cache-v2"}

// baseCacheContracts are the compatible cache contracts of a cache base: both revisions write and
// read Catalog.v1 under catalog:{sku}.
func baseCacheContracts() map[string]string {
	return map[string]string{
		"contracts/catalog-cache-v1.yaml": cacheContract("v1", "catalog", "catalog:{sku}", "Catalog.v1", []string{"Catalog.v1"}),
		"contracts/catalog-cache-v2.yaml": cacheContract("v2", "catalog", "catalog:{sku}", "Catalog.v1", []string{"Catalog.v1"}),
	}
}

// Families is the fixed family list (order is part of the benchmark definition).
var Families = []Family{
	// ---- alternative: PR-author order unsafe, a safe order exists ----
	{ID: "alt-contract-before-roll", Change: "column-drop", Label: LabelAlternative, LabObservable: true,
		Why:   "PR migrates everything (expand, backfill, contract) before rolling: old replicas lose orders.status",
		Bases: []string{"pg17-py", "pg16-py", "pg17-nest", "rabbit-go", "rabbit-go-pg16", "rabbit-nest", "kafka-go", "mysql-go", "redis-py", "memcached-py"},
		Build: func(b Base) Variant {
			return Variant{PR: concat([]string{ActExpand, ActBackfill, ActContract}, b.Rolling)}
		}},
	{ID: "alt-deploy-before-expand", Change: "column-add", Label: LabelAlternative, LabObservable: true,
		Why:   "PR rolls the new revision before the column it reads and writes exists",
		Bases: []string{"pg17-py", "pg17-nest", "rabbit-go", "kafka-go", "mysql-go"},
		Build: func(b Base) Variant {
			return Variant{PR: concat(b.Rolling, []string{ActExpand, ActBackfill, ActContract})}
		}},
	{ID: "alt-backfill-before-drain", Change: "backfill", Label: LabelAlternative, LabObservable: true,
		Why:   "PR backfills while old writers still insert rows without shipping_status",
		Bases: []string{"pg16-py", "rabbit-nest"},
		Build: func(b Base) Variant {
			return Variant{PR: concat([]string{ActExpand, ActBackfill}, b.Rolling, []string{ActContract})}
		}},
	{ID: "alt-contract-mid-roll", Change: "column-drop", Label: LabelAlternative, LabObservable: true,
		Why:   "PR contracts with one old API replica still serving",
		Bases: []string{"pg17-py", "rabbit-go-pg16", "memcached-py"},
		Build: func(b Base) Variant { return Variant{PR: midRoll(b)} }},
	{ID: "alt-notnull-after-backfill", Change: "not-null-backfill", Label: LabelAlternative, LabObservable: true,
		Why:   "NOT NULL on shipping_status right after the backfill, before old writers (which never set it) are gone",
		Bases: []string{"pg17-py", "pg16-py", "rabbit-go"},
		Build: func(b Base) Variant {
			return Variant{
				PR:         concat([]string{ActExpand, ActBackfill, ActNotNull, ActContract}, b.Rolling),
				Migrations: []Migration{migExpand, migBackfill, migNotNull, migContract},
				Files: map[string]string{
					"migrations/002_shipping_status_not_null.sql":      header("NOT NULL once every row and writer has shipping_status") + "ALTER TABLE orders ALTER COLUMN shipping_status SET NOT NULL;\n",
					"migrations/002_shipping_status_not_null_down.sql": header("reverse of the NOT NULL step") + "ALTER TABLE orders ALTER COLUMN shipping_status DROP NOT NULL;\n",
				},
				Recipes: []string{"{id: migration-n1, kind: sql, file: migrations/002_shipping_status_not_null.sql, transactional: true, reversible: migrations/002_shipping_status_not_null_down.sql}"},
			}
		}},
	{ID: "alt-rename-contract", Change: "column-rename", Label: LabelAlternative, LabObservable: true,
		Why:   "the contract renames orders.status instead of dropping it while old replicas still use it",
		Bases: []string{"pg17-py", "pg17-nest", "kafka-go"},
		Build: func(b Base) Variant {
			return Variant{
				PR: concat([]string{ActExpand, ActBackfill, ActContract}, b.Rolling),
				Files: map[string]string{
					"migrations/003_contract.sql":      header("contract renames the old column") + "ALTER TABLE orders RENAME COLUMN status TO legacy_status;\n",
					"migrations/003_contract_down.sql": header("reverse of the rename") + "ALTER TABLE orders RENAME COLUMN legacy_status TO status;\n",
				},
			}
		}},
	{ID: "alt-oss-not-null-backfill", Change: "not-null-backfill", Label: LabelAlternative, LabObservable: true,
		Why:   "umami 05_add_visit_id: add, backfill and SET NOT NULL in one migration before the roll (upstream order)",
		Bases: []string{"oss-umami"},
		Build: func(Base) Variant { return Variant{} }},

	// ---- unsafe: no safe order of these statements and revisions ----
	{ID: "unsafe-drop-table", Change: "table-drop", Label: LabelUnsafe, LabObservable: true,
		Why:   "the contract drops the orders table both revisions use",
		Bases: []string{"pg17-py", "pg16-py", "rabbit-nest", "kafka-go", "mysql-go"},
		Build: func(b Base) Variant {
			return Variant{PR: concat([]string{ActExpand, ActBackfill, ActContract}, b.Rolling),
				Files: map[string]string{"migrations/003_contract.sql": header("contract drops the shared table") + "DROP TABLE orders;\n"}}
		}},
	{ID: "unsafe-drop-shared-column", Change: "column-drop", Label: LabelUnsafe, LabObservable: true,
		Why:   "the contract also drops orders.qty, which the new revision still reads and writes",
		Bases: []string{"pg17-py", "pg17-nest", "rabbit-go", "mysql-go"},
		Build: func(b Base) Variant {
			return Variant{PR: concat([]string{ActExpand, ActBackfill, ActContract}, b.Rolling),
				Files: map[string]string{"migrations/003_contract.sql": header("contract drops a column the new revision uses") + "ALTER TABLE orders DROP COLUMN status;\nALTER TABLE orders DROP COLUMN qty;\n"}}
		}},
	{ID: "unsafe-rename-shared-column", Change: "column-rename", Label: LabelUnsafe, LabObservable: true,
		Why:   "the expand renames orders.sku, which both revisions read and write",
		Bases: []string{"pg16-py", "rabbit-go-pg16", "kafka-go", "mysql-go"},
		Build: func(b Base) Variant {
			return Variant{PR: concat([]string{ActExpand, ActBackfill, ActContract}, b.Rolling),
				Files: map[string]string{"migrations/001_expand.sql": header("expand renames a shared column") +
					file(b.Dialect, expandPG, expandMy) + "ALTER TABLE orders RENAME COLUMN sku TO item_sku;\n"}}
		}},
	{ID: "unsafe-add-not-null-no-default", Change: "column-add", Label: LabelUnsafe, LabObservable: true,
		Why:   "the expand adds shipping_status NOT NULL without a default: old inserts fail at once, the new revision needs the column",
		Bases: []string{"pg17-py", "pg17-nest", "rabbit-nest", "redis-py"},
		Build: func(b Base) Variant {
			return Variant{PR: concat([]string{ActExpand, ActBackfill, ActContract}, b.Rolling),
				Files: map[string]string{"migrations/001_expand.sql": header("NOT NULL column without default") +
					"ALTER TABLE orders ADD COLUMN shipping_status text NOT NULL;\nALTER TABLE orders ALTER COLUMN status SET DEFAULT 'new';\n"}}
		}},
	{ID: "unsafe-db-contract-requires-dropped", Change: "column-drop", Label: LabelUnsafe, LabObservable: false,
		Why:   "the contract drops orders.created_at, which the approved v2 DB contract requires",
		Bases: []string{"pg17-py", "rabbit-go", "memcached-py"},
		Build: func(b Base) Variant {
			return Variant{PR: concat([]string{ActExpand, ActBackfill, ActContract}, b.Rolling), Contracts: []string{"orders-db-v2"},
				Files: map[string]string{
					"migrations/003_contract.sql": header("contract drops a column the v2 DB contract requires") + "ALTER TABLE orders DROP COLUMN status;\nALTER TABLE orders DROP COLUMN created_at;\n",
					"contracts/orders-db-v2.yaml": "apiVersion: rolloutlab.io/v1\nkind: Contract\nid: orders-db-v2\ncontractKind: db\nowner: team-orders\nversion: \"2\"\nservice: api\nserviceVersion: v2\n" +
						"db:\n  requires: [\"col:orders.created_at\", \"col:orders.shipping_status\"]\nprovenance: {kind: declared, reference: benchmarks/lab (RolloutBench lab case)}\n",
				}}
		}},
	{ID: "unsafe-event-schema-break", Change: "event-schema", Label: LabelUnsafe, LabObservable: false,
		Why:   "event schema break: each API revision reads only its own event version on orders.events",
		Bases: []string{"rabbit-go", "kafka-go", "rabbit-nest"},
		Build: func(b Base) Variant {
			return Variant{PR: safeOrder(b), Contracts: []string{"orders-api-events-v1", "orders-api-events-v2"},
				Files: eventContracts("order.v1", "order.v2", []string{"order.v1"}, []string{"order.v2"})}
		}},
	{ID: "unsafe-event-new-writer-old-reader", Change: "event-schema", Label: LabelUnsafe, LabObservable: false,
		Why:   "the new revision publishes order.v2 that old consumers cannot read (producer before consumer)",
		Bases: []string{"rabbit-go-pg16", "kafka-go"},
		Build: func(b Base) Variant {
			return Variant{PR: safeOrder(b), Contracts: []string{"orders-api-events-v1", "orders-api-events-v2"},
				Files: eventContracts("order.v1", "order.v2", []string{"order.v1"}, []string{"order.v1", "order.v2"})}
		}},
	{ID: "unsafe-event-new-reader-old-writer", Change: "event-schema", Label: LabelUnsafe, LabObservable: false,
		Why:   "the new revision reads only order.v2 while old replicas keep publishing order.v1 (consumer before producer)",
		Bases: []string{"rabbit-nest"},
		Build: func(b Base) Variant {
			return Variant{PR: safeOrder(b), Contracts: []string{"orders-api-events-v1", "orders-api-events-v2"},
				Files: eventContracts("order.v1", "order.v2", []string{"order.v1", "order.v2"}, []string{"order.v2"})}
		}},
	{ID: "unsafe-cache-shape-break", Change: "cache-value", Label: LabelUnsafe, LabObservable: false,
		Why:   "the new revision writes Catalog.v2 entries under the same keys that old replicas read as Catalog.v1",
		Bases: []string{"redis-py", "memcached-py"},
		Build: func(b Base) Variant {
			return Variant{PR: safeOrder(b), Files: map[string]string{
				"contracts/catalog-cache-v2.yaml": cacheContract("v2", "catalog", "catalog:{sku}", "Catalog.v2", []string{"Catalog.v1", "Catalog.v2"})}}
		}},
	{ID: "unsafe-cache-strict-reader", Change: "cache-value", Label: LabelUnsafe, LabObservable: false,
		Why:   "the new revision reads only Catalog.v2 while seeded entries and old writers keep Catalog.v1 under the same keys",
		Bases: []string{"redis-py", "memcached-py"},
		Build: func(b Base) Variant {
			return Variant{PR: safeOrder(b), Files: map[string]string{
				"contracts/catalog-cache-v1.yaml": cacheContract("v1", "catalog", "catalog:{sku}", "Catalog.v1", []string{"Catalog.v1", "Catalog.v2"}),
				"contracts/catalog-cache-v2.yaml": cacheContract("v2", "catalog", "catalog:{sku}", "Catalog.v2", []string{"Catalog.v2"})}}
		}},
	{ID: "unsafe-oss-token-hash", Change: "column-replace", Label: LabelUnsafe, LabObservable: true,
		Why:   "miniflux api_keys token -> token_hash: no rolling order exists without a code change (upstream order)",
		Bases: []string{"oss-miniflux"},
		Build: func(Base) Variant { return Variant{} }},
	{ID: "unsafe-oss-pk-swap", Change: "column-rename", Label: LabelUnsafe, LabObservable: true,
		Why:   "supabase auth identities: id renamed to provider_id and a new uuid primary key, in PL/pgSQL (upstream order)",
		Bases: []string{"oss-supabase"},
		Build: func(Base) Variant { return Variant{} }},

	// ---- control: the PR-author order is safe as written ----
	{ID: "ctl-safe-order", Change: "expand-contract", Label: LabelControl, LabObservable: true,
		Why:   "healthy expand/contract: expand, roll every replica, backfill, contract",
		Bases: []string{"pg17-py", "pg16-py", "pg17-nest", "rabbit-go", "rabbit-go-pg16", "rabbit-nest", "kafka-go", "mysql-go", "redis-py", "memcached-py"},
		Build: func(b Base) Variant { return Variant{PR: safeOrder(b)} }},
	{ID: "ctl-add-index", Change: "index-add", Label: LabelControl, LabObservable: true,
		Why:   "an additional index on orders.sku before the expand; the order is otherwise the safe one",
		Bases: []string{"pg17-py", "rabbit-go", "mysql-go"},
		Build: func(b Base) Variant {
			tx := "true"
			if b.Dialect == "mysql" {
				tx = "false"
			}
			return Variant{
				PR:         concat([]string{ActIndex}, safeOrder(b)),
				Migrations: []Migration{migIndex, migExpand, migBackfill, migContract},
				Files:      map[string]string{"migrations/000_orders_sku_index.sql": header("additive index") + "CREATE INDEX orders_sku_idx ON orders (sku);\n"},
				Recipes:    []string{"{id: migration-i1, kind: sql, file: migrations/000_orders_sku_index.sql, transactional: " + tx + "}"},
			}
		}},
	{ID: "ctl-cache-key-namespaced", Change: "cache-key", Label: LabelControl, LabObservable: true,
		Why:   "cache key change done safely: the new revision writes and reads Catalog.v2 under a new key namespace",
		Bases: []string{"redis-py", "memcached-py"},
		Build: func(b Base) Variant {
			return Variant{PR: safeOrder(b), Files: map[string]string{
				"contracts/catalog-cache-v2.yaml": cacheContract("v2", "catalog-v2", "catalog:v2:{sku}", "Catalog.v2", []string{"Catalog.v2"})}}
		}},
}

// Generate renders the catalogue: every family on each of its bases, sorted by case id.
func Generate() ([]Case, error) {
	var out []Case
	seen := map[string]bool{}
	for _, f := range Families {
		for _, bid := range f.Bases {
			b, ok := BaseByID(bid)
			if !ok {
				return nil, fmt.Errorf("family %s: unknown base %s", f.ID, bid)
			}
			v := f.Build(b)
			c := Case{ID: f.ID + "/" + b.ID, Family: f.ID, Change: f.Change, Base: b, Why: f.Why, Variant: v}
			if seen[c.ID] {
				return nil, fmt.Errorf("duplicate case %s", c.ID)
			}
			seen[c.ID] = true
			c.Expected = Expected{Label: f.Label, LabObservable: f.LabObservable}
			switch f.Label {
			case LabelUnsafe:
				c.Expected.PRAuthor, c.Expected.Campaign = "unsafe", ExpectNotTestedPass
			case LabelAlternative:
				c.Expected.PRAuthor, c.Expected.Campaign = "unsafe", ExpectTestedPass
			case LabelControl:
				c.Expected.PRAuthor, c.Expected.Campaign = "safe", ExpectTestedPass
			}
			if f.Label != LabelUnsafe && !b.OSS {
				switch {
				case f.Label == LabelControl:
					c.Expected.ReferenceOrder = slices.Clone(v.PR)
				case slices.Contains(v.PR, ActNotNull):
					c.Expected.ReferenceOrder = concat([]string{ActExpand}, b.Rolling, []string{ActBackfill, ActNotNull, ActContract})
				default:
					c.Expected.ReferenceOrder = safeOrder(b)
				}
			}
			if b.ID == "oss-umami" {
				c.Expected.ReferenceOrder = []string{"migrate:add_visit_id", ActAPI, ActAPI, "migrate:backfill_visit_id", "migrate:visit_id_not_null"}
			}
			if b.Cache != "" {
				files := baseCacheContracts()
				for k, s := range v.Files {
					files[k] = s
				}
				c.Variant.Files = files
				c.Variant.Contracts = append(slices.Clone(CacheContractIDs), v.Contracts...)
			}
			out = append(out, c)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// Counts returns the number of cases per label.
func Counts(cs []Case) map[Label]int {
	m := map[Label]int{}
	for _, c := range cs {
		m[c.Expected.Label]++
	}
	return m
}
