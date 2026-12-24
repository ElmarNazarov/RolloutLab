package docgen

import (
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/rolloutlab/rolloutlab/internal/api"
	"github.com/rolloutlab/rolloutlab/internal/cli"
	"github.com/rolloutlab/rolloutlab/internal/domain"
)

var methods = []string{"get", "put", "post", "patch", "delete"}

// API renders the REST reference from the OpenAPI document the server serves (api.OpenAPI, the
// embedded internal/api/openapi.yaml) and the problem types from the domain error codes.
func API(root string) (string, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(api.OpenAPI, &doc); err != nil {
		return "", err
	}
	if len(doc.Content) == 0 {
		return "", fmt.Errorf("empty OpenAPI document")
	}
	d := doc.Content[0]
	var b strings.Builder
	b.WriteString(header("internal/api/openapi.yaml and the domain error codes"))
	info := mget(d, "info")
	fmt.Fprintf(&b, "# REST API reference\n\n%s %s. %s\n\n", str(mget(info, "title")), str(mget(info, "version")), oneLine(str(mget(info, "description"))))
	base := "/v1"
	if s := mget(d, "servers"); s != nil && len(s.Content) > 0 {
		base = str(mget(s.Content[0], "url"))
	}
	fmt.Fprintf(&b, "Every path below is relative to `%s`. Requests carry `Authorization: Bearer <token>` (a token\n", base)
	b.WriteString("from `rolloutlab token create`, the bootstrap token of the first `serve`, or an OIDC token when\n")
	b.WriteString("the server is configured for OIDC). The machine-readable contract is\n")
	b.WriteString("[`internal/api/openapi.yaml`](../../internal/api/openapi.yaml), also served at `/v1/openapi.yaml`;\n")
	b.WriteString("errors are RFC 9457 problem documents ([problem types](#problem-types)). `x-rolloutlab-effect`\n")
	b.WriteString("tells whether an operation only reads or changes state.\n\n")

	type op struct {
		method, path string
		n, pathItem  *yaml.Node
	}
	var ops []op
	paths := mget(d, "paths")
	if paths == nil {
		return "", fmt.Errorf("no paths")
	}
	for i := 0; i+1 < len(paths.Content); i += 2 {
		p, item := paths.Content[i].Value, paths.Content[i+1]
		for _, m := range methods {
			if n := mget(item, m); n != nil {
				ops = append(ops, op{m, p, n, item})
			}
		}
	}
	b.WriteString("## Operations\n\n| Method | Path | Summary | Effect |\n|---|---|---|---|\n")
	for _, o := range ops {
		fmt.Fprintf(&b, "| %s | [`%s`](#%s) | %s | %s |\n", strings.ToUpper(o.method), o.path, opAnchor(o.method, o.path),
			cell(str(mget(o.n, "summary"))), str(mget(o.n, "x-rolloutlab-effect")))
	}
	b.WriteString("\n")
	for _, o := range ops {
		fmt.Fprintf(&b, "### %s %s\n\n", strings.ToUpper(o.method), o.path)
		if s := str(mget(o.n, "summary")); s != "" {
			fmt.Fprintf(&b, "%s.", strings.TrimSuffix(s, "."))
		}
		if e := str(mget(o.n, "x-rolloutlab-effect")); e != "" {
			fmt.Fprintf(&b, " Effect: `%s`.", e)
		}
		if t := mget(o.n, "tags"); t != nil && len(t.Content) > 0 {
			fmt.Fprintf(&b, " Tag: `%s`.", t.Content[0].Value)
		}
		b.WriteString("\n\n")
		if s := str(mget(o.n, "description")); s != "" {
			fmt.Fprintf(&b, "%s\n\n", oneLine(s))
		}
		var params []*yaml.Node
		for _, src := range []*yaml.Node{mget(o.pathItem, "parameters"), mget(o.n, "parameters")} {
			if src != nil {
				for _, p := range src.Content {
					params = append(params, resolve(d, p))
				}
			}
		}
		if len(params) > 0 {
			b.WriteString("| Parameter | In | Type | Required | Description |\n|---|---|---|---|---|\n")
			for _, p := range params {
				req := "no"
				if str(mget(p, "required")) == "true" {
					req = "yes"
				}
				fmt.Fprintf(&b, "| `%s` | %s | %s | %s | %s |\n", str(mget(p, "name")), str(mget(p, "in")), schemaType(d, mget(p, "schema")), req, cell(oneLine(str(mget(p, "description")))))
			}
			b.WriteString("\n")
		}
		if rb := resolve(d, mget(o.n, "requestBody")); rb != nil {
			req := "optional"
			if str(mget(rb, "required")) == "true" {
				req = "required"
			}
			for _, ct := range keys(mget(rb, "content")) {
				s := mget(mget(mget(rb, "content"), ct), "schema")
				fmt.Fprintf(&b, "Request body (%s, `%s`): %s.\n", req, ct, schemaType(d, s))
				if props := propsTable(d, s); props != "" {
					b.WriteString("\n" + props)
				}
				b.WriteString("\n")
			}
		}
		b.WriteString("| Status | Description | Body |\n|---|---|---|\n")
		resps := mget(o.n, "responses")
		for _, code := range keys(resps) {
			r := resolve(d, mget(resps, code))
			body := "—"
			if c := mget(r, "content"); c != nil {
				var parts []string
				for _, ct := range keys(c) {
					parts = append(parts, fmt.Sprintf("`%s` %s", ct, schemaType(d, mget(mget(c, ct), "schema"))))
				}
				body = strings.Join(parts, ", ")
			}
			fmt.Fprintf(&b, "| %s | %s | %s |\n", code, cell(oneLine(str(mget(r, "description")))), body)
		}
		b.WriteString("\n")
	}

	codes, err := consts(filepath.Join(root, "internal/domain/domain.go"), "Code")
	if err != nil {
		return "", err
	}
	b.WriteString("## Problem types\n\n")
	b.WriteString("Every error response is `application/problem+json` with `type`, `title`, `status`, `code`,\n")
	b.WriteString("`detail` and `request_id`, and `fields` for field errors. A refused submission under overload\n")
	b.WriteString("(`RESOURCE_LIMIT`) also carries `Retry-After`. The CLI maps the same codes to exit codes.\n\n")
	b.WriteString("| Code | Type | HTTP status | CLI exit code |\n|---|---|---|---|\n")
	for _, c := range codes {
		dc := domain.Code(c.Value)
		fmt.Fprintf(&b, "| `%s` | `%s` | %d | %d |\n", c.Value, api.ProblemType(dc), api.ProblemStatus(dc), cli.CodeFor(domain.E(dc, "x")))
	}
	return b.String(), nil
}

func opAnchor(method, path string) string {
	s := strings.ToLower(method + " " + path)
	var out []rune
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-', r == '_':
			out = append(out, r)
		case r == ' ':
			out = append(out, '-')
		}
	}
	return string(out)
}

func mget(n *yaml.Node, key string) *yaml.Node {
	if n == nil || n.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].Value == key {
			return n.Content[i+1]
		}
	}
	return nil
}

func keys(n *yaml.Node) []string {
	if n == nil || n.Kind != yaml.MappingNode {
		return nil
	}
	var out []string
	for i := 0; i+1 < len(n.Content); i += 2 {
		out = append(out, n.Content[i].Value)
	}
	return out
}

func str(n *yaml.Node) string {
	if n == nil || n.Kind != yaml.ScalarNode {
		return ""
	}
	return n.Value
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// resolve follows a local $ref (#/a/b/c) from the document root.
func resolve(d, n *yaml.Node) *yaml.Node {
	for i := 0; n != nil && i < 8; i++ {
		ref := str(mget(n, "$ref"))
		if !strings.HasPrefix(ref, "#/") {
			return n
		}
		cur := d
		for _, part := range strings.Split(strings.TrimPrefix(ref, "#/"), "/") {
			cur = mget(cur, part)
		}
		n = cur
	}
	return n
}

func schemaType(d, s *yaml.Node) string {
	if s == nil {
		return "—"
	}
	if ref := str(mget(s, "$ref")); ref != "" {
		return "`" + ref[strings.LastIndex(ref, "/")+1:] + "`"
	}
	if e := mget(s, "enum"); e != nil {
		var vs []string
		for _, v := range e.Content {
			vs = append(vs, v.Value)
		}
		return "one of `" + strings.Join(vs, "`, `") + "`"
	}
	t := str(mget(s, "type"))
	if t == "array" {
		return "array of " + schemaType(d, mget(s, "items"))
	}
	if t == "" {
		if o := mget(s, "oneOf"); o != nil {
			var vs []string
			for _, v := range o.Content {
				vs = append(vs, schemaType(d, v))
			}
			return strings.Join(vs, " or ")
		}
		return "any"
	}
	if f := str(mget(s, "format")); f != "" {
		t += " (" + f + ")"
	}
	return t
}

func propsTable(d, s *yaml.Node) string {
	s = resolve(d, s)
	props := mget(s, "properties")
	if props == nil {
		return ""
	}
	required := map[string]bool{}
	if r := mget(s, "required"); r != nil {
		for _, v := range r.Content {
			required[v.Value] = true
		}
	}
	names := keys(props)
	sort.Strings(names)
	var b strings.Builder
	b.WriteString("| Field | Type | Required | Description |\n|---|---|---|---|\n")
	for _, n := range names {
		p := mget(props, n)
		req := "no"
		if required[n] {
			req = "yes"
		}
		fmt.Fprintf(&b, "| `%s` | %s | %s | %s |\n", n, schemaType(d, p), req, cell(oneLine(str(mget(p, "description")))))
	}
	return b.String()
}
