package grpcwire

import (
	"strings"
	"testing"
)

// Wire-compatibility rules (RL-FR-15, RL-FR-04): table-driven over normalised contracts.

func msg(name string, fields ...Field) Message { return Message{Name: name, Fields: fields} }

func fld(name string, num int32, typ string) Field {
	f := Field{Name: name, Number: num, Type: typ, Label: "optional"}
	if i := strings.Index(typ, ":"); i > 0 {
		f.Type, f.TypeName = typ[:i], typ[i+1:]
	}
	return f
}

func rep(f Field) Field               { f.Label = "repeated"; return f }
func req(f Field) Field               { f.Label = "required"; return f }
func inOneof(f Field, o string) Field { f.Oneof = o; return f }

func svc(name string, methods ...Method) Service { return Service{Name: name, Methods: methods} }

func unary(name, in, out string) Method { return Method{Name: name, Input: in, Output: out} }

// base is the old contract every case starts from.
func base() *Contract {
	return &Contract{
		Services: []Service{svc("shop.v1.Orders",
			unary("Create", "shop.v1.CreateRequest", "shop.v1.Order"),
			unary("Get", "shop.v1.GetRequest", "shop.v1.Order"))},
		Messages: []Message{
			msg("shop.v1.CreateRequest", fld("sku", 1, "string"), fld("qty", 2, "int32")),
			msg("shop.v1.GetRequest", fld("id", 1, "string")),
			msg("shop.v1.Order", fld("id", 1, "string"), fld("qty", 2, "int32"), fld("state", 3, "enum:shop.v1.State"),
				fld("item", 4, "message:shop.v1.Item")),
			msg("shop.v1.Item", fld("sku", 1, "string"), fld("price", 2, "int64")),
		},
		Enums: []Enum{{Name: "shop.v1.State", Values: []EnumValue{{"STATE_UNSPECIFIED", 0}, {"OPEN", 1}, {"SHIPPED", 2}}}},
	}
}

func message(c *Contract, name string) *Message {
	for i := range c.Messages {
		if c.Messages[i].Name == name {
			return &c.Messages[i]
		}
	}
	return nil
}

func TestDiffRules(t *testing.T) {
	type want struct {
		rule string
		sev  Severity
		subj string // substring of the subject
	}
	cases := []struct {
		name   string
		mutate func(c *Contract)
		want   []want
		worst  Severity
	}{
		{"identical", func(c *Contract) {}, nil, Compatible},
		{"service removed", func(c *Contract) { c.Services = nil },
			[]want{{RuleServiceRemoved, Breaking, "shop.v1.Orders"}}, Breaking},
		{"service added", func(c *Contract) {
			c.Services = append(c.Services, svc("shop.v1.Admin", unary("Ping", "shop.v1.GetRequest", "shop.v1.GetRequest")))
		},
			[]want{{RuleServiceAdded, MixedWindow, "shop.v1.Admin"}}, MixedWindow},
		{"rpc removed", func(c *Contract) { c.Services[0].Methods = c.Services[0].Methods[:1] },
			[]want{{RuleRPCRemoved, Breaking, "shop.v1.Orders/Get"}}, Breaking},
		{"rpc added", func(c *Contract) {
			c.Services[0].Methods = append(c.Services[0].Methods, unary("Cancel", "shop.v1.GetRequest", "shop.v1.Order"))
		}, []want{{RuleRPCAdded, MixedWindow, "shop.v1.Orders/Cancel"}}, MixedWindow},
		{"rpc becomes server streaming", func(c *Contract) { c.Services[0].Methods[1].ServerStreaming = true },
			[]want{{RuleRPCStreaming, Breaking, "shop.v1.Orders/Get"}}, Breaking},
		{"request message renamed with identical fields", func(c *Contract) {
			message(c, "shop.v1.GetRequest").Name = "shop.v1.FetchRequest"
			c.Services[0].Methods[1].Input = "shop.v1.FetchRequest"
		}, nil, Compatible},
		{"field removed without reservation", func(c *Contract) {
			m := message(c, "shop.v1.Order")
			m.Fields = m.Fields[:1]
			m.Fields = append(m.Fields, fld("state", 3, "enum:shop.v1.State"), fld("item", 4, "message:shop.v1.Item"))
		}, []want{{RuleFieldRemoved, Breaking, "shop.v1.Order.qty"}}, Breaking},
		{"field removed with number reserved", func(c *Contract) {
			m := message(c, "shop.v1.Order")
			m.Fields = []Field{m.Fields[0], m.Fields[2], m.Fields[3]}
			m.Reserved = []Range{{2, 2}}
		}, []want{{RuleFieldRemoved, Lossy, "shop.v1.Order.qty"}}, Lossy},
		{"field renumbered", func(c *Contract) { message(c, "shop.v1.CreateRequest").Fields[1].Number = 5 },
			[]want{{RuleFieldRenumbered, Breaking, "shop.v1.CreateRequest.qty"}}, Breaking},
		{"field renamed keeps number and type", func(c *Contract) { message(c, "shop.v1.CreateRequest").Fields[1].Name = "quantity" },
			[]want{{RuleFieldRenamed, Compatible, "shop.v1.CreateRequest.qty"}}, Compatible},
		{"type change across wire types", func(c *Contract) { message(c, "shop.v1.Order").Fields[1].Type = "string" },
			[]want{{RuleFieldType, Breaking, "shop.v1.Order.qty"}}, Breaking},
		{"type change within varint group is lossy", func(c *Contract) { message(c, "shop.v1.Order").Fields[1].Type = "int64" },
			[]want{{RuleFieldType, Lossy, "shop.v1.Order.qty"}}, Lossy},
		{"zigzag to varint breaks", func(c *Contract) { message(c, "shop.v1.Item").Fields[1].Type = "sint64" },
			[]want{{RuleFieldType, Breaking, "shop.v1.Item.price"}}, Breaking},
		{"string to bytes is lossy", func(c *Contract) { message(c, "shop.v1.GetRequest").Fields[0].Type = "bytes" },
			[]want{{RuleFieldType, Lossy, "shop.v1.GetRequest.id"}}, Lossy},
		{"nested message field type change is found through the rpc", func(c *Contract) { message(c, "shop.v1.Item").Fields[0].Type = "int32" },
			[]want{{RuleFieldType, Breaking, "shop.v1.Item.sku"}}, Breaking},
		{"singular to repeated message breaks", func(c *Contract) { f := &message(c, "shop.v1.Order").Fields[3]; *f = rep(*f) },
			[]want{{RuleFieldCardinality, Breaking, "shop.v1.Order.item"}}, Breaking},
		{"singular to repeated scalar is lossy", func(c *Contract) { f := &message(c, "shop.v1.Order").Fields[1]; *f = rep(*f) },
			[]want{{RuleFieldCardinality, Lossy, "shop.v1.Order.qty"}}, Lossy},
		{"optional becomes required", func(c *Contract) { f := &message(c, "shop.v1.CreateRequest").Fields[0]; *f = req(*f) },
			[]want{{RuleFieldCardinality, Breaking, "shop.v1.CreateRequest.sku"}}, Breaking},
		{"field moved into a oneof", func(c *Contract) { f := &message(c, "shop.v1.CreateRequest").Fields[0]; *f = inOneof(*f, "key") },
			[]want{{RuleFieldOneof, Lossy, "shop.v1.CreateRequest.sku"}}, Lossy},
		{"optional field added", func(c *Contract) {
			m := message(c, "shop.v1.Order")
			m.Fields = append(m.Fields, fld("note", 5, "string"))
		}, []want{{RuleFieldAdded, Compatible, "shop.v1.Order.note"}}, Compatible},
		{"required field added", func(c *Contract) {
			m := message(c, "shop.v1.CreateRequest")
			m.Fields = append(m.Fields, req(fld("customer", 3, "string")))
		}, []want{{RuleFieldAdded, Breaking, "shop.v1.CreateRequest.customer"}}, Breaking},
		{"enum value removed", func(c *Contract) { c.Enums[0].Values = c.Enums[0].Values[:2] },
			[]want{{RuleEnumValueRemoved, Breaking, "shop.v1.State.SHIPPED"}}, Breaking},
		{"enum value removed with number reserved", func(c *Contract) {
			c.Enums[0].Values = c.Enums[0].Values[:2]
			c.Enums[0].Reserved = []Range{{2, 2}}
		}, []want{{RuleEnumValueRemoved, Lossy, "shop.v1.State.SHIPPED"}}, Lossy},
		{"enum value renumbered", func(c *Contract) { c.Enums[0].Values[2].Number = 9 },
			[]want{{RuleEnumValueRenumbered, Breaking, "shop.v1.State.SHIPPED"}}, Breaking},
		{"enum value added", func(c *Contract) { c.Enums[0].Values = append(c.Enums[0].Values, EnumValue{"CANCELLED", 3}) },
			[]want{{RuleEnumValueAdded, MixedWindow, "shop.v1.State.CANCELLED"}}, MixedWindow},
		{"enum becomes closed", func(c *Contract) { c.Enums[0].Closed = true },
			[]want{{RuleEnumClosed, Lossy, "shop.v1.State"}}, Lossy},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			old, nw := base(), base()
			tc.mutate(nw)
			got := Diff(old, nw)
			if len(got) != len(tc.want) {
				t.Fatalf("findings = %+v, want %+v", got, tc.want)
			}
			for i, w := range tc.want {
				if i >= len(got) || got[i].Rule != w.rule || got[i].Severity != w.sev || !strings.Contains(got[i].Subject, w.subj) {
					t.Fatalf("finding %d = %+v, want %+v (all: %+v)", i, got, w, got)
				}
				if got[i].Detail == "" {
					t.Fatalf("finding %d has no detail", i)
				}
			}
			if ws := Worst(got); ws != tc.worst {
				t.Fatalf("worst = %s, want %s", ws, tc.worst)
			}
		})
	}
}

func TestReservedNumberRules(t *testing.T) {
	old, nw := base(), base()
	message(old, "shop.v1.GetRequest").Reserved = []Range{{5, 9}}
	message(old, "shop.v1.GetRequest").ReservedNames = []string{"tenant"}
	m := message(nw, "shop.v1.GetRequest")
	m.Reserved = []Range{{5, 6}}
	m.Fields = append(m.Fields, fld("tenant", 7, "string"))
	got := Diff(old, nw)
	rules := map[string]Severity{}
	for _, f := range got {
		rules[f.Rule] = f.Severity
	}
	if rules[RuleFieldNumberReused] != Breaking {
		t.Fatalf("number reuse not breaking: %+v", got)
	}
	if rules[RuleReservedRemoved] != Lossy {
		t.Fatalf("reserved range removal not lossy: %+v", got)
	}
	if Worst(got) != Breaking {
		t.Fatalf("worst = %s", Worst(got))
	}
}

func TestEnumNumberReuse(t *testing.T) {
	old, nw := base(), base()
	old.Enums[0].Reserved = []Range{{4, 4}}
	nw.Enums[0].Reserved = []Range{{4, 4}}
	nw.Enums[0].Values = append(nw.Enums[0].Values, EnumValue{"LOST", 4})
	got := Diff(old, nw)
	if len(got) != 1 || got[0].Rule != RuleEnumNumberReused || got[0].Severity != Breaking {
		t.Fatalf("got %+v", got)
	}
}

func TestDiffIsDeterministicAndCycleSafe(t *testing.T) {
	old, nw := base(), base()
	// A self-referencing message (tree) must not loop.
	for _, c := range []*Contract{old, nw} {
		c.Messages = append(c.Messages, msg("shop.v1.Node", fld("child", 1, "message:shop.v1.Node"), fld("v", 2, "int32")))
		c.Services[0].Methods = append(c.Services[0].Methods, unary("Tree", "shop.v1.Node", "shop.v1.Node"))
	}
	message(nw, "shop.v1.Node").Fields[1].Type = "string"
	a, b := Diff(old, nw), Diff(old, nw)
	if len(a) != 1 || a[0].Rule != RuleFieldType {
		t.Fatalf("got %+v", a)
	}
	if len(a) != len(b) || a[0] != b[0] {
		t.Fatal("diff is not deterministic")
	}
}

func TestUnresolvedTypeIsNeverCompatible(t *testing.T) {
	old, nw := base(), base()
	message(nw, "shop.v1.Order").Fields[3].TypeName = "shop.v1.Missing"
	got := Diff(old, nw)
	if Worst(got) == Compatible || Worst(got) == MixedWindow {
		t.Fatalf("unresolved type must not pass: %+v", got)
	}
}

func TestFindingsAreBounded(t *testing.T) {
	old, nw := base(), &Contract{}
	for i := 0; i < MaxFindings+50; i++ {
		old.Services = append(old.Services, svc("s.S"+itoa(i), unary("M", "shop.v1.GetRequest", "shop.v1.GetRequest")))
	}
	got := Diff(old, nw)
	if len(got) != MaxFindings+1 || got[len(got)-1].Rule != RuleTruncated || Worst(got) != Breaking {
		t.Fatalf("len=%d last=%+v", len(got), got[len(got)-1])
	}
}

func itoa(i int) string {
	if i == 0 {
		return "0"
	}
	s := ""
	for ; i > 0; i /= 10 {
		s = string(rune('0'+i%10)) + s
	}
	return s
}
