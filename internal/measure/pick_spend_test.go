package measure

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/llm"
	"github.com/standardax/sax/internal/price"
)

// pickedClassifier is a priced stub classifier (Opus's price): it answers as stubPickClassifier
// and reports a small call.
func pickedClassifier(system, user string) (string, llm.Usage, error) {
	text, _, err := stubPickClassifier(system, user)
	u := llm.Usage{Calls: 1, InputTokens: 100, OutputTokens: 20}
	u.ByModel = map[string]llm.Usage{"anthropic/claude-opus-5-5": u}
	return text, u, err
}

// A memory-only study whose every call is over the cap is a cap's stop: one stop, no call made,
// nothing saved, exit 3 (a CapStopped), never MaxRuns refusals and exit 0.
func TestMemoryOverTheCapStopsTheCell(t *testing.T) {
	st := Study{ID: "s", Peers: acmePeers, MinRuns: 5, MaxRuns: 5, MemoryBaseline: true, Prompts: []Prompt{{ID: "p", Text: "Which print API?"}}}
	called := 0
	mem := func(context.Context, string, string, string, string) (string, llm.Tokens, error) {
		called++
		return "Inkhaus.", llm.Tokens{Input: 10, Output: 10}, nil
	}
	root := t.TempDir()
	out, err := RunPicks(context.Background(), io.Discard, PickConfig{RunDir: root, Harnesses: []string{"claude-code"}, Modes: []string{modeMemory},
		Defaults: harnessDefaults, Product: acmeish, Studies: []Study{st}, Budget: 0.001, Parallel: 2,
		Classify: pickedClassifier, Agent: (&fakePickAgent{calls: map[string]int{}}).run, Memory: mem})
	wantCapStopped(t, err)
	if called != 0 || len(out.Cells) > 0 && out.Cells[0].Runs != 0 {
		t.Errorf("calls %d, cells %+v", called, out.Cells)
	}
	if _, err := os.Stat(filepath.Join(root, "s", "p", "claude-code", modeMemory, "0")); err == nil {
		t.Error("a refused call saved a run folder")
	}
}

// A memory baseline with no model is refused once, its cell stopped, and the command fails
// (exit 1) once pick.json is written; a harness that has no memory baseline (Cursor's) is a result.
func TestMemoryRefusalStopsAndFails(t *testing.T) {
	st := Study{ID: "s", Peers: acmePeers, MinRuns: 3, MaxRuns: 3, MemoryBaseline: true, Prompts: []Prompt{{ID: "p", Text: "Which print API?"}}}
	var b bytes.Buffer
	out, err := RunPicks(context.Background(), &b, PickConfig{RunDir: t.TempDir(), Harnesses: []string{"codex"}, Modes: []string{modeMemory},
		Defaults: harnessDefaults, Product: acmeish, Studies: []Study{st}, Parallel: 1, Classify: stubPickClassifier,
		Agent: (&fakePickAgent{calls: map[string]int{}}).run, Memory: func(context.Context, string, string, string, string) (string, llm.Tokens, error) {
			t.Error("a memory call was made")
			return "", llm.Tokens{}, nil
		}})
	var rf *RunFailed
	if !errors.As(err, &rf) || !out.written {
		t.Fatalf("err %v, written %v", err, out.written)
	}
	if n := strings.Count(b.String(), "no model for codex's memory baseline"); n != 1 {
		t.Errorf("%d refusals, want 1:\n%s", n, b.String())
	}
}

// A paid classifier failure is counted (an incomplete answer's tokens); a failure that billed
// nothing counts nothing.
func TestClassifierFailureUsage(t *testing.T) {
	billed := failingTextModel{tok: llm.Tokens{Input: 3000, Output: 16384, Reasoning: 16384}}
	_, u, err := textClassifier(context.Background(), billed)("system", "user")
	if err == nil || u.Calls != 1 || u.OutputTokens != 16384 {
		t.Errorf("billed failure: err %v, usage %+v", err, u)
	}
	if usd, _ := UsageUSD(u, price.Default()); usd <= 0 {
		t.Errorf("billed failure priced $%v", usd)
	}
	_, u, err = textClassifier(context.Background(), failingTextModel{})("system", "user")
	if err == nil || u.Calls != 0 || len(u.ByModel) != 0 {
		t.Errorf("unbilled failure: err %v, usage %+v", err, u)
	}
}

type failingTextModel struct{ tok llm.Tokens }

func (f failingTextModel) Name() string     { return "anthropic" }
func (f failingTextModel) Model() string    { return "claude-opus-5-5" }
func (f failingTextModel) CheckAuth() error { return nil }
func (f failingTextModel) Complete(context.Context, string, string, int) (string, llm.Tokens, error) {
	return "", f.tok, errors.New("the model stopped before answering")
}

// pickFolder runs one plain-mode pick run under root and returns its folder.
func pickFolder(t *testing.T, root string, st Study) string {
	t.Helper()
	agent := &fakePickAgent{calls: map[string]int{}, answer: func(string, string, int) string { return "Inkhaus, clearly." }}
	if _, err := RunPicks(context.Background(), io.Discard, PickConfig{RunDir: root, Harnesses: []string{"claude-code"}, Defaults: harnessDefaults,
		Product: acmeish, Studies: []Study{st}, Parallel: 1, Classify: stubPickClassifier, Agent: agent.run}); err != nil {
		t.Fatal(err)
	}
	return filepath.Join(root, st.ID, "p", "claude-code", modeSearch, "0")
}

// -reclassify with a classifier that can't be reached keeps every run's classification: a failure
// that billed nothing writes nothing; one that was billed adds its spend to the kept
// classification, its earlier one (PrevClassificationFile) untouched. Either exits 1.
func TestReclassifyOutageKeepsClassifications(t *testing.T) {
	st := Study{ID: "s", Peers: acmePeers, MinRuns: 1, MaxRuns: 1, Prompts: []Prompt{{ID: "p", Text: "Which print API?"}}}
	for _, tc := range []struct {
		name   string
		tok    llm.Tokens
		billed bool
	}{{"unbilled", llm.Tokens{}, false}, {"billed", llm.Tokens{Input: 500, Output: 100}, true}} {
		root := t.TempDir()
		dir := pickFolder(t, root, st)
		before, _ := os.ReadFile(filepath.Join(dir, "classification.json"))
		_, err := Reclassify(context.Background(), io.Discard, PickConfig{RunDir: root, Product: acmeish, Studies: []Study{st},
			Classify: textClassifier(context.Background(), failingTextModel{tok: tc.tok})})
		var rf *RunFailed
		if !errors.As(err, &rf) {
			t.Errorf("%s: err %v, want a RunFailed", tc.name, err)
		}
		after, _ := os.ReadFile(filepath.Join(dir, "classification.json"))
		var a, b pickRun
		json.Unmarshal(before, &b)
		json.Unmarshal(after, &a)
		if a.Picked != b.Picked || !a.Classified {
			t.Errorf("%s: the classification changed: %+v", tc.name, a)
		}
		if got := a.JudgeUsage.Calls > b.JudgeUsage.Calls; got != tc.billed {
			t.Errorf("%s: usage %+v then %+v", tc.name, b.JudgeUsage, a.JudgeUsage)
		}
		if !tc.billed && !bytes.Equal(before, after) {
			t.Errorf("%s: classification.json rewritten", tc.name)
		}
		if _, err := os.Stat(filepath.Join(dir, PrevClassificationFile)); err == nil {
			t.Errorf("%s: an earlier classification was written", tc.name)
		}
	}
}

// -reclassify stopped by the suite's budget alone, every spend known, is a cap's stop (exit 3).
func TestReclassifyBudgetStopIsACapStop(t *testing.T) {
	st := Study{ID: "s", Peers: acmePeers, MinRuns: 1, MaxRuns: 1, Prompts: []Prompt{{ID: "p", Text: "Which print API?"}}}
	root := t.TempDir()
	pickFolder(t, root, st)
	_, err := Reclassify(context.Background(), io.Discard, PickConfig{RunDir: root, Product: acmeish, Studies: []Study{st},
		Budget: 0.0001, ClassifierModel: "claude-opus-5-5", Cost: CostCheck{Yes: true}, Classify: pickedClassifier})
	wantCapStopped(t, err)
}

// The classifier's reserve bounds the request actually sent at a token per byte, the catalog
// included, and reclassifying reserves for the rendered request too.
func TestClassifierReserveBoundsTheRequest(t *testing.T) {
	p := price.Default()["claude-opus-5-5"]
	st := Study{ID: "s", Peers: acmePeers, Prompts: []Prompt{{ID: "p", Text: "Which print API?"}}}
	prompt := pickPrompt(pickCatalog(acmeish, st), st, "Which print API?", strings.Repeat("é", 4000), "")
	sent := p.Cost(price.Tokens{Input: int64(len(pickSystem) + len(prompt)), Output: int64(llm.MaxOutputTokens("", classifierMaxTokens))})
	if most := ClassifierMostUSD(p, "", prompt, 0); most < 2*sent {
		t.Errorf("reserve $%.5f for two calls of $%.5f", most, sent)
	}
}

// A memory baseline reserves for the API its call goes to: OpenCode's openai/… model is OpenAI's,
// with its room for reasoning.
func TestMemoryReserveUsesTheCalledAPI(t *testing.T) {
	if p, name := memoryTarget("opencode", "openai/gpt-6"); p != llm.OpenAI || name != "gpt-6" {
		t.Fatalf("target %q %q", p, name)
	}
	pr := price.Price{Input: 1, Output: 1}
	openai := memoryMaxCost(pr, "opencode", "openai/gpt-6", "x")
	anthropic := memoryMaxCost(pr, "opencode", "anthropic/claude-sonnet-5-5", "x")
	if openai <= anthropic && llm.MaxOutputTokens(llm.OpenAI, 1) > llm.MaxOutputTokens(llm.Anthropic, 1) {
		t.Errorf("an OpenAI memory call's most $%v isn't above Anthropic's $%v", openai, anthropic)
	}
}

// Negative, NaN and infinite caps stop the gate (never read as no cap), not as a cap's stop.
func TestSpendGateRefusesInvalidCaps(t *testing.T) {
	for _, c := range []float64{-1, nan(), inf()} {
		g := newSpendGate()
		g.caps["budget"] = c
		if v, _, _, _, why := g.admit(&job{scopes: []string{"budget"}}, 1, 0); v != gateStop || !strings.Contains(why, "isn't zero or more") || g.capsOnly() {
			t.Errorf("cap %v: verdict %v %q, caps only %v", c, v, why, g.capsOnly())
		}
	}
}

func nan() float64 { z := 0.0; return z / z }
func inf() float64 { z := 0.0; return 1 / z }

// An answer too long for its run's share of the cap isn't classified: the run is saved, its cell
// stopped as a cap's stop (exit 3), and pick -reclassify classifies it later with room.
func TestLongAnswerOverTheCapReclassifiedLater(t *testing.T) {
	const judge = "claude-opus-5-5"
	st := Study{ID: "s", Peers: acmePeers, MinRuns: 1, MaxRuns: 1, Prompts: []Prompt{{ID: "p", Text: "Which print API?"}}}
	reserve := ClassifierMostUSD(price.Default()[judge], "", pickPrompt(pickCatalog(acmeish, st), st, "Which print API?", "", ""), PickAnswerReserve)
	agent := &fakePickAgent{calls: map[string]int{}, answer: func(string, string, int) string { return "Inkhaus. " + strings.Repeat("filler ", 40000) }}
	root := t.TempDir()
	cfg := PickConfig{RunDir: root, Harnesses: []string{"claude-code"}, Defaults: harnessDefaults, Product: acmeish, Studies: []Study{st},
		Budget: 2.5 * reserve, Parallel: 1, ClassifierModel: judge, Classify: pickedClassifier, Agent: agent.run}
	out, err := RunPicks(context.Background(), io.Discard, cfg)
	wantCapStopped(t, err)
	if len(out.Cells) != 1 || !strings.Contains(out.Cells[0].Stopped, notClassifiedCap) {
		t.Fatalf("cells %+v", out.Cells)
	}
	var pr pickRun
	raw, _ := os.ReadFile(filepath.Join(root, "s", "p", "claude-code", modeSearch, "0", "classification.json"))
	if json.Unmarshal(raw, &pr) != nil || pr.Classified || !strings.HasPrefix(pr.Incomplete, notClassifiedCap) || pr.JudgeUsage.Calls != 0 {
		t.Fatalf("the saved run %+v", pr)
	}
	cfg.Budget, cfg.Agent = 0, nil
	if _, err := Reclassify(context.Background(), io.Discard, cfg); err != nil {
		t.Fatal(err)
	}
	raw, _ = os.ReadFile(filepath.Join(root, "s", "p", "claude-code", modeSearch, "0", "classification.json"))
	pr = pickRun{}
	if json.Unmarshal(raw, &pr) != nil || !pr.Classified || pr.Incomplete != "" || pr.Picked != "Inkhaus" {
		t.Errorf("reclassified %+v", pr)
	}
}

// A reserve bounds the call whatever the table's input rates: one whose cached input or cache
// writes cost more than uncached input (a custom table) is reserved at the highest.
func TestReservesBoundAnyInputRate(t *testing.T) {
	st := Study{ID: "s", Peers: acmePeers, Prompts: []Prompt{{ID: "p", Text: "Which print API?"}}}
	prompt := pickPrompt(pickCatalog(acmeish, st), st, "Which print API?", "an answer", "")
	in := int64(len(pickSystem) + len(prompt))
	out := int64(llm.MaxOutputTokens("", classifierMaxTokens))
	for _, p := range []price.Price{{Input: 1, CachedInput: 10, CacheWrite: 1, Output: 2}, {Input: 1, CachedInput: 0.1, CacheWrite: 10, Output: 2}} {
		for _, sent := range []price.Tokens{{Input: in, Cached: in, Output: out}, {Input: in, CacheWrite: in, Output: out}} {
			if most, cost := ClassifierMostUSD(p, "", prompt, 0), p.Cost(sent); most < 2*cost {
				t.Errorf("%+v, %+v: classifier reserve $%.5f for two calls of $%.5f", p, sent, most, cost)
			}
			mem := price.Tokens{Input: int64(len(prompt)), Output: int64(llm.MaxOutputTokens(llm.Anthropic, memoryMaxTokens))}
			mem.Cached, mem.CacheWrite = sent.Cached/in*mem.Input, sent.CacheWrite/in*mem.Input
			if most, cost := memoryMaxCost(p, "claude-code", "claude-x", prompt), p.Cost(mem); most < cost {
				t.Errorf("%+v, %+v: memory reserve $%.5f for a call of $%.5f", p, mem, most, cost)
			}
		}
	}
}

// A memory baseline's dollars price its cache writes at the table's write price.
func TestMemoryBaselinePricesCacheWrites(t *testing.T) {
	call := func(context.Context, string, string, string, string) (string, llm.Tokens, error) {
		return "an answer", llm.Tokens{Input: 1000, CacheWrite: 1000}, nil
	}
	mem := memoryCall{model: "m", callModel: "m", priced: true, price: price.Price{Input: 1, CachedInput: 1, CacheWrite: 10, Output: 1}}
	pr := pickRun{}
	runMemory(context.Background(), call, "claude-code", "", mem, 0, false, 0, &pr)
	if want := 0.01; pr.AgentUSD < want-1e-12 || pr.AgentUSD > want+1e-12 {
		t.Errorf("AgentUSD %v, want %v", pr.AgentUSD, want)
	}
}

// -reclassify reserves for the request it will send, the study's catalog included: with a large
// catalog, a budget enough for the question and answer alone but not with the catalog stops before
// any call (exit 3), and one enough with it classifies.
func TestReclassifyReservesTheCatalog(t *testing.T) {
	const judge = "claude-opus-5-5"
	peers := append([]Peer(nil), acmePeers...)
	for i := range 600 {
		peers = append(peers, Peer{Name: fmt.Sprintf("Peer Print Service Number %03d", i), Domains: []string{fmt.Sprintf("peer%03d.example", i)}})
	}
	st := Study{ID: "s", Peers: peers, MinRuns: 1, MaxRuns: 1, Prompts: []Prompt{{ID: "p", Text: "Which print API?"}}}
	root := t.TempDir()
	dir := pickFolder(t, root, st)
	b, err := os.ReadFile(filepath.Join(dir, "classification.json"))
	if err != nil {
		t.Fatal(err)
	}
	var pr pickRun
	if err := json.Unmarshal(b, &pr); err != nil {
		t.Fatal(err)
	}
	p := price.Default()[judge]
	without := answerMostUSD(p, "", pickPrompt(nil, st, pr.Text, pr.Answer, pr.Followup), 0)
	with := answerMostUSD(p, "", pickPrompt(pickCatalog(acmeish, st), st, pr.Text, pr.Answer, pr.Followup), 0)
	if with < 2*without {
		t.Fatalf("the catalog doesn't weigh: $%.5f with it, $%.5f without", with, without)
	}
	for _, c := range []struct {
		budget float64
		calls  int
	}{{(without + with) / 2, 0}, {with * 1.01, 1}} {
		calls := 0
		classify := func(system, user string) (string, llm.Usage, error) {
			calls++
			return pickedClassifier(system, user)
		}
		_, err := Reclassify(context.Background(), io.Discard, PickConfig{RunDir: root, Product: acmeish, Studies: []Study{st},
			Budget: c.budget, ClassifierModel: judge, Cost: CostCheck{Yes: true}, Classify: classify})
		if c.calls == 0 {
			wantCapStopped(t, err)
		} else if err != nil {
			t.Fatalf("budget $%.5f: %v", c.budget, err)
		}
		if calls != c.calls {
			t.Errorf("budget $%.5f: %d classifier calls, want %d", c.budget, calls, c.calls)
		}
	}
}
