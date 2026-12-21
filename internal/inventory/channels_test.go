package inventory

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/rolloutlab/rolloutlab/internal/releases"
)

// RL-FR-16, RL-FR-17: the usage summary carries the channel topology, encoding, corpus and cache
// conventions of approved contracts, so the lab drives channels as the contracts declare them.
func TestChannelUseCarriesContractTopology(t *testing.T) {
	dir := t.TempDir()
	if err := os.CopyFS(dir, os.DirFS("../../examples/warehouse")); err != nil {
		t.Fatal(err)
	}
	contract := `apiVersion: rolloutlab.io/v1
kind: Contract
id: orders-events-v1
contractKind: event
version: "1"
service: api
serviceVersion: v1
event:
  channel: orders
  writes: OrderCreated.v1
  encoding: avro
  avroSchema: {type: record, name: OrderCreated, fields: [{name: id, type: long}]}
  exchange: {name: orders-x, type: topic}
  routingKey: orders.created.v1
  partitions: 3
  keyField: id
  outOfOrderAllowed: true
  corpus: events/orders-v1.jsonl
provenance: {kind: declared, reference: x}
`
	cache := `apiVersion: rolloutlab.io/v1
kind: Contract
id: catalog-cache-v1
contractKind: cache
version: "1"
service: api
serviceVersion: v1
cache:
  channel: catalog
  writes: Catalog.v1
  keyPattern: "catalog:{sku}"
  flags: true
  seed: [{key: sku-1, value: {name: Widget}}]
provenance: {kind: declared, reference: x}
`
	for rel, data := range map[string]string{"contracts/orders-events-v1.yaml": contract, "contracts/catalog-cache-v1.yaml": cache, "events/orders-v1.jsonl": "{\"id\": 1}\n"} {
		p := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	reg, err := releases.LoadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	spec := reg.Releases["release.yaml"]
	spec.Contracts = append(spec.Contracts, "orders-events-v1", "catalog-cache-v1")
	inv, err := Build(reg, spec, Options{ApprovedContracts: map[string]bool{"orders-events-v1": true, "catalog-cache-v1": true}})
	if err != nil {
		t.Fatal(err)
	}
	var ev, ca *ChannelUse
	for _, u := range inv.Usage {
		if u.Service != "api" || u.Version != "old" {
			continue
		}
		for i := range u.Channels {
			switch u.Channels[i].Channel {
			case "orders":
				ev = &u.Channels[i]
			case "catalog":
				ca = &u.Channels[i]
			}
		}
	}
	if ev == nil || ca == nil {
		t.Fatalf("channels missing from usage: %+v", inv.Usage)
	}
	if ev.Kind != "queue" || ev.Encoding != "avro" || len(ev.AvroSchema) == 0 || ev.Exchange == nil || ev.Exchange.Type != "topic" ||
		ev.RoutingKey != "orders.created.v1" || ev.Partitions != 3 || ev.KeyField != "id" || !ev.OutOfOrderAllowed || ev.Corpus != "events/orders-v1.jsonl" {
		t.Fatalf("event channel %+v", ev)
	}
	if ca.Kind != "cache" || ca.KeyPattern != "catalog:{sku}" || !ca.Flags || len(ca.Seed) != 1 || ca.Seed[0].Key != "sku-1" {
		t.Fatalf("cache channel %+v", ca)
	}
}
