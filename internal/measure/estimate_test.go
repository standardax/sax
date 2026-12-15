package measure

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/verdict"
)

// run prints its estimate before running: the history's median per case and harness, else the
// case's Limits.USD, else unknown, times the most runs; and the suite's Budget.
func TestPrintRunEstimate(t *testing.T) {
	hist := t.TempDir()
	for i, usd := range []float64{0.10, 0.30, 0.20} {
		writeRun(t, filepath.Join(hist, "a", "claude-code", string(rune('0'+i))), rec.Record{Case: "x/a", Harness: rec.Harness{Name: "claude-code", Model: "m"},
			CostUSD: usd, AgentUSD: usd}, &verdict.Run{})
	}
	s := Suite{Cases: []CaseMeta{{ID: "x/a"}, {ID: "x/b", LimitUSD: 1}, {ID: "x/c"}}, Budget: 5}
	var w bytes.Buffer
	PrintRunEstimate(&w, s, RunEstimateConfig{Cases: []int{0, 1, 2}, Harnesses: []string{"claude-code"}, Models: map[string]string{"claude-code": "m"}, RunsEach: 2, History: []string{hist}})
	got := w.String()
	for _, want := range []string{"at most 6 runs (3 cases × 1 harness × 2)", "about $2.40 for 2 of 3 cells, priced from the history (1) and Limits.USD (1)",
		"unknown for x/c on claude-code", "the suite's Budget stops runs at $5.00"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in %q", want, got)
		}
	}
	// Priced from Limits.USD alone, the figure is the most the runs can spend.
	w.Reset()
	PrintRunEstimate(&w, s, RunEstimateConfig{Cases: []int{1}, Harnesses: []string{"claude-code", "codex"}, RunsEach: 2})
	if got := w.String(); !strings.Contains(got, "at most 4 runs (1 case × 2 harnesses × 2), up to $4.00 at each run's Limits.USD") {
		t.Errorf("Limits.USD alone: %q", got)
	}
	// The estimate names the model each harness runs: the one asked for, else its default, else
	// (Cursor) its account's.
	if got := w.String(); !strings.Contains(got, "; models: Claude Code claude-sonnet-5-5, Codex gpt-6.2-sol\n") {
		t.Errorf("models: %q", got)
	}
	w.Reset()
	PrintRunEstimate(&w, s, RunEstimateConfig{Cases: []int{1}, Harnesses: []string{"cursor"}, Models: map[string]string{"codex": "x"}, RunsEach: 1})
	if got := w.String(); !strings.HasSuffix(got, "; model: Cursor its account's default\n") {
		t.Errorf("Cursor's model: %q", got)
	}
	w.Reset()
	PrintRunEstimate(&w, s, RunEstimateConfig{Cases: []int{1, 2}, Harnesses: []string{"claude-code"}, RunsEach: 1})
	if got := w.String(); !strings.Contains(got, "up to $1.00 for 1 of 2 cells at each run's Limits.USD; unknown for x/c") {
		t.Errorf("Limits.USD and unknown: %q", got)
	}
	// Another model's runs don't price this one.
	w.Reset()
	PrintRunEstimate(&w, s, RunEstimateConfig{Cases: []int{0}, Harnesses: []string{"claude-code"}, Models: map[string]string{"claude-code": "other"}, RunsEach: 1, History: []string{hist}})
	if !strings.Contains(w.String(), "unknown for x/a") {
		t.Errorf("other model: %q", w.String())
	}
}

// pick prints its estimate per study before running: the runs its cells may make and their cost
// from the history's pick runs, with its caps.
func TestPrintPickEstimate(t *testing.T) {
	hist := t.TempDir()
	for i, usd := range []float64{0.5, 1.5} {
		dir := filepath.Join(hist, "s", "p", "claude-code", "plain", string(rune('0'+i)))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		b, _ := json.Marshal(pickRun{SchemaVersion: 4, Study: "s", Prompt: "p", Harness: "claude-code", Model: "claude-sonnet-5-5", Mode: modePlain, CostUSD: usd})
		if err := os.WriteFile(filepath.Join(dir, "classification.json"), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	st := Study{ID: "s", MinRuns: 2, MaxRuns: 4, MaxUSD: 10}
	cells := []*pickCellRun{{st: st, harness: "claude-code", mode: modePlain}, {st: st, harness: "codex", mode: modePlain}}
	var w bytes.Buffer
	printPickEstimate(&w, cells, []string{hist}, 0, nil)
	got := w.String()
	for _, want := range []string{"estimate, pick s: 4 to 8 runs", "about $2.00 to $4.00 for the 1 of 2 cells the history prices", "capped by its MaxUSD $10.00"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in %q", want, got)
		}
	}
	w.Reset()
	printPickEstimate(&w, cells[1:], nil, 3, nil)
	if got := w.String(); !strings.Contains(got, "cost unknown") || !strings.Contains(got, "the suite's Budget $3.00") {
		t.Errorf("no history: %q", got)
	}
}

// Without history, a cell is priced in the line at a typical run (agent and classifier), as
// sax-check's estimate and the pick's admission are, and the line says so; a cell with no typical
// figure (a memory baseline, a model or classifier with no price) stays unknown. What pick returns
// for its cap check is the history's part alone, with unknown set, as before.
func TestPrintPickEstimateTypical(t *testing.T) {
	st := Study{ID: "s", MinRuns: 2, MaxRuns: 4}
	search := []*pickCellRun{{st: st, harness: "claude-code", mode: modeSearch}, {st: st, harness: "codex", mode: modeSearch}}
	typical := func(c *pickCellRun) float64 {
		if c.mode == modeMemory {
			return 0
		}
		return 0.1
	}
	var w bytes.Buffer
	usd, unknown := printPickEstimate(&w, search, nil, 3, typical)
	if got := w.String(); usd != 0 || !unknown || !strings.Contains(got, "about $0.40 to $0.80 at a typical run of each mode (no runs of the study in the history)") {
		t.Errorf("all typical: $%v, unknown %v: %q", usd, unknown, got)
	}
	w.Reset()
	cells := append(search, &pickCellRun{st: st, harness: "claude-code", mode: modeMemory})
	usd, unknown = printPickEstimate(&w, cells, nil, 3, typical)
	if got := w.String(); usd != 0 || !unknown || !strings.Contains(got, "about $0.40 to $0.80 at a typical run for 2 of 3 cells (no runs of the study in the history)") {
		t.Errorf("typical and unknown: $%v, unknown %v: %q", usd, unknown, got)
	}
	// History prices one cell, a typical run the other: the line has both, the return the history's.
	hist := t.TempDir()
	dir := filepath.Join(hist, "s", "p", "claude-code", "search", "0")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(pickRun{SchemaVersion: 4, Study: "s", Prompt: "p", Harness: "claude-code", Model: "claude-sonnet-5-5-20261001", Mode: modeSearch, CostUSD: 0.5})
	if err := os.WriteFile(filepath.Join(dir, "classification.json"), b, 0o644); err != nil {
		t.Fatal(err)
	}
	w.Reset()
	usd, unknown = printPickEstimate(&w, search, []string{hist}, 3, typical)
	if got := w.String(); usd != 2 || !unknown || !strings.Contains(got, "about $1.00 to $2.00 for the 1 of 2 cells the history prices, and $0.20 to $0.40 at a typical run for 1") {
		t.Errorf("history and typical: $%v, unknown %v: %q", usd, unknown, got)
	}
}

// pick -estimate-only prices a cell without history at a typical run: Codex with no model asked
// for (it chooses its own) at the one it's known to choose, and a classifier with no price leaves
// the cells unknown rather than priced at $0 for classifying.
func TestPickEstimateOnlyTypical(t *testing.T) {
	st := Study{ID: "s", Segment: "indie authors", Peers: acmePeers, MinRuns: 1, MaxRuns: 1, Prompts: []Prompt{{ID: "p", Text: "Which print API should I use?"}}}
	defs := map[string]HarnessDefaults{"codex": {Image: "sax/codex", KeyEnv: "CODEX_API_KEY"}}
	for _, tc := range []struct{ judge, want string }{{"", "at a typical run of each mode"}, {"made-up-model", "cost unknown"}} {
		var w bytes.Buffer
		_, err := RunPicks(context.Background(), &w, PickConfig{RunDir: t.TempDir(), Harnesses: []string{"codex"}, Modes: []string{"search"}, Defaults: defs,
			Product: acmeish, Studies: []Study{st}, Parallel: 1, Agent: (&fakePickAgent{calls: map[string]int{}}).run, ClassifierProvider: "anthropic", ClassifierModel: tc.judge,
			Cost: CostCheck{EstimateOnly: true}})
		if !errors.Is(err, ErrEstimateOnly) || !strings.Contains(w.String(), tc.want) {
			t.Errorf("judge %q: %v: %q", tc.judge, err, w.String())
		}
	}
}

// The refusal past a spending cap: under it or with no cap, start; over it, refuse (a
// *CostRefused, which the command exits 3 on) unless -yes or a person confirms; an unknown part
// of the estimate can't be checked, so it's refused under a cap.
func TestCostCheck(t *testing.T) {
	var w bytes.Buffer
	if err := (CostCheck{}).Allow(&w, 100, false); err != nil {
		t.Error("no cap refused:", err)
	}
	if err := (CostCheck{MaxUSD: 5}).Allow(&w, 4.99, false); err != nil {
		t.Error("under the cap refused:", err)
	}
	err := (CostCheck{MaxUSD: 5}).Allow(&w, 12, false)
	var cr *CostRefused
	if !errors.As(err, &cr) || cr.EstimateUSD != 12 || cr.MaxUSD != 5 || !strings.Contains(err.Error(), "-yes") {
		t.Errorf("over the cap: %v", err)
	}
	if err := (CostCheck{MaxUSD: 5, Yes: true}).Allow(&w, 12, false); err != nil {
		t.Error("-yes refused:", err)
	}
	asked := ""
	if err := (CostCheck{MaxUSD: 5, Confirm: func(q string) bool { asked = q; return true }}).Allow(&w, 12, false); err != nil || !strings.Contains(asked, "$12.00") {
		t.Errorf("confirmed: %v, asked %q", err, asked)
	}
	if err := (CostCheck{MaxUSD: 5, Confirm: func(string) bool { return false }}).Allow(&w, 12, false); err == nil {
		t.Error("declined, yet allowed")
	}
	// An unknown part can't be checked against a cap: refused, unless -yes or confirmed.
	err = (CostCheck{MaxUSD: 5}).Allow(&w, 1, true)
	if !errors.As(err, &cr) || !cr.Unknown || !strings.Contains(err.Error(), "unknown") {
		t.Errorf("unknown part under a cap: %v", err)
	}
	w.Reset()
	if err := (CostCheck{MaxUSD: 5, Yes: true}).Allow(&w, 1, true); err != nil || !strings.Contains(w.String(), "couldn't be checked") {
		t.Errorf("unknown part with -yes: %v %q", err, w.String())
	}
	if err := (CostCheck{}).Allow(&w, 1, true); err != nil {
		t.Errorf("unknown part with no cap: %v", err)
	}
	// -max-usd 0: nothing paid may run; nothing to pay for may.
	err = (CostCheck{Capped: true}).Allow(&w, 0.5, false)
	if !errors.As(err, &cr) || !strings.Contains(err.Error(), "-max-usd 0 lets nothing paid run") {
		t.Errorf("-max-usd 0 over $0.50: %v", err)
	}
	if err := (CostCheck{Capped: true}).Allow(&w, 0, false); err != nil {
		t.Errorf("-max-usd 0 with nothing to pay for: %v", err)
	}
	if err := (CostCheck{Capped: true}).Allow(&w, 0, true); !errors.As(err, &cr) || !cr.Unknown {
		t.Errorf("-max-usd 0 with an unknown estimate: %v", err)
	}
	// A Budget bounds an unknown estimate: its most is the Budget, checked against the cap.
	if err := (CostCheck{MaxUSD: 5, Bound: 4}).Allow(&w, 1, true); err != nil {
		t.Errorf("unknown part bounded by a $4 Budget under -max-usd 5: %v", err)
	}
	if err := (CostCheck{MaxUSD: 5, Bound: 6}).Allow(&w, 1, true); !errors.As(err, &cr) || cr.Unknown || cr.EstimateUSD != 6 {
		t.Errorf("unknown part bounded by a $6 Budget under -max-usd 5: %v", err)
	}
	// -max-usd 0 is absolute: neither -yes nor a terminal's yes starts paid or unknown work.
	for _, c := range []struct {
		est     float64
		unknown bool
		bound   float64
	}{{1, false, 0}, {0, true, 0}, {0.5, true, 0}, {0, true, 3}} {
		if err := (CostCheck{Capped: true, Yes: true, Bound: c.bound}).Allow(&w, c.est, c.unknown); !errors.As(err, &cr) || strings.Contains(err.Error(), "Pass -yes") {
			t.Errorf("-max-usd 0 -yes, %+v: %v", c, err)
		}
		if err := (CostCheck{Capped: true, Bound: c.bound, Confirm: func(string) bool { return true }}).Allow(&w, c.est, c.unknown); !errors.As(err, &cr) {
			t.Errorf("-max-usd 0 confirmed, %+v: %v", c, err)
		}
	}
	if err := (CostCheck{Capped: true, Yes: true}).Allow(&w, 0, false); err != nil {
		t.Errorf("-max-usd 0 -yes with nothing to pay for: %v", err)
	}
	// A Budget bounds only the unknown part: a known part over it stays the estimate's most.
	if err := (CostCheck{MaxUSD: 10, Capped: true, Bound: 5}).Allow(&w, 20, true); !errors.As(err, &cr) || cr.EstimateUSD != 20 || cr.Unknown || !cr.Bounded {
		t.Errorf("known $20 plus an unknown part, Budget $5, -max-usd 10: %v", err)
	}
	if err := (CostCheck{MaxUSD: 5, Capped: true, Bound: 100}).Allow(&w, 1, true); !errors.As(err, &cr) || cr.EstimateUSD != 100 || !strings.Contains(err.Error(), "Budget bounds it") {
		t.Errorf("unknown part, Budget $100, -max-usd 5: %v", err)
	}
	// -estimate-only stops after the estimate, cap or none.
	if err := (CostCheck{EstimateOnly: true}).Allow(&w, 0, false); !errors.Is(err, ErrEstimateOnly) {
		t.Errorf("-estimate-only: %v", err)
	}
}

// fix refuses before its first run when the estimate's most is over the cap: no folder is
// claimed and no run made; with -yes it runs.
func TestFixRefusedForCost(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "fix")
	runs := 0
	run := func(ctx context.Context, q RunReq) (Result, error) {
		runs++
		return Result{Record: &rec.Record{Case: "use/x", Harness: rec.Harness{Name: "claude-code"}}}, nil
	}
	cfg := FixConfig{Case: CaseMeta{ID: "use/x", LimitUSD: 2}, Dir: dir, N: 10, Harness: "claude-code", Shims: []json.RawMessage{[]byte(`{}`)},
		Cost: CostCheck{MaxUSD: 5}, git: func(string, ...string) (string, error) { return "", errors.New("no git") }}
	var w bytes.Buffer
	_, err := Fix(context.Background(), &w, cfg, run)
	var cr *CostRefused
	if !errors.As(err, &cr) || cr.EstimateUSD != 42 {
		t.Fatalf("not refused for cost: %v\n%s", err, w.String())
	}
	if runs != 0 {
		t.Errorf("%d runs made", runs)
	}
	if _, err := os.Stat(dir); err == nil {
		t.Error("the fix folder was made")
	}
	cfg.Cost.Yes, cfg.N = true, 1
	if _, err := Fix(context.Background(), &w, cfg, run); err != nil || runs == 0 {
		t.Errorf("-yes: %v, %d runs", err, runs)
	}
}

// fix with an unknown estimate (no Limits.USD, no history) is refused under a cap, and
// -estimate-only stops it after the estimate; neither claims the folder.
func TestFixUnknownEstimateAndEstimateOnly(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "fix")
	runs := 0
	run := func(ctx context.Context, q RunReq) (Result, error) {
		runs++
		return Result{Record: &rec.Record{Case: "use/x", Harness: rec.Harness{Name: "claude-code"}}}, nil
	}
	cfg := FixConfig{Case: CaseMeta{ID: "use/x"}, Dir: dir, N: 10, Harness: "claude-code", Shims: []json.RawMessage{[]byte(`{}`)},
		Cost: CostCheck{MaxUSD: 5}, git: func(string, ...string) (string, error) { return "", errors.New("no git") }}
	var w bytes.Buffer
	_, err := Fix(context.Background(), &w, cfg, run)
	var cr *CostRefused
	if !errors.As(err, &cr) || !cr.Unknown {
		t.Fatalf("unknown estimate not refused: %v\n%s", err, w.String())
	}
	cfg.Cost = CostCheck{EstimateOnly: true}
	if _, err := Fix(context.Background(), &w, cfg, run); !errors.Is(err, ErrEstimateOnly) {
		t.Fatalf("-estimate-only: %v", err)
	}
	if runs != 0 {
		t.Errorf("%d runs made", runs)
	}
	if _, err := os.Stat(dir); err == nil {
		t.Error("the fix folder was made")
	}
}

// A pick cell is priced from the history's runs of its own model only, as a run's estimate is: a
// study last run on a cheap model doesn't lower the estimate for a dearer one. With no model for
// the harness, its default's runs count.
func TestPrintPickEstimateByModel(t *testing.T) {
	hist := t.TempDir()
	dir := filepath.Join(hist, "s", "p", "claude-code", "plain", "0")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(pickRun{SchemaVersion: 4, Study: "s", Prompt: "p", Harness: "claude-code", Model: "cheap-model", Mode: modePlain, CostUSD: 0.01})
	if err := os.WriteFile(filepath.Join(dir, "classification.json"), b, 0o644); err != nil {
		t.Fatal(err)
	}
	cells := []*pickCellRun{{st: Study{ID: "s", MinRuns: 1, MaxRuns: 1}, harness: "claude-code", mode: modePlain}}
	for model, want := range map[string]float64{"claude-opus-5-5": 0, "cheap-model": 0.01, "anthropic:cheap-model": 0.01, "": 0} {
		var w bytes.Buffer
		cells[0].def.Model = model
		if usd, _ := printPickEstimate(&w, cells, []string{hist}, 0, nil); math.Abs(usd-want) > 1e-9 {
			t.Errorf("%q: $%v, want $%v: %q", model, usd, want, w.String())
		}
	}
}

// Two model names are one model when they differ only by a chat provider prefix or a trailing
// date; a provider/model name keeps its provider, and with no model given the harness's is used.
func TestSameModel(t *testing.T) {
	for _, c := range []struct {
		h, model, recorded string
		want               bool
	}{
		{"chat", "anthropic:claude-x", "claude-x", true},
		{"claude-code", "claude-x", "claude-x-20261001", true},
		{"claude-code", "claude-x", "claude-x-mini", false},
		{"claude-code", "claude-x", "", false},
		{"opencode", "a/model-x", "b/model-x", false},
		{"opencode", "a/model-x", "a/model-x", true},
		{"claude-code", "", RunModel("claude-code", ""), true},
		{"claude-code", "", "cheap-model", false},
	} {
		if got := SameModel(c.h, c.model, c.recorded); got != c.want {
			t.Errorf("SameModel(%q, %q, %q) = %v", c.h, c.model, c.recorded, got)
		}
	}
}
