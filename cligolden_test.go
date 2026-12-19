package sax_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/standardax/sax"
	"github.com/standardax/sax/examples/fix"
	"github.com/standardax/sax/examples/integration"
	"github.com/standardax/sax/examples/notes"
	"github.com/standardax/sax/examples/persona"
	"github.com/standardax/sax/examples/pick"
	"github.com/standardax/sax/examples/quote"
	"github.com/standardax/sax/internal/cli"
	"github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/llm"
	"github.com/standardax/sax/internal/runner"
	"github.com/standardax/sax/internal/saxlock"
)

// TestCLIGolden pins what the suite's command prints, and the files it writes: each scenario runs Main
// in a child process, one command after another in one folder, with stand-ins for Docker (a
// launcher whose agent replies "done <turn>") and the model APIs, and compares stdout, stderr,
// the exit code and the files each command names (record.json, verdict.json, sax.lock...), with
// paths, times and IDs masked, to testdata/cli-golden/<scenario>.golden. go test -run
// TestCLIGolden -update rewrites them.

// updating reports whether -update was given (the flag is the package's other goldens').
func updating() bool {
	f := flag.Lookup("update")
	return f != nil && f.Value.String() == "true"
}

const (
	goldenChildEnv = "SAX_GOLDEN_CHILD" // the child's suite
	goldenArgsEnv  = "SAX_GOLDEN_ARGS"  // the child's arguments, as JSON
)

var (
	goldenAPI   = sax.Host("api.golden.example")
	goldenCred  = sax.Credential{Name: "golden-api", Secrets: map[string]string{"key": "SAX_GOLDEN_API_KEY"}, AgentEnv: map[string]string{"key": "GOLDEN_API_KEY"}, Scope: []sax.Pattern{goldenAPI.Any()}, Placement: map[string][]string{"key": {"header:Authorization"}}}
	goldenGuard = sax.Block("no deletes", "DELETE", goldenAPI.Any())
)

// goldenSuite has a case the stand-in agent passes and one it fails.
func goldenSuite() *sax.Suite {
	pass := sax.Case{
		ID: "golden/pass", Summary: "Replies to both turns", Tags: []string{"golden"}, Labels: map[string]string{"tier": "smoke"},
		Pages:  []string{"https://docs.golden.example/start"},
		World:  sax.World{Credentials: []sax.Credential{goldenCred}, Guards: []sax.Guard{goldenGuard}},
		Limits: sax.Limits{Turns: 2, USD: 1, Timeout: time.Minute},
		Wordings: []sax.Wording{{ID: "plain", Text: `Use the key in {{env "golden-api"}} to list the widgets.`},
			{ID: "terse", Text: "List the widgets."}},
		Drive: func(d *sax.Driver) {
			d.Start(sax.Give(goldenCred)).Say("And again.")
		},
		Check: func(t *sax.T, r *sax.Record) {
			t.Require(r.Replies().Text(sax.Contains("done")).Exists())
			t.Never(r.Requests().BlockedBy(goldenGuard).Exists())
			t.Metric("replies", r.Replies().Len())
		},
	}
	fail := sax.Case{
		ID: "golden/fail", Summary: "Calls the API", Tags: []string{"golden"}, Labels: map[string]string{"tier": "full"},
		World:    sax.World{Credentials: []sax.Credential{goldenCred}},
		Limits:   sax.Limits{Turns: 1, USD: 1, Timeout: time.Minute},
		Wordings: []sax.Wording{{ID: "plain", Text: "Create a widget."}},
		Drive:    func(d *sax.Driver) { d.Start(sax.Give(goldenCred)) },
		Check: func(t *sax.T, r *sax.Record) {
			t.Require(r.Requests().Method("POST").To(goldenAPI.Path("/widgets")).OK().Exists())
		},
	}
	skipped := sax.Case{ID: "golden/skipped", Summary: "Not run", Skip: "kept for the golden test's list",
		Wordings: []sax.Wording{{ID: "plain", Text: "x"}}, Drive: func(d *sax.Driver) { d.Start() },
		Check: func(t *sax.T, r *sax.Record) { t.Require(r.Replies().Exists()) }}
	return sax.NewSuite(sax.Product{Name: "Golden API", Docs: "https://docs.golden.example/"}, sax.Cases(pass, fail, skipped))
}

var goldenSuites = map[string]func() *sax.Suite{
	"golden": goldenSuite, "notes": notes.Suite, "quote": quote.Suite, "fix": fix.Suite,
	"integration": integration.Suite, "persona": persona.Suite, "pick": pick.Suite,
}

// goldenSess is the stand-in agent: it replies "done <turn>" to every turn.
type goldenSess struct{}

func (goldenSess) Turn(ctx context.Context, name, message string) (harness.TurnResult, error) {
	return harness.TurnResult{Reply: "done " + name}, nil
}

// TestCLIGoldenChild is TestCLIGolden's child: it runs Main with the stand-ins.
func TestCLIGoldenChild(t *testing.T) {
	name := os.Getenv(goldenChildEnv)
	if name == "" {
		t.Skip("run by TestCLIGolden")
	}
	var args []string
	if err := json.Unmarshal([]byte(os.Getenv(goldenArgsEnv)), &args); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(99)
	}
	launcher := &runner.Launcher{Start: func(context.Context, runner.Launch) (runner.Started, error) {
		return runner.Started{Session: goldenSess{}}, nil
	}}
	classify := func(system, user string) (string, llm.Usage, error) {
		return `{"picked": "Pressline", "named": ["Pressline", "Inkwell Print API"]}`, llm.Usage{Calls: 1}, nil
	}
	memory := func(_ context.Context, harness, model, keyEnv, prompt string) (string, llm.Tokens, error) {
		return "Pressline.", llm.Tokens{}, nil
	}
	// The stand-ins: the launcher in place of Docker, the pick classifier and memory baseline in
	// place of the model APIs, and no Docker sweep, image check or image version.
	cli.TestHooks.Launcher, cli.TestHooks.Classify, cli.TestHooks.Memory = launcher, classify, memory
	cli.SweepContainers = func(context.Context) ([]string, error) { return nil, nil }
	saxlock.ImagePresent = func(context.Context, string) (bool, error) { return true, nil }
	saxlock.ImageVersion = func(_ context.Context, image, cli string) (string, error) { return cli + " 1.0.0 (golden)", nil }
	s := goldenSuites[name]
	os.Args = append([]string{"sax"}, args...)
	if s == nil {
		os.Exit(sax.Main(nil))
	}
	os.Exit(sax.Main(s()))
}

// goldenCmd is one command of a scenario: the suite it runs, its arguments ($TMP is the
// scenario's folder) and the files under $TMP it writes that the golden holds.
type goldenCmd struct {
	suite string
	args  string
	files []string
}

func g(suite, args string, files ...string) goldenCmd { return goldenCmd{suite, args, files} }

var goldenCommands = []string{"list", "validate", "report", "test pick", "judge", "test", "fix", "mcp-auth", "manifest", "pin", "accept"}

// goldenScenarios are the scenarios, each run in a fresh folder holding an empty suite folder
// ($TMP/suite) and a candidate page ($TMP/pages/start.md).
func goldenScenarios() map[string][]goldenCmd {
	sc := map[string][]goldenCmd{}
	var help []goldenCmd
	help = append(help, g("golden", ""), g("golden", "-h"), g("golden", "nope"), g("golden", "test nope"), g("golden", "experience"))
	for _, c := range goldenCommands {
		help = append(help, g("golden", c+" -h"))
	}
	sc["help"] = help
	for _, ex := range []string{"notes", "quote", "fix", "integration", "persona", "pick"} {
		d := "-suite-dir examples/" + ex
		sc["example-"+ex] = []goldenCmd{
			g(ex, "list "+d), g(ex, "validate "+d), g(ex, "manifest "+d), g(ex, "manifest -v "+d),
			g(ex, "manifest -json "+d),
		}
	}
	for _, a := range []string{"bad", "clean", "config", "more"} {
		sc["analyze-"+a] = []goldenCmd{g("golden", "validate -suite-dir testdata/analyze/"+a)}
	}
	const sd = " -suite-dir $TMP/suite -judge-key-env SAX_GOLDEN_NO_KEY"
	sc["golden"] = []goldenCmd{
		g("golden", "list -suite-dir $TMP/suite"),
		g("golden", "list -tag golden -label tier=smoke -suite-dir $TMP/suite"),
		g("golden", "validate -suite-dir $TMP/suite"),
		g("golden", "manifest -suite-dir $TMP/suite"),
		g("golden", "manifest -v -suite-dir $TMP/suite"),
		g("golden", "manifest -case golden/pass -suite-dir $TMP/suite"),
		g("golden", "manifest -json -suite-dir $TMP/suite"),
		g("golden", "test -case golden/pass -run-dir $TMP/runs/pass"+sd, "runs/pass/record.json", "runs/pass/verdict.json", "runs/pass/selection.json"),
		g("golden", "test -case golden/fail -run-dir $TMP/runs/fail"+sd, "runs/fail/record.json", "runs/fail/verdict.json"),
		g("golden", "test -case golden/nope -run-dir $TMP/runs/nope"+sd),
		g("golden", "run -case golden/nope -run-dir $TMP/runs/nope"+sd), // the earlier form: one note, then the same
		g("golden", "test -case golden/skipped -run-dir $TMP/runs/skipped"+sd),
		g("golden", "test -case golden/pass -run-dir $TMP/runs/nokey -harness-key-env SAX_GOLDEN_UNSET_KEY"+sd), // refused before anything ran: exit 2
		g("golden", "test -tag golden"+sd), // a selection needs a run folder: exit 2
		g("golden", "test -tag golden -run-dir $TMP/sel"+sd, "sel/selection.json", "sel/golden_pass/verdict.json", "sel/golden_fail/verdict.json"),
		g("golden", "test -tag golden -n 2 -harness claude-code,codex -run-dir $TMP/rep"+sd, "rep/selection.json", "rep/golden_pass/codex/1/verdict.json"),
		g("golden", "test -case golden/pass -estimate-only -history $TMP/rep"+sd),
		g("golden", "report $TMP/runs/pass $TMP/runs/fail"),
		g("golden", "report -v $TMP/rep"),
		g("golden", "report -group nope $TMP/rep"), // not a label of the suite's: exit 2
		g("golden", "report -group harness $TMP/rep"),
		g("golden", "report -json $TMP/runs/pass"),
		g("golden", "report -runs - $TMP/rep"),
		g("golden", "report -failures $TMP/runs/fail"),
		g("golden", "report -compare $TMP/sel $TMP/rep"),
		g("golden", "judge -case golden/fail -run-dir $TMP/runs/fail"+sd, "runs/fail/verdict.json"),
		g("golden", "judge -case golden/pass -run-dir $TMP/runs/pass"+sd, "runs/pass/verdict.json"),
		g("golden", "judge -run-dir $TMP/runs/fail"+sd),                   // the case is record.json's
		g("golden", "judge -case golden/pass -run-dir $TMP/runs/fail"+sd), // not the run's case: exit 2
		g("golden", "pin -suite-dir $TMP/suite -harness claude-code,codex", "suite/sax.lock"),
		g("golden", "pin -suite-dir $TMP/suite -judge-provider openai", "suite/sax.lock"),
		g("golden", "accept -case golden/fail -run-dir $TMP/runs/fail"+sd),
		g("golden", "accept -case golden/pass -run-dir $TMP/runs/pass"+sd, "suite/sax.lock", "suite/sax.manifest.json"),
		g("golden", "manifest -diff accepted -suite-dir $TMP/suite"),
		g("golden", "validate -suite-dir $TMP/suite"),
		g("golden", "validate -live -run-dir $TMP/live"+sd),
		g("golden", "validate -live -calibrate -run-dir $TMP/cal"+sd, "suite/calibration.json"),
		g("golden", "fix -case golden/pass -run-dir $TMP/fix -n 2 -pages https://docs.golden.example/=$TMP/pages"+sd, "fix/fix.json", "fix/fix.partial.json"),
		g("golden", "test -case golden/pass -run-dir $TMP/cand -pages https://docs.golden.example/=$TMP/pages"+sd, "cand/record.json"),
	}
	sc["example-run"] = []goldenCmd{
		g("notes", "test -case use/create-note -run-dir $TMP/notes -suite-dir examples/notes -judge-key-env SAX_GOLDEN_NO_KEY", "notes/record.json", "notes/verdict.json"),
		g("notes", "validate -live -case use/create-note -run-dir $TMP/live -suite-dir examples/notes -judge-key-env SAX_GOLDEN_NO_KEY"),
	}
	sc["pick"] = []goldenCmd{
		g("pick", "test pick -run-dir $TMP/pick -suite-dir examples/pick -classifier-key-env SAX_GOLDEN_NO_KEY", "pick/pick.json"),
		g("pick", "test pick -reclassify -run-dir $TMP/pick -suite-dir examples/pick -classifier-key-env SAX_GOLDEN_NO_KEY", "pick/pick.json"),
		g("pick", "test pick -estimate-only -run-dir $TMP/pick2 -suite-dir examples/pick"),
		g("pick", "pick -estimate-only -run-dir $TMP/pick2 -suite-dir examples/pick"), // the earlier form: one note, then the same
	}
	return sc
}

func TestCLIGolden(t *testing.T) {
	if os.Getenv(goldenChildEnv) != "" {
		return
	}
	root, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for name, cmds := range goldenScenarios() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			// The report wraps lines holding paths at 100 columns, before $TMP is masked: a folder
			// at least 100 long wraps the same on every system (a token that long always stands
			// on its own line), so a shorter one is padded.
			tmp := t.TempDir()
			if len(tmp) < 100 {
				tmp = filepath.Join(tmp, strings.Repeat("p", 110-len(tmp)-1))
			}
			for _, d := range []string{"suite", "pages"} {
				if err := os.MkdirAll(filepath.Join(tmp, d), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(filepath.Join(tmp, "pages", "start.md"), []byte("# Start\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			var b bytes.Buffer
			for _, c := range cmds {
				runGoldenCmd(t, &b, root, tmp, c)
			}
			got := maskGolden(b.String(), root, tmp)
			path := filepath.Join("testdata", "cli-golden", name+".golden")
			if updating() {
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
					t.Fatal(err)
				}
				return
			}
			want, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("%v (go test -run TestCLIGolden -update writes it)", err)
			}
			if got != string(want) {
				t.Errorf("%s differs from what the commands print now (go test -run TestCLIGolden -update rewrites it once the change is intended):\n%s", path, lineDiff(string(want), got))
			}
		})
	}
}

// runGoldenCmd runs one command in a child and writes what it printed and the files it names.
func runGoldenCmd(t *testing.T, b *bytes.Buffer, root, tmp string, c goldenCmd) {
	t.Helper()
	args := strings.Fields(strings.ReplaceAll(c.args, "$TMP", tmp))
	aj, _ := json.Marshal(args)
	cmd := exec.Command(os.Args[0], "-test.run=^TestCLIGoldenChild$")
	cmd.Dir = root
	cmd.Env = append(goldenEnv(), goldenChildEnv+"="+c.suite, goldenArgsEnv+"="+string(aj))
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	code := 0
	var ee *exec.ExitError
	switch {
	case errors.As(err, &ee):
		code = ee.ExitCode()
	case err != nil:
		t.Fatal(err)
	}
	fmt.Fprintf(b, "=== %s: %s\n--- exit %d\n--- stdout\n%s--- stderr\n%s", c.suite, c.args, code, stdout.String(), stderr.String())
	for _, f := range c.files {
		data, err := os.ReadFile(filepath.Join(tmp, filepath.FromSlash(f)))
		if err != nil {
			fmt.Fprintf(b, "--- file %s: absent\n", f)
			continue
		}
		fmt.Fprintf(b, "--- file %s\n%s\n", f, maskJSON(data))
	}
}

// goldenEnv is the child's environment: the parent's, less what changes a command's output (keys,
// the terminal, a suite directory), with stand-in credential values.
func goldenEnv() []string {
	var env []string
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		if strings.HasSuffix(k, "_KEY") || strings.HasSuffix(k, "_TOKEN") || strings.HasPrefix(k, "SAX_") ||
			k == "NO_COLOR" || k == "TERM" || k == "GOOGLE_APPLICATION_CREDENTIALS" {
			continue
		}
		env = append(env, kv)
	}
	return append(env, "TERM=dumb", "SAX_GOLDEN_API_KEY=golden-secret-value-0123456789",
		"ACME_NOTES_KEY=notes-secret-value-0123456789", "ANTHROPIC_API_KEY=sk-ant-api03-golden"+strings.Repeat("k", 40),
		"CODEX_API_KEY=sk-golden"+strings.Repeat("k", 40))
}

// maskJSON indents a JSON file and masks what changes run to run in it.
func maskJSON(data []byte) string {
	var v any
	if json.Unmarshal(data, &v) != nil {
		return string(data)
	}
	v = maskValue("", v)
	out, _ := json.MarshalIndent(v, "", "  ")
	return string(out)
}

// maskedKeys are JSON keys whose values change run to run.
var maskedKeys = regexp.MustCompile(`^(run_id|started|ended|start|end|at|duration|duration_ns|elapsed|date|time|commit|took|wall|seconds|ms|created|updated|written|line|dirty|sax_rev|sax_revs)$`)

func maskValue(key string, v any) any {
	switch x := v.(type) {
	case map[string]any:
		delete(x, "dirty") // present only while the suite's folder has uncommitted changes
		for k, e := range x {
			if key == "placeholders" { // fresh each run
				e = "MASKED"
			}
			x[k] = maskValue(k, e)
		}
		return x
	case []any:
		for i, e := range x {
			x[i] = maskValue(key, e)
		}
		return x
	case float64, string:
		if maskedKeys.MatchString(key) {
			return "MASKED"
		}
	}
	return v
}

var goldenMasks = []struct {
	re   *regexp.Regexp
	with string
}{
	{regexp.MustCompile(`\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(\.\d+)?(Z|[+-]\d\d:\d\d)`), "TIME"},
	{regexp.MustCompile(`\b\d{4}-\d\d-\d\d\b`), "DATE"},
	{regexp.MustCompile(`suite rev [0-9a-f]{7,}(-dirty)?`), "suite rev REV"},
	{regexp.MustCompile(`"suite_rev": "[0-9a-f]{7,}(-dirty)?"`), `"suite_rev": "REV"`},
	{regexp.MustCompile(`"sax_rev": "[^"]*"`), `"sax_rev": "REV"`},
	{regexp.MustCompile(`\bsax (\(unknown revision\)|[0-9a-f]{8}(\+dirty)?|v\d+\.\d+\.\d+\S*)`), "sax REV"},
	{regexp.MustCompile(`\b\d+(\.\d+)?(ns|µs|ms|s)\b`), "DUR"},
	{regexp.MustCompile(`\b[0-9a-f]{12}\b`), "RUNID"},
	{regexp.MustCompile(`cligolden_test\.go:\d+`), "cligolden_test.go:LINE"},
}

// maskGolden replaces the scenario's folder, the module's and what changes run to run.
func maskGolden(s, root, tmp string) string {
	for _, p := range []string{tmp, root} {
		if real, err := filepath.EvalSymlinks(p); err == nil && real != p {
			s = strings.ReplaceAll(s, real, map[string]string{tmp: "$TMP", root: "$ROOT"}[p])
		}
	}
	s = strings.ReplaceAll(s, tmp, "$TMP")
	s = strings.ReplaceAll(s, root, "$ROOT")
	for _, m := range goldenMasks {
		s = m.re.ReplaceAllString(s, m.with)
	}
	return s
}

// lineDiff is the first lines where two texts differ, with a little context.
func lineDiff(want, got string) string {
	w, g := strings.Split(want, "\n"), strings.Split(got, "\n")
	for i := 0; i < len(w) || i < len(g); i++ {
		var wl, gl string
		if i < len(w) {
			wl = w[i]
		}
		if i < len(g) {
			gl = g[i]
		}
		if wl != gl {
			from := max(0, i-3)
			var b strings.Builder
			for j := from; j < i; j++ {
				fmt.Fprintf(&b, "  %s\n", w[j])
			}
			fmt.Fprintf(&b, "- %s\n+ %s\n", wl, gl)
			return b.String()
		}
	}
	return ""
}
