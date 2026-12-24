package docgen

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"strconv"
	"strings"
)

// constInfo is one constant declaration read from source.
type constInfo struct {
	Name  string
	Value string // the literal value (string unquoted, numbers as written)
}

// consts returns, in source order, the constants of the named type (typ non-empty) or with the name
// prefix (typ empty, prefix in name) declared with a literal value in the file.
func consts(path, typ string) ([]constInfo, error) { return constsMatching(path, typ, "") }

func constsMatching(path, typ, prefix string) ([]constInfo, error) {
	f, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
	if err != nil {
		return nil, err
	}
	var out []constInfo
	for _, decl := range f.Decls {
		gd, ok := decl.(*ast.GenDecl)
		if !ok || gd.Tok != token.CONST {
			continue
		}
		for _, spec := range gd.Specs {
			vs := spec.(*ast.ValueSpec)
			tname := ""
			if id, ok := vs.Type.(*ast.Ident); ok {
				tname = id.Name
			}
			for i, n := range vs.Names {
				if i >= len(vs.Values) {
					continue
				}
				lit, ok := vs.Values[i].(*ast.BasicLit)
				if !ok {
					continue
				}
				if typ != "" && tname != typ {
					continue
				}
				if prefix != "" && !strings.HasPrefix(n.Name, prefix) {
					continue
				}
				v := lit.Value
				if lit.Kind == token.STRING {
					v, _ = strconv.Unquote(lit.Value)
				}
				out = append(out, constInfo{n.Name, v})
			}
		}
	}
	return out, nil
}

// hasLiteral reports whether the Go file contains the exact string literal s.
func hasLiteral(path, s string) bool {
	b, err := os.ReadFile(path)
	return err == nil && strings.Contains(string(b), strconv.Quote(s))
}
