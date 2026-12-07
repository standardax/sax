package measure

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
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
	PrintRunEstimate(&w, s, RunEstimateConfig{Cases: []int{0, 1, 2}, Harnesses: []string{"claude-code"}, RunsEach: 2, History: []string{hist}})
	got := w.String()
	for _, want := range []string{"at most 6 runs (3 cases × 1 harness × 2)", "about $2.40 for 2 of 3 cells, priced from the history (1) and Limits.USD (1)",
		"unknown for x/c on claude-code", "the suite's Budget stops runs at $5.00"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in %q", want, got)
		}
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
		b, _ := json.Marshal(pickRun{SchemaVersion: 3, Study: "s", Prompt: "p", Harness: "claude-code", Mode: modePlain, CostUSD: usd})
		if err := os.WriteFile(filepath.Join(dir, "classification.json"), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	st := Study{ID: "s", MinRuns: 2, MaxRuns: 4, MaxUSD: 10}
	cells := []*pickCellRun{{st: st, harness: "claude-code", mode: modePlain}, {st: st, harness: "codex", mode: modePlain}}
	var w bytes.Buffer
	printPickEstimate(&w, cells, []string{hist}, 0)
	got := w.String()
	for _, want := range []string{"estimate, pick s: 4 to 8 runs", "about $2.00 to $4.00 for the 1 of 2 cells the history prices", "capped by its MaxUSD $10.00"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in %q", want, got)
		}
	}
	w.Reset()
	printPickEstimate(&w, cells[1:], nil, 3)
	if got := w.String(); !strings.Contains(got, "cost unknown") || !strings.Contains(got, "the suite's Budget $3.00") {
		t.Errorf("no history: %q", got)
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
