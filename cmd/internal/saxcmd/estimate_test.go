package saxcmd

import (
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/standardax/sax/checkconfig"
	"github.com/standardax/sax/internal/measure"
)

// Earlier runs price a run only when they ran its model: a folder last run on a cheap model
// doesn't lower the estimate for a dearer one, which is priced at a typical run instead. A run
// with no model asked for runs the harness's default, else the one it's known to choose (Codex's),
// and a record's date suffix or provider prefix doesn't make it another model.
func TestHistoryByModel(t *testing.T) {
	c, err := LoadConfig(examplePath)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	write := func(rel, file, body string) {
		d := filepath.Join(dir, rel)
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d, file), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("keyless/use_x/claude-code/0", "record.json", `{"schema_version":4,"case":"use/x","harness":{"name":"claude-code","model":"cheap-model"},"agent_usd":0.001,"judge_usd":0.001}`)
	write("keyless/use_x/codex/0", "record.json", `{"schema_version":4,"case":"use/x","harness":{"name":"codex","model":"cheap-model"},"agent_usd":0.001,"judge_usd":0.001}`)
	write("keyless/use_x/codex/1", "record.json", `{"schema_version":4,"case":"use/x","harness":{"name":"codex","model":"openai:`+measure.RunModel("codex", "")+`"},"agent_usd":0.5,"judge_usd":0.001}`)
	write("keyless/use_x/agy/0", "record.json", `{"schema_version":4,"case":"use/x","harness":{"name":"agy","model":"`+measure.RunModel("agy", "")+`-20261001"},"agent_usd":0.5,"judge_usd":0.001}`)
	write("pick/s/p/claude-code/search/0", "classification.json", `{"schema_version":4,"study":"s","harness":"claude-code","model":"cheap-model","mode":"search","cost_usd":0.001,"agent_usd":0.001}`)
	rs, err := walkRuns(dir)
	if err != nil {
		t.Fatal(err)
	}
	h := checkconfig.HistoryOf(rs)
	k := len(c.Pick.Prompts) * max(c.Pick.Runs, 5)
	for _, model := range []string{"claude-opus-5-5", ""} { // "": Claude Code's default
		if e := estimateWith(c, []string{"claude-code"}, []string{modeKeyless}, true, h, "", map[string]string{"claude-code": model}); e.FromHistory != 0 {
			t.Errorf("%q: priced from a cheaper model's runs: %+v", model, e)
		}
	}
	if e := estimateWith(c, []string{"claude-code"}, []string{modeKeyless}, true, h, "", map[string]string{"claude-code": "cheap-model"}); e.FromHistory != 1+k {
		t.Errorf("the same model's runs: %+v", e)
	}
	for _, hn := range []string{"codex", "agy"} {
		if e := estimateWith(c, []string{hn}, []string{modeKeyless}, false, h, "", nil); e.FromHistory != 1 || math.Abs(e.Tasks-0.501) > 1e-9 {
			t.Errorf("%s's own model: %+v", hn, e)
		}
	}
}

// Pick history prices only the agent, from earlier runs with the follow-up as configured; the
// classifying is priced at today's classifier whatever the history (a dearer one raises it).
func TestPickHistoryFollowupAndClassifier(t *testing.T) {
	c, err := LoadConfig(examplePath)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	write := func(rel, body string) {
		d := filepath.Join(dir, rel)
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d, "classification.json"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("pick/s/p/claude-code/search/0", `{"schema_version":4,"study":"s","harness":"claude-code","model":"m","mode":"search","cost_usd":0.35,"agent_usd":0.3,"judge_usd":0.05}`)
	write("pick/s/p/claude-code/search/1", `{"schema_version":4,"study":"s","harness":"claude-code","model":"m","mode":"search","cost_usd":0.7,"agent_usd":0.6,"judge_usd":0.1,"followup":"compared","followup_usd":0.3}`)
	write("pick/s/p/claude-code/search/2", `{"schema_version":4,"study":"s","harness":"claude-code","model":"m","mode":"search","cost_usd":0.5,"agent_usd":0.5,"judge_unpriced":"made-up"}`)
	rs, err := walkRuns(dir)
	if err != nil {
		t.Fatal(err)
	}
	h := checkconfig.HistoryOf(rs)
	k := float64(len(c.Pick.Prompts) * max(c.Pick.Runs, 5))
	models := map[string]string{"claude-code": "m"}
	c.Pick.Followup = false
	e := estimateWith(c, []string{"claude-code"}, nil, true, h, "claude-sonnet-5-6", models)
	if math.Abs(e.PickHistory-k*0.4) > 1e-9 || e.PickClassifier <= 0 {
		t.Errorf("no follow-up: history $%.4f, classifier $%.4f", e.PickHistory, e.PickClassifier)
	}
	if dearer := estimateWith(c, []string{"claude-code"}, nil, true, h, "claude-opus-5-5", models); dearer.Total() <= e.Total() || dearer.PickHistory != e.PickHistory {
		t.Errorf("a dearer classifier: $%.4f, not above $%.4f", dearer.Total(), e.Total())
	}
	c.Pick.Followup = true
	if e := estimateWith(c, []string{"claude-code"}, nil, true, h, "claude-sonnet-5-6", models); math.Abs(e.PickHistory-k*0.6) > 1e-9 {
		t.Errorf("follow-up: history $%.4f", e.PickHistory)
	}
	if strings.Contains(e.Parts(), "agents $0.00") {
		t.Errorf("parts %q", e.Parts())
	}
}

// estimateWith is c's estimate of one run per task on harnesses, read from earlier runs h, with
// the classifier classifier (none: "") at sax's built-in prices.
func estimateWith(c *Config, harnesses, modes []string, pick bool, h checkconfig.History, classifier string, models map[string]string) checkconfig.Estimate {
	return c.Estimate(checkconfig.EstimateInput{Harnesses: harnesses, Runs: 1, Modes: modes, Pick: pick, History: h,
		Classifier: checkconfig.Classifier{Model: classifier}, Models: models})
}
