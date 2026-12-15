package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/measure"
	"github.com/standardax/sax/internal/price"
	"github.com/standardax/sax/internal/suite"
)

// A -prices table that adds or changes a price runs only with -confirm-prices given its notice's
// code: without it (or with another code) run, fix and pick exit 2 before anything runs, printing
// the notice; -estimate-only prints it and the estimate; the right code runs and says so. A table
// repeating sax's own prices needs no code, -confirm-prices alone is refused, and so is either
// flag given twice.
func TestCustomPricesNeedConfirmation(t *testing.T) {
	dir := t.TempDir()
	custom := filepath.Join(dir, "custom.json")
	if err := os.WriteFile(custom, []byte(`{"gpt-mini-x": {"input": 0.75, "output": 4.5}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	same := filepath.Join(dir, "same.json")
	if err := os.WriteFile(same, []byte(`{"gpt-6.2-sol": {"input": 2.00, "cached_input": 0.10, "output": 10.00}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := price.ReadCustomFile(custom)
	if err != nil || c.Code == "" {
		t.Fatalf("%+v %v", c, err)
	}
	s := &suite.Suite{Cases: []suite.CaseInfo{{CaseMeta: measure.CaseMeta{ID: "a/x", LimitUSD: 1}}}}
	for _, cmd := range []string{"run", "fix"} {
		for _, tc := range []struct {
			args   []string
			code   int
			stderr string
		}{
			{[]string{"-prices", custom}, 2, "this command needs -confirm-prices"},
			{[]string{"-prices", custom, "-confirm-prices", "00000000"}, 2, `-confirm-prices "00000000" isn't this table's`},
			{[]string{"-prices", custom, "-estimate-only"}, 0, "CUSTOM PRICE NOTICE"},
			{[]string{"-prices", custom, "-confirm-prices", c.Code, "-estimate-only"}, 0, "CUSTOM PRICES " + c.Code},
			{[]string{"-prices", same, "-estimate-only"}, 0, ""},
			{[]string{"-prices", same, "-confirm-prices", "x", "-estimate-only"}, 2, "nothing to confirm"},
			{[]string{"-confirm-prices", c.Code, "-estimate-only"}, 2, "-confirm-prices goes with -prices"},
			{[]string{"-prices", custom, "-prices", same, "-estimate-only"}, 2, "-prices given twice"},
			{[]string{"-prices", custom, "-confirm-prices", c.Code, "-confirm-prices", c.Code, "-estimate-only"}, 2, "-confirm-prices given twice"},
		} {
			args := append([]string{cmd, "-case", "a/x"}, tc.args...)
			if cmd == "fix" {
				args = append(args, "-run-dir", filepath.Join(dir, "fix"))
			}
			code, _, stderr := captured(t, func() int { return Main(args, s) })
			if cmd == "fix" && tc.code == 0 && strings.Contains(stderr, "fix needs a candidate") {
				code = 0 // past the price check, refused for what it's missing
			}
			if code != tc.code || !strings.Contains(stderr, tc.stderr) {
				t.Errorf("%v: exit %d, stderr %q; want %d and %q", args, code, stderr, tc.code, tc.stderr)
			}
			if tc.code == 2 && strings.Contains(stderr, "estimate:") {
				t.Errorf("%v: refused after its estimate: %q", args, stderr)
			}
			if tc.stderr == "this command needs -confirm-prices" && !strings.Contains(stderr, "gpt-mini-x: not in sax's table") {
				t.Errorf("%v: the refusal shows no notice: %q", args, stderr)
			}
		}
	}
	code, _, stderr := captured(t, func() int { return Main([]string{"pick", "-prices", custom}, &suite.Suite{}) })
	if code != 2 || !strings.Contains(stderr, "-confirm-prices") {
		t.Errorf("pick: exit %d, stderr %q", code, stderr)
	}
}

// The table is read once: a file rewritten after the check changes no price the command uses.
func TestPinnedPricesIgnoreRewrites(t *testing.T) {
	path := filepath.Join(t.TempDir(), "p.json")
	if err := os.WriteFile(path, []byte(`{"gpt-mini-x": {"input": 1, "output": 2}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := price.ReadCustomFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var stderr strings.Builder
	pinned, _, ok := pinPrices(path, c.Code, false, &stderr)
	if !ok {
		t.Fatalf("refused: %s", stderr.String())
	}
	if err := os.WriteFile(path, []byte(`{"gpt-mini-x": {"input": 0.001, "output": 0.001}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	o := RunOptions{PricesFile: path, Prices: pinned}
	tab, err := o.Prices.TableOr(o.PricesFile)
	if err != nil || tab["gpt-mini-x"].Input != 1 {
		t.Errorf("the rewritten file was read: %+v %v", tab["gpt-mini-x"], err)
	}
}

// An unpriced judge model is refused before a capped run starts; an uncapped run, or a priced
// model, isn't.
func TestRefuseUnpricedJudge(t *testing.T) {
	prices := price.Default()
	if err := refuseUnpricedJudge("a/x", true, JudgeChoice{Model: "judge-x"}, prices); err == nil || !strings.Contains(err.Error(), "judge's model judge-x") {
		t.Errorf("unpriced judge: %v", err)
	}
	if err := refuseUnpricedJudge("a/x", true, JudgeChoice{Model: "claude-opus-5-5", Fast: "anthropic", FastModel: "fast-x"}, prices); err == nil {
		t.Error("an unpriced first-pass model ran")
	}
	if err := refuseUnpricedJudge("a/x", true, JudgeChoice{Model: "claude-opus-5-5", FastModel: "fast-x"}, prices); err != nil {
		t.Errorf("a first-pass model with no escalation: %v", err)
	}
	if err := refuseUnpricedJudge("a/x", false, JudgeChoice{Model: "judge-x"}, prices); err != nil {
		t.Errorf("uncapped: %v", err)
	}
	if err := refuseUnpricedJudge("a/x", true, JudgeChoice{Model: "claude-opus-5-5"}, prices); err != nil {
		t.Errorf("priced: %v", err)
	}
}
