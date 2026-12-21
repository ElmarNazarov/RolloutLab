package releases

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rolloutlab/rolloutlab/schemas"
)

func contractDoc(event, cache string) string {
	d := "apiVersion: rolloutlab.io/v1\nkind: Contract\nid: c1\ncontractKind: event\nversion: \"1\"\nservice: orders\nserviceVersion: v1\nprovenance: {kind: declared, reference: x}\n"
	if event != "" {
		d += "event: " + event + "\n"
	}
	if cache != "" {
		d += "cache: " + cache + "\n"
	}
	return d
}

const avroOrder = `{"type": "record", "name": "OrderCreated", "fields": [{"name": "id", "type": "long"}, {"name": "sku", "type": "string"}]}`

// RL-FR-16: event contracts declare an encoding (avro needs a record schema), a RabbitMQ exchange
// (direct, topic or fanout) with routing and binding keys, Kafka partitions and consumer group.
func TestEventContractEncodingAndTopologySchema(t *testing.T) {
	for ev, ok := range map[string]bool{
		"{channel: orders, writes: OrderCreated.v1}":                                                            true,
		"{channel: orders, writes: OrderCreated.v1, encoding: json}":                                            true,
		"{channel: orders, writes: OrderCreated.v1, encoding: avro}":                                            false,
		"{channel: orders, writes: OrderCreated.v1, encoding: avro, avroSchema: " + avroOrder + "}":             true,
		"{channel: orders, writes: OrderCreated.v1, encoding: avro, avroSchema: {type: string}}":                false,
		"{channel: orders, writes: OrderCreated.v1, encoding: protobuf}":                                        false,
		"{channel: orders, exchange: {name: orders-x, type: topic}, routingKey: orders.created.v1}":             true,
		"{channel: orders, exchange: {name: orders-x, type: fanout}, queue: billing-orders, bindingKey: \"#\"}": true,
		"{channel: orders, exchange: {name: orders-x, type: headers}}":                                          false,
		"{channel: orders, partitions: 3, consumerGroup: billing, keyField: id}":                                true,
		"{channel: orders, partitions: 0}":                                                                      false,
		"{channel: orders, routingKey: \"bad key\"}":                                                            false,
		"{channel: orders, writes: OrderCreated.v1, corpus: events/orders-v1.jsonl}":                            true,
	} {
		var c Contract
		err := Decode([]byte(contractDoc(ev, "")), schemas.Contract, &c)
		if (err == nil) != ok {
			t.Fatalf("%s: err %v, want ok=%v", ev, err, ok)
		}
	}
	var c Contract
	if err := Decode([]byte(contractDoc("{channel: orders, writes: A, encoding: avro, avroSchema: "+avroOrder+", exchange: {name: x, type: topic}, routingKey: a.b, partitions: 2}", "")), schemas.Contract, &c); err != nil {
		t.Fatal(err)
	}
	if c.Event.Encoding != "avro" || !json.Valid(c.Event.AvroSchema) || c.Event.Exchange.Type != "topic" || c.Event.RoutingKey != "a.b" || c.Event.Partitions != 2 {
		t.Fatalf("decoded %+v", c.Event)
	}
}

// RL-FR-17: cache contracts declare a key convention with exactly one placeholder, flag storage
// (which needs a key pattern) and bounded seed entries whose values are strings or objects.
func TestCacheContractKeyPatternAndSeedSchema(t *testing.T) {
	many := make([]string, 257)
	for i := range many {
		many[i] = "{key: k, value: v}"
	}
	for cache, ok := range map[string]bool{
		"{channel: catalog, keyPattern: \"catalog:{id}\"}":                                                    true,
		"{channel: catalog, keyPattern: \"app/v2/catalog:{sku}:json\"}":                                       true,
		"{channel: catalog, keyPattern: catalog}":                                                             false,
		"{channel: catalog, keyPattern: \"a:{x}:{y}\"}":                                                       false,
		"{channel: catalog, keyPattern: \"a b:{x}\"}":                                                         false,
		"{channel: flags, flags: true}":                                                                       false,
		"{channel: flags, flags: true, keyPattern: \"cfg:flag:{name}\"}":                                      true,
		"{channel: catalog, seed: [{key: \"42\", value: {sku: sku-1, price: \"10\"}}, {key: x, value: raw}]}": true,
		"{channel: catalog, seed: [{key: \"42\", value: 7}]}":                                                 false,
		"{channel: catalog, seed: [{key: \"has space\", value: v}]}":                                          false,
		"{channel: catalog, seed: [" + strings.Join(many, ", ") + "]}":                                        false,
	} {
		var c Contract
		err := Decode([]byte(contractDoc("", cache)), schemas.Contract, &c)
		if (err == nil) != ok {
			t.Fatalf("%s: err %v, want ok=%v", cache, err, ok)
		}
	}
}

// RL-FR-16: on load an Avro schema must compile and a corpus must be a bounded release file of JSON
// objects; the corpus is part of the contract's approval digest.
func TestCorpusAndAvroValidatedOnLoad(t *testing.T) {
	dir := t.TempDir()
	if err := os.CopyFS(dir, os.DirFS("../../examples/warehouse")); err != nil {
		t.Fatal(err)
	}
	write := func(rel, data string) {
		t.Helper()
		p := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	doc := func(event string) string {
		return strings.Replace(strings.Replace(contractDoc(event, ""), "id: c1", "id: orders-events-v1", 1), "service: orders", "service: api", 1)
	}
	write("contracts/orders-events-v1.yaml", doc("{channel: orders, writes: OrderCreated.v1, encoding: avro, avroSchema: "+avroOrder+", corpus: events/orders-v1.jsonl}"))
	write("events/orders-v1.jsonl", "{\"id\": 12345678901234, \"sku\": \"sku-1\"}\n\n{\"id\": 2, \"sku\": \"sku-2\"}\n")
	reg, err := LoadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	entries, err := reg.Corpus("events/orders-v1.jsonl")
	if err != nil || len(entries) != 2 {
		t.Fatalf("corpus %v %v", entries, err)
	}
	if n, ok := entries[0]["id"].(json.Number); !ok || n.String() != "12345678901234" {
		t.Fatalf("corpus numbers must stay exact: %#v", entries[0]["id"])
	}
	spec := reg.Releases["release.yaml"]
	spec.Contracts = append(spec.Contracts, "orders-events-v1")
	r1, _, err := Resolve(spec, reg)
	if err != nil {
		t.Fatal(err)
	}
	write("events/orders-v1.jsonl", "{\"id\": 3, \"sku\": \"sku-3\"}\n")
	reg2, err := LoadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	r2, _, err := Resolve(spec, reg2)
	if err != nil {
		t.Fatal(err)
	}
	if r1.Inputs.Contracts["orders-events-v1"] == "" || r1.Inputs.Contracts["orders-events-v1"] == r2.Inputs.Contracts["orders-events-v1"] {
		t.Fatal("a changed corpus must change the contract digest")
	}

	for name, bad := range map[string][2]string{
		"missing corpus":        {"{channel: orders, writes: A, corpus: events/none.jsonl}", ""},
		"corpus not objects":    {"{channel: orders, writes: A, corpus: events/bad.jsonl}", "[1, 2]\n"},
		"corpus two values":     {"{channel: orders, writes: A, corpus: events/bad.jsonl}", "{\"a\": 1} {\"b\": 2}\n"},
		"corpus without class":  {"{channel: orders, corpus: events/orders-v1.jsonl}", ""},
		"avro does not compile": {"{channel: orders, writes: A, encoding: avro, avroSchema: {type: record, name: R, fields: [{name: a, type: nosuchtype}]}}", ""},
		"avro schema with json": {"{channel: orders, writes: A, encoding: json, avroSchema: " + avroOrder + "}", ""},
	} {
		if bad[1] != "" {
			write("events/bad.jsonl", bad[1])
		}
		write("contracts/orders-events-v1.yaml", doc(bad[0]))
		if _, err := LoadDir(dir); err == nil {
			t.Fatalf("%s: load must fail", name)
		}
	}
	big := strings.Repeat("{\"a\": 1}\n", MaxCorpusEntries+1)
	if _, err := ParseCorpus([]byte(big)); err == nil {
		t.Fatal("corpus above the entry limit must be refused")
	}
}
