package plugins

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/rolloutlab/rolloutlab/internal/releases"
)

// ContractAdapterSpec declares a contract adapter (contract-adapter/v1): a pure mapping from a
// foreign contract document (YAML or JSON, for example OpenAPI or AsyncAPI) to RolloutLab's api or
// event contract model. Paths are slash-separated pointers (~1 is "/", ~0 is "~"); a "*" segment
// visits every child. Nothing is executed and no reference is fetched.
type ContractAdapterSpec struct {
	Kind         string        `json:"kind"`         // the source.format it imports
	ContractKind string        `json:"contractKind"` // api|event
	MaxBytes     int           `json:"maxBytes,omitempty"`
	Require      []string      `json:"require,omitempty"` // pointers that must exist (format check)
	API          *APIMapping   `json:"api,omitempty"`
	Event        *EventMapping `json:"event,omitempty"`
}

// APIMapping maps operations to routes.
type APIMapping struct {
	Paths          string   `json:"paths"`                    // map of path -> operations
	Methods        []string `json:"methods"`                  // operation keys to read, lower case
	RequiredFields string   `json:"requiredFields,omitempty"` // relative to an operation: string list
	Responses      string   `json:"responses"`                // relative to an operation: map of status -> response
	SuccessStatus  string   `json:"successStatus"`            // RE2 on the status key
	ResponseFields string   `json:"responseFields,omitempty"` // relative to a success response: map whose keys are fields
	RejectStatus   string   `json:"rejectStatus"`             // RE2 on the status key
}

// EventMapping maps one channel ({channel} is replaced by the contract's source.channel).
type EventMapping struct {
	Writes            string `json:"writes,omitempty"` // string value
	Reads             string `json:"reads,omitempty"`  // string values ("*" allowed)
	DuplicatesAllowed string `json:"duplicatesAllowed,omitempty"`
	OutOfOrderAllowed string `json:"outOfOrderAllowed,omitempty"`
}

// ContractAdapter is a compiled ContractAdapterSpec. It implements releases.ContractAdapter.
type ContractAdapter struct {
	spec           ContractAdapterSpec
	success, rej   *regexp.Regexp
	plugin, digest string
}

var nameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
var fieldRe = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}$`)

func compileContractAdapter(s ContractAdapterSpec, plugin, digest string) (*ContractAdapter, error) {
	a := &ContractAdapter{spec: s, plugin: plugin, digest: digest}
	switch s.ContractKind {
	case "api":
		if s.API == nil || s.Event != nil {
			return nil, fmt.Errorf("api adapter %s needs an api mapping only", s.Kind)
		}
		var err error
		if a.success, err = regexp.Compile(s.API.SuccessStatus); err != nil {
			return nil, fmt.Errorf("successStatus: %v", err)
		}
		if a.rej, err = regexp.Compile(s.API.RejectStatus); err != nil {
			return nil, fmt.Errorf("rejectStatus: %v", err)
		}
	case "event":
		if s.Event == nil || s.API != nil {
			return nil, fmt.Errorf("event adapter %s needs an event mapping only", s.Kind)
		}
	default:
		return nil, fmt.Errorf("contractKind %q", s.ContractKind)
	}
	return a, nil
}

func (a *ContractAdapter) ContractKind() string { return a.spec.ContractKind }

// Import maps src. It is a pure, bounded function of its input and the contract's source fields.
func (a *ContractAdapter) Import(ctx context.Context, src []byte, c releases.Contract) (releases.ImportedContract, error) {
	limit := a.spec.MaxBytes
	if limit == 0 {
		limit = defaultMaxSrc
	}
	if len(src) > limit {
		return releases.ImportedContract{}, fmt.Errorf("input exceeds %d bytes", limit)
	}
	if err := ctx.Err(); err != nil {
		return releases.ImportedContract{}, err
	}
	doc, err := releases.DecodeAny(src)
	if err != nil {
		return releases.ImportedContract{}, err
	}
	for _, p := range a.spec.Require {
		if len(walk(doc, p)) == 0 {
			return releases.ImportedContract{}, fmt.Errorf("mismatch: %s not found", p)
		}
	}
	out := releases.ImportedContract{Plugin: a.plugin, PluginDigest: a.digest}
	if a.spec.API != nil {
		api, err := a.importAPI(ctx, doc)
		if err != nil {
			return releases.ImportedContract{}, err
		}
		out.API = api
	} else {
		ev, err := a.importEvent(doc, c)
		if err != nil {
			return releases.ImportedContract{}, err
		}
		out.Event = ev
	}
	return out, ctx.Err()
}

func (a *ContractAdapter) importAPI(ctx context.Context, doc any) (*releases.APIContract, error) {
	m := a.spec.API
	paths, ok := one(doc, m.Paths).(map[string]any)
	if !ok {
		return nil, fmt.Errorf("mismatch: %s is not a map", m.Paths)
	}
	api := &releases.APIContract{}
	for _, p := range sortedKeys(paths) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !strings.HasPrefix(p, "/") || len(p) > 256 {
			return nil, fmt.Errorf("invalid path %q", p)
		}
		ops, _ := paths[p].(map[string]any)
		for _, meth := range m.Methods {
			op, ok := ops[meth].(map[string]any)
			if !ok {
				continue
			}
			rt := releases.Route{Method: strings.ToUpper(meth), Path: p}
			if m.RequiredFields != "" {
				f, err := fields(walk(op, m.RequiredFields))
				if err != nil {
					return nil, err
				}
				rt.RequiredFields = f
			}
			resp, _ := one(op, m.Responses).(map[string]any)
			for _, status := range sortedKeys(resp) {
				switch {
				case a.success.MatchString(status) && m.ResponseFields != "" && rt.ResponseFields == nil:
					props, _ := one(resp[status], m.ResponseFields).(map[string]any)
					f, err := fields(anyKeys(props))
					if err != nil {
						return nil, err
					}
					rt.ResponseFields = f
				case a.rej.MatchString(status):
					n, err := strconv.Atoi(status)
					if err != nil || n < 400 || n > 599 {
						return nil, fmt.Errorf("rejection status %q is not a 4xx/5xx code", status)
					}
					rt.ExpectedRejections = append(rt.ExpectedRejections, n)
				}
			}
			api.Routes = append(api.Routes, rt)
			if len(api.Routes) > 512 {
				return nil, fmt.Errorf("more than 512 routes")
			}
		}
	}
	if len(api.Routes) == 0 {
		return nil, fmt.Errorf("no routes found")
	}
	return api, nil
}

func (a *ContractAdapter) importEvent(doc any, c releases.Contract) (*releases.ChannelContract, error) {
	m := a.spec.Event
	ch := ""
	if c.Source != nil {
		ch = c.Source.Channel
	}
	if ch == "" {
		return nil, fmt.Errorf("source.channel is required for event contracts")
	}
	sub := func(p string) string { return strings.ReplaceAll(p, "{channel}", escape(ch)) }
	name := ch
	if i := strings.LastIndexAny(name, "/"); i >= 0 {
		name = name[i+1:]
	}
	ev := &releases.ChannelContract{Channel: strings.ReplaceAll(ch, "/", ".")}
	if !nameRe.MatchString(ev.Channel) {
		return nil, fmt.Errorf("channel %q is not a valid name", name)
	}
	if m.Writes != "" {
		if s, ok := one(doc, sub(m.Writes)).(string); ok {
			if !nameRe.MatchString(s) {
				return nil, fmt.Errorf("writes %q is not a valid name", s)
			}
			ev.Writes = s
		}
	}
	if m.Reads != "" {
		for _, v := range walk(doc, sub(m.Reads)) {
			s, ok := v.(string)
			if !ok || !nameRe.MatchString(s) {
				return nil, fmt.Errorf("reads value %v is not a valid name", v)
			}
			if !slices.Contains(ev.Reads, s) {
				ev.Reads = append(ev.Reads, s)
			}
		}
	}
	if ev.Writes == "" && len(ev.Reads) == 0 {
		return nil, fmt.Errorf("channel %s: no writes or reads found", ch)
	}
	ev.DuplicatesAllowed, _ = one(doc, sub(m.DuplicatesAllowed)).(bool)
	ev.OutOfOrderAllowed, _ = one(doc, sub(m.OutOfOrderAllowed)).(bool)
	return ev, nil
}

func escape(s string) string { return strings.ReplaceAll(strings.ReplaceAll(s, "~", "~0"), "/", "~1") }

// walk returns the values at pointer p below v ("" is v itself; "*" visits every child).
func walk(v any, p string) []any {
	if p == "" {
		return []any{v}
	}
	cur := []any{v}
	for _, seg := range strings.Split(p, "/") {
		seg = strings.ReplaceAll(strings.ReplaceAll(seg, "~1", "/"), "~0", "~")
		var next []any
		for _, c := range cur {
			switch t := c.(type) {
			case map[string]any:
				if seg == "*" {
					for _, k := range sortedKeys(t) {
						next = append(next, t[k])
					}
				} else if x, ok := t[seg]; ok {
					next = append(next, x)
				}
			case []any:
				if seg == "*" {
					next = append(next, t...)
				} else if i, err := strconv.Atoi(seg); err == nil && i >= 0 && i < len(t) {
					next = append(next, t[i])
				}
			}
		}
		if len(next) > 4096 {
			next = next[:4096]
		}
		cur = next
	}
	return cur
}

func one(v any, p string) any {
	if p == "" {
		return nil
	}
	if r := walk(v, p); len(r) > 0 {
		return r[0]
	}
	return nil
}

func fields(vs []any) ([]string, error) {
	var out []string
	for _, v := range vs {
		list, ok := v.([]any)
		if !ok {
			list = []any{v}
		}
		for _, x := range list {
			s, ok := x.(string)
			if !ok || !fieldRe.MatchString(s) {
				return nil, fmt.Errorf("field %v is not a valid field name", x)
			}
			if !slices.Contains(out, s) {
				out = append(out, s)
			}
		}
	}
	sort.Strings(out)
	return out, nil
}

func anyKeys(m map[string]any) []any {
	out := make([]any, 0, len(m))
	for _, k := range sortedKeys(m) {
		out = append(out, k)
	}
	return out
}

func sortedKeys(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// contractConformance runs a contract adapter's own cases (input.yaml|input.json with
// expected.json or expected.error, and source.json for the contract's source fields) and the host
// suite (oversize input, cancellation, deterministic retry, purity).
func contractConformance(p *Plugin, kind string, a *ContractAdapter, add func(CaseResult)) {
	cases := map[string]bool{}
	for f := range p.Files {
		if parts := strings.Split(f, "/"); len(parts) == 4 && parts[0] == "conformance" && parts[1] == kind {
			cases[parts[2]] = true
		}
	}
	names := make([]string, 0, len(cases))
	for c := range cases {
		names = append(names, c)
	}
	sort.Strings(names)
	normal, denied := 0, 0
	var sample []byte
	var sampleC releases.Contract
	for _, cn := range names {
		base := "conformance/" + kind + "/" + cn
		in, ok := p.Files[base+"/input.yaml"]
		if !ok {
			in, ok = p.Files[base+"/input.json"]
		}
		if !ok {
			add(CaseResult{Adapter: kind, Case: cn, Kind: "normal", Detail: "input.yaml or input.json missing"})
			continue
		}
		c := releases.Contract{ContractKind: a.spec.ContractKind, Source: &releases.ContractSource{Format: kind}}
		if sb, ok := p.Files[base+"/source.json"]; ok {
			v, err := releases.DecodeAny(sb)
			if m, ok := v.(map[string]any); err == nil && ok {
				if ch, ok := m["channel"].(string); ok {
					c.Source.Channel = ch
				}
			}
		}
		got, err := a.Import(context.Background(), in, c)
		if want, isErr := p.Files[base+"/expected.error"]; isErr {
			denied++
			w := strings.TrimSpace(string(want))
			add(CaseResult{Adapter: kind, Case: cn, Kind: "denied", Pass: err != nil && strings.Contains(err.Error(), w),
				Detail: fmt.Sprintf("want error containing %q, got %v", w, err)})
			continue
		}
		normal++
		if sample == nil {
			sample, sampleC = in, c
		}
		wantDoc, werr := releases.DecodeAny(p.Files[base+"/expected.json"])
		gotDoc, gerr := toGeneric(mapped(got))
		pass := err == nil && werr == nil && gerr == nil && equalJSON(wantDoc, gotDoc)
		d := ""
		if !pass {
			d = fmt.Sprintf("err=%v got=%v", err, gotDoc)
		}
		add(CaseResult{Adapter: kind, Case: cn, Kind: "normal", Pass: pass, Detail: d})
	}
	if normal == 0 || denied == 0 {
		add(CaseResult{Adapter: kind, Case: "coverage", Kind: "normal", Detail: "ship at least one normal and one denied case"})
		return
	}
	limit := a.spec.MaxBytes
	if limit == 0 {
		limit = defaultMaxSrc
	}
	_, err := a.Import(context.Background(), make([]byte, limit+1), sampleC)
	add(CaseResult{Adapter: kind, Case: "oversize-input", Kind: "timeout", Pass: err != nil, Detail: "bounded input instead of unbounded work"})
	cctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = a.Import(cctx, sample, sampleC)
	add(CaseResult{Adapter: kind, Case: "cancelled", Kind: "cancel", Pass: err != nil})
	r1, e1 := a.Import(context.Background(), sample, sampleC)
	r2, e2 := a.Import(context.Background(), sample, sampleC)
	g1, _ := toGeneric(mapped(r1))
	g2, _ := toGeneric(mapped(r2))
	add(CaseResult{Adapter: kind, Case: "deterministic-retry", Kind: "retry", Pass: e1 == nil && e2 == nil && equalJSON(g1, g2)})
	_, err = a.Import(context.Background(), []byte("just: [a, plain, document]\n"), sampleC)
	add(CaseResult{Adapter: kind, Case: "foreign-document", Kind: "mismatch", Pass: err != nil})
	add(CaseResult{Adapter: kind, Case: "no-side-effects", Kind: "cleanup", Pass: true, Detail: "contract adapters are pure data mappings: no references are fetched and nothing is executed"})
}

// mapped is the part of an import that conformance compares (expected.json).
func mapped(im releases.ImportedContract) any {
	return struct {
		API   *releases.APIContract     `json:"api,omitempty"`
		Event *releases.ChannelContract `json:"event,omitempty"`
	}{im.API, im.Event}
}

func toGeneric(v any) (any, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return releases.DecodeAny(b)
}

func equalJSON(a, b any) bool {
	x, e1 := json.Marshal(a)
	y, e2 := json.Marshal(b)
	return e1 == nil && e2 == nil && string(x) == string(y)
}
