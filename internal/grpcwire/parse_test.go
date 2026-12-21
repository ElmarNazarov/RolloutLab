package grpcwire

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/descriptorpb"
)

// Parsing .proto sources and FileDescriptorSets into the wire model (RL-FR-15, RL-FR-05).

func tree(files map[string]string) Reader {
	return func(p string) ([]byte, error) {
		s, ok := files[p]
		if !ok {
			return nil, os.ErrNotExist
		}
		return []byte(s), nil
	}
}

const commonV1 = `syntax = "proto3";
package shop.v1;
message Money { string currency = 1; int64 units = 2; }
`

const ordersV1 = `syntax = "proto3";
package shop.v1;
import "shop/v1/common.proto";
import "google/protobuf/timestamp.proto";

enum State {
  STATE_UNSPECIFIED = 0;
  OPEN = 1;
  SHIPPED = 2;
  reserved 7 to 9;
}

message Order {
  string id = 1;
  int32 qty = 2;
  State state = 3;
  Money total = 4;
  map<string, string> labels = 5;
  oneof ref { string sku = 6; string bundle = 7; }
  optional string note = 8;
  google.protobuf.Timestamp created = 9;
  message Line { string sku = 1; }
  repeated Line lines = 10;
  reserved 20 to 25;
  reserved "legacy";
}

message GetRequest { string id = 1; }
message CreateRequest { string sku = 1; int32 qty = 2; }

service Orders {
  rpc Get(GetRequest) returns (Order);
  rpc Create(CreateRequest) returns (Order);
  rpc Watch(GetRequest) returns (stream Order);
}
`

func TestParseProtoModel(t *testing.T) {
	r := tree(map[string]string{"proto/shop/v1/orders.proto": ordersV1, "proto/shop/v1/common.proto": commonV1})
	c, used, err := ParseProto(context.Background(), "proto", "proto/shop/v1/orders.proto", r)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(used, ",") != "proto/shop/v1/common.proto,proto/shop/v1/orders.proto" {
		t.Fatalf("used = %v", used)
	}
	if len(c.Services) != 1 || len(c.Services[0].Methods) != 3 || !c.Services[0].Methods[2].ServerStreaming {
		t.Fatalf("services = %+v", c.Services)
	}
	o := c.message("shop.v1.Order")
	if o == nil {
		t.Fatal("Order missing")
	}
	byName := map[string]Field{}
	for _, f := range o.Fields {
		byName[f.Name] = f
	}
	if f := byName["labels"]; f.Label != "repeated" || f.Type != "message" || f.TypeName != "shop.v1.Order.LabelsEntry" {
		t.Fatalf("map field = %+v", f)
	}
	if byName["sku"].Oneof != "ref" || byName["note"].Oneof != "" {
		t.Fatalf("oneof: sku=%+v note=%+v (synthetic oneofs of proto3 optional are not oneofs)", byName["sku"], byName["note"])
	}
	if f := byName["state"]; f.Type != "enum" || f.TypeName != "shop.v1.State" {
		t.Fatalf("enum field = %+v", f)
	}
	if f := byName["created"]; f.TypeName != "google.protobuf.Timestamp" || c.message("google.protobuf.Timestamp") == nil {
		t.Fatalf("well-known import not resolved: %+v", f)
	}
	if len(o.Reserved) != 1 || o.Reserved[0] != (Range{20, 25}) || len(o.ReservedNames) != 1 {
		t.Fatalf("reserved = %+v %v", o.Reserved, o.ReservedNames)
	}
	if e := c.enum("shop.v1.State"); e == nil || len(e.Reserved) != 1 || e.Reserved[0] != (Range{7, 9}) || e.Closed {
		t.Fatalf("enum = %+v", e)
	}
	if c.message("shop.v1.Order.Line") == nil || c.message("shop.v1.Order.LabelsEntry") == nil {
		t.Fatal("nested messages missing")
	}
}

func TestParseProtoDenied(t *testing.T) {
	cases := map[string]struct {
		files map[string]string
		root  string
		entry string
		want  string
	}{
		"syntax error":      {map[string]string{"a.proto": "syntax = \"proto3\"; message {"}, "", "a.proto", "a.proto"},
		"missing import":    {map[string]string{"a.proto": "syntax = \"proto3\"; import \"b.proto\";"}, "", "a.proto", "b.proto"},
		"parent import":     {map[string]string{"p/a.proto": "syntax = \"proto3\"; import \"../x.proto\";", "x.proto": "syntax = \"proto3\";"}, "p", "p/a.proto", "x.proto"},
		"entry not in root": {map[string]string{"a.proto": "syntax = \"proto3\";"}, "proto", "a.proto", "not below"},
		"unknown type":      {map[string]string{"a.proto": "syntax = \"proto3\"; message A { Missing m = 1; }"}, "", "a.proto", "Missing"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			_, _, err := ParseProto(context.Background(), tc.root, tc.entry, tree(tc.files))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
	t.Run("too many files", func(t *testing.T) {
		files := map[string]string{}
		for i := 0; i <= MaxFiles; i++ {
			next := ""
			if i < MaxFiles {
				next = fmt.Sprintf("import \"f%d.proto\";", i+1)
			}
			files[fmt.Sprintf("f%d.proto", i)] = "syntax = \"proto3\"; " + next
		}
		if _, _, err := ParseProto(context.Background(), "", "f0.proto", tree(files)); err == nil || !strings.Contains(err.Error(), "more than") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("cancelled", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if _, _, err := ParseProto(ctx, "", "a.proto", tree(map[string]string{"a.proto": "syntax = \"proto3\";"})); err == nil {
			t.Fatal("cancelled parse succeeded")
		}
	})
}

func descriptorSet(t *testing.T, c *Contract) []byte {
	t.Helper()
	set := &descriptorpb.FileDescriptorSet{}
	c.files.RangeFiles(func(f protoreflect.FileDescriptor) bool {
		set.File = append(set.File, protodesc.ToFileDescriptorProto(f))
		return true
	})
	b, err := proto.Marshal(set)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestParseDescriptorSetMatchesSource(t *testing.T) {
	r := tree(map[string]string{"shop/v1/orders.proto": ordersV1, "shop/v1/common.proto": commonV1})
	fromSrc, _, err := ParseProto(context.Background(), "", "shop/v1/orders.proto", r)
	if err != nil {
		t.Fatal(err)
	}
	fromSet, err := ParseDescriptorSet(descriptorSet(t, fromSrc))
	if err != nil {
		t.Fatal(err)
	}
	a, _ := json.Marshal(fromSrc)
	b, _ := json.Marshal(fromSet)
	if string(a) != string(b) {
		t.Fatalf("descriptor set model differs:\n%s\n%s", a, b)
	}
	for name, data := range map[string][]byte{"garbage": []byte("not a descriptor set \xff\xff"), "empty": nil} {
		if _, err := ParseDescriptorSet(data); err == nil {
			t.Fatalf("%s descriptor set accepted", name)
		}
	}
	// A set that lacks an imported file is refused.
	var set descriptorpb.FileDescriptorSet
	_ = proto.Unmarshal(descriptorSet(t, fromSrc), &set)
	var kept []*descriptorpb.FileDescriptorProto
	for _, f := range set.File {
		if f.GetName() != "shop/v1/common.proto" {
			kept = append(kept, f)
		}
	}
	set.File = kept
	b2, _ := proto.Marshal(&set)
	if _, err := ParseDescriptorSet(b2); err == nil {
		t.Fatal("descriptor set without its imports accepted")
	}
}

const ordersV2 = `syntax = "proto3";
package shop.v1;
import "shop/v1/common.proto";
import "google/protobuf/timestamp.proto";

enum State {
  STATE_UNSPECIFIED = 0;
  OPEN = 1;
  reserved 7 to 9;
}

message Order {
  string id = 1;
  int32 qty = 12;
  State state = 3;
  Money total = 4;
  map<string, string> labels = 5;
  oneof ref { string sku = 6; string bundle = 7; }
  optional string note = 8;
  google.protobuf.Timestamp created = 9;
  message Line { string sku = 1; }
  repeated Line lines = 10;
  reserved 20 to 25;
  reserved "legacy";
}

message GetRequest { string id = 1; }
message CreateRequest { string sku = 1; int32 qty = 2; }

service Orders {
  rpc Get(GetRequest) returns (Order);
  rpc Watch(GetRequest) returns (stream Order);
}
`

func TestParsedContractsDiff(t *testing.T) {
	parse := func(src string) *Contract {
		c, _, err := ParseProto(context.Background(), "", "shop/v1/orders.proto",
			tree(map[string]string{"shop/v1/orders.proto": src, "shop/v1/common.proto": commonV1}))
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	got := Diff(parse(ordersV1), parse(ordersV2))
	rules := map[string]string{}
	for _, f := range got {
		rules[f.Rule] = f.Subject
	}
	if rules[RuleRPCRemoved] != "shop.v1.Orders/Create" || rules[RuleFieldRenumbered] != "shop.v1.Order.qty" ||
		rules[RuleEnumValueRemoved] != "shop.v1.State.SHIPPED" || Worst(got) != Breaking {
		t.Fatalf("findings = %+v", got)
	}
	if same := Diff(parse(ordersV1), parse(ordersV1)); len(same) != 0 {
		t.Fatalf("identical contracts differ: %+v", same)
	}
}

func TestCodecRoundTrip(t *testing.T) {
	r := tree(map[string]string{"shop/v1/orders.proto": ordersV1, "shop/v1/common.proto": commonV1})
	c, _, err := ParseProto(context.Background(), "", "shop/v1/orders.proto", r)
	if err != nil {
		t.Fatal(err)
	}
	b, err := c.EncodeRequest("shop.v1.Orders/Create", map[string]any{"sku": "A-1", "qty": "3"})
	if err != nil {
		t.Fatal(err)
	}
	// CreateRequest and the first two Order fields share numbers, so the bytes decode as an Order.
	doc, err := c.DecodeResponse("shop.v1.Orders/Get", b)
	if err != nil {
		t.Fatal(err)
	}
	if doc["id"] != "A-1" || fmt.Sprint(doc["qty"]) != "3" {
		t.Fatalf("doc = %v", doc)
	}
	for name, call := range map[string]func() error{
		"unknown field": func() error {
			_, err := c.EncodeRequest("shop.v1.Orders/Create", map[string]any{"nope": "x"})
			return err
		},
		"unknown rpc":    func() error { _, err := c.EncodeRequest("shop.v1.Orders/Delete", nil); return err },
		"streaming rpc":  func() error { _, err := c.EncodeRequest("shop.v1.Orders/Watch", nil); return err },
		"bad rpc name":   func() error { _, err := c.EncodeRequest("Orders", nil); return err },
		"bad response":   func() error { _, err := c.DecodeResponse("shop.v1.Orders/Get", []byte{0xff, 0xff, 0xff}); return err },
		"no descriptors": func() error { _, err := (&Contract{}).EncodeRequest("shop.v1.Orders/Get", nil); return err },
		"bad caller":     func() error { _, err := (Callers{Old: c}).EncodeRequest("mid", "shop.v1.Orders/Get", nil); return err },
		"missing caller": func() error { _, err := (Callers{Old: c}).EncodeRequest("new", "shop.v1.Orders/Get", nil); return err },
	} {
		if call() == nil {
			t.Fatalf("%s: no error", name)
		}
	}
	if _, err := (Callers{Old: c}).EncodeRequest("", "shop.v1.Orders/Get", map[string]any{"id": "x"}); err != nil {
		t.Fatalf("default caller is old: %v", err)
	}
}
