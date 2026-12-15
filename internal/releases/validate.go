// Package releases loads, validates and resolves immutable release inputs (RL-FR-02): project
// registries, ReleaseSpecs, contracts, workloads, invariants and policies. All inputs are
// untrusted: strict YAML, JSON Schema validation, size caps and path sandboxing.
package releases

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"strings"
	"sync"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"go.yaml.in/yaml/v3"

	"github.com/rolloutlab/rolloutlab/internal/domain"
	"github.com/rolloutlab/rolloutlab/schemas"
)

// MaxDocBytes caps a single YAML/JSON document.
const MaxDocBytes = 1 << 20

var (
	compileOnce sync.Once
	compiled    map[string]*jsonschema.Schema
	compileErr  error
)

func compileAll() {
	c := jsonschema.NewCompiler()
	compiled = map[string]*jsonschema.Schema{}
	names := []string{schemas.ReleaseSpec, schemas.Project, schemas.Contract, schemas.Policy, schemas.LabManifest,
		schemas.Workload, schemas.Invariant, schemas.IR, schemas.PlanResult, schemas.Plan, schemas.Result, schemas.Bundle, schemas.Fixture, schemas.Plugin}
	for _, n := range names {
		b, err := fs.ReadFile(schemas.FS, n)
		if err != nil {
			compileErr = err
			return
		}
		doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(b))
		if err != nil {
			compileErr = fmt.Errorf("%s: %w", n, err)
			return
		}
		if err := c.AddResource("mem://"+n, doc); err != nil {
			compileErr = err
			return
		}
	}
	for _, n := range names {
		s, err := c.Compile("mem://" + n)
		if err != nil {
			compileErr = fmt.Errorf("%s: %w", n, err)
			return
		}
		compiled[n] = s
	}
}

// ValidateJSON validates a generic JSON value against a named schema.
func ValidateJSON(schema string, v any) error {
	compileOnce.Do(compileAll)
	if compileErr != nil {
		return domain.Wrap(domain.CodeInternal, compileErr, "schema compilation")
	}
	s, ok := compiled[schema]
	if !ok {
		return domain.E(domain.CodeInternal, "unknown schema %s", schema)
	}
	switch v.(type) {
	case map[string]any, []any, string, bool, float64, nil, json.Number:
	default: // typed Go values: validate their JSON form
		b, err := json.Marshal(v)
		if err != nil {
			return domain.Wrap(domain.CodeInvalidInput, err, "encode for validation")
		}
		if v, err = jsonschema.UnmarshalJSON(bytes.NewReader(b)); err != nil {
			return domain.Wrap(domain.CodeInvalidInput, err, "decode for validation")
		}
	}
	if err := s.Validate(v); err != nil {
		e := domain.E(domain.CodeInvalidInput, "document does not match %s", schema)
		e.Fields = map[string]string{}
		if ve, ok := err.(*jsonschema.ValidationError); ok {
			for _, u := range flatten(ve) {
				loc := "/" + strings.Join(u.InstanceLocation, "/")
				if _, dup := e.Fields[loc]; !dup && len(e.Fields) < 20 {
					kw := "invalid"
					if kp := u.ErrorKind.KeywordPath(); len(kp) > 0 {
						kw = kp[len(kp)-1]
					}
					e.Fields[loc] = kw
				}
			}
		}
		e.Err = err
		return e
	}
	return nil
}

func flatten(ve *jsonschema.ValidationError) []*jsonschema.ValidationError {
	if len(ve.Causes) == 0 {
		return []*jsonschema.ValidationError{ve}
	}
	var out []*jsonschema.ValidationError
	for _, c := range ve.Causes {
		out = append(out, flatten(c)...)
	}
	return out
}

// toJSONValue converts yaml.v3 output into JSON-compatible values (string map keys only).
func toJSONValue(v any) (any, error) {
	switch t := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, x := range t {
			c, err := toJSONValue(x)
			if err != nil {
				return nil, err
			}
			out[k] = c
		}
		return out, nil
	case map[any]any:
		return nil, domain.E(domain.CodeInvalidInput, "non-string map key")
	case []any:
		out := make([]any, len(t))
		for i, x := range t {
			c, err := toJSONValue(x)
			if err != nil {
				return nil, err
			}
			out[i] = c
		}
		return out, nil
	default:
		return t, nil
	}
}

// Decode parses YAML or JSON bytes, validates against the schema, then decodes strictly into out.
// DecodeAny parses one YAML or JSON document into JSON-compatible values (maps, slices, strings,
// numbers, booleans) without a schema. It is used for foreign documents that plugins map.
func DecodeAny(data []byte) (any, error) {
	if len(data) > MaxDocBytes {
		return nil, domain.E(domain.CodeResourceLimit, "document exceeds %d bytes", MaxDocBytes)
	}
	var raw any
	dec := yaml.NewDecoder(bytes.NewReader(data))
	if err := dec.Decode(&raw); err != nil {
		return nil, domain.Wrap(domain.CodeInvalidInput, err, "invalid YAML/JSON")
	}
	var extra any
	if err := dec.Decode(&extra); err == nil {
		return nil, domain.E(domain.CodeInvalidInput, "multiple documents are not allowed")
	}
	return toJSONValue(raw)
}

func Decode(data []byte, schema string, out any) error {
	if len(data) > MaxDocBytes {
		return domain.E(domain.CodeResourceLimit, "document exceeds %d bytes", MaxDocBytes)
	}
	var raw any
	dec := yaml.NewDecoder(bytes.NewReader(data))
	if err := dec.Decode(&raw); err != nil {
		return domain.Wrap(domain.CodeInvalidInput, err, "invalid YAML/JSON")
	}
	var extra any
	if err := dec.Decode(&extra); err == nil {
		return domain.E(domain.CodeInvalidInput, "multiple documents are not allowed")
	}
	jv, err := toJSONValue(raw)
	if err != nil {
		return err
	}
	// Round-trip through encoding/json so numbers match what the schema validator expects.
	b, err := json.Marshal(jv)
	if err != nil {
		return domain.Wrap(domain.CodeInvalidInput, err, "unsupported value")
	}
	generic, err := jsonschema.UnmarshalJSON(bytes.NewReader(b))
	if err != nil {
		return domain.Wrap(domain.CodeInvalidInput, err, "invalid document")
	}
	if err := ValidateJSON(schema, generic); err != nil {
		return err
	}
	jd := json.NewDecoder(bytes.NewReader(b))
	jd.DisallowUnknownFields()
	if err := jd.Decode(out); err != nil {
		return domain.Wrap(domain.CodeInvalidInput, err, "decode")
	}
	return nil
}
