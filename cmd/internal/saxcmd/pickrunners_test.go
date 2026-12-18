package saxcmd

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/probe"
	"github.com/standardax/sax/results"
)

// examplePairs is the example vendor.json with pick.runners: two of agy's models and one of
// claude-code's.
func examplePairs(t *testing.T) *Config {
	t.Helper()
	c := loadExample(t)
	c.Pick.Runners = []PickRunner{{Harness: "agy", Model: "gemini-4-hydrogen-medium"}, {Harness: "agy", Model: "gemini-4-neon-medium"},
		{Harness: "claude-code", Model: "claude-sonnet-5-5"}}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	return c
}

// The pick step runs the pairs on the run's harnesses as -runners, without -harness and -model,
// and names keys only for their harnesses; without pairs it's as before.
func TestPickStepArgsRunners(t *testing.T) {
	c := examplePairs(t)
	o := options{runDir: t.TempDir(), harnessKeys: map[string]string{"codex": "OPENAI_API_KEY", "agy": "MY_GEMINI"},
		models: map[string]string{"agy": "gemini-4-neon-high", "codex": "gpt-x"}}
	args := strings.Join(pickStepArgs(o, []string{"codex", "agy"}, c.Pick), " ")
	for _, want := range []string{"-runners agy=gemini-4-hydrogen-medium,agy=gemini-4-neon-medium", "-harness-key-env agy=MY_GEMINI"} {
		if !strings.Contains(args, want) {
			t.Errorf("args lack %q: %s", want, args)
		}
	}
	for _, not := range []string{"-harness ", "-model", "codex", "claude-code"} {
		if strings.Contains(args, not) {
			t.Errorf("args hold %q: %s", not, args)
		}
	}
	c.Pick.Runners = nil
	if args := strings.Join(pickStepArgs(o, []string{"codex", "agy"}, c.Pick), " "); !strings.Contains(args, "-harness codex,agy") || !strings.Contains(args, "-model codex=gpt-x,agy=gemini-4-neon-high") {
		t.Errorf("without pairs: %s", args)
	}
}

// A pair on a harness the run didn't choose is left out, said in a warning; with none left the pick
// study doesn't run; -model naming a harness with pairs says it sets only the task runs.
func TestPickRunnerWarnings(t *testing.T) {
	c := examplePairs(t)
	o := options{harness: "claude-code,codex", models: map[string]string{"claude-code": "claude-opus-5-5"}}
	ws := strings.Join(pickRunnerWarnings(c, o), "\n")
	for _, want := range []string{"agy (gemini-4-hydrogen-medium) left out", "agy (gemini-4-neon-medium) left out", "-model claude-code=claude-opus-5-5 sets claude-code's task runs only"} {
		if !strings.Contains(ws, want) {
			t.Errorf("warnings lack %q:\n%s", want, ws)
		}
	}
	if _, pick := planSteps(c, o, modeKeyless); !pick {
		t.Error("claude-code's pair: the pick study doesn't run")
	}
	o.harness = "codex"
	if ws := pickRunnerWarnings(c, o); !strings.Contains(strings.Join(ws, "\n"), "names none of this run's harnesses (codex)") {
		t.Errorf("no pair left: %v", ws)
	}
	if _, pick := planSteps(c, o, modeKeyless); pick {
		t.Error("no pair on codex, yet the pick study runs")
	}
	o.noPick = true
	if ws := pickRunnerWarnings(c, o); ws != nil {
		t.Errorf("-no-pick: %v", ws)
	}
}

// env-precheck checks each pair's price as the runner prices it, and the key its model's provider
// reads; with no task runs, the harnesses' own models and keys aren't checked, only the pairs'.
func TestEnvPrecheckRunners(t *testing.T) {
	c := loadExample(t)
	c.Pick.Runners = []PickRunner{{Harness: "agy", Model: "gemini-4-hydrogen-medium"}, {Harness: "opencode", Model: "openai/no-such-model"}}
	env := map[string]string{"ANTHROPIC_API_KEY": "x", "GEMINI_API_KEY": "y"}
	o := gateOptions{harnesses: []string{"agy", "opencode"}, runners: c.Pick.Runners, mode: modeKeyless, suiteDir: t.TempDir(), docker: gateOK, pick: true,
		getenv: func(k string) string { return env[k] }, proxy: func(context.Context) error { return nil }}
	status := func(g []Gate) map[string]Gate {
		out := map[string]Gate{}
		for _, x := range g {
			out[x.Name] = x
		}
		return out
	}
	g := status(envPrecheck(context.Background(), c, o))
	if x := g["pricing pick runner agy (gemini-4-hydrogen-medium)"]; x.Status != "pass" {
		t.Errorf("agy's pair: %+v", x)
	}
	if x := g["pricing pick runner opencode (openai/no-such-model)"]; x.Status != "fail" || !strings.Contains(x.Detail, "no price for pick.runners' opencode model openai/no-such-model") {
		t.Errorf("unpriced pair: %+v", x)
	}
	if x := g["harness key pick runner opencode (openai/no-such-model)"]; x.Status != "fail" || !strings.Contains(x.Detail, "OPENAI_API_KEY") {
		t.Errorf("the pair's own key: %+v", x)
	}
	if _, ok := g["pricing agy pick"]; ok {
		t.Error("the pick model's row beside pick.runners")
	}
	if _, ok := g["harness key agy"]; !ok {
		t.Error("with task runs, agy's own key isn't checked")
	}
	o.noTasks = true
	g = status(envPrecheck(context.Background(), c, o))
	if _, ok := g["harness key agy"]; ok {
		t.Error("no task runs, yet agy's own key is checked")
	}
	if x := g["harness key pick runner agy (gemini-4-hydrogen-medium)"]; x.Status != "pass" {
		t.Errorf("no task runs: the pair's key %+v", x)
	}
}

// The report's pick-share rows are per pair: two models of one harness are two rows, each naming
// its model.
func TestReportPickRowsPerPair(t *testing.T) {
	dir := t.TempDir()
	if err := writeJSON(filepath.Join(dir, "probe.json"), &probe.Report{}); err != nil {
		t.Fatal(err)
	}
	c := loadExample(t)
	for i, m := range []string{"gemini-4-hydrogen-medium", "gemini-4-neon-medium"} {
		runDir := filepath.Join(dir, "pick", "pick_acme", "invoice-extraction", "agy@"+m, "search", "0")
		if err := os.MkdirAll(runDir, 0o700); err != nil {
			t.Fatal(err)
		}
		picked := []string{c.Product, c.Peers[0].Name}[i]
		b, _ := json.Marshal(map[string]any{"schema_version": 4, "study": "pick/acme", "prompt": "invoice-extraction", "harness": "agy",
			"model": m, "runner_model": m, "mode": "search", "run": 0, "classified": true, "picked": picked, "text": c.Pick.Prompts[0].Text})
		if err := os.WriteFile(filepath.Join(runDir, "classification.json"), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var out, errb bytes.Buffer
	if code := run(context.Background(), []string{"-config", examplePath, "-run-dir", dir, "-report", "-json"}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	var rep Report
	if err := json.Unmarshal(out.Bytes(), &rep); err != nil {
		t.Fatal(err)
	}
	var rows []string
	for _, st := range rep.Stages {
		for _, f := range st.Findings {
			if f.Pick != nil && f.Pick.Harness == "agy" {
				rows = append(rows, f.Pick.RunnerModel+": "+f.Text)
			}
		}
	}
	slices.Sort(rows)
	if len(rows) != 2 || !strings.Contains(rows[0], "gemini-4-hydrogen-medium: invoice-extraction · agy on gemini-4-hydrogen-medium") ||
		!strings.Contains(rows[1], "agy on gemini-4-neon-medium") {
		t.Errorf("rows %q", rows)
	}
}

// suite -mode pick passes vendor.json's pairs to the pick command, unless its own flags choose the
// harnesses or models, it reclassifies, or it asks for help.
func TestSuiteRunners(t *testing.T) {
	c := examplePairs(t)
	want := "agy=gemini-4-hydrogen-medium,agy=gemini-4-neon-medium,claude-code=claude-sonnet-5-5"
	if got, err := suiteRunners(c, modePick, parseCommand("pick", []string{"-estimate-only"})); err != nil || got != want {
		t.Errorf("%q %v", got, err)
	}
	for _, args := range [][]string{{"-harness", "agy"}, {"-model", "m"}, {"-runners", "agy=m"}, {"-reclassify"}, {"-h"}} {
		if got, err := suiteRunners(c, modePick, parseCommand("pick", args)); err != nil || got != "" {
			t.Errorf("%v: %q %v", args, got, err)
		}
	}
	// -reclassify=false runs the study: the configured runners still run it.
	if got, err := suiteRunners(c, modePick, parseCommand("pick", []string{"-reclassify=false"})); err != nil || got != want {
		t.Errorf("-reclassify=false: %q %v", got, err)
	}
	if got, _ := suiteRunners(c, modeKeyed, parseCommand("run", nil)); got != "" {
		t.Errorf("run: %q", got)
	}
}

// A pair whose every pick run ended incomplete is said, though its harness's other pair has results.
func TestAllIncompletePerPair(t *testing.T) {
	var runs []results.Run
	for i, m := range []string{"a", "a", "b", "b"} {
		cl := &results.Classification{Harness: "agy", RunnerModel: m, Classified: m == "a"}
		if m == "b" {
			cl.Incomplete = "the model refused"
		}
		runs = append(runs, results.Run{Dir: fmt.Sprint(i), Classification: cl})
	}
	got := allIncomplete(runs, map[string]bool{}, "pick", true)
	if len(got) != 1 || !strings.Contains(got[0], "every pick agy (b) run (2 of 2)") {
		t.Errorf("%q", got)
	}
}
