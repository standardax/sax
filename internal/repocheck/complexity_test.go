package repocheck

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"
)

// TestMainDispatches: Main only picks a command, each its own func(ctx, ..., args) int, so a
// command's code can be read, tested and grown alone.
func TestMainDispatches(t *testing.T) {
	chdirRoot(t)
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, filepath.Join("internal", "cli", "main.go"), nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range f.Decls {
		if fd, ok := d.(*ast.FuncDecl); ok && fd.Name.Name == "Main" && fd.Recv == nil {
			if n := fset.Position(fd.End()).Line - fset.Position(fd.Pos()).Line; n > 50 {
				t.Errorf("Main is %d lines: give a command its own function", n)
			}
			return
		}
	}
	t.Fatal("no Main in internal/cli/main.go")
}

// maxFuncLines is how long a function may be before it needs a place in longFuncs.
const maxFuncLines = 150

// pkgFuncLines are tighter limits than maxFuncLines for a package's functions: the runner's, once
// startSandbox was split into its steps.
var pkgFuncLines = map[string]int{"internal/runner": 120}

// longFuncs are the functions over maxFuncLines, each with the most lines it may have and why it
// is long: one may shrink (then lower its number, or drop it under maxFuncLines), never grow
// unnoticed, and a new one is listed with its reason in the same change.
var longFuncs = map[string]struct {
	lines  int
	reason string
}{
	"internal/sandbox/sandboxtest/sandboxtest.go:Run":  {435, "the conformance suite: one subtest per guarantee, in order on one sandbox (later checks added)"},
	"internal/measure/pick_run.go:RunPicks":            {295, "the pick study's loop over cases, harnesses and rounds; 282: runs never started after Ctrl-C aren't saved, failed and refused calls are counted, no folder under -estimate-only; 295: each run holds its classifier's most under a cap"},
	"internal/sandbox/sandbox.go:Start":                {250, "the Docker sandbox's start, each step ordered against the agent seeing anything"},
	"internal/measure/fix.go:Fix":                      {231, "sax fix's loop over arms and rounds; 231: refuses another command's selection.json, says an early stop's direction"},
	"cmd/sax-check/config.go:Config.Validate":          {210, "one finding per field of vendor.json, in the file's order"},
	"internal/runner/blindprobe.go:BlindProbe":         {142, "a test's probe of the agent's view: one check after another"},
	"backends/modal/instance.go:Backend.Start":         {185, "Modal's start: deferred with the Modal package split"},
	"cmd/sax-check/main.go:run":                        {181, "sax-check's steps, in order; 181: peers' evidence written to peers.json"},
	"cmd/sax-check/main.go:agentRuns":                  {163, "sax-check's agent runs per harness"},
	"internal/harness/codex/rollout.go:webCall.events": {162, "one case per kind of Codex web call"},
	"manifest.go:buildCaseManifest":                    {154, "one manifest section per part of the world"},
}

func TestFunctionLengths(t *testing.T) {
	chdirRoot(t)
	seen := map[string]bool{}
	err := filepath.WalkDir(".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path != "." && (strings.HasPrefix(d.Name(), ".") || d.Name() == "testdata") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return err
		}
		for _, decl := range f.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			key := funcKey(path, fd)
			n := fset.Position(fd.End()).Line - fset.Position(fd.Pos()).Line + 1
			limit := maxFuncLines
			if l, ok := pkgFuncLines[filepath.ToSlash(filepath.Dir(path))]; ok {
				limit = l
			}
			lf, listed := longFuncs[key]
			switch {
			case listed:
				seen[key] = true
				if n > lf.lines {
					t.Errorf("%s grew to %d lines, past its %d: split it, or raise its number with a reason", key, n, lf.lines)
				} else if n <= limit {
					t.Errorf("%s is %d lines, under %d: drop it from longFuncs", key, n, limit)
				}
			case n > limit:
				t.Errorf("%s is %d lines, past %d: split it, or list it in longFuncs with a reason", key, n, limit)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for k := range longFuncs {
		if !seen[k] {
			t.Errorf("longFuncs lists %s, which no longer exists", k)
		}
	}
}

// funcKey names a function for longFuncs: its file and name, a method's prefixed by its receiver's type
// (a generic type's without its type parameters: Set.Len for func (s Set[E]) Len()).
func funcKey(path string, fd *ast.FuncDecl) string {
	name := fd.Name.Name
	if fd.Recv != nil && len(fd.Recv.List) > 0 {
		if t := recvName(fd.Recv.List[0].Type); t != "" {
			name = t + "." + name
		}
	}
	return filepath.ToSlash(path) + ":" + name
}

// recvName is a receiver's type name, through a pointer and type parameters.
func recvName(e ast.Expr) string {
	for {
		switch x := e.(type) {
		case *ast.StarExpr:
			e = x.X
		case *ast.IndexExpr:
			e = x.X
		case *ast.IndexListExpr:
			e = x.X
		case *ast.ParenExpr:
			e = x.X
		case *ast.Ident:
			return x.Name
		default:
			return ""
		}
	}
}

// TestFuncKeyGenericReceivers: a method on a generic type is named by its type, as any method is.
func TestFuncKeyGenericReceivers(t *testing.T) {
	src := `package p
func F() {}
func (T) A() {}
func (t *T) B() {}
func (s Set[E]) C() {}
func (m *Map[K, V]) D() {}
`
	f, err := parser.ParseFile(token.NewFileSet(), "p.go", src, 0)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, d := range f.Decls {
		got = append(got, funcKey("x/p.go", d.(*ast.FuncDecl)))
	}
	want := []string{"x/p.go:F", "x/p.go:T.A", "x/p.go:T.B", "x/p.go:Set.C", "x/p.go:Map.D"}
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Errorf("keys %v, want %v", got, want)
	}
}
