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
// is long, in a line: one may shrink without a change here, never grow unnoticed, and a new one is
// listed with its reason in the same change.
var longFuncs = map[string]struct {
	lines  int
	reason string
}{
	"internal/cli/judgerun.go:JudgeRun":                {151, "sax judge end to end: fetch, keys, the judges (evidence, readiness, reused), judging, notes, the verdict written and stored back"},
	"internal/cli/run.go:runCase":                      {151, "one run end to end: locks, the judges and their spend checks, the runner's spec and hooks, the preflight"},
	"internal/sandbox/sandboxtest/sandboxtest.go:Run":  {435, "the conformance suite: one subtest per guarantee, in order on one sandbox"},
	"internal/measure/pick_run.go:RunPicks":            {297, "the pick study's loop over cases, harnesses and rounds, and its plan and estimate recorded in pick.json"},
	"internal/sandbox/sandbox.go:Start":                {250, "the Docker sandbox's start, each step ordered against the agent seeing anything"},
	"internal/measure/fix.go:Fix":                      {240, "sax fix's loop over arms and rounds, its Before hook, and the candidate pages' reach"},
	"cmd/internal/saxcmd/main.go:agentRuns":            {175, "sax-check's steps: the gate, the estimate, a plan's hold, each step capped at what's left, what stops the rest, and report.json's steps not run"},
	"internal/cli/main.go:runMain":                     {168, "run's three paths (repeats, a selection, one case), each estimated, held in a plan and settled"},
	"checkconfig/config.go:Config.validate":            {212, "one finding per field of vendor.json, in the file's order (refusals and ready each one call)"},
	"internal/runner/blindprobe.go:BlindProbe":         {147, "a test's probe of the agent's view: one check after another (the harness key's in checkHarnessKey)"},
	"backends/modal/instance.go:Backend.Start":         {185, "Modal's start: deferred with the Modal package split"},
	"internal/harness/codex/rollout.go:webCall.events": {162, "one case per kind of Codex web call"},
	"saxconfig/checks.go:loader.assertionKind":         {230, "one case per assertion kind of the config's JSON, each the sax call it builds"},
	"saxconfig/selectors.go:loader.filter":             {260, "one case per selector filter of the config's JSON, each the sax filter it builds"},
	"saxconfig/checks.go:loader.statementOf":           {155, "one case per statement kind of the config's JSON, each the sax statement it builds"},
	"saxconfig/values.go:loader.matcherOf":             {205, "one case per matcher of the config's JSON, each the sax matcher it builds"},
	"saxconfig/values.go:loader.valueOf":               {175, "one case per value of the config's JSON, each the sax value it reads"},
	"saxconfig/steps.go:stepRunner.request":            {180, "a step's request read and refused key by key: method, URL, headers, body, expect, retry, poll"},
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
