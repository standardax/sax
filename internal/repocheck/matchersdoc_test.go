package repocheck

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"strings"
	"testing"
)

// Every exported function that returns a Matcher is listed in docs/author/checks.md's Matchers
// section, so an author reading the page sees every matcher there is.
func TestChecksDocListsEveryMatcher(t *testing.T) {
	chdirRoot(t)
	page, err := os.ReadFile("docs/author/checks.md")
	if err != nil {
		t.Fatal(err)
	}
	sec := string(page)
	if i := strings.Index(sec, "\n## Matchers\n"); i >= 0 {
		sec = sec[i:]
		if j := strings.Index(sec[1:], "\n## "); j >= 0 {
			sec = sec[:j+1]
		}
	} else {
		t.Fatal("checks.md has no Matchers section")
	}
	pkgs, err := parser.ParseDir(token.NewFileSet(), ".", func(fi os.FileInfo) bool { return !strings.HasSuffix(fi.Name(), "_test.go") }, 0)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, f := range pkgs["sax"].Files {
		for _, d := range f.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Recv != nil || !fn.Name.IsExported() || fn.Type.Results == nil || len(fn.Type.Results.List) != 1 {
				continue
			}
			if id, ok := fn.Type.Results.List[0].Type.(*ast.Ident); !ok || id.Name != "Matcher" {
				continue
			}
			n++
			if !strings.Contains(sec, "`sax."+fn.Name.Name+"`") && !strings.Contains(sec, "`sax."+fn.Name.Name+"(") {
				t.Errorf("checks.md's Matchers section doesn't list sax.%s", fn.Name.Name)
			}
		}
	}
	if n < 20 {
		t.Errorf("found only %d matchers", n)
	}
}

// Every exported method of Set, of the event sets (each type embedding Set: Requests, Commands,
// Edits...) and of Val and Vals is named in docs/author/checks.md, as "`Name(" or ".Name(", so the
// page shows the whole filter and value API.
func TestChecksDocListsEverySetAndValueMethod(t *testing.T) {
	chdirRoot(t)
	page, err := os.ReadFile("docs/author/checks.md")
	if err != nil {
		t.Fatal(err)
	}
	doc := string(page)
	pkgs, err := parser.ParseDir(token.NewFileSet(), "internal/sax", func(fi os.FileInfo) bool { return !strings.HasSuffix(fi.Name(), "_test.go") }, 0)
	if err != nil {
		t.Fatal(err)
	}
	files := pkgs["sax"].Files
	recvs := map[string]bool{"Set": true, "Val": true, "Vals": true}
	for _, f := range files {
		ast.Inspect(f, func(n ast.Node) bool {
			ts, ok := n.(*ast.TypeSpec)
			if !ok {
				return true
			}
			if st, ok := ts.Type.(*ast.StructType); ok {
				for _, fl := range st.Fields.List {
					if ix, ok := fl.Type.(*ast.IndexExpr); ok && len(fl.Names) == 0 {
						if id, ok := ix.X.(*ast.Ident); ok && id.Name == "Set" {
							recvs[ts.Name.Name] = true
						}
					}
				}
			}
			return false
		})
	}
	seen := map[string]bool{}
	for _, f := range files {
		for _, d := range f.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Recv == nil || !fn.Name.IsExported() {
				continue
			}
			typ := fn.Recv.List[0].Type
			if s, ok := typ.(*ast.StarExpr); ok {
				typ = s.X
			}
			if ix, ok := typ.(*ast.IndexExpr); ok {
				typ = ix.X
			}
			id, ok := typ.(*ast.Ident)
			if !ok || !recvs[id.Name] {
				continue
			}
			name := fn.Name.Name
			if seen[name] {
				continue
			}
			seen[name] = true
			if !strings.Contains(doc, "`"+name+"(") && !strings.Contains(doc, "."+name+"(") {
				t.Errorf("checks.md doesn't name %s.%s (as `%s( or .%s()", id.Name, name, name, name)
			}
		}
	}
	if len(recvs) < 10 || len(seen) < 40 {
		t.Errorf("found only %d receiver types and %d methods", len(recvs), len(seen))
	}
}
