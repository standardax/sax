package repocheck

import (
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// documentedInternal are the internal packages whose doc comments are a published contract: the
// extension points docs/extend points at (go doc ./internal/<package>), and internal/sax, where
// the root's aliases are declared with their fields and methods.
var documentedInternal = map[string]bool{"internal/sax": true, "internal/sandbox": true, "internal/inbox": true, "internal/llm": true,
	"internal/lock": true, "internal/secrets": true, "internal/store": true, "internal/harness": true}

// TestExportedIdentifiersDocumented checks that every exported identifier in the module's public
// packages (those outside internal/, and documentedInternal) has a doc comment, so go doc shows
// what each one does: every exported
// top-level func, type, var and const, and every exported method of an exported type. A const,
// var or type in a grouped declaration counts as documented when the group has a doc comment or
// the spec has its own doc or trailing line comment. A func or method needs a doc comment
// directly above it: go doc doesn't show a trailing comment on a one-line func. testdata and
// directories starting with "_" or "." are skipped, as go build skips them, and so is a nested
// module.
func TestExportedIdentifiersDocumented(t *testing.T) {
	chdirRoot(t)
	var missing []string
	err := filepath.WalkDir(".", func(dir string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			return nil
		}
		if dir != "." {
			name := d.Name()
			if name == "testdata" || strings.HasPrefix(name, "_") || strings.HasPrefix(name, ".") {
				return filepath.SkipDir
			}
			if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
				return filepath.SkipDir
			}
		}
		if rel := filepath.ToSlash(dir); strings.HasPrefix(rel, "internal/") && !documentedInternal[rel] || rel == "internal" {
			return nil // walked for documentedInternal; not checked
		}
		pkg, err := build.ImportDir(dir, 0)
		if err != nil {
			return nil // no buildable Go files here
		}
		fset := token.NewFileSet()
		for _, name := range pkg.GoFiles {
			path := filepath.Join(dir, name)
			f, err := parser.ParseFile(fset, path, nil, parser.ParseComments)
			if err != nil {
				return err
			}
			for _, pos := range undocumented(f) {
				p := fset.Position(pos.at)
				missing = append(missing, p.Filename+":"+strconv.Itoa(p.Line)+" "+pos.name)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(missing) > 0 {
		t.Errorf("%d exported identifiers have no doc comment; give each one, starting with its name:\n%s",
			len(missing), strings.Join(missing, "\n"))
	}
}

// TestDocCommentsOpenWithTheirName checks that no top-level func's doc comment opens with another
// func's name: a declaration put between a doc comment and its func leaves the func with the
// other's doc (validateSuite and storeFlag did).
func TestDocCommentsOpenWithTheirName(t *testing.T) {
	chdirRoot(t)
	var bad []string
	err := filepath.WalkDir(".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path != "." && (d.Name() == "testdata" || strings.HasPrefix(d.Name(), "_") || strings.HasPrefix(d.Name(), ".")) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, path, nil, parser.ParseComments)
		if err != nil {
			return err
		}
		funcs := map[string]bool{}
		for _, decl := range f.Decls {
			if fd, ok := decl.(*ast.FuncDecl); ok && fd.Recv == nil {
				funcs[fd.Name.Name] = true
			}
		}
		for _, decl := range f.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok || fd.Recv != nil || fd.Doc == nil {
				continue
			}
			first, _, _ := strings.Cut(strings.TrimPrefix(fd.Doc.List[0].Text, "// "), " ")
			if first != fd.Name.Name && funcs[first] {
				bad = append(bad, fset.Position(fd.Pos()).String()+": "+fd.Name.Name+"'s doc comment is "+first+"'s")
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(bad) > 0 {
		t.Errorf("doc comments on the wrong func:\n%s", strings.Join(bad, "\n"))
	}
}

type undocumentedName struct {
	name string
	at   token.Pos
}

// undocumented lists a file's exported identifiers without a doc comment.
func undocumented(f *ast.File) []undocumentedName {
	var out []undocumentedName
	for _, decl := range f.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			if !d.Name.IsExported() || d.Doc != nil {
				continue
			}
			name := d.Name.Name
			if d.Recv != nil {
				recv := recvName(d.Recv.List[0].Type)
				if !token.IsExported(recv) {
					continue
				}
				name = recv + "." + name
			}
			out = append(out, undocumentedName{name, d.Pos()})
		case *ast.GenDecl:
			if d.Doc != nil {
				continue
			}
			grouped := d.Lparen.IsValid() // a trailing comment documents a spec only in a group
			for _, spec := range d.Specs {
				switch s := spec.(type) {
				case *ast.TypeSpec:
					if s.Name.IsExported() && s.Doc == nil && (!grouped || s.Comment == nil) {
						out = append(out, undocumentedName{s.Name.Name, s.Pos()})
					}
				case *ast.ValueSpec:
					if s.Doc != nil || (grouped && s.Comment != nil) {
						continue
					}
					for _, n := range s.Names {
						if n.IsExported() {
							out = append(out, undocumentedName{n.Name, n.Pos()})
						}
					}
				}
			}
		}
	}
	return out
}
