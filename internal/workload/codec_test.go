package workload

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"strings"
	"testing"

	"github.com/linkedin/goavro/v2"
)

const orderSchema = `{"type": "record", "name": "OrderCreated", "namespace": "shop", "fields": [
	{"name": "id", "type": "long"},
	{"name": "qty", "type": "int"},
	{"name": "price", "type": "double"},
	{"name": "paid", "type": "boolean"},
	{"name": "sku", "type": "string"},
	{"name": "status", "type": {"type": "enum", "name": "Status", "symbols": ["NEW", "PAID"]}},
	{"name": "note", "type": ["null", "string"]},
	{"name": "channel", "type": "string", "default": "web"}
]}`

// RL-FR-16: Avro events use the single-object encoding (C3 01, little-endian CRC-64-AVRO
// fingerprint, binary body) and decode back to the coerced workload values.
func TestAvroSingleObjectEncoding(t *testing.T) {
	e, err := NewAvroEncoding([]byte(orderSchema))
	if err != nil {
		t.Fatal(err)
	}
	b, err := e.Encode(map[string]any{"id": "900001", "qty": 3, "price": json.Number("9.5"), "paid": "true", "sku": "sku-1", "status": "PAID", "note": "gift"})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(b, []byte{0xC3, 0x01}) {
		t.Fatalf("not single-object encoded: % x", b[:4])
	}
	if fp := binary.LittleEndian.Uint64(b[2:10]); fp != e.Fingerprint() {
		t.Fatalf("fingerprint %x, want %x", fp, e.Fingerprint())
	}
	codec, _ := goavro.NewCodec(orderSchema)
	native, _, err := codec.NativeFromSingle(b)
	if err != nil {
		t.Fatal(err)
	}
	m := native.(map[string]any)
	if m["id"] != int64(900001) || m["qty"] != int32(3) || m["price"] != 9.5 || m["paid"] != true || m["sku"] != "sku-1" || m["status"] != "PAID" || m["channel"] != "web" {
		t.Fatalf("decoded %#v", m)
	}
	if u, ok := m["note"].(map[string]any); !ok || u["string"] != "gift" {
		t.Fatalf("nullable union %#v", m["note"])
	}
	// A missing nullable field is null; numbers keep their exact value.
	b, err = e.Encode(map[string]any{"id": 1e6, "qty": "1", "price": "1", "paid": false, "sku": "s", "status": "NEW"})
	if err != nil {
		t.Fatal(err)
	}
	native, _, _ = codec.NativeFromSingle(b)
	if m := native.(map[string]any); m["note"] != nil || m["id"] != int64(1000000) {
		t.Fatalf("decoded %#v", m)
	}
}

// RL-FR-16: values that do not fit the schema and schemas the lab cannot drive are refused, never
// silently sent as something else.
func TestAvroCoercionErrors(t *testing.T) {
	e, err := NewAvroEncoding([]byte(orderSchema))
	if err != nil {
		t.Fatal(err)
	}
	base := map[string]any{"id": "1", "qty": "1", "price": "1", "paid": "true", "sku": "s", "status": "NEW"}
	for name, mut := range map[string]func(m map[string]any){
		"long not a number": func(m map[string]any) { m["id"] = "abc" },
		"int overflow":      func(m map[string]any) { m["qty"] = "99999999999" },
		"bad boolean":       func(m map[string]any) { m["paid"] = "maybe" },
		"bad enum":          func(m map[string]any) { m["status"] = "LOST" },
		"missing required":  func(m map[string]any) { delete(m, "sku") },
		"unknown field":     func(m map[string]any) { m["extra"] = "x" },
	} {
		m := map[string]any{}
		for k, v := range base {
			m[k] = v
		}
		mut(m)
		if _, err := e.Encode(m); err == nil {
			t.Fatalf("%s: must be refused", name)
		}
	}
	for name, s := range map[string]string{
		"not a record":  `{"type": "string"}`,
		"nested record": `{"type": "record", "name": "R", "fields": [{"name": "a", "type": {"type": "record", "name": "S", "fields": []}}]}`,
		"array field":   `{"type": "record", "name": "R", "fields": [{"name": "a", "type": {"type": "array", "items": "int"}}]}`,
		"logical type":  `{"type": "record", "name": "R", "fields": [{"name": "a", "type": {"type": "long", "logicalType": "timestamp-millis"}}]}`,
		"wide union":    `{"type": "record", "name": "R", "fields": [{"name": "a", "type": ["null", "int", "string"]}]}`,
		"invalid":       `{"type": "record", "name": "R", "fields": [{"name": "a", "type": "nosuch"}]}`,
	} {
		if _, err := NewAvroEncoding([]byte(s)); err == nil {
			t.Fatalf("%s: schema must be refused", name)
		}
	}
	c := &Codecs{}
	c.SetBroken("orders", "OrderCreated.v2", errAvro("bad schema"))
	if _, err := c.Encode("orders", "OrderCreated.v2", map[string]any{"id": "1"}); err == nil {
		t.Fatal("a class with an unusable encoding must never fall back to JSON")
	}
}

type errAvro string

func (e errAvro) Error() string { return string(e) }

// RL-FR-16: classes without an Avro schema are JSON; the record key comes from the declared key
// field and a payload without it is refused.
func TestJSONEncodingDefault(t *testing.T) {
	c := &Codecs{KeyFields: map[string]string{"orders": "id"}}
	e, _ := NewAvroEncoding([]byte(`{"type": "record", "name": "R", "fields": [{"name": "id", "type": "long"}]}`))
	c.SetAvro("orders", "OrderCreated.v2", e)
	out, err := c.Encode("orders", "OrderCreated.v1", map[string]any{"id": 7, "sku": "a"})
	if err != nil || out.ContentType != ContentJSON || out.Key != "7" || string(out.Body) != `{"id":7,"sku":"a"}` {
		t.Fatalf("json %+v %v", out, err)
	}
	out, err = c.Encode("orders", "OrderCreated.v2", map[string]any{"id": "7"})
	if err != nil || out.ContentType != ContentAvro || out.Key != "7" || !bytes.HasPrefix(out.Body, []byte{0xC3, 0x01}) {
		t.Fatalf("avro %+v %v", out, err)
	}
	if _, err := c.Encode("orders", "OrderCreated.v1", map[string]any{"sku": "a"}); err == nil || !strings.Contains(err.Error(), "key field") {
		t.Fatalf("missing key field: %v", err)
	}
	if out, _ := (&Codecs{}).Encode("other", "X", map[string]any{"a": "b"}); out.Key != "" {
		t.Fatalf("no key field means the event id: %+v", out)
	}
}
