package saxcmd

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/clicontract"
	"github.com/standardax/sax/internal/outrec"
	"github.com/standardax/sax/internal/runfiles"
	"github.com/standardax/sax/internal/verdict"
)

// notRunStub stands in for sax test use's run: it says its progress on stdout up to a blank line,
// then a report, writes a run folder whose selection.json says what the run didn't make (a skip
// and a stop, each with not_run, as the NOT RUN rows count them), and exits 3 (a cap stopped it).
func notRunStub(t *testing.T) {
	t.Helper()
	old := execOp
	t.Cleanup(func() { execOp = old })
	execOp = func(_ context.Context, o op, stdout, stderr io.Writer) int {
		fmt.Fprintln(stdout, "estimate: at most 8 runs (2 cases × 2 harnesses × 2), about $2.40")
		fmt.Fprintln(stdout, "PASSED     use/send-status  claude-code #0  wording   $0.20  runs/nr/use_send-status/claude-code/0")
		fmt.Fprintln(stdout)
		fmt.Fprintln(stdout, "LEGACY STDOUT: the old report")
		fmt.Fprintln(stdout, "NOT RUN  build/status-script codex: 2 runs (the suite's budget is spent ($2.10 of $2.00))")
		dir := suiteLineOf(o).cmd.value("run-dir")
		writeRunFolder(t, dir, fullAttempts[:5])
		sel := runfiles.SelectionFile{SchemaVersion: verdict.SchemaVersion, Command: "run",
			Selected: []runfiles.SelCase{{Case: "use/send-status"}, {Case: "build/status-script"}},
			Skipped: []runfiles.SelSkip{{Case: "build/status-script", Harness: "codex", Kind: runfiles.SkipBudget,
				Reason: "the suite's budget is spent ($2.10 of $2.00)", NotRun: 2}},
			Stopped: []runfiles.SelStop{{Case: "build/status-script", Harness: "claude-code", NotRun: 1,
				Reason: "the suite's budget is spent ($2.10 of $2.00)"}}}
		b, _ := json.Marshal(sel)
		if err := os.WriteFile(filepath.Join(dir, runfiles.SelectionFileName), b, 0o600); err != nil {
			t.Fatal(err)
		}
		return 3
	}
}

// TestUseNotRunGolden: the runs a run didn't make (its NOT RUN rows) are in what sax test use
// prints, compact and -v (not tested, with how many), and typed in the envelope's not_tested.
func TestUseNotRunGolden(t *testing.T) {
	line := []string{"test", "use", "--full", "--harness", "claude-code,codex", "-n", "2", "--out", "runs/nr", "--max-usd", "2"}
	for _, m := range []struct {
		suffix    string
		pre, post []string
	}{{".txt", nil, nil}, {".v.txt", nil, []string{"-v"}}, {".json", []string{"--format", "json"}, nil}} {
		t.Run(m.suffix, func(t *testing.T) {
			inSuiteFolder(t)
			fixedClock(t)
			notRunStub(t)
			var out, errb bytes.Buffer
			code := entry(context.Background(), append(append(append([]string{}, m.pre...), line...), m.post...), &out, &errb)
			if code != 3 {
				t.Fatalf("exit %d; stderr %s; stdout %s", code, errb.String(), out.String())
			}
			if m.suffix == ".json" {
				env := oneObject(t, out.String())
				var rows []clicontract.NotTested
				for _, n := range env.Data.NotTested {
					if n.Runs > 0 {
						rows = append(rows, n)
					}
				}
				if len(rows) != 2 || rows[0].Case != "build/status-script" || rows[0].Harness != "codex" || rows[0].Runs != 2 ||
					rows[1].Harness != "claude-code" || rows[1].Runs != 1 || !strings.Contains(rows[0].Why, "budget is spent") {
					t.Errorf("not_tested rows: %+v", rows)
				}
			} else {
				if !strings.Contains(strings.Join(strings.Fields(out.String()), " "), "use: build/status-script on codex: 2 runs") {
					t.Errorf("no NOT RUN row in the text:\n%s", out.String())
				}
				// Progress shows once, on stderr; the report after the blank line never.
				if n := strings.Count(errb.String(), "PASSED     use/send-status"); n != 1 {
					t.Errorf("progress line shown %d times: %s", n, errb.String())
				}
			}
			got := versionRE.ReplaceAllString(out.String(), `"sax_version": "(masked)"`)
			compareContractGolden(t, filepath.Join(contractDir, "use-not-run"+m.suffix), got)
		})
	}
}

// TestSelectionNotRunOldFile: a selection.json from before not_run never says "0 runs".
func TestSelectionNotRunOldFile(t *testing.T) {
	sel := &runfiles.SelectionFile{Skipped: []runfiles.SelSkip{{Case: "use/a", Harness: "codex", Kind: runfiles.SkipBudget, Reason: "spent"},
		{Case: "use/b", Kind: runfiles.SkipCase, Reason: "skip: flaky"}},
		Stopped: []runfiles.SelStop{{Case: "use/c", Harness: "codex", Dir: "use_c/codex/0", Limit: "usd limit", Reason: "usd limit"}}}
	rows, explained := selectionNotRun(sel, func(string) bool { return true })
	if len(rows) != 2 || explained != 1 || rows[0].What != "use: use/a on codex" || rows[0].Runs != 0 || rows[1].What != "use: use/b" {
		t.Errorf("%+v %d", rows, explained)
	}
}

// TestCheckFolderNotRun: a check's folder view lists each step folder's runs not made and each
// step it didn't run, and a failed env-precheck is the error (not stderr's last line).
func TestCheckFolderNotRun(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "keyed"), 0o755); err != nil {
		t.Fatal(err)
	}
	sel := runfiles.SelectionFile{Command: "run", Skipped: []runfiles.SelSkip{{Case: "use/x", Harness: "codex", Kind: runfiles.SkipBudget, Reason: "spent", NotRun: 2}}}
	b, _ := json.Marshal(sel)
	if err := os.WriteFile(filepath.Join(dir, "keyed", runfiles.SelectionFileName), b, 0o600); err != nil {
		t.Fatal(err)
	}
	rows := checkNotRun(dir, checkReport{StepsNotRun: []runfiles.StepNotRun{{Step: "pick", Reason: "-max-usd reached ($3.00 spent)"}}})
	if len(rows) != 2 || rows[0].Runs != 2 || rows[0].Harness != "codex" || rows[1].Step != "pick" || rows[1].What != "pick" {
		t.Errorf("%+v", rows)
	}
	if g := failedGates([]runfiles.Gate{{Name: "docker", Status: "pass"}, {Name: "image", Status: "fail", Detail: "sax-proxy:1 missing"}}); len(g) != 1 || g[0] != "image: sax-proxy:1 missing" {
		t.Errorf("%q", g)
	}
}

// TestValidateOneErrorIsTheError: when one error finding failed validate (here -require-samples'
// own, as its site records it), the error says it, in text and JSON.
func TestValidateOneErrorIsTheError(t *testing.T) {
	msg := "-require-samples: 2 cases have no recorded sample"
	runGolden(t, "validate-require-samples", []string{"validate"}, 1, func(t *testing.T) {
		consentStub(t, 1, "LEGACY\n"+msg+"\n", "", nil,
			outrec.Record{Kind: outrec.KindFinding, Item: &outrec.Item{State: "warning", Where: "use/a", Message: "no recorded sample: its checks have met only hand-written records"}},
			outrec.Record{Kind: outrec.KindFinding, Item: &outrec.Item{State: "error", Message: msg}})
	})
}

// readEnvelope reads the --json-file a test wrote, one object.
func readEnvelope(t *testing.T, path string) (clicontract.Envelope, string) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("mode %v %v", fi.Mode(), err)
	}
	return oneObject(t, string(b)), string(b)
}

// TestJSONFile: --json-file writes exactly the object --format json prints (its warnings too),
// with the text on stdout as without it; the flag's path never in command.
func TestJSONFile(t *testing.T) {
	line := []string{"test", "use", "--full", "--harness", "claude-code,codex", "-n", "2", "--out", "runs/nr", "--max-usd", "2"}
	run := func(t *testing.T, args ...string) (int, string, string) {
		inSuiteFolder(t)
		fixedClock(t)
		notRunStub(t)
		var out, errb bytes.Buffer
		code := entry(context.Background(), args, &out, &errb)
		return code, out.String(), errb.String()
	}
	var jsonOut string
	t.Run("format json", func(t *testing.T) {
		_, jsonOut, _ = run(t, append([]string{"--format", "json"}, line...)...)
	})
	t.Run("text", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "out.json")
		code, text, _ := run(t, append(append([]string{}, line...), "--json-file", path)...)
		if code != 3 || strings.Contains(text, "{") && strings.Contains(text, `"schema"`) {
			t.Fatalf("exit %d text %s", code, text)
		}
		_, got := readEnvelope(t, path)
		if got != jsonOut {
			t.Errorf("--json-file differs from --format json:\n%s\n---\n%s", got, jsonOut)
		}
		if strings.Contains(got, path) || strings.Contains(got, "json-file") {
			t.Errorf("the file names its own path: %s", got)
		}
	})
	t.Run("with format json", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "out.json")
		_, out, _ := run(t, append([]string{"--format", "json", "--json-file=" + path}, line...)...)
		if _, got := readEnvelope(t, path); got != out || out != jsonOut {
			t.Errorf("file and stdout differ")
		}
	})
	t.Run("write fails", func(t *testing.T) {
		code, _, errText := run(t, append(append([]string{}, line...), "--json-file", filepath.Join(t.TempDir(), "no", "such", "out.json"))...)
		if code != 3 || !strings.Contains(errText, "warning: --json-file:") {
			t.Errorf("exit %d stderr %s", code, errText)
		}
	})
}

// TestJSONFileRefusals: a contract line refused before it ran writes its sax.error.v1 (as --format
// json prints it) in text mode too; a line that prints no contract refuses --json-file.
func TestJSONFileRefusals(t *testing.T) {
	inSuiteFolder(t)
	fixedClock(t)
	path := filepath.Join(t.TempDir(), "out.json")
	var out, errb bytes.Buffer
	code := entry(context.Background(), []string{"test", "use", "--bogus-flag", "--json-file", path}, &out, &errb)
	if code != 2 {
		t.Fatalf("exit %d", code)
	}
	env, _ := readEnvelope(t, path)
	if env.Schema != clicontract.SchemaError || env.Error == nil || env.Exit != 2 || env.OK {
		t.Errorf("%+v", env)
	}
	var jout, jerr bytes.Buffer
	entry(context.Background(), []string{"--format", "json", "test", "use", "--bogus-flag"}, &jout, &jerr)
	if b, _ := os.ReadFile(path); string(b) != jerr.String() {
		t.Errorf("--json-file differs from --format json's stderr:\n%s\n---\n%s", b, jerr.String())
	}
	for _, line := range [][]string{{"config", "live-notice", "-config", "vendor.json", "-mode", "keyed", "-max-usd", "1", "-json"}, {"version"}, {"-config", "vendor.json"}} {
		p := filepath.Join(t.TempDir(), "x.json")
		out.Reset()
		errb.Reset()
		if code := entry(context.Background(), append(append([]string{}, line...), "--json-file", p), &out, &errb); code != 2 ||
			line[0] != "version" && !strings.Contains(errb.String(), "--json-file goes with") {
			t.Errorf("%v: exit %d stderr %s", line, code, errb.String())
		}
		if _, err := os.Stat(p); err == nil {
			t.Errorf("%v wrote %s", line, p)
		}
	}
}

// TestJSONFileNoData: a run that failed before it wrote anything prints its own output in text
// (what its progress didn't show) and writes the sax.error.v1 --format json would.
func TestJSONFileNoData(t *testing.T) {
	inSuiteFolder(t)
	fixedClock(t)
	old := execOp
	t.Cleanup(func() { execOp = old })
	execOp = func(_ context.Context, o op, stdout, stderr io.Writer) int {
		fmt.Fprintln(stdout, "estimate: about $2.40")
		fmt.Fprintln(stdout, "ERROR      use/send-status  claude-code #0  wording   $0.00  x  the harness key ANTHROPIC_API_KEY is not set")
		fmt.Fprintln(stdout)
		fmt.Fprintln(stdout, "Total: 1 run")
		fmt.Fprintln(stderr, "sax: not every run was made: see the lines above")
		return 1
	}
	path := filepath.Join(t.TempDir(), "out.json")
	var out, errb bytes.Buffer
	code := entry(context.Background(), []string{"test", "use", "--harness", "claude-code", "--max-usd", "2", "--out", "runs/x", "--json-file", path}, &out, &errb)
	if code != 1 {
		t.Fatalf("exit %d", code)
	}
	if strings.Contains(out.String(), "ERROR      use/send-status") || !strings.Contains(out.String(), "Total: 1 run") {
		t.Errorf("stdout repeats progress or lost the rest: %q", out.String())
	}
	if n := strings.Count(errb.String(), "ERROR      use/send-status"); n != 1 {
		t.Errorf("progress shown %d times", n)
	}
	env, _ := readEnvelope(t, path)
	if env.Schema != clicontract.SchemaError || env.Exit != 1 || env.Error == nil {
		t.Errorf("%+v", env)
	}
}

// TestUntilBlankConsumed counts only the lines it showed, whole.
func TestUntilBlankConsumed(t *testing.T) {
	for _, c := range []struct {
		in   string
		want int
	}{{"a\nb\n\nc\n", 4}, {"a\nb\n", 4}, {"a\nunterminated", 2}, {"\nlater\n", 0}} {
		var w bytes.Buffer
		u := &untilBlank{w: &w}
		u.Write([]byte(c.in))
		if u.consumed != c.want || w.Len() != c.want {
			t.Errorf("%q: consumed %d shown %d, want %d", c.in, u.consumed, w.Len(), c.want)
		}
	}
}

// TestJSONFileNested: an entry nested in a command with --json-file never writes the outer
// command's file; the outer's own envelope does.
func TestJSONFileNested(t *testing.T) {
	path := filepath.Join(t.TempDir(), "out.json")
	entryDepth++
	defer func() { entryDepth-- }()
	defer setJSONFile(path, io.Discard)()
	entryDepth++
	saveEnvelope(contractPreflight([]string{"inner"}, clicontract.RunError("inner"), clicontract.Header{}, nil, nil))
	entryDepth--
	if _, err := os.Stat(path); err == nil {
		t.Fatal("a nested entry wrote the outer command's --json-file")
	}
	saveEnvelope(contractPreflight([]string{"outer"}, clicontract.RunError("outer"), clicontract.Header{}, nil, nil))
	if env, _ := readEnvelope(t, path); env.Error == nil || env.Error.Message != "outer" {
		t.Errorf("%+v", env)
	}
}
