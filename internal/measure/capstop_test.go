package measure

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/price"
	"github.com/standardax/sax/internal/rec"
)

func wantCapStopped(t *testing.T, err error) {
	t.Helper()
	var cs *CapStopped
	if !errors.As(err, &cs) {
		t.Fatalf("err %v, want a CapStopped (exit 3)", err)
	}
}

// The first pick run of a cell is admitted only when what's left covers a typical run of its mode
// at its model's price (and its classifier's most): an Opus search run with a starter repository
// isn't started with $0.15 left, so nothing is spent and the study ends as a cap's stop. With more
// left it runs.
func TestPickFirstRunExpectedUnderCap(t *testing.T) {
	st := Study{ID: "s", Peers: acmePeers, PlainTwin: true, MinRuns: 1, MaxRuns: 1, Repo: "starter", Prompts: []Prompt{{ID: "p", Text: "Which print API?"}}}
	opus := map[string]HarnessDefaults{"claude-code": {Model: "claude-opus-5-5", Image: "sax/claude-code", KeyEnv: "ANTHROPIC_API_KEY"}}
	for _, tc := range []struct {
		budget float64
		runs   int
	}{{0.15, 0}, {1, 1}} {
		agent := &fakePickAgent{calls: map[string]int{}, cost: 0.18, answer: func(string, string, int) string { return "Inkhaus." }}
		dir := filepath.Join(t.TempDir(), "pick") // not there yet: no run makes it when none starts
		out, err := RunPicks(context.Background(), io.Discard, PickConfig{RunDir: dir, Harnesses: []string{"claude-code"}, Modes: []string{"search"},
			Defaults: opus, Product: acmeish, Studies: []Study{st}, Budget: tc.budget, Parallel: 1, Classify: stubPickClassifier, Agent: agent.run})
		if len(agent.seen) != tc.runs {
			t.Fatalf("$%.2f: %d runs, want %d (%v)", tc.budget, len(agent.seen), tc.runs, err)
		}
		if tc.runs == 0 {
			wantCapStopped(t, err)
			// No run, so no cell in pick.json: the error says why (printed by the command).
			if out.SpentUSD != 0 || len(out.Cells) != 0 || !strings.Contains(err.Error(), "less than a run is expected to cost") {
				t.Fatalf("spent $%.2f, %d cells: %v", out.SpentUSD, len(out.Cells), err)
			}
			if _, err := os.Stat(filepath.Join(dir, "pick.json")); err != nil {
				t.Fatal(err)
			}
		} else if err != nil {
			t.Fatalf("$%.2f: %v", tc.budget, err)
		}
	}
	if typical := PickRunTypicalUSD(price.Default()["claude-opus-5-5"], "search", false, true); typical < 0.15 || typical > 0.25 {
		t.Errorf("a typical Opus search run: $%.4f", typical)
	}
}

// A study without a starter repository expects a smaller search run (about $0.14 on Opus 5.5 against
// $0.23 with one), so with $0.20 left its first run starts where the same study with a repository's
// doesn't.
func TestPickFirstRunExpectedByRepo(t *testing.T) {
	opus := map[string]HarnessDefaults{"claude-code": {Model: "claude-opus-5-5", Image: "sax/claude-code", KeyEnv: "ANTHROPIC_API_KEY"}}
	for _, tc := range []struct {
		repo string
		runs int
	}{{"", 1}, {"starter", 0}} {
		st := Study{ID: "s", Peers: acmePeers, PlainTwin: true, MinRuns: 1, MaxRuns: 1, Repo: tc.repo, Prompts: []Prompt{{ID: "p", Text: "Which print API?"}}}
		agent := &fakePickAgent{calls: map[string]int{}, cost: 0.01, answer: func(string, string, int) string { return "Inkhaus." }}
		_, err := RunPicks(context.Background(), io.Discard, PickConfig{RunDir: t.TempDir(), Harnesses: []string{"claude-code"}, Modes: []string{"search"},
			Defaults: opus, Product: acmeish, Studies: []Study{st}, Budget: 0.20, Parallel: 1, Classify: stubPickClassifier, Agent: agent.run})
		if len(agent.seen) != tc.runs {
			t.Errorf("repo %q: %d runs, want %d (%v)", tc.repo, len(agent.seen), tc.runs, err)
		}
	}
}

// A run too dear for what's left stops its own cell, not the others under the same cap: Claude
// Code's Opus search cell with a starter repository (about $0.23 a run, its searches included)
// stops with $0.17 left, Codex's cheaper one (about $0.13) still runs.
func TestPickExpectedStopIsPerCell(t *testing.T) {
	st := Study{ID: "s", Peers: acmePeers, PlainTwin: true, MinRuns: 1, MaxRuns: 1, Repo: "starter", Prompts: []Prompt{{ID: "p", Text: "Which print API?"}}}
	defs := map[string]HarnessDefaults{
		"claude-code": {Model: "claude-opus-5-5", Image: "sax/claude-code", KeyEnv: "ANTHROPIC_API_KEY"},
		"codex":       {Model: "gpt-6.2-sol", Image: "sax/codex", KeyEnv: "CODEX_API_KEY"},
	}
	agent := &fakePickAgent{calls: map[string]int{}, cost: 0.01, answer: func(string, string, int) string { return "Inkhaus." }}
	out, err := RunPicks(context.Background(), io.Discard, PickConfig{RunDir: t.TempDir(), Harnesses: []string{"claude-code", "codex"}, Modes: []string{"search"},
		Defaults: defs, Product: acmeish, Studies: []Study{st}, Budget: 0.17, Parallel: 1, Classify: stubPickClassifier, Agent: agent.run})
	wantCapStopped(t, err)
	if len(agent.seen) != 1 || agent.seen[0].Harness != "codex" {
		t.Fatalf("%d runs, want Codex's alone: %+v", len(agent.seen), agent.seen)
	}
	if len(out.Cells) != 1 || strings.Contains(out.Cells[0].Stopped, "expected") || !strings.Contains(err.Error(), "less than a run is expected to cost") {
		t.Errorf("cells %+v: %v", out.Cells, err)
	}
}

// A cap closed because a run's spend was unknown isn't a cap's stop alone: exit 1, not 3.
func TestPickUnknownSpendStopIsFailure(t *testing.T) {
	st := Study{ID: "s", Peers: acmePeers, MinRuns: 3, MaxRuns: 3, Prompts: []Prompt{{ID: "p", Text: "Which print API?"}}}
	agent := func(ctx context.Context, q AgentReq) (Result, error) {
		return Result{Unpriced: "m-x", Record: &rec.Record{Case: q.ID, Harness: rec.Harness{Name: q.Harness, Model: "m-x"},
			Turns: []rec.Turn{{Name: "start", Message: q.Prompt.Text, Reply: "Inkhaus."}}}}, nil
	}
	_, err := RunPicks(context.Background(), io.Discard, PickConfig{RunDir: t.TempDir(), Harnesses: []string{"claude-code"},
		Defaults: harnessDefaults, Product: acmeish, Studies: []Study{st}, Budget: 5, Parallel: 1, Classify: stubPickClassifier, Agent: agent})
	wantRunFailed(t, err)
}

// S2-SA6-6: a pick run with a model call the proxy couldn't meter (HarnessUnmetered, no model
// named) has an unknown spend too: exit 1, not 3.
func TestPickUnmeteredSpendStopIsFailure(t *testing.T) {
	st := Study{ID: "s", Peers: acmePeers, MinRuns: 3, MaxRuns: 3, Prompts: []Prompt{{ID: "p", Text: "Which print API?"}}}
	agent := func(ctx context.Context, q AgentReq) (Result, error) {
		return Result{Record: &rec.Record{Case: q.ID, Harness: rec.Harness{Name: q.Harness, Model: "m-x"}, HarnessUnmetered: 1,
			Turns: []rec.Turn{{Name: "start", Message: q.Prompt.Text, Reply: "Inkhaus."}}}}, nil
	}
	_, err := RunPicks(context.Background(), io.Discard, PickConfig{RunDir: t.TempDir(), Harnesses: []string{"claude-code"},
		Defaults: harnessDefaults, Product: acmeish, Studies: []Study{st}, Budget: 5, Parallel: 1, Classify: stubPickClassifier, Agent: agent})
	wantRunFailed(t, err)
}

// Task runs: the suite's budget alone stopping runs (spent, and a run stopped at it with its spend
// known) is a CapStopped; a run not made for another reason beside it, or an unknown spend, keeps
// it a RunFailed. RunChosen (a selection's one run a case) likewise.
func TestRunsCapStopped(t *testing.T) {
	stopped := func(cost float64, how string, unpriced string) RunFunc {
		return func(ctx context.Context, q RunReq) (Result, error) {
			res, err := fakeRun(func(RunReq) bool { return true }, cost)(ctx, q)
			if q.BudgetSet && cost > q.BudgetLeft {
				res.Record.Stopped, res.Record.Incomplete = how, how+": the run spent past what was left"
			}
			if unpriced == "unmetered" {
				// A model call the proxy couldn't meter, in a record that names no model for it.
				res.Record.HarnessUnmetered = 1
				return res, err
			}
			res.Record.AgentUnpriced, res.Unpriced = unpriced, unpriced
			return res, err
		}
	}
	for _, tc := range []struct {
		name     string
		run      RunFunc
		capOnly  bool
		repeated bool
	}{
		{"cap alone", stopped(1.5, "suite budget", ""), true, true},
		{"cap alone, selection", stopped(1.5, "suite budget", ""), true, false},
		{"another stop", stopped(1.5, "timeout-like", ""), false, true},
		{"unknown spend", stopped(1.5, "suite budget", "gpt-x"), false, true},
		{"an unmetered call", stopped(1.5, "suite budget", "unmetered"), false, true},
		{"an unmetered call, selection", stopped(1.5, "suite budget", "unmetered"), false, false},
	} {
		var b bytes.Buffer
		var err error
		if tc.repeated {
			s := suiteOf(2, "a")
			err = RunRepeatsChosen(context.Background(), &b, s, Chosen{Run: all(s)}, t.TempDir(), Plan{N: 4}, "", tc.run)
		} else {
			s := suiteOf(2, "a", "b", "c")
			err = RunChosen(context.Background(), &b, s, Chosen{Run: all(s)}, t.TempDir(), "claude-code", "", tc.run)
		}
		var cs *CapStopped
		var rf *RunFailed
		if got := errors.As(err, &cs); got != tc.capOnly || (!tc.capOnly && !errors.As(err, &rf)) {
			t.Errorf("%s: err %v (CapStopped %v), want CapStopped %v:\n%s", tc.name, err, got, tc.capOnly, b.String())
		}
	}
}
