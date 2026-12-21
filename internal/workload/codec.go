package workload

import (
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"

	"github.com/linkedin/goavro/v2"
)

// Event payload encodings (RL-FR-16). JSON is the default; Avro events use the Avro single-object
// encoding (magic C3 01, CRC-64-AVRO schema fingerprint, binary body), which needs no schema
// registry. Workload values are strings or numbers; they are coerced to the declared field types.

// Content types of encoded events.
const (
	ContentJSON = "application/json"
	ContentAvro = "avro/binary"
)

// EncodedEvent is an event payload ready for a broker.
type EncodedEvent struct {
	Body        []byte
	ContentType string
	// Key is the record key (Kafka partitioning); empty means the event id.
	Key string
}

// EventCodec encodes the payload of an event class written to a channel.
type EventCodec interface {
	Encode(channel, class string, body map[string]any) (EncodedEvent, error)
}

// AvroEncoding encodes payloads with one Avro record schema.
type AvroEncoding struct {
	codec  *goavro.Codec
	fields []avroField
}

type avroField struct {
	name       string
	typ        any
	hasDefault bool
	nullable   bool
}

// NewAvroEncoding parses an Avro record schema. Only records whose fields are primitives, enums or
// nullable unions of those are supported; anything else is refused here, not at publish time.
func NewAvroEncoding(schema []byte) (*AvroEncoding, error) {
	var doc map[string]any
	if err := json.Unmarshal(schema, &doc); err != nil {
		return nil, fmt.Errorf("avro schema: %v", err)
	}
	if doc["type"] != "record" {
		return nil, fmt.Errorf("avro schema: only record schemas are supported")
	}
	codec, err := goavro.NewCodec(string(schema))
	if err != nil {
		return nil, fmt.Errorf("avro schema: %v", err)
	}
	raw, _ := doc["fields"].([]any)
	e := &AvroEncoding{codec: codec}
	for _, f := range raw {
		m, _ := f.(map[string]any)
		name, _ := m["name"].(string)
		_, hasDefault := m["default"]
		af := avroField{name: name, typ: m["type"], hasDefault: hasDefault}
		if !supportedAvroType(af.typ, true) {
			return nil, fmt.Errorf("avro schema: field %s: only primitive, enum and nullable union fields are supported", name)
		}
		if u, ok := af.typ.([]any); ok {
			for _, x := range u {
				if x == "null" {
					af.nullable = true
				}
			}
		}
		e.fields = append(e.fields, af)
	}
	return e, nil
}

func supportedAvroType(t any, unionOK bool) bool {
	switch v := t.(type) {
	case string:
		switch v {
		case "null", "boolean", "int", "long", "float", "double", "string", "bytes":
			return true
		}
	case map[string]any:
		if _, logical := v["logicalType"]; logical {
			return false
		}
		if v["type"] == "enum" {
			return true
		}
		if s, ok := v["type"].(string); ok {
			return supportedAvroType(s, false)
		}
	case []any:
		if !unionOK {
			return false
		}
		nonNull := 0
		for _, x := range v {
			if x == "null" {
				continue
			}
			nonNull++
			if !supportedAvroType(x, false) {
				return false
			}
		}
		return nonNull == 1
	}
	return false
}

// Fingerprint is the schema's CRC-64-AVRO (Rabin) fingerprint used by the single-object encoding.
func (e *AvroEncoding) Fingerprint() uint64 { return uint64(e.codec.SchemaCRC64Avro()) }

// Encode coerces body to the record and returns its single-object encoding.
func (e *AvroEncoding) Encode(body map[string]any) ([]byte, error) {
	rec := map[string]any{}
	for _, f := range e.fields {
		v, ok := body[f.name]
		if !ok || v == nil {
			switch {
			case !ok && f.hasDefault:
				// the codec writes the schema default
			case f.nullable:
				rec[f.name] = nil
			default:
				return nil, fmt.Errorf("field %s missing", f.name)
			}
			continue
		}
		cv, err := coerceAvro(f.typ, v)
		if err != nil {
			return nil, fmt.Errorf("field %s: %v", f.name, err)
		}
		rec[f.name] = cv
	}
	extra := []string{}
	for k := range body {
		known := false
		for _, f := range e.fields {
			if f.name == k {
				known = true
			}
		}
		if !known {
			extra = append(extra, k)
		}
	}
	if len(extra) > 0 {
		sort.Strings(extra)
		return nil, fmt.Errorf("fields not in the schema: %s", strings.Join(extra, ", "))
	}
	return e.codec.SingleFromNative(nil, rec)
}

func coerceAvro(t any, v any) (any, error) {
	switch typ := t.(type) {
	case []any:
		for _, x := range typ {
			if x == "null" {
				continue
			}
			cv, err := coerceAvro(x, v)
			if err != nil {
				return nil, err
			}
			return goavro.Union(avroTypeName(x), cv), nil
		}
	case map[string]any:
		if typ["type"] == "enum" {
			s := fmt.Sprint(v)
			syms, _ := typ["symbols"].([]any)
			for _, x := range syms {
				if x == s {
					return s, nil
				}
			}
			return nil, fmt.Errorf("%q is not an enum symbol", s)
		}
		return coerceAvro(typ["type"], v)
	case string:
		s := scalarString(v)
		switch typ {
		case "string":
			return s, nil
		case "bytes":
			return []byte(s), nil
		case "boolean":
			if b, ok := v.(bool); ok {
				return b, nil
			}
			b, err := strconv.ParseBool(s)
			if err != nil {
				return nil, fmt.Errorf("%q is not a boolean", s)
			}
			return b, nil
		case "int":
			n, err := strconv.ParseInt(s, 10, 32)
			if err != nil {
				return nil, fmt.Errorf("%q is not an int", s)
			}
			return int32(n), nil
		case "long":
			n, err := strconv.ParseInt(s, 10, 64)
			if err != nil {
				return nil, fmt.Errorf("%q is not a long", s)
			}
			return n, nil
		case "float":
			f, err := strconv.ParseFloat(s, 32)
			if err != nil {
				return nil, fmt.Errorf("%q is not a float", s)
			}
			return float32(f), nil
		case "double":
			f, err := strconv.ParseFloat(s, 64)
			if err != nil {
				return nil, fmt.Errorf("%q is not a double", s)
			}
			return f, nil
		}
	}
	return nil, fmt.Errorf("unsupported Avro type %v", t)
}

func avroTypeName(t any) string {
	switch v := t.(type) {
	case string:
		return v
	case map[string]any:
		if v["type"] == "enum" {
			n, _ := v["name"].(string)
			if ns, ok := v["namespace"].(string); ok && ns != "" && !strings.Contains(n, ".") {
				return ns + "." + n
			}
			return n
		}
		return avroTypeName(v["type"])
	}
	return ""
}

// scalarString renders a workload or corpus value without float exponent noise (1e+06).
func scalarString(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case json.Number:
		return x.String()
	case float64:
		if x == math.Trunc(x) && math.Abs(x) < 1<<53 {
			return strconv.FormatInt(int64(x), 10)
		}
		return strconv.FormatFloat(x, 'g', -1, 64)
	}
	return fmt.Sprint(v)
}

// Codecs encodes events per channel and class: Avro for classes with a registered schema, JSON
// otherwise. KeyFields names the payload field used as record key per channel.
type Codecs struct {
	avro      map[string]*AvroEncoding
	broken    map[string]error
	KeyFields map[string]string
}

// SetBroken records that a class declares an encoding the lab cannot build: its events are
// refused (UNSUPPORTED) instead of silently falling back to JSON.
func (c *Codecs) SetBroken(channel, class string, err error) {
	if c.broken == nil {
		c.broken = map[string]error{}
	}
	c.broken[codecKey(channel, class)] = err
}

func codecKey(channel, class string) string { return channel + "\x00" + class }

// SetAvro registers the Avro schema of a class written to a channel.
func (c *Codecs) SetAvro(channel, class string, e *AvroEncoding) {
	if c.avro == nil {
		c.avro = map[string]*AvroEncoding{}
	}
	c.avro[codecKey(channel, class)] = e
}

// Avro returns the Avro encoding of a class, if any.
func (c *Codecs) Avro(channel, class string) (*AvroEncoding, bool) {
	e, ok := c.avro[codecKey(channel, class)]
	return e, ok
}

// Encode implements EventCodec.
func (c *Codecs) Encode(channel, class string, body map[string]any) (EncodedEvent, error) {
	out := EncodedEvent{ContentType: ContentJSON}
	if err := c.broken[codecKey(channel, class)]; err != nil {
		return out, fmt.Errorf("%s has an unusable encoding: %v", class, err)
	}
	if f := c.KeyFields[channel]; f != "" {
		v, ok := body[f]
		if !ok || v == nil {
			return out, fmt.Errorf("record key field %s missing from the payload", f)
		}
		out.Key = scalarString(v)
	}
	if e, ok := c.Avro(channel, class); ok {
		b, err := e.Encode(body)
		if err != nil {
			return out, fmt.Errorf("payload of %s does not fit its Avro schema: %v", class, err)
		}
		out.Body, out.ContentType = b, ContentAvro
		return out, nil
	}
	b, err := json.Marshal(body)
	if err != nil {
		return out, err
	}
	out.Body = b
	return out, nil
}
