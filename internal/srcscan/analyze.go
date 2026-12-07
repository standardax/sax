// Package srcscan reads a suite's Go source without building it: the case literals sax collects,
// the determinism analyzer (validate's), the source hashes sax.lock's acceptances and a run's
// suite_rev cover, the suite's git revision, and pick prompts that name the product. It never
// imports package sax: the root hands it a directory, case IDs and plain data.
package srcscan

import (
	"errors"
	"fmt"
	"go/ast"
	"go/build"
	"go/constant"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
)

// The determinism analyzer and the suite's source as collected.
//
// It reads the suite package's own source (the Go files go build would compile in the suite
// directory) with go/parser and type-checks it with go/types against empty stand-ins for every
// import, so it needs no build of the dependencies and no network: an identifier resolves to an
// imported package (time.Now) or to the suite's own functions and variables, which is all the
// analysis needs. From each Case literal's Drive and Check (and each Baseline's check) it follows
// references to the suite's own functions, methods and function-valued variables, and reports
// reads of the clock, randomness, the network, the environment and the host filesystem, other
// processes and goroutines. Reset, Grade and Cleanup are exempt. It also warns about assertions
// (t.Require, t.Never) inside an if, switch or for in Check whose condition reads a local
// value (the record, or anything computed from it): Branch shows and validates them.

const saxImportPath = "github.com/standardax/sax"

// Pkg is the suite package's source, parsed and type-checked against stand-in imports.
type Pkg struct {
	dir   string
	fset  *token.FileSet
	files []*ast.File
	src   map[string][]byte // file name -> content
	pkg   *types.Package
	info  *types.Info

	decls   map[types.Object]ast.Node // package-level funcs and methods (*ast.FuncDecl), vars, consts and types (their spec)
	varInit map[types.Object]ast.Expr // a package-level var's initializer
	tVars   map[types.Object]bool     // parameters declared *sax.T, and locals assigned one
	// assertFns are locals bound to t.Require or t.Never (req := t.Require).
	assertFns map[types.Object]bool
	mutated   map[types.Object]bool // variables a function literal assigns or takes the address of
	// typeSels are selectors in a type's position (a field's, a parameter's, a conversion's
	// type): naming a type of net or database/sql reaches nothing.
	typeSels map[*ast.SelectorExpr]bool
	// Assigned are the package-level variables a function assigns, with where.
	assigned map[*types.Var]string
	calls    []ast.Node // the sax.NewSuite and sax.Cases calls
	cases    []*Case
	bases    []baseSrc

	depsOnce sync.Once // depsHash of dir, read once for every case
	deps     string
	depsErr  error

	platOnce    sync.Once // Constrained and FilesHash, read once
	constrained bool
	filesHash   string
}

// depsHash is depsHash(p.dir), computed once.
func (p *Pkg) DepsHash() (string, error) {
	p.depsOnce.Do(func() { p.deps, p.depsErr = depsHash(p.dir) })
	return p.deps, p.depsErr
}

// Case is a Case literal in the source.
type Case struct {
	id                  string // "" when the ID isn't a constant
	lit                 *ast.CompositeLit
	drive, check, grade ast.Expr
}

type baseSrc struct {
	name  string
	check ast.Expr
}

// stubImporter gives every import an empty, complete package: selectors on it stay unresolved,
// but the package itself (time, os, net/http) is known. sax's holds one type, Case (a struct
// without fields), so an expression of type sax.Case or *sax.Case can be told apart.
type stubImporter map[string]*types.Package

func (m stubImporter) Import(path string) (*types.Package, error) {
	if p, ok := m[path]; ok {
		return p, nil
	}
	p := types.NewPackage(path, guessPkgName(path))
	if path == saxImportPath {
		obj := types.NewTypeName(token.NoPos, p, "Case", nil)
		types.NewNamed(obj, types.NewStruct(nil, nil), nil)
		p.Scope().Insert(obj)
	}
	p.MarkComplete()
	m[path] = p
	return p, nil
}

// guessPkgName is an import path's usual package name: its last element without a major version
// (math/rand/v2 is rand, gopkg.in/yaml.v3 is yaml) or a go- prefix.
func guessPkgName(path string) string {
	parts := strings.Split(path, "/")
	name := parts[len(parts)-1]
	if len(parts) > 1 && len(name) > 1 && name[0] == 'v' && strings.Trim(name[1:], "0123456789") == "" {
		name = parts[len(parts)-2]
	}
	if i := strings.Index(name, ".v"); i > 0 {
		name = name[:i]
	}
	name = strings.TrimPrefix(name, "go-")
	return strings.NewReplacer("-", "_", ".", "_").Replace(name)
}

// ErrNoSource: the directory holds no Go files of the suite.
var ErrNoSource = errors.New("no Go source")

// Load reads and type-checks the Go package in dir.
func Load(dir string) (*Pkg, error) {
	bp, err := build.ImportDir(dir, 0)
	if err != nil {
		var noGo *build.NoGoError
		if errors.As(err, &noGo) {
			return nil, ErrNoSource
		}
		return nil, err
	}
	p := &Pkg{dir: dir, fset: token.NewFileSet(), src: map[string][]byte{},
		decls: map[types.Object]ast.Node{}, varInit: map[types.Object]ast.Expr{}, tVars: map[types.Object]bool{}, assertFns: map[types.Object]bool{},
		mutated: map[types.Object]bool{}, typeSels: map[*ast.SelectorExpr]bool{}, assigned: map[*types.Var]string{}}
	names := append(append([]string(nil), bp.GoFiles...), bp.CgoFiles...)
	sort.Strings(names)
	for _, name := range names {
		path := filepath.Join(dir, name)
		b, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		f, err := parser.ParseFile(p.fset, path, b, parser.SkipObjectResolution)
		if err != nil {
			return nil, err
		}
		p.src[path] = b
		p.files = append(p.files, f)
	}
	if len(p.files) == 0 {
		return nil, ErrNoSource
	}
	p.info = &types.Info{
		Uses:       map[*ast.Ident]types.Object{},
		Defs:       map[*ast.Ident]types.Object{},
		Types:      map[ast.Expr]types.TypeAndValue{},
		Implicits:  map[ast.Node]types.Object{},              // a type switch's variable in each clause (configVars)
		Selections: map[*ast.SelectorExpr]*types.Selection{}, // a method's own package (ownMethod)
	}
	conf := types.Config{Importer: stubImporter{}, Error: func(error) {}, FakeImportC: true}
	p.pkg, _ = conf.Check("suite", p.fset, p.files, p.info) // errors are expected: the imports are stand-ins
	p.index()
	p.indexTypesAndAssignments()
	return p, nil
}

// indexTypesAndAssignments records the selectors in type positions and the package-level
// variables functions assign.
func (p *Pkg) indexTypesAndAssignments() {
	markType := func(e ast.Expr) {
		ast.Inspect(e, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.SelectorExpr:
				p.typeSels[x] = true
			case *ast.FuncLit, *ast.CompositeLit, *ast.CallExpr:
				return false
			}
			return true
		})
	}
	for _, f := range p.files {
		ast.Inspect(f, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.Field:
				markType(x.Type)
			case *ast.ValueSpec:
				if x.Type != nil {
					markType(x.Type)
				}
			case *ast.TypeSpec:
				markType(x.Type)
			case *ast.CompositeLit:
				if x.Type != nil {
					markType(x.Type)
				}
			case *ast.TypeAssertExpr:
				if x.Type != nil {
					markType(x.Type)
				}
			case *ast.CallExpr:
				// A conversion: sql.NullString(x), the callee a type.
				if tv, ok := p.info.Types[x.Fun]; ok && tv.IsType() {
					markType(x.Fun)
				}
			}
			return true
		})
		for _, d := range f.Decls {
			var body ast.Node = d
			name := "a function literal"
			if fd, ok := d.(*ast.FuncDecl); ok {
				if fd.Body == nil {
					continue
				}
				body, name = fd.Body, fd.Name.Name
			}
			// A package var's own initializer isn't an assignment; function literals in one
			// (a case's Drive) are.
			ast.Inspect(body, func(n ast.Node) bool {
				var lhs []ast.Expr
				switch x := n.(type) {
				case *ast.AssignStmt:
					if x.Tok != token.DEFINE {
						lhs = x.Lhs
					}
				case *ast.IncDecStmt:
					lhs = []ast.Expr{x.X}
				}
				for _, l := range lhs {
					for {
						switch y := l.(type) {
						case *ast.SelectorExpr:
							l = y.X
							continue
						case *ast.IndexExpr:
							l = y.X
							continue
						case *ast.ParenExpr:
							l = y.X
							continue
						case *ast.StarExpr:
							l = y.X
							continue
						}
						break
					}
					if id, ok := l.(*ast.Ident); ok {
						if v, ok := p.info.Uses[id].(*types.Var); ok && v.Parent() == p.pkg.Scope() {
							if _, seen := p.assigned[v]; !seen {
								p.assigned[v] = name
							}
						}
					}
				}
				return true
			})
		}
	}
}

// inits are the package's init functions' bodies.
func (p *Pkg) inits() []ast.Node {
	var out []ast.Node
	for _, f := range p.files {
		for _, d := range f.Decls {
			if fd, ok := d.(*ast.FuncDecl); ok && fd.Recv == nil && fd.Name.Name == "init" && fd.Body != nil {
				out = append(out, fd.Body)
			}
		}
	}
	return out
}

// index records the package-level declarations, the *sax.T parameters, the Case literals and the
// baselines.
func (p *Pkg) index() {
	for _, f := range p.files {
		for _, d := range f.Decls {
			switch d := d.(type) {
			case *ast.FuncDecl:
				if obj := p.info.Defs[d.Name]; obj != nil {
					p.decls[obj] = d
				}
			case *ast.GenDecl:
				// A constant of a group that counts with iota (or repeats an implicit value) takes
				// its value from its place in the group: the group is its declaration.
				group := d.Tok == token.CONST && len(d.Specs) > 1 && implicitConsts(d)
				for _, sp := range d.Specs {
					switch sp := sp.(type) {
					case *ast.ValueSpec:
						for i, n := range sp.Names {
							obj := p.info.Defs[n]
							if obj == nil {
								continue
							}
							p.decls[obj] = sp
							if group {
								p.decls[obj] = d
							}
							if len(sp.Values) == len(sp.Names) {
								p.varInit[obj] = sp.Values[i]
							}
						}
					case *ast.TypeSpec:
						if obj := p.info.Defs[sp.Name]; obj != nil {
							p.decls[obj] = sp
						}
					}
				}
			}
		}
		ast.Inspect(f, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.FuncType:
				if n.Params != nil {
					for _, fld := range n.Params.List {
						if st, ok := fld.Type.(*ast.StarExpr); ok && p.isSax(st.X, "T") {
							for _, name := range fld.Names {
								if obj := p.info.Defs[name]; obj != nil {
									p.tVars[obj] = true
								}
							}
						}
					}
				}
			case *ast.CompositeLit:
				if p.isSax(n.Type, "Case") {
					p.addCase(n)
				}
				// Cases with their type elided: []sax.Case{{…}}, []*sax.Case{{…}} and
				// map[K]sax.Case{k: {…}} (or *sax.Case).
				var elt ast.Expr
				switch t := n.Type.(type) {
				case *ast.ArrayType:
					elt = t.Elt
				case *ast.MapType:
					elt = t.Value
				}
				if st, ok := elt.(*ast.StarExpr); ok {
					elt = st.X
				}
				if elt != nil && p.isSax(elt, "Case") {
					for _, e := range n.Elts {
						if kv, ok := e.(*ast.KeyValueExpr); ok {
							e = kv.Value
						}
						if cl, ok := e.(*ast.CompositeLit); ok && cl.Type == nil {
							p.addCase(cl)
						}
					}
				}
			case *ast.CallExpr:
				if p.isSax(n.Fun, "Baseline") && len(n.Args) == 2 {
					name, _ := p.stringConst(n.Args[0])
					p.bases = append(p.bases, baseSrc{name: name, check: n.Args[1]})
				}
				if p.isSax(n.Fun, "NewSuite") || p.isSax(n.Fun, "Cases") {
					p.calls = append(p.calls, n)
				}
			case *ast.AssignStmt:
				p.tAliases(n)
				// c.Drive = ..., c.Check = ..., c.Grade = ... on a sax.Case built in code.
				if len(n.Lhs) == len(n.Rhs) {
					for i, l := range n.Lhs {
						sel, ok := l.(*ast.SelectorExpr)
						if !ok || !p.isCaseValue(sel.X) {
							continue
						}
						c := &Case{}
						switch sel.Sel.Name {
						case "Drive":
							c.drive = n.Rhs[i]
						case "Check":
							c.check = n.Rhs[i]
						case "Grade":
							c.grade = n.Rhs[i]
						default:
							continue
						}
						p.cases = append(p.cases, c)
					}
				}
			case *ast.FuncLit:
				p.noteMutations(n)
			}
			return true
		})
	}
}

// isCaseValue reports whether e is of type sax.Case or *sax.Case.
func (p *Pkg) isCaseValue(e ast.Expr) bool {
	tv, ok := p.info.Types[e]
	if !ok || tv.Type == nil {
		return false
	}
	t := tv.Type
	if ptr, ok := t.(*types.Pointer); ok {
		t = ptr.Elem()
	}
	n, ok := t.(*types.Named)
	return ok && n.Obj().Name() == "Case" && n.Obj().Pkg() != nil && n.Obj().Pkg().Path() == saxImportPath
}

// noteMutations records the variables a function literal assigns (x = ..., x.f = ..., x[i] = ...,
// x++, for x = range) or takes the address of: a closure may change them while the run goes on.
func (p *Pkg) noteMutations(fl *ast.FuncLit) {
	note := func(e ast.Expr) {
		for {
			switch x := e.(type) {
			case *ast.SelectorExpr:
				e = x.X
				continue
			case *ast.IndexExpr:
				e = x.X
				continue
			case *ast.StarExpr:
				e = x.X
				continue
			case *ast.ParenExpr:
				e = x.X
				continue
			case *ast.Ident:
				if obj := p.info.Uses[x]; obj != nil {
					p.mutated[obj] = true
				}
			}
			return
		}
	}
	ast.Inspect(fl.Body, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.AssignStmt:
			if n.Tok != token.DEFINE {
				for _, l := range n.Lhs {
					note(l)
				}
			}
		case *ast.IncDecStmt:
			note(n.X)
		case *ast.RangeStmt:
			if n.Tok == token.ASSIGN {
				note(n.Key)
				note(n.Value)
			}
		case *ast.UnaryExpr:
			if n.Op == token.AND {
				note(n.X)
			}
		case *ast.CallExpr:
			// x.Mutate() with a pointer receiver takes x's address implicitly.
			if sel, ok := n.Fun.(*ast.SelectorExpr); ok {
				if s := p.info.Selections[sel]; s != nil && s.Kind() == types.MethodVal {
					if sig, ok := s.Obj().Type().(*types.Signature); ok && sig.Recv() != nil {
						if _, ptr := sig.Recv().Type().(*types.Pointer); ptr {
							note(sel.X)
						}
					}
				}
			}
		}
		return true
	})
}

func (p *Pkg) addCase(lit *ast.CompositeLit) {
	c := &Case{lit: lit}
	for _, e := range lit.Elts {
		kv, ok := e.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		k, ok := kv.Key.(*ast.Ident)
		if !ok {
			continue
		}
		switch k.Name {
		case "ID":
			c.id, _ = p.stringConst(kv.Value)
		case "Drive":
			c.drive = kv.Value
		case "Check":
			c.check = kv.Value
		case "Grade":
			c.grade = kv.Value
		}
	}
	p.cases = append(p.cases, c)
}

func (p *Pkg) stringConst(e ast.Expr) (string, bool) {
	if tv, ok := p.info.Types[e]; ok && tv.Value != nil && tv.Value.Kind() == constant.String {
		return constant.StringVal(tv.Value), true
	}
	return "", false
}

// isSax reports whether e is sax.<name> (the sax package under any import name).
func (p *Pkg) isSax(e ast.Expr, name string) bool {
	sel, ok := e.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != name {
		return false
	}
	return p.importOf(sel.X) == saxImportPath
}

// implicitConsts reports whether a const group has a spec without values or one using iota.
func implicitConsts(d *ast.GenDecl) bool {
	for _, sp := range d.Specs {
		vs, ok := sp.(*ast.ValueSpec)
		if !ok {
			continue
		}
		if len(vs.Values) == 0 {
			return true
		}
		for _, v := range vs.Values {
			iota := false
			ast.Inspect(v, func(n ast.Node) bool {
				if id, ok := n.(*ast.Ident); ok && id.Name == "iota" {
					iota = true
				}
				return !iota
			})
			if iota {
				return true
			}
		}
	}
	return false
}

// ownMethod reports whether sel names a method the suite's package declares.
func (p *Pkg) ownMethod(sel *ast.SelectorExpr) bool {
	s := p.info.Selections[sel]
	return s != nil && s.Obj().Pkg() == p.pkg
}

// importOf is the import path an identifier names, or "".
func (p *Pkg) importOf(e ast.Expr) string {
	id, ok := e.(*ast.Ident)
	if !ok {
		return ""
	}
	if pn, ok := p.info.Uses[id].(*types.PkgName); ok {
		return pn.Imported().Path()
	}
	return ""
}

func (p *Pkg) pos(at token.Pos) string {
	ps := p.fset.Position(at)
	name := ps.Filename
	if rel, err := filepath.Rel(p.dir, name); err == nil && !strings.HasPrefix(rel, "..") {
		name = rel
	}
	return fmt.Sprintf("%s:%d", name, ps.Line)
}

// reached is a node the walk reached and the chain of suite functions it was reached through.
type reached struct {
	node  ast.Node
	chain []string
}

// walk visits root and every package-level declaration it reaches through identifiers, once
// each: follow decides which objects to follow (and returns the node to walk for one).
func (p *Pkg) walk(root ast.Node, follow func(obj types.Object) ast.Node, visit func(n ast.Node, chain []string)) []reached {
	seen := map[ast.Node]bool{root: true}
	queue := []reached{{node: root}}
	var all []reached
	for len(queue) > 0 {
		it := queue[0]
		queue = queue[1:]
		all = append(all, it)
		ast.Inspect(it.node, func(n ast.Node) bool {
			if n == nil {
				return true
			}
			if visit != nil {
				visit(n, it.chain)
			}
			if id, ok := n.(*ast.Ident); ok {
				if obj := p.info.Uses[id]; obj != nil && obj.Pkg() == p.pkg {
					if next := follow(obj); next != nil && !seen[next] {
						seen[next] = true
						queue = append(queue, reached{node: next, chain: append(append([]string(nil), it.chain...), obj.Name())})
					}
				}
			}
			return true
		})
	}
	return all
}

// followCode follows the suite's functions and methods, and package-level variables through their
// initializers, whatever they are: the code Drive and Check run.
func (p *Pkg) followCode(obj types.Object) ast.Node {
	switch obj.(type) {
	case *types.Func:
		if d, ok := p.decls[obj].(*ast.FuncDecl); ok && d.Body != nil {
			return d.Body
		}
	case *types.Var:
		if init, ok := p.varInit[obj]; ok {
			// Any initializer: a function value (var clock = time.Now), or a value computed from
			// the host (var start = time.Now(), a composite holding one) that Drive or Check reads.
			return init
		}
	}
	return nil
}

// tAliases records n's locals that are a *sax.T (u := t) or bound to t.Require or t.Never
// (req := t.Require), so an assertion through them counts as one.
func (p *Pkg) tAliases(n *ast.AssignStmt) {
	for i, rhs := range n.Rhs {
		if i >= len(n.Lhs) {
			break
		}
		lhs, ok := n.Lhs[i].(*ast.Ident)
		if !ok {
			continue
		}
		obj := p.info.Defs[lhs]
		if obj == nil {
			obj = p.info.Uses[lhs]
		}
		if obj == nil {
			continue
		}
		if id, ok := rhs.(*ast.Ident); ok && p.tVars[p.info.Uses[id]] {
			p.tVars[obj] = true
		}
		if sel, ok := rhs.(*ast.SelectorExpr); ok && (sel.Sel.Name == "Require" || sel.Sel.Name == "Never") {
			if id, ok := sel.X.(*ast.Ident); ok && p.tVars[p.info.Uses[id]] {
				p.assertFns[obj] = true
			}
		}
	}
}

// followAll follows every package-level declaration: what a case's source depends on.
func (p *Pkg) followAll(obj types.Object) ast.Node {
	if obj.Parent() != p.pkg.Scope() && !isMethod(obj) {
		return nil
	}
	return p.decls[obj]
}

func isMethod(obj types.Object) bool {
	f, ok := obj.(*types.Func)
	return ok && f.Type().(*types.Signature).Recv() != nil
}

// DriveBranches lists where a case's Drive (and the suite code it calls) branches: an if,
// switch, for or select means it can take turns other than the ones a run shows.
func (p *Pkg) DriveBranches(c *Case) []string {
	if c == nil || c.drive == nil {
		return nil
	}
	var out []string
	p.walk(p.rootNode(c.drive), p.followCode, func(n ast.Node, _ []string) {
		switch n.(type) {
		case *ast.IfStmt, *ast.SwitchStmt, *ast.TypeSwitchStmt, *ast.ForStmt, *ast.RangeStmt, *ast.SelectStmt:
			out = append(out, p.pos(n.Pos()))
		}
	})
	return uniq(out)
}

// HoldsJudge reports whether a case's Drive or Check (and the suite code they reach) calls Holds
// with a sax.Judge call in its argument: a branch on the judge, which without the judge's key
// reads false. nil reports false.
func (p *Pkg) HoldsJudge(c *Case) bool {
	if c == nil {
		return false
	}
	found := false
	for _, root := range []ast.Expr{c.drive, c.check} {
		if root == nil {
			continue
		}
		p.walk(p.rootNode(root), p.followCode, func(n ast.Node, _ []string) {
			call, ok := n.(*ast.CallExpr)
			if found || !ok {
				return
			}
			if sel, ok := call.Fun.(*ast.SelectorExpr); !ok || sel.Sel.Name != "Holds" {
				return
			}
			for _, a := range call.Args {
				ast.Inspect(a, func(x ast.Node) bool {
					if j, ok := x.(*ast.CallExpr); ok && p.isSax(j.Fun, "Judge") {
						found = true
					}
					return !found
				})
			}
		})
	}
	return found
}

// LiteralIDs are the IDs of the source's case literals, and whether every case it found has a
// constant ID (a case whose ID is computed, or built in code, makes it false).
func (p *Pkg) LiteralIDs() (ids map[string]bool, allConstant bool) {
	ids, allConstant = map[string]bool{}, len(p.cases) > 0
	for _, c := range p.cases {
		if c.id == "" || c.lit == nil {
			allConstant = false
			continue
		}
		ids[c.id] = true
	}
	return ids, allConstant
}

// CaseByID is the Case literal with this ID, or nil.
func (p *Pkg) CaseByID(id string) *Case {
	var found *Case
	for _, c := range p.cases {
		if c.id == id && c.lit != nil {
			if found != nil {
				return nil // two literals with one ID (a loop over a template): ambiguous
			}
			found = c
		}
	}
	return found
}

// Determinism runs the analyzer over the suite's source in suiteDir. saxtest.Validate runs
// it too; the lock's checks, which call Docker, run only under the validate command.
func Determinism(suiteDir string) (findings, warnings []string, src *Pkg) {
	src, err := Load(suiteDir)
	switch {
	case err == ErrNoSource:
		warnings = append(warnings, "determinism: no Go source in "+suiteDir+", so the analyzer didn't run (give -suite-dir the suite's package directory)")
		src = nil
	case err != nil:
		warnings = append(warnings, "determinism: can't read the suite's source: "+err.Error())
		src = nil
	case len(src.cases) == 0:
		warnings = append(warnings, "determinism: no sax.Case literal in "+suiteDir+"'s source, so the analyzer checked nothing (give -suite-dir the suite's package directory)")
	default:
		a := src.Analyze()
		for _, f := range a.Findings {
			findings = append(findings, "determinism: "+f)
		}
		for _, w := range a.Warnings {
			warnings = append(warnings, "determinism: "+w)
		}
	}
	return findings, warnings, src
}
