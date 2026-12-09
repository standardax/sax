package runner

import (
	"context"
	harnessapi "github.com/standardax/sax/internal/harness"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/harness/codex"
	"github.com/standardax/sax/internal/sandbox"
)

// TestHarnessNamesOnlyInTable: what sets one harness apart is a field of its Def (its driver's
// register.go), read by name, so adding a harness is a driver package. No code outside
// internal/harness names a harness in a string literal: not to compare a run's harness with it,
// nor as a map key, in slices.Contains or strings.HasPrefix.
func TestHarnessNamesOnlyInTable(t *testing.T) {
	names := map[string]bool{}
	for _, d := range harnessapi.All() {
		names[d.Name] = d.Agent // "reference" is also a manifest's VerifiedBy
	}
	root := filepath.Join("..", "..")
	allowed := func(rel string) bool {
		return strings.HasPrefix(rel, "internal/harness/") || strings.HasPrefix(rel, "testdata/") ||
			strings.Contains(rel, "/testdata/")
	}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			if rel == "backends" || rel == "examples" || strings.HasSuffix(rel, "testdata") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") || allowed(rel) {
			return nil
		}
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return err
		}
		isName := func(e ast.Expr) bool {
			l, ok := e.(*ast.BasicLit)
			if !ok || l.Kind != token.STRING {
				return false
			}
			s, _ := strconv.Unquote(l.Value)
			return names[s]
		}
		ast.Inspect(f, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.BasicLit:
				// A name as a literal anywhere (a comparison, a case, a map key, slices.Contains,
				// HasPrefix) sets the harness apart outside the table.
				if isName(n) {
					t.Errorf("%s: names a harness: give the harness a field in the table (HarnessCaps)", fset.Position(n.Pos()))
				}
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestHarnessTraits(t *testing.T) {
	cc, cx, op := harnessapi.Of("claude-code"), harnessapi.Of("codex"), harnessapi.Of("opencode")
	if !cc.KeepsCwd || cx.KeepsCwd {
		t.Errorf("KeepsCwd: claude-code %v, codex %v", cc.KeepsCwd, cx.KeepsCwd)
	}
	if !cx.FetchStatusUnknown || cc.FetchStatusUnknown {
		t.Errorf("FetchStatusUnknown: codex %v, claude-code %v", cx.FetchStatusUnknown, cc.FetchStatusUnknown)
	}
	if cc.Title != "Claude Code" || op.Title != "OpenCode" || harnessapi.Of("agy").Title != "agy" || harnessapi.Of("nope").Title != "nope" {
		t.Errorf("titles: %q %q %q", cc.Title, op.Title, harnessapi.Of("agy").Title)
	}
	if !cx.ChoosesModel || cc.ChoosesModel {
		t.Errorf("ChoosesModel: codex %v, claude-code %v", cx.ChoosesModel, cc.ChoosesModel)
	}
	if cc.ModelProvider != "anthropic" || cx.ModelProvider != "openai" || harnessapi.Of("agy").ModelProvider != "gemini" ||
		op.ModelProvider != "" || harnessapi.Of("chat").ModelProvider != "" {
		t.Errorf("ModelProvider: %q %q %q", cc.ModelProvider, cx.ModelProvider, op.ModelProvider)
	}
	for _, h := range []string{"claude-code", "opencode", "pi"} {
		if !harnessapi.Of(h).ClaudeSkills {
			t.Errorf("%s loads ~/.claude/skills", h)
		}
	}
	if harnessapi.Of("codex").ClaudeSkills || harnessapi.Of("agy").ClaudeSkills {
		t.Error("codex and agy don't load ~/.claude/skills")
	}
	if !slices.Contains(cx.StateVars, "CODEX_HOME") || !slices.Contains(op.StateVars, "XDG_CONFIG_HOME") {
		t.Errorf("StateVars: codex %v, opencode %v", cx.StateVars, op.StateVars)
	}
}

// TestEnvOwnedHarnessState: World.Env can't move a harness's configuration out of the run's
// home (CODEX_HOME, XDG_CONFIG_HOME), where the runner writes its MCP servers.
func TestEnvOwnedHarnessState(t *testing.T) {
	for _, v := range []string{"CODEX_HOME", "CLAUDE_CONFIG_DIR", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "OPENCODE_CONFIG", "PI_CODING_AGENT_DIR"} {
		if envOwned(v, nil) == "" {
			t.Errorf("%s isn't owned", v)
		}
	}
	if envOwned("MY_VAR", nil) != "" {
		t.Error("MY_VAR is owned")
	}
}

// TestHarnessFetchByUA: a request carries the harness's fetch user agent in a run of that harness
// only (alone it labels nothing: TestClaudeUserFetchIsTheHarnesss).
func TestHarnessFetchByUA(t *testing.T) {
	q := map[string][]string{"User-Agent": {"Claude-User (claude-code/2)"}}
	if !lookupHarness("claude-code").fetchUA(q) {
		t.Error("claude-code's WebFetch isn't the harness's")
	}
	if lookupHarness("codex").fetchUA(q) {
		t.Error("a Claude-User request in a codex run is the harness's")
	}
}

// emptyExecer runs every command with no output: a harness that never finished its turn.
type emptyExecer struct{}

func (emptyExecer) Exec(context.Context, []string, sandbox.ExecOptions) (sandbox.ExecResult, error) {
	return sandbox.ExecResult{ExitCode: 1}, nil
}

// A Codex turn that reported no usage has no "0 input" tokens note.
func TestCodexNoUsageNoNote(t *testing.T) {
	cs := play(codex.New(emptyExecer{}, "gpt-x"))
	res, _ := cs.Turn(context.Background(), "start", "hi")
	for _, n := range res.Notes {
		if strings.HasPrefix(n, "codex turn start:") {
			t.Errorf("a note of tokens for a turn that reported none: %q", n)
		}
	}
}
