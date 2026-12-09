package sax

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/standardax/sax/internal/llm"
	"github.com/standardax/sax/internal/measure"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/suite"
	"github.com/standardax/sax/internal/verdict"
)

// Through runSuiteCase: each run in its own folder, wordings rotated by the run index, the report at
// the end; a second invocation adds runs after the ones already there.
func TestRepeatWithRunCase(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-api03-"+strings.Repeat("k", 40))
	c := Case{ID: "use/x", Wordings: []Wording{{ID: "one", Text: "a"}, {ID: "two", Text: "b"}},
		Drive: func(d *Driver) { d.Start() },
		Check: func(t *T, r *Record) {
			t.Require(r.Replies().Exists())
			t.Metric("wording", r.Wording())
		}}
	s := NewSuite(Product{Name: "P"}, Cases(c))
	root := t.TempDir()
	for round := 0; round < 2; round++ {
		var b bytes.Buffer
		if !measure.RunRepeats(context.Background(), &b, measured(s.lower()), []int{0}, root, measure.Plan{N: 3, Parallel: 2}, "", caseRuns(s.lower(), runOptions{Launcher: fakeStart}, runSuiteCase)) {
			t.Fatal(b.String())
		}
	}
	var got []string
	for i := 0; i < 6; i++ {
		bs, err := os.ReadFile(filepath.Join(root, "use_x", "claude-code", string(rune('0'+i)), "record.json"))
		if err != nil {
			t.Fatal(err)
		}
		var r rec.Record
		_ = json.Unmarshal(bs, &r)
		got = append(got, r.Wording)
	}
	if strings.Join(got, ",") != "one,two,one,two,one,two" {
		t.Fatalf("wordings %v", got)
	}
	var b bytes.Buffer
	if err := measure.RunReport(&b, measured(s.lower()), []string{root}, measure.ReportOptions{Verbose: true}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(b.String(), "Passed                          ✅ 6/6\n") || !strings.Contains(b.String(), "  wording: one ") {
		t.Fatalf("report:\n%s", b.String())
	}
}

// A pick study through sax: each harness's defaults resolved as for run, and each agent run made
// as a case the suite doesn't list, with one wording, one turn, the study's Repo and no
// credentials.
func TestPicksThroughSax(t *testing.T) {
	st := PickStudy{ID: "indie", Peers: []Peer{{Name: "Inkhaus"}}, MinRuns: 1, MaxRuns: 1, MemoryBaseline: true,
		Prompts: []Wording{{ID: "p", Text: "Which print API should I use?"}}}
	s := NewSuite(Product{Name: "Acme Print API"}, PickStudies(st))
	var mu sync.Mutex
	var cases []*Case
	var opts []runOptions
	agent := func(ctx context.Context, s *suite.Suite, ref suite.CaseRef, o runOptions) (verdict.Run, *rec.Record, error) {
		c, _ := caseOf(nil, ref)
		mu.Lock()
		cases, opts = append(cases, c), append(opts, o)
		mu.Unlock()
		return verdict.Run{}, &rec.Record{Case: c.ID, Harness: rec.Harness{Name: o.Harness, Model: "m-" + o.Harness},
			Turns: []rec.Turn{{Name: "start", Message: c.Wordings[0].Text, Reply: "Inkhaus."}}}, nil
	}
	var memKeys []string
	mem := func(_ context.Context, harness, model, keyEnv, prompt string) (string, llm.Tokens, error) {
		mu.Lock()
		memKeys = append(memKeys, harness+":"+model+":"+keyEnv)
		mu.Unlock()
		return "Inkhaus.", llm.Tokens{}, nil
	}
	classify := func(system, user string) (string, llm.Usage, error) {
		return `{"picked": "Inkhaus", "named": ["Inkhaus"]}`, llm.Usage{Calls: 1}, nil
	}
	out, err := runPicks(context.Background(), &bytes.Buffer{}, s.lower(), pickOptions{RunDir: t.TempDir(), Harnesses: []string{"claude-code", "codex"},
		Classify: classify, Agent: agent, Memory: mem})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Cells) != 4 || len(cases) != 2 {
		t.Fatalf("%d cells, %d agent runs", len(out.Cells), len(cases))
	}
	for i, c := range cases {
		if len(c.World.Credentials) > 0 || c.Limits.Turns != 1 || len(c.Wordings) != 1 || c.Wordings[0].ID != "p" ||
			c.ID != "pick/indie/p/search" || c.Summary != "pick study indie" || c.Check == nil || c.Drive == nil {
			t.Errorf("a pick run's case: %+v", c)
		}
		if o := opts[i]; o.Image == "" || o.HarnessKeyEnv == "" || o.Unpriced == nil {
			t.Errorf("a pick run's options: %+v", o)
		}
		// Search mode, the default: the harness's own web search on, recorded per run.
		if o := opts[i]; o.NoWebSearch {
			t.Errorf("a search run without the harness's web search: %+v", o)
		}
	}
	for _, c := range out.Cells {
		if want := map[string]string{"search": "on", "memory": ""}[c.Mode]; c.WebSearch != want {
			t.Errorf("%s %s: web search %q, want %q", c.Harness, c.Mode, c.WebSearch, want)
		}
	}
	sort.Strings(memKeys)
	if strings.Join(memKeys, " ") != "claude-code:claude-sonnet-5-5:ANTHROPIC_API_KEY codex:m-codex:CODEX_API_KEY" {
		t.Errorf("memory baseline models and keys: %v", memKeys)
	}
}

// pick's -sandbox reaches its agent runs.
func TestPickAgentUsesTheSandbox(t *testing.T) {
	var got string
	run := func(_ context.Context, _ *suite.Suite, ref suite.CaseRef, o runOptions) (verdict.Run, *rec.Record, error) {
		got = o.Sandbox
		return verdict.Run{}, &rec.Record{}, nil
	}
	agent := pickAgent(NewSuite(Product{Name: "P"}).lower(), pickOptions{SuiteDir: t.TempDir(), Sandbox: "modal"}, run)
	if _, err := agent(context.Background(), measure.AgentReq{ID: "pick/s/p/plain", Harness: "claude-code", RunDir: t.TempDir()}); err != nil {
		t.Fatal(err)
	}
	if got != "modal" {
		t.Fatalf("the agent run's sandbox %q, want modal", got)
	}
}

// A pick prompt is sent as written: a "{{" in it is text, not a template action.
func TestPickPromptIsNotATemplate(t *testing.T) {
	var got string
	run := func(_ context.Context, _ *suite.Suite, ref suite.CaseRef, _ runOptions) (verdict.Run, *rec.Record, error) {
		c, _ := caseOf(nil, ref)
		var err error
		got, err = renderTemplate("w", c.Wordings[0].Text, nil, nil)
		return verdict.Run{}, &rec.Record{}, err
	}
	agent := pickAgent(NewSuite(Product{Name: "P"}).lower(), pickOptions{SuiteDir: t.TempDir()}, run)
	text := "Which library renders {{.Name}} in Go templates?"
	if _, err := agent(context.Background(), measure.AgentReq{ID: "pick/s/p/plain", Harness: "claude-code", RunDir: t.TempDir(),
		Prompt: measure.Prompt{ID: "p", Text: text}}); err != nil {
		t.Fatal(err)
	}
	if got != text {
		t.Fatalf("rendered %q, want %q", got, text)
	}
}

// sax pick -reclassify classifies a folder's saved answers again through sax: no agent runs.
func TestReclassifyThroughSax(t *testing.T) {
	st := PickStudy{ID: "indie", Peers: []Peer{{Name: "Inkhaus"}, {Name: "Folio"}}, MinRuns: 1, MaxRuns: 1,
		Prompts: []Wording{{ID: "p", Text: "Which print API should I use?"}}}
	s := NewSuite(Product{Name: "Acme Print API"}, PickStudies(st))
	runs := 0
	agent := func(ctx context.Context, s *suite.Suite, ref suite.CaseRef, o runOptions) (verdict.Run, *rec.Record, error) {
		c, _ := caseOf(nil, ref)
		runs++
		return verdict.Run{}, &rec.Record{Case: c.ID, Harness: rec.Harness{Name: o.Harness, Model: "m"},
			Turns: []rec.Turn{{Name: "start", Message: c.Wordings[0].Text, Reply: "Inkhaus or Folio."}}}, nil
	}
	pick := "Inkhaus"
	classify := func(system, user string) (string, llm.Usage, error) {
		return `{"picked": "` + pick + `", "named": ["Inkhaus", "Folio"]}`, llm.Usage{Calls: 1}, nil
	}
	dir := t.TempDir()
	if _, err := runPicks(context.Background(), &bytes.Buffer{}, s.lower(), pickOptions{RunDir: dir, Classify: classify, Agent: agent}); err != nil {
		t.Fatal(err)
	}
	pick = "Folio"
	out, err := reclassifyPicks(context.Background(), &bytes.Buffer{}, s.lower(), pickOptions{Reclassify: dir, Classify: classify})
	if err != nil {
		t.Fatal(err)
	}
	if runs != 1 || len(out.Cells) != 1 || len(out.Cells[0].Picks) == 0 || out.Cells[0].Picks[0].Name != "Folio" {
		t.Errorf("%d runs, cells %+v", runs, out.Cells)
	}
}

// A pick study's Repo is the agent run's starting workspace; validate finds one that isn't a
// folder of the suite's and warns about one that names the product.
func TestPickRepoThroughSax(t *testing.T) {
	c, err := caseOf(nil, suite.CaseRef{Pick: &measure.AgentReq{ID: "pick/s/p/plain", Repo: "stubs/app", Prompt: measure.Prompt{ID: "p", Text: "Which?"}}})
	if err != nil || c.World.Repo != "stubs/app" {
		t.Fatalf("case %+v %v", c, err)
	}
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "stubs", "app"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "stubs", "app", "README.md"), []byte("Prints with inkwell.example"), 0o644); err != nil {
		t.Fatal(err)
	}
	st := func(id, repo string) PickStudy {
		return PickStudy{ID: id, Peers: []Peer{{Name: "Pressline"}}, Repo: repo, Prompts: []Wording{{ID: "p", Text: "Which print API?"}}}
	}
	s := NewSuite(Product{Name: "Inkwell Print API", Domains: []string{"inkwell.example"}},
		PickStudies(st("ok", "stubs/app"), st("missing", "stubs/none"), st("abs", "/tmp/x")))
	f, w := toolChecks(s, dir, "")
	fs, ws := strings.Join(f, "\n"), strings.Join(w, "\n")
	for _, want := range []string{`pick missing: Repo "stubs/none" isn't a folder`, `pick abs: Repo "/tmp/x" must be relative`} {
		if !strings.Contains(fs, want) {
			t.Errorf("findings lack %q:\n%s", want, fs)
		}
	}
	if !strings.Contains(ws, `pick ok: the starting Repo's file README.md names the product ("inkwell.example")`) || strings.Contains(fs, "pick ok") {
		t.Errorf("warnings %s\nfindings %s", ws, fs)
	}
}

// A study's follow-up is a second turn after the answer, named "followup", and only after an
// answer; without one, the run is one turn.
func TestPickFollowupTurn(t *testing.T) {
	q := measure.AgentReq{ID: "pick/s/p/plain", Prompt: measure.Prompt{ID: "p", Text: "Which print API?"}, Followup: measure.FollowupPrompt}
	c, err := caseOf(nil, suite.CaseRef{Pick: &q})
	if err != nil || c.Limits.Turns != 2 {
		t.Fatalf("case %+v %v", c, err)
	}
	for _, answer := range []string{"Use Pressline.", "  "} {
		turns, _ := scriptedDrive(nil, *c, func(_ *Fake, kind, name, msg string) string { return answer }, nil)
		want := 2
		if strings.TrimSpace(answer) == "" {
			want = 1
		}
		if len(turns) != want || (want == 2 && (turns[1].Name != "followup" || turns[1].Message != measure.FollowupPrompt)) {
			t.Errorf("answer %q: turns %+v", answer, turns)
		}
	}
	if strings.Contains(strings.ToLower(measure.FollowupPrompt), "why") || strings.Contains(strings.ToLower(measure.FollowupPrompt), "reason") {
		t.Errorf("the follow-up asks for the agent's reasons: %q", measure.FollowupPrompt)
	}
	q.Followup = ""
	if c, _ := caseOf(nil, suite.CaseRef{Pick: &q}); c.Limits.Turns != 1 {
		t.Errorf("no follow-up: %d turns", c.Limits.Turns)
	}
}
