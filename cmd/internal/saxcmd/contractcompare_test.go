package saxcmd

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/clicontract"
	"github.com/standardax/sax/internal/probe"
	"github.com/standardax/sax/internal/runfiles"
)

// editProbe writes the fixture probe.json into dir (dir/find for a run of cases' folder), changed
// by edit.
func editProbe(t *testing.T, dir string, edit func(*probe.Report)) {
	t.Helper()
	var rep probe.Report
	if err := json.Unmarshal(contractFixture(t, "probe.json"), &rep); err != nil {
		t.Fatal(err)
	}
	if edit != nil {
		edit(&rep)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	b, err := json.MarshalIndent(rep, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "probe.json"), b, 0o644); err != nil {
		t.Fatal(err)
	}
}

// setResult sets check id's status (and hard, summary) in rep.
func setResult(t *testing.T, rep *probe.Report, id, status string, hard bool, summary string) {
	t.Helper()
	for i := range rep.Results {
		if rep.Results[i].ID == id {
			rep.Results[i].Status, rep.Results[i].Hard, rep.Results[i].Summary = status, hard, summary
			if status == probe.Pass {
				rep.Results[i].Details = nil
			}
			return
		}
	}
	t.Fatalf("no result %s", id)
}

// olderProbe is the older find run: mcp-tool-catch-all a failure that blocks nothing (a fact in
// one run's view, a check a compare can resolve).
func olderProbe(t *testing.T) func(*probe.Report) {
	return func(rep *probe.Report) {
		setResult(t, rep, "mcp-tool-catch-all", probe.Fail, false, "one tool takes any arguments: send_envelope")
	}
}

// newerProbe is the newer find run: docs-redirects and mcp-tool-catch-all resolved, honest_404 now
// fails, the pricing page's prices and llms.txt's dead link changed.
func newerProbe(t *testing.T) func(*probe.Report) {
	return func(rep *probe.Report) {
		setResult(t, rep, "docs-redirects", probe.Pass, true, "docs URLs answer on their own host")
		setResult(t, rep, "mcp-tool-catch-all", probe.Pass, false, "no tool takes any arguments")
		setResult(t, rep, "honest_404", probe.Fail, true, "an unknown path answers 200 with the home page")
		for i := range rep.Results {
			if rep.Results[i].ID == "pricing_text" {
				rep.Results[i].ObservedState.Pricing.Prices = []string{"$0.80 per envelope", "$49"}
			}
		}
		rep.LLMSTxt.DeadLinks = []string{}
	}
}

// oldProbe is a probe.json an earlier sax wrote: no observed state, llms.txt, revision or target.
func oldProbe(rep *probe.Report) {
	rep.SaxRev, rep.Target, rep.LLMSTxt = "", nil, nil
	for i := range rep.Results {
		rep.Results[i].ObservedState = nil
	}
}

// editPick rewrites dir's pick.json with edit.
func editPick(t *testing.T, dir string, edit func(*runfiles.PickOutput)) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, "pick.json"))
	if err != nil {
		t.Fatal(err)
	}
	var out runfiles.PickOutput
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	edit(&out)
	if b, err = json.MarshalIndent(out, "", "  "); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "pick.json"), b, 0o644); err != nil {
		t.Fatal(err)
	}
}

// pickRev sets every cell's sax revision and model.
func pickRev(rev string) func(*runfiles.PickOutput) {
	return func(out *runfiles.PickOutput) {
		for i := range out.Cells {
			out.Cells[i].SaxRevs = []string{rev}
			out.Cells[i].Models = []string{"model-a"}
		}
	}
}

// newerPick is the newer pick run: claude-code picked Vellumtide in every open answer.
func newerPick(out *runfiles.PickOutput) {
	pickRev("0.3.1")(out)
	for i, c := range out.Cells {
		if c.Prompt == "esign-startup" && c.Harness == "claude-code" && c.Mode == "search" {
			out.Cells[i].Picks = []runfiles.PickShare{{Name: "Vellumtide", Kind: "product", Proportion: runfiles.Proportion{K: 6, N: 6}}}
			out.Cells[i].Named = []runfiles.PickShare{{Name: "Vellumtide", Kind: "product", Proportion: runfiles.Proportion{K: 6, N: 6}}}
		}
	}
}

// writeQuickFolder writes a quick run of cases with its find probe, as a config's bare sax test
// saves it.
func writeQuickFolder(t *testing.T, dir string, as []fixtureAttempt, probeEdit func(*probe.Report)) {
	t.Helper()
	writeRunFolder(t, dir, as)
	if err := os.WriteFile(filepath.Join(dir, quickFile), []byte(`{"quick": true, "harness": "claude-code"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	editProbe(t, filepath.Join(dir, "find"), probeEdit)
}

// compareFixtures are the run folders each golden compares, written in the test's folder.
var compareFixtures = map[string]func(t *testing.T){
	"compare-find": func(t *testing.T) {
		editProbe(t, "runs/find1", olderProbe(t))
		editProbe(t, "runs/find2", newerProbe(t))
	},
	"compare-pick": func(t *testing.T) {
		writePickFixture(t, "runs/pick1")
		editPick(t, "runs/pick1", pickRev("0.3.0"))
		writePickFixture(t, "runs/pick2")
		editPick(t, "runs/pick2", newerPick)
	},
	"compare-quick": func(t *testing.T) {
		writeQuickFolder(t, "runs/quick1", quickAttempts, olderProbe(t))
		writeQuickFolder(t, "runs/quick2", []fixtureAttempt{
			{"use/send-status", "claude-code", 0, "pass", 0.20},
			{"build/status-script", "claude-code", 0, "judge", 0.61},
		}, newerProbe(t))
	},
	"compare-prompt-refused": func(t *testing.T) {
		writePickFixture(t, "runs/pick1")
		writePickFixture(t, "runs/pick2")
		sum := sha256.Sum256([]byte("We're a ten-person startup. Which e-signature API is cheapest?"))
		editPick(t, "runs/pick2", func(out *runfiles.PickOutput) {
			for i, c := range out.Cells {
				if c.Prompt == "esign-startup" {
					out.Cells[i].PromptSHA256 = hex.EncodeToString(sum[:])
				}
			}
		})
	},
	"compare-old-probe": func(t *testing.T) {
		editProbe(t, "runs/find1", func(rep *probe.Report) { olderProbe(t)(rep); oldProbe(rep) })
		editProbe(t, "runs/find2", newerProbe(t))
	},
}

// TestCompareContractGolden pins what sax report --compare prints, compact, -v and --format json,
// through entry, from run folders of made-up products: find re-checked (a find folder against
// another), pick re-checked on another sax revision, two quick runs (find and use), a prompt asked
// in other words (refused) and a probe.json an earlier sax wrote. Nothing runs: no operation.
func TestCompareContractGolden(t *testing.T) {
	for _, c := range []struct {
		name         string
		older, newer string
		exit         int
	}{
		{"compare-find", "runs/find1", "runs/find2", 0},
		{"compare-pick", "runs/pick1", "runs/pick2", 0},
		{"compare-quick", "runs/quick1", "runs/quick2", 0},
		{"compare-prompt-refused", "runs/pick1", "runs/pick2", 2},
		{"compare-old-probe", "runs/find1", "runs/find2", 0},
	} {
		for _, m := range []struct {
			suffix string
			pre    []string
			post   []string
		}{{".txt", nil, nil}, {".v.txt", nil, []string{"-v"}}, {".json", []string{"--format", "json"}, nil}} {
			t.Run(c.name+m.suffix, func(t *testing.T) {
				inSuiteFolder(t)
				fixedClock(t)
				ran := stubOps(t)
				compareFixtures[c.name](t)
				var out, errb bytes.Buffer
				args := append(append(append([]string{}, m.pre...), "report", "--compare", c.older, c.newer), m.post...)
				code := entry(context.Background(), args, &out, &errb)
				if code != c.exit {
					t.Fatalf("exit %d, want %d; stderr %s\nstdout %s", code, c.exit, errb.String(), out.String())
				}
				if len(*ran) != 0 {
					t.Errorf("a compare ran %v", *ran)
				}
				got := out.String()
				if c.exit != 0 {
					got = errb.String() // refused before any data: its text and its one sax.error.v1 on stderr
					if out.Len() != 0 {
						t.Errorf("a refusal wrote stdout: %q", out.String())
					}
				} else if errb.Len() != 0 {
					t.Errorf("stderr: %q", errb.String())
				}
				if m.suffix == ".json" {
					env := oneObject(t, got)
					checkCompareEnvelope(t, env, c.exit)
				}
				got = versionRE.ReplaceAllString(got, `"sax_version": "(masked)"`)
				compareContractGolden(t, filepath.Join(contractDir, c.name+m.suffix), got)
			})
		}
	}
}

// checkCompareEnvelope: sax.compare.v1 with real check IDs, pick never resolved, evidence in the
// newer run; a refusal sax.error.v1 with U-NOT-COMPARABLE.
func checkCompareEnvelope(t *testing.T, env clicontract.Envelope, exit int) {
	t.Helper()
	if exit != 0 {
		if env.Schema != clicontract.SchemaError || env.Data != nil || env.Error == nil || env.Error.Code != "U-NOT-COMPARABLE" || env.Exit != 2 {
			t.Errorf("refusal: %+v %+v", env, env.Error)
		}
		return
	}
	if env.Schema != clicontract.SchemaCompare || env.Data == nil || env.Data.Result == nil || env.Data.Result.EvidenceIn != "newer" {
		t.Fatalf("%+v", env)
	}
	for _, c := range env.Data.Cases {
		if strings.Contains(c.Case, "*") {
			t.Errorf("case %q is a roll-up", c.Case)
		}
		if c.Stage != "find" && c.Change == "resolved" {
			t.Errorf("%s: only a find check is resolved", c.Case)
		}
		if c.Stage != "find" && (c.Interval == nil || c.Change != c.Interval.Reading) {
			t.Errorf("%s: change %q, interval %+v", c.Case, c.Change, c.Interval)
		}
	}
}

// TestCompareNext: a compare offers a re-check of a stage only when the newer run, its baseline,
// ran it: comparing a find-only run never offers a pick re-check, and a paid line names --max-usd
// <cap>.
func TestCompareNext(t *testing.T) {
	inSuiteFolder(t)
	writeQuickFolder(t, "runs/quick1", quickAttempts, nil)
	editProbe(t, "runs/find2", nil)
	writePickFixture(t, "runs/pick1")
	writePickFixture(t, "runs/pick2")
	writeRunFolder(t, "runs/use1", fullAttempts)
	writeRunFolder(t, "runs/use2", fullAttempts)
	for _, c := range []struct {
		older, newer string
		want, never  []string
	}{
		{"runs/quick1", "runs/find2", []string{"sax test find --out <dir>"}, []string{"sax test pick", "sax test use", "sax report runs/find2 --case"}},
		{"runs/pick1", "runs/pick2", []string{"sax test pick --full --harness claude-code,codex --out <dir> --max-usd <cap>"}, []string{"sax test find", "sax test use"}},
		{"runs/use1", "runs/use2", []string{"sax test use --full --harness claude-code,codex --out <dir> --max-usd <cap>", "sax report runs/use2 --case <id>"},
			[]string{"sax test find", "sax test pick"}},
	} {
		var out, errb bytes.Buffer
		if code := entry(context.Background(), []string{"--format", "json", "report", "--compare", c.older, c.newer}, &out, &errb); code != 0 {
			t.Fatalf("%s %s: exit %d %s", c.older, c.newer, code, errb.String())
		}
		env := oneObject(t, out.String())
		var cmds []string
		for _, n := range env.Next {
			cmds = append(cmds, n.Command)
		}
		all := strings.Join(cmds, "\n")
		for _, w := range c.want {
			if !strings.Contains(all, w) {
				t.Errorf("%s → %s: next %q lacks %q", c.older, c.newer, cmds, w)
			}
		}
		for _, w := range c.never {
			if strings.Contains(all, w) {
				t.Errorf("%s → %s: next %q offers %q", c.older, c.newer, cmds, w)
			}
		}
	}
}

// TestCompareRefusals: two runs with no stage in common are refused (U-NOT-COMPARABLE); a fix's
// folder, and a line with a flag of report's own, keep the earlier compare.
func TestCompareRefusals(t *testing.T) {
	inSuiteFolder(t)
	editProbe(t, "runs/find1", nil)
	writePickFixture(t, "runs/pick1")
	var out, errb bytes.Buffer
	if code := entry(context.Background(), []string{"--format", "json", "report", "--compare", "runs/find1", "runs/pick1"}, &out, &errb); code != 2 || out.Len() != 0 {
		t.Fatalf("exit %d, stdout %q", code, out.String())
	}
	if env := oneObject(t, errb.String()); env.Error == nil || env.Error.Code != "U-NOT-COMPARABLE" {
		t.Errorf("%+v", env.Error)
	}
	for _, line := range [][]string{
		{"report", "--compare", "runs/find1", "runs/find1", "-failures"},
		{"report", "--compare", "runs/find1", "nowhere"},
	} {
		if k := contractLineKey(line); k == contractCompare {
			t.Errorf("%v: the contract's compare", line)
		}
	}
	if k := contractLineKey([]string{"report", "--compare", "runs/find1", "runs/find1", "-v"}); k != contractCompare {
		t.Errorf("key %q", k)
	}
}

// TestCompareOldFormsUnchanged: the old forms of report's compare still lower to report -compare
// (measure.RunCompare), the contract's builder never reading them.
func TestCompareOldFormsUnchanged(t *testing.T) {
	inSuiteFolder(t)
	editProbe(t, "runs/find1", nil)
	editProbe(t, "runs/find2", nil)
	for _, line := range [][]string{
		{"suite", "-config", "vendor.json", "--", "report", "-compare", "runs/find1", "runs/find2"},
		{"report", "--compare", "runs/find1", "runs/find2", "-group", "harness"},
	} {
		ran := stubOps(t)
		var out, errb bytes.Buffer
		entry(context.Background(), line, &out, &errb)
		if len(*ran) != 1 || !strings.Contains(strings.Join((*ran)[0].Args, " "), "-compare runs/find1 runs/find2") {
			t.Errorf("%v: ran %v, stderr %s", line, *ran, errb.String())
		}
	}
}

// TestComparePickMatching: a pick.json that records no web search (an earlier sax) matches on
// the rest; cells whose web search differs aren't compared, and the difference is a warning; a
// prompt wording only one run records is unknown on that run's side alone; next keeps --config.
func TestComparePickMatching(t *testing.T) {
	inSuiteFolder(t)
	writePickFixture(t, "runs/pick1")
	editPick(t, "runs/pick1", func(out *runfiles.PickOutput) {
		for i := range out.Cells {
			out.Cells[i].WebSearch = ""
		}
	})
	writePickFixture(t, "runs/pick2")
	editPick(t, "runs/pick2", func(out *runfiles.PickOutput) {
		for i := range out.Cells {
			out.Cells[i].PromptSHA256 = promptSHA("runs/pick2", out.Cells[i])
		}
	})
	if err := os.RemoveAll("runs/pick1/pick_vellumtide"); err != nil { // no classification.json: the older wording unknown
		t.Fatal(err)
	}
	var out, errb bytes.Buffer
	if code := entry(context.Background(), []string{"--format", "json", "report", "--compare", "runs/pick1", "runs/pick2", "--config", "sax.yaml"}, &out, &errb); code != 0 {
		t.Fatalf("exit %d %s", code, errb.String())
	}
	env := oneObject(t, out.String())
	got := map[string]clicontract.Comparison{}
	for _, c := range env.Data.Result.Comparable {
		got[c.What] = c
	}
	if w := got["prompt_wording"]; w.Older != "" || w.Newer == "" {
		t.Errorf("prompt wording: %+v", w)
	}
	if len(env.Data.Cases) != 2 || len(env.Warnings) != 0 {
		t.Errorf("cases %d, warnings %q", len(env.Data.Cases), env.Warnings)
	}
	if !strings.Contains(env.Next[0].Command, "--config sax.yaml") {
		t.Errorf("next %q", env.Next[0].Command)
	}

	editPick(t, "runs/pick1", func(out *runfiles.PickOutput) {
		for i := range out.Cells {
			out.Cells[i].WebSearch = "on"
			if out.Cells[i].Prompt == "esign-startup" {
				out.Cells[i].WebSearch = "off"
			}
		}
	})
	out.Reset()
	errb.Reset()
	if code := entry(context.Background(), []string{"--format", "json", "report", "--compare", "runs/pick1", "runs/pick2"}, &out, &errb); code != 0 {
		t.Fatalf("exit %d %s", code, errb.String())
	}
	env = oneObject(t, out.String())
	if len(env.Data.Cases) != 1 || env.Data.Cases[0].Case != "pick/offer-letters" ||
		!slices.ContainsFunc(env.Warnings, func(w string) bool { return strings.HasPrefix(w, "web search differs: off → on") }) {
		t.Errorf("cases %+v, warnings %q", env.Data.Cases, env.Warnings)
	}
}
