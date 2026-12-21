package repocheck

import (
	"fmt"
	"go/importer"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
)

const module = "github.com/standardax/sax"

// surface is a public package's API as a program using it sees it, read by type-checking the
// package's source: every exported constant (its type and value), variable, function and type,
// and, for each type, what's reachable through it (fields, tags, embedded fields, methods),
// written with the package's own names. The internal packages it aliases never show: a type of
// theirs that the package gives no name is a problem. Another public package's type (results.Run
// in checkconfig) shows by its package's name.
type surface struct {
	pkg     *types.Package
	names   map[*types.TypeName]string // a module type → its name in the package
	problem []string
}

// sourceImporter type-checks from source, once for every package these tests load.
var sourceImporter = sync.OnceValue(func() types.Importer {
	return importer.ForCompiler(token.NewFileSet(), "source", nil)
})

// publicPackages are the packages whose API is pinned in <package>/testdata/surface.golden.
var publicPackages = []string{"apianswer", "checkconfig", "ready", "ready/words", "results", "saxasset", "scan"}

func loadSurface(t *testing.T, rel string) *surface {
	t.Helper()
	pkg, err := sourceImporter().Import(module + "/" + rel)
	if err != nil {
		t.Fatal(err)
	}
	s := &surface{pkg: pkg, names: map[*types.TypeName]string{}}
	for _, name := range pkg.Scope().Names() {
		tn, ok := pkg.Scope().Lookup(name).(*types.TypeName)
		if !ok || !tn.Exported() {
			continue
		}
		if tn.IsAlias() {
			n, ok := types.Unalias(tn.Type()).(*types.Named)
			if !ok || !inModule(n.Obj()) {
				s.problem = append(s.problem, fmt.Sprintf("%s aliases %s, not one of sax's types", name, tn.Type()))
				continue
			}
			if n.TypeArgs().Len() > 0 || n.TypeParams().Len() > 0 {
				s.problem = append(s.problem, fmt.Sprintf("%s is generic", name))
			}
			if prev, dup := s.names[n.Obj()]; dup {
				s.problem = append(s.problem, fmt.Sprintf("%s and %s name the same type", prev, name))
			}
			s.names[n.Obj()] = name
			continue
		}
		if n, ok := tn.Type().(*types.Named); ok && n.TypeParams().Len() > 0 {
			s.problem = append(s.problem, fmt.Sprintf("%s is generic", name))
		}
		s.names[tn] = name
	}
	return s
}

// inModule reports whether a type is sax's (the package's own, an internal package's, or another
// public package's).
func inModule(tn *types.TypeName) bool {
	if tn.Pkg() == nil {
		return false
	}
	p := tn.Pkg().Path()
	return p == module || strings.HasPrefix(p, module+"/")
}

// stdlib reports whether a package path is the standard library's (no dot in its first element).
func stdlib(path string) bool {
	first, _, _ := strings.Cut(path, "/")
	return !strings.Contains(first, ".")
}

// typ writes t with the package's names, noting an internal sax type it doesn't name, and a type
// from outside the standard library and sax. Another public package's type is written with that
// package's name.
func (s *surface) typ(t types.Type) string {
	switch t := t.(type) {
	case *types.Alias:
		return s.typ(types.Unalias(t))
	case *types.Named:
		tn := t.Obj()
		switch {
		case tn.Pkg() == nil: // error, comparable
			return tn.Name()
		case inModule(tn):
			if n, ok := s.names[tn]; ok {
				return n
			}
			if rel := strings.TrimPrefix(tn.Pkg().Path(), module+"/"); tn.Pkg() != s.pkg && tn.Exported() && slices.Contains(publicPackages, rel) {
				return tn.Pkg().Name() + "." + tn.Name()
			}
			s.problem = append(s.problem, fmt.Sprintf("%s.%s is reachable but has no name in %s", strings.TrimPrefix(tn.Pkg().Path(), module+"/"), tn.Name(), s.pkg.Name()))
			return "?" + tn.Pkg().Name() + "." + tn.Name()
		case !stdlib(tn.Pkg().Path()):
			s.problem = append(s.problem, fmt.Sprintf("%s.%s, a third party's type, is reachable", tn.Pkg().Path(), tn.Name()))
		}
		return tn.Pkg().Path() + "." + tn.Name()
	case *types.Basic:
		return t.Name()
	case *types.Pointer:
		return "*" + s.typ(t.Elem())
	case *types.Slice:
		return "[]" + s.typ(t.Elem())
	case *types.Array:
		return fmt.Sprintf("[%d]%s", t.Len(), s.typ(t.Elem()))
	case *types.Map:
		return "map[" + s.typ(t.Key()) + "]" + s.typ(t.Elem())
	case *types.Chan:
		return map[types.ChanDir]string{types.SendRecv: "chan ", types.SendOnly: "chan<- ", types.RecvOnly: "<-chan "}[t.Dir()] + s.typ(t.Elem())
	case *types.Signature:
		return "func" + s.sig(t)
	case *types.Interface:
		var ms []string
		for i := range t.NumMethods() {
			m := t.Method(i)
			ms = append(ms, m.Name()+s.sig(m.Type().(*types.Signature)))
		}
		for i := range t.NumEmbeddeds() {
			ms = append(ms, s.typ(t.EmbeddedType(i)))
		}
		sort.Strings(ms)
		return "interface{" + strings.Join(ms, "; ") + "}"
	case *types.Struct:
		var fs []string
		for i := range t.NumFields() {
			fs = append(fs, s.field(t.Field(i), t.Tag(i)))
		}
		return "struct{" + strings.Join(fs, "; ") + "}"
	}
	s.problem = append(s.problem, fmt.Sprintf("a type this test can't write: %T", t))
	return t.String()
}

// sig writes a signature's parameters and results (no receiver), variadic as written.
func (s *surface) sig(sig *types.Signature) string {
	tuple := func(tu *types.Tuple, variadic bool) []string {
		var out []string
		for i := range tu.Len() {
			ty := tu.At(i).Type()
			if variadic && i == tu.Len()-1 {
				out = append(out, "..."+s.typ(ty.(*types.Slice).Elem()))
				continue
			}
			out = append(out, s.typ(ty))
		}
		return out
	}
	out := "(" + strings.Join(tuple(sig.Params(), sig.Variadic()), ", ") + ")"
	switch res := tuple(sig.Results(), false); len(res) {
	case 0:
	case 1:
		out += " " + res[0]
	default:
		out += " (" + strings.Join(res, ", ") + ")"
	}
	return out
}

// field writes a struct field: its name (an embedded one marked, with the name a selector uses),
// its type and its tag. An unexported field that isn't embedded isn't API: it shows as such, so a
// type that gains one shows it (comparability can change too).
func (s *surface) field(f *types.Var, tag string) string {
	var b strings.Builder
	switch {
	case f.Embedded():
		b.WriteString("embedded " + f.Name() + " " + s.typ(f.Type()))
	case !f.Exported():
		return "unexported " + f.Name()
	default:
		b.WriteString(f.Name() + " " + s.typ(f.Type()))
	}
	if tag != "" {
		b.WriteString(" `" + tag + "`")
	}
	return b.String()
}

// methods writes a named type's exported methods: those of its value, then those only its
// pointer has.
func (s *surface) methods(t types.Type) []string {
	var out []string
	val := map[string]bool{}
	for _, recv := range []types.Type{t, types.NewPointer(t)} {
		ms := types.NewMethodSet(recv)
		for i := range ms.Len() {
			m := ms.At(i).Obj().(*types.Func)
			if !m.Exported() || val[m.Name()] {
				continue
			}
			r := "(T)"
			if _, ptr := recv.(*types.Pointer); ptr {
				r = "(*T)"
			} else {
				val[m.Name()] = true
			}
			out = append(out, "method "+r+" "+m.Name()+s.sig(m.Type().(*types.Signature)))
		}
	}
	return out
}

// render is the whole surface, one line per declaration and per field and method of each type.
func (s *surface) render() string {
	var consts, vars, funcs, typesOut []string
	scope := s.pkg.Scope()
	for _, name := range scope.Names() {
		obj := scope.Lookup(name)
		if !obj.Exported() {
			continue
		}
		switch o := obj.(type) {
		case *types.Const:
			consts = append(consts, fmt.Sprintf("const %s %s = %s", name, s.typ(o.Type()), o.Val().ExactString()))
		case *types.Var:
			vars = append(vars, fmt.Sprintf("var %s %s", name, s.typ(o.Type())))
		case *types.Func:
			funcs = append(funcs, "func "+name+s.sig(o.Type().(*types.Signature)))
		}
	}
	// Every type the package names, whatever declares it.
	byName := map[string]*types.TypeName{}
	for tn, n := range s.names {
		byName[n] = tn
	}
	for _, n := range slices.Sorted(func(yield func(string) bool) {
		for k := range byName {
			if !yield(k) {
				return
			}
		}
	}) {
		tn := byName[n]
		named := tn.Type().(*types.Named)
		cmp := "comparable"
		if !types.Comparable(named) {
			cmp = "not comparable"
		}
		head := fmt.Sprintf("type %s (%s)", n, cmp)
		if st, ok := named.Underlying().(*types.Struct); ok {
			typesOut = append(typesOut, head+" struct")
			for i := range st.NumFields() {
				typesOut = append(typesOut, "\t"+s.field(st.Field(i), st.Tag(i)))
			}
		} else {
			typesOut = append(typesOut, head+" "+s.typ(named.Underlying()))
		}
		for _, m := range s.methods(named) {
			typesOut = append(typesOut, "\t"+m)
		}
	}
	var b strings.Builder
	for _, part := range [][]string{consts, vars, funcs, typesOut} {
		for _, l := range part {
			b.WriteString(l + "\n")
		}
		b.WriteString("\n")
	}
	return b.String()
}

// The whole API of each public package a program imports beside sax (checkconfig, results, scan)
// is in <package>/testdata/surface.golden: every exported constant (type and value), variable,
// function and type, and each type's fields (names, types, tags), embedded fields, comparability
// and methods, written with the package's names. A change to an internal package that changes one
// shows as a diff there; rewrite them (go test ./internal/repocheck -run TestSurface -update) only
// for a change meant to change the API.
func TestSurface(t *testing.T) {
	chdirRoot(t)
	for _, rel := range publicPackages {
		t.Run(rel, func(t *testing.T) {
			s := loadSurface(t, rel)
			got := s.render()
			for _, p := range s.problem {
				t.Error(p)
			}
			golden := filepath.Join(rel, "testdata", "surface.golden")
			if *updateGolden {
				if err := os.MkdirAll(filepath.Dir(golden), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(golden, []byte(got), 0o644); err != nil {
					t.Fatal(err)
				}
				return
			}
			want, err := os.ReadFile(golden)
			if err != nil {
				t.Fatal(err)
			}
			if got != string(want) {
				t.Errorf("%s's API changed (go test ./internal/repocheck -run TestSurface -update, if meant):\n%s", rel, lineDiff(string(want), got))
			}
		})
	}
}

// lineDiff lists the lines only one side has.
func lineDiff(want, got string) string {
	w, g := strings.Split(want, "\n"), strings.Split(got, "\n")
	var out []string
	for _, l := range w {
		if !slices.Contains(g, l) {
			out = append(out, "- "+l)
		}
	}
	for _, l := range g {
		if !slices.Contains(w, l) {
			out = append(out, "+ "+l)
		}
	}
	return strings.Join(out, "\n")
}
