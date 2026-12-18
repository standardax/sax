package saxcmd

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"math"
	"slices"
	"strings"
	"testing"
)

// gateOK is a sandbox image that has every tool.
func gateOK(context.Context, string, string) (string, error) { return "", nil }

// keysEnv sets the default harnesses' key variables: those named to a stand-in value, the rest
// empty, so a test never depends on the keys the shell happens to hold.
func keysEnv(t *testing.T, set ...string) {
	t.Helper()
	for _, k := range []string{"ANTHROPIC_API_KEY", "CODEX_API_KEY", "GEMINI_API_KEY", "MY_GEMINI"} {
		v := ""
		if slices.Contains(set, k) {
			v = "test-value-not-a-key-1234567890"
		}
		t.Setenv(k, v)
	}
}

// estimateOnly runs sax-check -estimate-only -json with args and returns its exit, its decoded
// output and its stderr.
func estimateOnly(t *testing.T, args ...string) (int, estimateOutput, string) {
	t.Helper()
	var out, errb bytes.Buffer
	full := append([]string{"-config", examplePath, "-estimate-only", "-json", "-max-usd", "50"}, args...)
	code := run(context.Background(), full, &out, &errb)
	var got estimateOutput
	if code == 0 {
		if err := json.Unmarshal(out.Bytes(), &got); err != nil {
			t.Fatalf("json %q: %v", out.String(), err)
		}
	}
	return code, got, errb.String()
}

// The default with every key: all three default harnesses run, none skipped.
func TestDefaultHarnessesAllKeys(t *testing.T) {
	keysEnv(t, "ANTHROPIC_API_KEY", "CODEX_API_KEY", "GEMINI_API_KEY")
	code, got, errs := estimateOnly(t)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errs)
	}
	if !slices.Equal(got.Harnesses, []string{"claude-code", "codex", "agy"}) || len(got.Skipped) != 0 {
		t.Errorf("harnesses %v, skipped %+v", got.Harnesses, got.Skipped)
	}
	if strings.Contains(errs, "skipping") {
		t.Errorf("a skip warned with every key set: %s", errs)
	}
}

// The default with some keys: the harnesses whose key is set run; each other is skipped, with one
// warning line naming its variable, and the estimate counts only those that run.
func TestDefaultHarnessesSomeKeys(t *testing.T) {
	keysEnv(t, "ANTHROPIC_API_KEY", "CODEX_API_KEY", "GEMINI_API_KEY")
	_, all, _ := estimateOnly(t)
	keysEnv(t, "ANTHROPIC_API_KEY")
	code, got, errs := estimateOnly(t)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errs)
	}
	if !slices.Equal(got.Harnesses, []string{"claude-code"}) {
		t.Errorf("harnesses %v, want claude-code alone", got.Harnesses)
	}
	want := []SkippedHarness{{Harness: "codex", Why: "CODEX_API_KEY isn't set"}, {Harness: "agy", Why: "GEMINI_API_KEY isn't set"}}
	if !slices.Equal(got.Skipped, want) {
		t.Errorf("skipped %+v, want %+v", got.Skipped, want)
	}
	for _, line := range []string{
		"skipping codex: CODEX_API_KEY isn't set (pass -harness to choose harnesses)",
		"skipping agy: GEMINI_API_KEY isn't set (pass -harness to choose harnesses)",
	} {
		if strings.Count(errs, line) != 1 {
			t.Errorf("stderr should say %q once: %s", line, errs)
		}
	}
	if !(got.TaskRuns < all.TaskRuns) || !(got.EstimateUSD < all.EstimateUSD) {
		t.Errorf("the estimate counts skipped harnesses: %+v vs all %+v", got, all)
	}
	// The text estimate line names them too.
	var out, errb bytes.Buffer
	if code := run(context.Background(), []string{"-config", examplePath, "-estimate-only", "-max-usd", "50"}, &out, &errb); code != 0 ||
		!strings.Contains(out.String(), "harnesses: claude-code (skipped codex: CODEX_API_KEY isn't set; agy: GEMINI_API_KEY isn't set)") {
		t.Errorf("text estimate: exit %d, %q", code, out.String())
	}
}

// The default with no key: exit 1 before anything runs, naming each missing variable and never a
// value.
func TestDefaultHarnessesNoKeys(t *testing.T) {
	keysEnv(t)
	code, _, errs := estimateOnly(t)
	if code != 1 {
		t.Fatalf("exit %d, want 1: %s", code, errs)
	}
	for _, v := range []string{"ANTHROPIC_API_KEY", "CODEX_API_KEY", "GEMINI_API_KEY", "-harness"} {
		if !strings.Contains(errs, v) {
			t.Errorf("stderr doesn't name %s: %s", v, errs)
		}
	}
	// A full run stops before the probe: no run folder, no request.
	dir := t.TempDir() + "/not-made"
	var errb bytes.Buffer
	if code := run(context.Background(), []string{"-config", examplePath, "-run-dir", dir, "-max-usd", "0"}, io.Discard, &errb); code != 1 ||
		strings.Contains(errb.String(), "reading") || strings.Contains(errb.String(), "static probe (free) runs") {
		t.Errorf("full run with no key: exit %d: %s", code, errb.String())
	}
	// -static-only needs no key.
	sel, err := selectHarnesses(options{harness: defaultHarnessList, staticOnly: true}, t.TempDir(), func(string) string { return "" })
	if err != nil || len(sel.Skipped) != 0 {
		t.Errorf("-static-only: %+v, %v", sel, err)
	}
}

// A default harness the flags name (-harness-key-env, -model) is chosen, not skipped: its missing
// key fails env-precheck, and the hint says to set it or drop the entry.
func TestDefaultHarnessNamedByFlagsIsKept(t *testing.T) {
	getenv := func(k string) string {
		if k == "ANTHROPIC_API_KEY" {
			return "x"
		}
		return ""
	}
	sel, err := selectHarnesses(options{harness: defaultHarnessList, harnessKeys: map[string]string{"agy": "MY_GEMINI"}}, t.TempDir(), getenv)
	if err != nil || !slices.Equal(sel.Harnesses, []string{"claude-code", "agy"}) || len(sel.Skipped) != 1 || sel.Skipped[0].Harness != "codex" {
		t.Fatalf("selection %+v, %v", sel, err)
	}
	sel, err = selectHarnesses(options{harness: defaultHarnessList, models: map[string]string{"codex": "gpt-6.2-sol"}}, t.TempDir(), getenv)
	if err != nil || !slices.Contains(sel.Harnesses, "codex") {
		t.Fatalf("-model codex=: selection %+v, %v", sel, err)
	}
	g := envPrecheck(context.Background(), crawlkit(t), gateOptions{
		harnesses: []string{"claude-code", "agy"}, mode: modeKeyless, suiteDir: t.TempDir(), docker: gateOK,
		getenv: getenv, keys: map[string]string{"agy": "MY_GEMINI"}, proxy: func(context.Context) error { return nil },
	})
	for _, x := range g {
		if x.Name == "harness key agy" {
			if x.Status != "fail" || !strings.Contains(x.Detail, "MY_GEMINI") || strings.Contains(x.Detail, "pass -harness without") {
				t.Errorf("gate: %+v", x)
			}
			return
		}
	}
	t.Errorf("no agy key gate: %+v", g)
}

// Explicit -harness with a listed harness's key missing: env-precheck fails it, naming the
// harness and the variable; nothing is skipped.
func TestExplicitHarnessKeyMissing(t *testing.T) {
	sel, err := selectHarnesses(options{harness: "claude-code,agy", harnessSet: true}, t.TempDir(), func(string) string { return "" })
	if err != nil || !slices.Equal(sel.Harnesses, []string{"claude-code", "agy"}) || len(sel.Skipped) != 0 || sel.Source != "-harness" {
		t.Fatalf("selection %+v, %v", sel, err)
	}
	g := envPrecheck(context.Background(), crawlkit(t), gateOptions{
		harnesses: sel.Harnesses, mode: modeKeyless, suiteDir: t.TempDir(), docker: gateOK, explicit: true,
		getenv: func(k string) string {
			if k == "ANTHROPIC_API_KEY" {
				return "x"
			}
			return ""
		}, proxy: func(context.Context) error { return nil },
	})
	found := false
	for _, x := range g {
		if x.Name == "harness key agy" {
			found = x.Status == "fail" && strings.Contains(x.Detail, "GEMINI_API_KEY") && strings.Contains(x.Detail, "agy")
		}
	}
	if !found || !gateFailed(g) {
		t.Errorf("gate: %+v", g)
	}
}

// Explicit -harness plus a key configured for a harness it doesn't list: refused (exit 2) before
// anything runs, naming the harness and both fixes. In the default, an entry for a harness outside
// the defaults is refused the same way.
func TestKeyForUnlistedHarnessRefused(t *testing.T) {
	keysEnv(t, "ANTHROPIC_API_KEY", "MY_GEMINI")
	for _, tc := range []struct {
		args []string
		want []string
	}{
		{[]string{"-harness", "claude-code", "-harness-key-env", "agy=MY_GEMINI"}, []string{"agy", "add agy to -harness", "remove"}},
		{[]string{"-harness", "claude-code", "-harness-key-env", " claude-code=ANTHROPIC_API_KEY , agy=MY_GEMINI"}, []string{"agy", "add agy to -harness"}},
		{[]string{"-harness-key-env", "opencode=MY_GEMINI"}, []string{"opencode", "default", "-harness", "remove"}},
	} {
		var errb bytes.Buffer
		code := run(context.Background(), append([]string{"-config", examplePath, "-estimate-only"}, tc.args...), io.Discard, &errb)
		if code != 2 {
			t.Errorf("%v: exit %d, want 2: %s", tc.args, code, errb.String())
		}
		for _, w := range tc.want {
			if !strings.Contains(errb.String(), w) {
				t.Errorf("%v: stderr doesn't say %q: %s", tc.args, w, errb.String())
			}
		}
	}
	// An entry naming no harness sax runs never echoes the name: it may be a pasted key.
	var errb bytes.Buffer
	pasted := "sk-live-abcdef0123456789"
	if code := run(context.Background(), []string{"-config", examplePath, "-estimate-only", "-harness", "claude-code", "-harness-key-env", pasted + "=MY_GEMINI"}, io.Discard, &errb); code != 2 ||
		strings.Contains(errb.String(), pasted) || strings.Contains(errb.String(), "abcdef") {
		t.Errorf("unknown harness entry: exit %d: %s", code, errb.String())
	}
}

// Explicit -harness with an ambient key for an unlisted harness: a variable that merely exists in
// the environment isn't a key setting, so the run goes on, without that harness.
func TestAmbientKeyForUnlistedHarnessPasses(t *testing.T) {
	keysEnv(t, "ANTHROPIC_API_KEY", "GEMINI_API_KEY", "CODEX_API_KEY")
	code, got, errs := estimateOnly(t, "-harness", "claude-code")
	if code != 0 || !slices.Equal(got.Harnesses, []string{"claude-code"}) || len(got.Skipped) != 0 {
		t.Errorf("exit %d, %+v: %s", code, got, errs)
	}
	g := envPrecheck(context.Background(), crawlkit(t), gateOptions{
		harnesses: []string{"claude-code"}, mode: modeKeyless, suiteDir: t.TempDir(), docker: gateOK, explicit: true,
		getenv: func(string) string { return "x" }, proxy: func(context.Context) error { return nil },
	})
	if gateFailed(g) {
		t.Errorf("gate failed on an ambient key: %+v", g)
	}
}

// The report records the selection: the header names the harnesses that ran and those skipped,
// and -report keeps the earlier report's selection.
func TestReportRecordsSelection(t *testing.T) {
	rep := &Report{Product: "Crawlkit", Mode: modeKeyless, Date: "2026-12-08",
		Selection: &Selection{Source: "default", Harnesses: []string{"claude-code"}, Skipped: []SkippedHarness{{Harness: "agy", Why: "GEMINI_API_KEY isn't set\nforged"}}}}
	var b bytes.Buffer
	if err := writeReport(&b, rep, true, false); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(b.String(), "harnesses: claude-code (skipped agy: GEMINI_API_KEY isn't") || strings.Contains(b.String(), "\nforged") {
		t.Errorf("header: %s", b.String())
	}
	dir := t.TempDir()
	if err := writeJSON(dir+"/report.json", rep); err != nil {
		t.Fatal(err)
	}
	if err := writeJSON(dir+"/probe.json", map[string]any{}); err != nil {
		t.Fatal(err)
	}
	bld := newBuilder(crawlkit(t), modeKeyless)
	if _, err := readPrevious(dir, bld); err != nil {
		t.Fatal(err)
	}
	if bld.rep.Selection == nil || bld.rep.Selection.Skipped[0].Harness != "agy" {
		t.Errorf("-report dropped the selection: %+v", bld.rep.Selection)
	}
}

// A key pasted into -harness, or a second -harness-key-env entry for one harness, is refused
// without echoing the value; a short misspelled name is still named, to be fixed.
func TestHarnessFlagNeverEchoesAPastedKey(t *testing.T) {
	keysEnv(t, "ANTHROPIC_API_KEY")
	pasted := "sk-ant-api03-abcdefghijklmnopqrstuvwxyz0123456789"
	for _, args := range [][]string{
		{"-harness", pasted},
		{"-harness", "claude-code," + pasted},
		{"-harness", pasted + ",,claude-code"},
		{"-harness", "claude-code", "-harness-key-env", "claude-code=ANTHROPIC_API_KEY,claude-code=MY_GEMINI"},
	} {
		var errb bytes.Buffer
		code := run(context.Background(), append([]string{"-config", examplePath, "-estimate-only"}, args...), io.Discard, &errb)
		if code != 2 || strings.Contains(errb.String(), "abcdefghij") || strings.Contains(errb.String(), "MY_GEMINI") {
			t.Errorf("%v: exit %d: %s", args, code, errb.String())
		}
	}
	var errb bytes.Buffer
	if code := run(context.Background(), []string{"-config", examplePath, "-estimate-only", "-harness", "claude-cod"}, io.Discard, &errb); code != 2 || !strings.Contains(errb.String(), `"claude-cod"`) {
		t.Errorf("a misspelled harness should be named: exit %d: %s", code, errb.String())
	}
}

// -estimate-only -json splits the estimate by harness, with the provider that bills each, and
// gives the classifier's line; the lines add up to estimate_usd.
func TestEstimateOnlyJSONLines(t *testing.T) {
	code, got, errs := estimateOnly(t, "-harness", "claude-code,codex")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errs)
	}
	var kinds []string
	sum := 0.0
	for _, l := range got.Lines {
		kinds = append(kinds, l.Kind+":"+l.Harness+":"+l.Provider)
		sum += l.USD
	}
	if want := []string{"harness:claude-code:anthropic", "harness:codex:openai", "classifier::anthropic"}; !slices.Equal(kinds, want) {
		t.Errorf("lines %v, want %v", kinds, want)
	}
	if math.Abs(sum-got.EstimateUSD) > 0.001 || got.EstimateUSD <= 0 {
		t.Errorf("lines sum $%.4f, estimate $%.4f", sum, got.EstimateUSD)
	}
	// The task runs' worst case, each at limits.usd, is there for a caller that reserves money:
	// the example's $1.00 limits.usd a run.
	if got.TaskRuns == 0 || math.Abs(got.TaskCapUSD-float64(got.TaskRuns)) > 1e-9 {
		t.Errorf("task_cap_usd $%.4f for %d task runs, estimate $%.4f", got.TaskCapUSD, got.TaskRuns, got.EstimateUSD)
	}
}
