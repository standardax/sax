package repocheck

import (
	"go/types"
	"slices"
	"strings"
	"testing"
)

// Every type of sax's that a public package's API reaches has a name in it (or is another public
// package's), so a program using it can name what it holds (a helper taking a
// *results.PickEvidence, say). The walk starts at every exported constant, variable, function and
// type the package declares and goes through fields (exported or embedded), elements, keys,
// signatures and methods; a reachable type of an internal package without a name there, a third
// party's type, or a generic declaration fails (surface.problem).
func TestEveryReachableTypeIsNamed(t *testing.T) {
	for _, rel := range publicPackages {
		t.Run(rel, func(t *testing.T) { reachAll(t, rel) })
	}
	// The packages loaded whole: their entry points are there and walked (no count floor, which
	// an API made smaller would trip).
	for rel, names := range map[string][]string{
		"results":     {"Walk", "Load", "LoadSelection", "Run", "Record", "Verdict", "Classification"},
		"scan":        {"New", "Scanner", "Substitute"},
		"checkconfig": {"Decode", "Config", "Estimate", "Problems"},
	} {
		scope := loadSurface(t, rel).pkg.Scope()
		for _, name := range names {
			if scope.Lookup(name) == nil {
				t.Errorf("%s has no %s: the package didn't load whole", rel, name)
			}
		}
	}
}

// reachAll walks every type the package rel's API reaches and fails on the ones without a name.
func reachAll(t *testing.T, rel string) {
	s := loadSurface(t, rel)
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
			s.typ(ty)                            // notes a sax type the package doesn't name
			for i := range ty.TypeArgs().Len() { // an instantiated generic's arguments
				walk(ty.TypeArgs().At(i))
			}
			if pk := ty.Obj().Pkg(); pk != nil && pk != s.pkg && slices.Contains(publicPackages, strings.TrimPrefix(pk.Path(), module+"/")) {
				return // another public package's type: its own surface's
			}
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
	scope := s.pkg.Scope()
	for _, name := range scope.Names() {
		if obj := scope.Lookup(name); obj.Exported() {
			walk(obj.Type())
		}
	}
	for _, name := range scope.Names() {
		if tn, ok := scope.Lookup(name).(*types.TypeName); ok && tn.Exported() && !seen[types.Unalias(tn.Type())] {
			t.Errorf("%s.%s wasn't walked", rel, name)
		}
	}
	for _, p := range s.problem {
		t.Error(p)
	}
}
