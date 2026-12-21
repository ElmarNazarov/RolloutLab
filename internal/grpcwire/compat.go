package grpcwire

import (
	"fmt"
	"sort"
)

// Severity of a wire-compatibility finding (RL-FR-15). Only Compatible findings are harmless;
// MixedWindow findings break new peers talking to old replicas while both run; Lossy findings are
// wire-decodable but may lose or reinterpret data and need review (never a pass); Breaking findings
// break old peers talking to new replicas.
type Severity string

const (
	Compatible  Severity = "compatible"
	MixedWindow Severity = "mixed-window"
	Lossy       Severity = "lossy"
	Breaking    Severity = "breaking"
)

var rank = map[Severity]int{Compatible: 0, MixedWindow: 1, Lossy: 2, Breaking: 3}

// Rule identifiers of the findings.
const (
	RuleServiceRemoved      = "SERVICE_REMOVED"
	RuleServiceAdded        = "SERVICE_ADDED"
	RuleRPCRemoved          = "RPC_REMOVED"
	RuleRPCAdded            = "RPC_ADDED"
	RuleRPCStreaming        = "RPC_STREAMING_CHANGED"
	RuleFieldRemoved        = "FIELD_REMOVED"
	RuleFieldRenumbered     = "FIELD_RENUMBERED"
	RuleFieldRenamed        = "FIELD_RENAMED"
	RuleFieldType           = "FIELD_TYPE_CHANGED"
	RuleFieldCardinality    = "FIELD_CARDINALITY_CHANGED"
	RuleFieldOneof          = "FIELD_ONEOF_CHANGED"
	RuleFieldAdded          = "FIELD_ADDED"
	RuleFieldNumberReused   = "FIELD_NUMBER_REUSED"
	RuleReservedRemoved     = "RESERVED_RANGE_REMOVED"
	RuleEnumValueRemoved    = "ENUM_VALUE_REMOVED"
	RuleEnumValueRenumbered = "ENUM_VALUE_RENUMBERED"
	RuleEnumValueRenamed    = "ENUM_VALUE_RENAMED"
	RuleEnumValueAdded      = "ENUM_VALUE_ADDED"
	RuleEnumNumberReused    = "ENUM_NUMBER_REUSED"
	RuleEnumClosed          = "ENUM_CLOSED_CHANGED"
	RuleTypeUnresolved      = "TYPE_UNRESOLVED"
	RuleTruncated           = "FINDINGS_TRUNCATED"
)

// MaxFindings bounds a diff; a truncated diff ends with a Lossy RuleTruncated finding.
const MaxFindings = 1000

// Finding is one wire difference between the old and the new contract.
type Finding struct {
	Rule     string   `json:"rule"`
	Severity Severity `json:"severity"`
	Subject  string   `json:"subject"`
	Detail   string   `json:"detail"`
}

// Worst returns the most severe severity of fs (Compatible for none).
func Worst(fs []Finding) Severity {
	w := Compatible
	for _, f := range fs {
		if rank[f.Severity] > rank[w] {
			w = f.Severity
		}
	}
	return w
}

type differ struct {
	old, new *Contract
	out      []Finding
	seen     map[[2]string]bool
	full     bool
}

func (d *differ) add(rule string, sev Severity, subject, format string, args ...any) {
	if len(d.out) >= MaxFindings {
		d.full = true
		return
	}
	d.out = append(d.out, Finding{Rule: rule, Severity: sev, Subject: subject, Detail: fmt.Sprintf(format, args...)})
}

// Diff computes the wire compatibility of new against old: services and RPCs by name, request and
// response messages structurally (field numbers, wire types, cardinality, oneofs, reserved numbers)
// recursively, enums by number, and messages and enums present in both under the same name that no
// RPC reaches. The result is deterministic and bounded by MaxFindings.
func Diff(old, new *Contract) []Finding {
	d := &differ{old: old, new: new, seen: map[[2]string]bool{}}
	newSvc := map[string]Service{}
	for _, s := range new.Services {
		newSvc[s.Name] = s
	}
	oldSvc := map[string]bool{}
	for _, s := range sortedServices(old.Services) {
		oldSvc[s.Name] = true
		ns, ok := newSvc[s.Name]
		if !ok {
			d.add(RuleServiceRemoved, Breaking, s.Name, "service removed: old callers get UNIMPLEMENTED from new replicas")
			continue
		}
		nm := map[string]Method{}
		for _, m := range ns.Methods {
			nm[m.Name] = m
		}
		om := map[string]bool{}
		for _, m := range sortedMethods(s.Methods) {
			om[m.Name] = true
			subj := s.Name + "/" + m.Name
			n, ok := nm[m.Name]
			if !ok {
				d.add(RuleRPCRemoved, Breaking, subj, "rpc removed: old callers get UNIMPLEMENTED from new replicas")
				continue
			}
			if m.ClientStreaming != n.ClientStreaming || m.ServerStreaming != n.ServerStreaming {
				d.add(RuleRPCStreaming, Breaking, subj, "streaming changed from %s to %s", streaming(m), streaming(n))
				continue
			}
			d.messages(m.Input, n.Input, subj+" request")
			d.messages(m.Output, n.Output, subj+" response")
		}
		for _, m := range sortedMethods(ns.Methods) {
			if !om[m.Name] {
				d.add(RuleRPCAdded, MixedWindow, s.Name+"/"+m.Name, "rpc added: new callers get UNIMPLEMENTED from old replicas while both versions run")
			}
		}
	}
	for _, s := range sortedServices(new.Services) {
		if !oldSvc[s.Name] {
			d.add(RuleServiceAdded, MixedWindow, s.Name, "service added: new callers get UNIMPLEMENTED from old replicas while both versions run")
		}
	}
	// Messages and enums that no RPC reaches (for example payloads embedded elsewhere) are compared by name.
	for _, m := range sortedMessages(old.Messages) {
		if new.message(m.Name) != nil {
			d.messages(m.Name, m.Name, m.Name)
		}
	}
	for _, e := range old.Enums {
		if new.enum(e.Name) != nil {
			d.enums(e.Name, e.Name, e.Name)
		}
	}
	if d.full {
		d.out = append(d.out, Finding{Rule: RuleTruncated, Severity: Lossy, Subject: "contract",
			Detail: fmt.Sprintf("more than %d findings: the remaining differences were not classified", MaxFindings)})
	}
	return d.out
}

func streaming(m Method) string {
	switch {
	case m.ClientStreaming && m.ServerStreaming:
		return "bidirectional"
	case m.ClientStreaming:
		return "client streaming"
	case m.ServerStreaming:
		return "server streaming"
	}
	return "unary"
}

func (d *differ) messages(oldName, newName, via string) {
	key := [2]string{"m:" + oldName, newName}
	if d.seen[key] {
		return
	}
	d.seen[key] = true
	om, nm := d.old.message(oldName), d.new.message(newName)
	if om == nil || nm == nil {
		d.add(RuleTypeUnresolved, Lossy, via, "message %s (old) or %s (new) is not defined in the contract", oldName, newName)
		return
	}
	byNum, byName := map[int32]Field{}, map[string]Field{}
	for _, f := range nm.Fields {
		byNum[f.Number], byName[f.Name] = f, f
	}
	oldNames := map[string]bool{}
	oldNums := map[int32]bool{}
	for _, f := range sortedFields(om.Fields) {
		oldNames[f.Name], oldNums[f.Number] = true, true
		subj := om.Name + "." + f.Name
		g, ok := byNum[f.Number]
		if !ok {
			if h, moved := byName[f.Name]; moved {
				d.add(RuleFieldRenumbered, Breaking, subj, "field number changed from %d to %d: peers decode it as different fields", f.Number, h.Number)
			} else if reserved(nm.Reserved, f.Number) {
				d.add(RuleFieldRemoved, Lossy, subj, "field %d removed and reserved: old peers that read it see the default value", f.Number)
			} else {
				d.add(RuleFieldRemoved, Breaking, subj, "field %d removed without reserving its number: old peers lose it and the number can be reused", f.Number)
			}
			continue
		}
		if g.Name != f.Name {
			d.add(RuleFieldRenamed, Compatible, subj, "field %d renamed to %s (wire compatible; JSON names change)", f.Number, g.Name)
		}
		d.fieldType(f, g, subj)
		d.cardinality(f, g, subj)
		if f.Oneof != g.Oneof {
			d.add(RuleFieldOneof, Lossy, subj, "oneof membership changed from %q to %q: values set together may be dropped", f.Oneof, g.Oneof)
		}
	}
	for _, g := range sortedFields(nm.Fields) {
		if oldNums[g.Number] {
			continue
		}
		subj := nm.Name + "." + g.Name
		switch {
		case reserved(om.Reserved, g.Number):
			d.add(RuleFieldNumberReused, Breaking, subj, "field %d reuses a number the old contract reserved", g.Number)
		case oldNames[g.Name]:
			// reported as FIELD_RENUMBERED
		case g.Label == "required":
			d.add(RuleFieldAdded, Breaking, subj, "required field %d added: messages from old peers fail to parse", g.Number)
		default:
			d.add(RuleFieldAdded, Compatible, subj, "field %d added: old peers ignore it", g.Number)
		}
	}
	d.reservedRemoved(om.Reserved, nm.Reserved, om.Name)
}

func (d *differ) reservedRemoved(old, new []Range, subj string) {
	for _, r := range old {
		var lost []string
		start := int32(-1)
		for n := r.Start; ; n++ {
			if !reserved(new, n) {
				if start < 0 {
					start = n
				}
			} else if start >= 0 {
				lost = append(lost, rng(start, n-1))
				start = -1
			}
			if n == r.End || len(lost) > 16 {
				break
			}
		}
		if start >= 0 {
			lost = append(lost, rng(start, r.End))
		}
		for _, l := range lost {
			d.add(RuleReservedRemoved, Lossy, subj, "reserved numbers %s are no longer reserved: they may be reused with another meaning", l)
		}
	}
}

func rng(a, b int32) string {
	if a == b {
		return fmt.Sprint(a)
	}
	return fmt.Sprintf("%d-%d", a, b)
}

// Wire groups: kinds in one group share a wire encoding, so a change within a group is decodable
// but may truncate or reinterpret values (Lossy); a change across groups is Breaking.
var wireGroup = map[string]string{
	"int32": "varint", "int64": "varint", "uint32": "varint", "uint64": "varint", "bool": "varint", "enum": "varint",
	"sint32": "zigzag", "sint64": "zigzag",
	"fixed32": "fixed32", "sfixed32": "fixed32", "float": "float",
	"fixed64": "fixed64", "sfixed64": "fixed64", "double": "double",
	"string": "len", "bytes": "len", "message": "len",
	"group": "group",
}

func (d *differ) fieldType(f, g Field, subj string) {
	switch {
	case f.Type == "message" && g.Type == "message", f.Type == "group" && g.Type == "group":
		d.messages(f.TypeName, g.TypeName, subj)
	case f.Type == "enum" && g.Type == "enum":
		d.enums(f.TypeName, g.TypeName, subj)
	case f.Type == g.Type:
	case wireGroup[f.Type] != "" && wireGroup[f.Type] == wireGroup[g.Type]:
		d.add(RuleFieldType, Lossy, subj, "type changed from %s to %s: same wire encoding, values may be truncated or reinterpreted", typeOf(f), typeOf(g))
	default:
		d.add(RuleFieldType, Breaking, subj, "type changed from %s to %s: incompatible wire encoding", typeOf(f), typeOf(g))
	}
}

func typeOf(f Field) string {
	if f.TypeName != "" {
		return f.Type + " " + f.TypeName
	}
	return f.Type
}

func numeric(t string) bool {
	g := wireGroup[t]
	return g != "" && g != "len" && g != "group"
}

func (d *differ) cardinality(f, g Field, subj string) {
	if f.Label == g.Label {
		return
	}
	if f.Label == "required" || g.Label == "required" {
		d.add(RuleFieldCardinality, Breaking, subj, "label changed from %s to %s: messages without the field fail to parse", f.Label, g.Label)
		return
	}
	if numeric(f.Type) && numeric(g.Type) {
		d.add(RuleFieldCardinality, Lossy, subj, "label changed from %s to %s: decodable, but only the last of several values is kept", f.Label, g.Label)
		return
	}
	d.add(RuleFieldCardinality, Breaking, subj, "label changed from %s to %s: repeated and singular %s fields are not interchangeable", f.Label, g.Label, f.Type)
}

func (d *differ) enums(oldName, newName, via string) {
	key := [2]string{"e:" + oldName, newName}
	if d.seen[key] {
		return
	}
	d.seen[key] = true
	oe, ne := d.old.enum(oldName), d.new.enum(newName)
	if oe == nil || ne == nil {
		d.add(RuleTypeUnresolved, Lossy, via, "enum %s (old) or %s (new) is not defined in the contract", oldName, newName)
		return
	}
	byNum, byName := map[int32]EnumValue{}, map[string]EnumValue{}
	for _, v := range ne.Values {
		if _, dup := byNum[v.Number]; !dup {
			byNum[v.Number] = v
		}
		byName[v.Name] = v
	}
	oldNums, oldNames := map[int32]bool{}, map[string]bool{}
	for _, v := range sortedValues(oe.Values) {
		if oldNums[v.Number] {
			continue // alias
		}
		oldNums[v.Number], oldNames[v.Name] = true, true
		subj := oe.Name + "." + v.Name
		w, ok := byNum[v.Number]
		switch {
		case ok && w.Name != v.Name:
			d.add(RuleEnumValueRenamed, Compatible, subj, "value %d renamed to %s (wire compatible; JSON names change)", v.Number, w.Name)
		case ok:
		case byName[v.Name].Name == v.Name:
			d.add(RuleEnumValueRenumbered, Breaking, subj, "value number changed from %d to %d: peers read a different value", v.Number, byName[v.Name].Number)
		case reserved(ne.Reserved, v.Number):
			d.add(RuleEnumValueRemoved, Lossy, subj, "value %d removed and reserved: old peers may still send it", v.Number)
		default:
			d.add(RuleEnumValueRemoved, Breaking, subj, "value %d removed without reserving its number: old peers still send it", v.Number)
		}
	}
	for _, v := range sortedValues(ne.Values) {
		if oldNums[v.Number] {
			continue
		}
		subj := ne.Name + "." + v.Name
		switch {
		case reserved(oe.Reserved, v.Number):
			d.add(RuleEnumNumberReused, Breaking, subj, "value %d reuses a number the old contract reserved", v.Number)
		case oldNames[v.Name]:
			// reported as ENUM_VALUE_RENUMBERED
		default:
			d.add(RuleEnumValueAdded, MixedWindow, subj, "value %d added: old replicas do not know it while both versions run", v.Number)
		}
	}
	if oe.Closed != ne.Closed {
		d.add(RuleEnumClosed, Lossy, oe.Name, "enum changed from %s to %s: unknown values are handled differently", openness(oe.Closed), openness(ne.Closed))
	}
	d.reservedRemoved(oe.Reserved, ne.Reserved, oe.Name)
}

func openness(closed bool) string {
	if closed {
		return "closed"
	}
	return "open"
}

func sortedServices(in []Service) []Service {
	out := append([]Service(nil), in...)
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func sortedMethods(in []Method) []Method {
	out := append([]Method(nil), in...)
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func sortedMessages(in []Message) []Message {
	out := append([]Message(nil), in...)
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func sortedFields(in []Field) []Field {
	out := append([]Field(nil), in...)
	sort.Slice(out, func(i, j int) bool { return out[i].Number < out[j].Number })
	return out
}

func sortedValues(in []EnumValue) []EnumValue {
	out := append([]EnumValue(nil), in...)
	sort.SliceStable(out, func(i, j int) bool { return out[i].Number < out[j].Number })
	return out
}
