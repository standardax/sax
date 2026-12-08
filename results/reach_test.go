package results

import (
	"go/types"
	"testing"
)

// Every type of sax's that package results' API reaches has a name in results, so a program
// reading run folders can name what it holds (a helper taking a *results.PickEvidence, say). The
// walk starts at every exported constant, variable, function and type results declares and goes
// through fields (exported or embedded), elements, keys, signatures and methods; a reachable type
// of an internal package without a results name, a third party's type, or a generic declaration
// fails (surface.problem).
func TestEveryReachableTypeIsNamed(t *testing.T) {
	s := loadSurface(t)
	seen := map[types.Type]bool{}
	var walk func(types.Type)
	walk = func(ty types.Type) {
		ty = types.Unalias(ty)
		if seen[ty] {
			return
		}
		seen[ty] = true
		switch ty := ty.(type) {
		case *types.Named:
			s.typ(ty) // notes a sax type results doesn't name
			walk(ty.Underlying())
			for _, recv := range []types.Type{ty, types.NewPointer(ty)} {
				ms := types.NewMethodSet(recv)
				for i := range ms.Len() {
					if m := ms.At(i).Obj(); m.Exported() {
						walk(m.Type())
					}
				}
			}
		case *types.Pointer:
			walk(ty.Elem())
		case *types.Slice:
			walk(ty.Elem())
		case *types.Array:
			walk(ty.Elem())
		case *types.Chan:
			walk(ty.Elem())
		case *types.Map:
			walk(ty.Key())
			walk(ty.Elem())
		case *types.Signature:
			for _, tu := range []*types.Tuple{ty.Params(), ty.Results()} {
				for i := range tu.Len() {
					walk(tu.At(i).Type())
				}
			}
		case *types.Interface:
			for i := range ty.NumMethods() {
				if m := ty.Method(i); m.Exported() {
					walk(m.Type())
				}
			}
		case *types.Struct:
			for i := range ty.NumFields() {
				if f := ty.Field(i); f.Exported() || f.Embedded() { // an embedded field's own are promoted
					walk(f.Type())
				}
			}
		}
	}
	// The package loaded is results itself, whole: its entry points are there and walked (no
	// count floor, which an API made smaller would trip).
	if s.pkg.Path() != module+"/results" {
		t.Fatalf("loaded %s, not results", s.pkg.Path())
	}
	scope := s.pkg.Scope()
	for _, name := range []string{"Walk", "Load", "LoadSelection", "Run", "Record", "Verdict", "Classification"} {
		if obj := scope.Lookup(name); obj == nil {
			t.Fatalf("results has no %s: the package didn't load whole", name)
		}
	}
	for _, name := range scope.Names() {
		if obj := scope.Lookup(name); obj.Exported() {
			walk(obj.Type())
		}
	}
	for _, name := range []string{"Run", "Record", "Verdict"} {
		if !seen[types.Unalias(scope.Lookup(name).Type())] {
			t.Errorf("%s wasn't walked", name)
		}
	}
	for _, p := range s.problem {
		t.Error(p)
	}
}
