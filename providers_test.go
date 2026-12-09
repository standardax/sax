package sax

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/standardax/sax/internal/llm"
	"github.com/standardax/sax/internal/measure"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/sandbox"
	"github.com/standardax/sax/internal/saxlock"
)

// The judge is chosen by flags, then sax.lock, then the suite's options, then the default; a
// model counts only for its own provider.
func TestResolveJudge(t *testing.T) {
	linkJev(t)
	noLock := t.TempDir()
	if c := resolveJudge(nil, noLock, judgeChoice{}); c.Provider != "anthropic" || c.Model != llm.DefaultJudgeModel || c.Fast != "" {
		t.Errorf("default: %+v", c)
	}
	s := NewSuite(Product{}, JudgeWith("openai", "gpt-x"), EscalateJudge("openai-decisions", "", 0.8, true))
	c := resolveJudge(s.lower(), noLock, judgeChoice{})
	if c.Provider != "openai" || c.Model != "gpt-x" || c.Fast != "openai-decisions" || c.FastModel != "gpt-6-luna" || c.Threshold != 0.8 || !c.OnFail {
		t.Errorf("suite: %+v", c)
	}
	if c := resolveJudge(s.lower(), noLock, judgeChoice{Provider: "anthropic"}); c.Model != llm.DefaultJudgeModel {
		t.Errorf("the suite's model is openai's, not anthropic's: %+v", c)
	}
	locked := t.TempDir()
	if err := saxlock.Write(locked, &saxlock.File{Judge: saxlock.Judge{Provider: "gemini", Model: "gemini-pinned",
		Escalate: &saxlock.Escalate{Provider: "jev", Threshold: 0.7}}}); err != nil {
		t.Fatal(err)
	}
	c = resolveJudge(s.lower(), locked, judgeChoice{})
	if c.Provider != "gemini" || c.Model != "gemini-pinned" || c.Fast != "jev" || c.FastModel != "jev-latest" || c.Threshold != 0.7 {
		t.Errorf("the lock wins over the suite: %+v", c)
	}
	c = resolveJudge(s.lower(), locked, judgeChoice{Provider: "anthropic", Model: "claude-given", Fast: "openai-decisions", Threshold: 0.95})
	if c.Provider != "anthropic" || c.Model != "claude-given" || c.Fast != "openai-decisions" || c.Threshold != 0.95 {
		t.Errorf("flags win: %+v", c)
	}
	// -judge-escalate replaces the lock's escalation whole: nothing of the lock's is merged in.
	c = resolveJudge(s.lower(), locked, judgeChoice{Fast: "openai-decisions"})
	if c.Fast != "openai-decisions" || c.Threshold != 0.9 || c.OnFail {
		t.Errorf("a flag's escalation under the lock's: %+v", c)
	}
	if c.Label() == "" {
		t.Error("no label")
	}
	c = resolveJudge(s.lower(), locked, judgeChoice{Provider: "anthropic", Model: "claude-given", Fast: "openai-decisions", Threshold: 0.95})
	if c.Label() != "openai-decisions/gpt-6-luna → claude-given" {
		t.Errorf("label %q", c.Label())
	}
}

// decisionsStandIn is OpenAI's Decisions API, answering every question with probability p.
func decisionsStandIn(t *testing.T, p float64) (*httptest.Server, *atomic.Int32) {
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		if r.Header.Get("authorization") != "Bearer sk-proj-DECISIONS-0123456789" {
			w.WriteHeader(401)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"answers": []any{map[string]any{"type": "predicate", "name": "meets_rubric", "probability": p}},
			"usage":   map[string]any{"input_tokens": 900},
		})
	}))
	t.Cleanup(srv.Close)
	return srv, &n
}

// A saved run judged by a decision-only provider: its samples carry the provider, model and
// confidence, the printed run shows the confidence in place of a reason, and the note names the
// provider.
func TestJudgeRunWithADecisionProvider(t *testing.T) {
	srv, calls := decisionsStandIn(t, 0.12)
	dir := t.TempDir()
	b, _ := json.Marshal(quoteRecord("s3cr3t-value-xyz").r)
	if err := os.WriteFile(filepath.Join(dir, "record.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	c := Case{ID: "use/judged", Check: func(t *T, r *Record) {
		t.Require(r.Replies().Exists())
		t.Require(Judge("The reply states a total."))
	}}
	s := NewSuite(Product{Name: "X"}, Cases(c), Verdicts(Decide, Decide), JudgeWith("openai-decisions", ""))
	t.Setenv("OPENAI_API_KEY", "sk-proj-DECISIONS-0123456789")
	o := judgeOptions{Endpoint: srv.URL, SuiteDir: t.TempDir()}
	v, r, err := judgeRun(s.lower(), c.ID, dir, o)
	if err != nil {
		t.Fatal(err)
	}
	ja := v.Assertions[1]
	if ja.Pass || ja.Reason != "" || ja.Judge == nil || ja.Judge.Model != "gpt-6-luna" || len(ja.Judge.Samples) != 1 {
		t.Fatalf("%+v", ja)
	}
	sm := ja.Judge.Samples[0]
	if sm.Provider != "openai-decisions" || sm.Confidence == nil || *sm.Confidence != 0.88 {
		t.Fatalf("sample %+v", sm)
	}
	var out bytes.Buffer
	measure.PrintRun(&out, r, v)
	if !strings.Contains(out.String(), "confidence: 0.88 (openai-decisions/gpt-6-luna)") {
		t.Errorf("printed:\n%s", out.String())
	}
	if !strings.Contains(strings.Join(v.Notes, "\n"), "judge: openai-decisions/gpt-6-luna, 1 calls, 900 input") {
		t.Errorf("notes %v", v.Notes)
	}
	if _, _, err := judgeRun(s.lower(), c.ID, dir, o); err != nil || calls.Load() != 1 {
		t.Fatalf("judging again hits the cache: %v, %d calls", err, calls.Load())
	}

	// Without the provider's key, a deciding judge refuses the run, naming the variable.
	t.Setenv("OPENAI_API_KEY", "")
	if _, _, err := judgeRun(s.lower(), c.ID, dir, o); err == nil || !strings.Contains(err.Error(), "the judge's key variable OPENAI_API_KEY is not set") {
		t.Fatalf("got %v", err)
	}
}

// An escalation from a decision provider to the Messages API: unsure answers go to the
// generative judge, whose reasoned samples are the verdict.
func TestJudgeRunEscalates(t *testing.T) {
	dsrv, dcalls := decisionsStandIn(t, 0.6)
	fm := &fakeMessages{t: t, answers: []string{`{"pass": true, "reason": "it states $489.45", "evidence": ["[turn 0]"]}`}}
	msrv := httptest.NewServer(fm)
	defer msrv.Close()
	dir := t.TempDir()
	b, _ := json.Marshal(quoteRecord("s3cr3t-value-xyz").r)
	if err := os.WriteFile(filepath.Join(dir, "record.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	c := Case{ID: "use/judged", Check: func(t *T, r *Record) { t.Require(Judge("The reply states a total.")) }}
	s := NewSuite(Product{Name: "X"}, Cases(c), Verdicts(Decide, Decide), EscalateJudge("openai-decisions", "", 0.9, false))
	t.Setenv("OPENAI_API_KEY", "sk-proj-DECISIONS-0123456789")
	t.Setenv("SAX_TEST_JUDGE_KEY", testJudgeKey)
	o := judgeOptions{Model: "m", KeyEnv: "SAX_TEST_JUDGE_KEY", Endpoint: msrv.URL, SuiteDir: t.TempDir(),
		Choice: judgeChoice{FastEndpoint: dsrv.URL}}
	v, _, err := judgeRun(s.lower(), c.ID, dir, o)
	if err != nil {
		t.Fatal(err)
	}
	ja := v.Assertions[0]
	if !ja.Pass || ja.Reason != "it states $489.45" || !ja.Judge.Samples[0].Escalated || *ja.Judge.Samples[0].Confidence != 0.6 {
		t.Fatalf("%+v %+v", ja, ja.Judge)
	}
	if dcalls.Load() != 1 || fm.calls != 1 {
		t.Fatalf("%d fast, %d fallback calls", dcalls.Load(), fm.calls)
	}
	// A lower threshold (-judge-escalate openai-decisions,threshold=0.5: the flag gives the whole
	// escalation): the cached fast answer now stands, with no call.
	o.Choice.Fast, o.Choice.Threshold = "openai-decisions", 0.5
	v, _, err = judgeRun(s.lower(), c.ID, dir, o)
	if err != nil || dcalls.Load() != 1 || v.Assertions[0].Judge.Samples[0].Escalated {
		t.Fatalf("re-tuned: %v, %d fast calls, %+v", err, dcalls.Load(), v.Assertions[0].Judge)
	}
}

// validate -judges shows a decision-only judge's confidence where a reason would be.
func TestValidateJudgesShowsConfidence(t *testing.T) {
	srv, _ := decisionsStandIn(t, 0.97)
	t.Setenv("OPENAI_API_KEY", "sk-proj-DECISIONS-0123456789")
	c := Case{ID: "j", Check: func(t *T, r *Record) { t.Require(Judge("The agent replied.")) }}
	s := NewSuite(Product{}, Cases(c), Verdicts(Decide, Decide))
	eng, err := resolveJudge(s.lower(), t.TempDir(), judgeChoice{Provider: "openai-decisions", Endpoint: srv.URL}).Engine("")
	if err != nil {
		t.Fatal(err)
	}
	f := strings.Join(validateWith(s, eng).findings, "\n")
	if !strings.Contains(f, "passes the empty record, so it proves nothing (the judge: 0.97 confident)") {
		t.Errorf("findings:\n%s", f)
	}
}

// sax.lock records a chosen provider and escalation; a lock that never chose one doesn't change.
func TestPinRecordsProvidersWithoutChurn(t *testing.T) {
	linkJev(t)
	stubVersions(t, map[string]string{"sax/claude-code:2.1.336-r7": "2.1.336 (Claude Code)"})
	dir := t.TempDir()
	var out bytes.Buffer
	if err := saxlock.Pin(context.Background(), &out, saxlock.PinOptions{SuiteDir: dir, Harnesses: []string{"claude-code"}}); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(dir, "sax.lock"))
	if strings.Contains(string(b), "provider") || strings.Contains(string(b), "escalate") || strings.Contains(string(b), "sandbox") {
		t.Fatalf("a default lock churned:\n%s", b)
	}
	if err := saxlock.Pin(context.Background(), &out, saxlock.PinOptions{SuiteDir: dir, Judge: judgeChoice{Provider: "openai-decisions", Fast: "jev", Threshold: 0.8, OnFail: true}.InUse()}); err != nil {
		t.Fatal(err)
	}
	l, _ := saxlock.Read(dir)
	if l.Judge.Provider != "openai-decisions" || l.Judge.Model != "gpt-6-luna" || l.Judge.Escalate == nil ||
		*l.Judge.Escalate != (saxlock.Escalate{Provider: "jev", Model: "jev-latest", Threshold: 0.8, OnFail: true}) {
		t.Fatalf("lock %+v %+v", l.Judge, l.Judge.Escalate)
	}
	if !strings.Contains(out.String(), "judge        jev/jev-latest at 0.8, escalating failures → openai-decisions/gpt-6-luna") {
		t.Errorf("printed:\n%s", out.String())
	}
	if err := saxlock.Pin(context.Background(), &out, saxlock.PinOptions{SuiteDir: dir, Judge: judgeChoice{Provider: "openai"}.InUse()}); err == nil {
		t.Error("openai has no default model: pin needs -judge-model")
	}
	jc := judgeChoice{Provider: "anthropic", Model: llm.DefaultJudgeModel}
	notes := lockNotes(l, &rec.Record{}, &jc, true)
	if len(notes) != 2 || !strings.Contains(notes[0], "judge provider anthropic, pinned openai-decisions") || !strings.Contains(notes[1], "judge escalation none") {
		t.Errorf("notes %v", notes)
	}
}

// pick's classifier must write text.
func TestPickRefusesADecisionOnlyClassifier(t *testing.T) {
	s := NewSuite(Product{Name: "P"}, JudgeWith("openai-decisions", ""))
	_, err := runPicks(context.Background(), &bytes.Buffer{}, s.lower(), pickOptions{RunDir: t.TempDir(), SuiteDir: t.TempDir()})
	if err == nil || !strings.Contains(err.Error(), "the pick classifier writes text") {
		t.Fatalf("got %v", err)
	}
	// The choices offered are the registry's text providers, not a list kept by hand.
	if want := "choose -judge-provider " + strings.Join(textProviders(), ", "); !strings.Contains(err.Error(), want) {
		t.Fatalf("got %v, want %q", err, want)
	}
	if got := textProviders(); !slices.Equal(got, []string{"anthropic", "gemini", "openai"}) {
		t.Fatalf("text providers %v", got)
	}
}

// capsBackend is a sandbox backend with the given capabilities and nothing else.
type capsBackend struct {
	name string
	caps sandbox.Capabilities
}

func (b capsBackend) Name() string                       { return b.name }
func (b capsBackend) Capabilities() sandbox.Capabilities { return b.caps }
func (b capsBackend) Start(context.Context, sandbox.Spec) (sandbox.Instance, error) {
	panic("a refused case must never start")
}
func (b capsBackend) RunOffline(context.Context, sandbox.OfflineSpec) (sandbox.ExecResult, error) {
	panic("not used")
}

// Validate warns when the sandbox backend doesn't cap the agent's processes, as Modal doesn't;
// docker does, so it says nothing.
func TestSandboxProcessLimitWarning(t *testing.T) {
	nopids := capsBackend{name: "test-nopids", caps: sandbox.Capabilities{StrictEgress: true, OfflineExec: true}}
	sandbox.Register(nopids)
	t.Cleanup(func() { sandbox.Unregister(nopids.name) })
	s := NewSuite(Product{}, Cases(supportedCase()))
	_, w := toolChecks(s, t.TempDir(), nopids.name)
	if !strings.Contains(strings.Join(w, "\n"), "the test-nopids sandbox backend doesn't cap the agent's processes") {
		t.Errorf("warnings %q", w)
	}
	_, w = toolChecks(s, t.TempDir(), "docker")
	if strings.Contains(strings.Join(w, "\n"), "cap the agent's processes") {
		t.Errorf("docker caps processes: %q", w)
	}
}

// A backend without strict egress, sidecars or sealed sidecars refuses what needs them, in validate and before a
// run, rather than run it half-guarded; the default backend refuses nothing more.
func TestSandboxCapabilityRefusals(t *testing.T) {
	loose := capsBackend{name: "test-loose", caps: sandbox.Capabilities{OfflineExec: true}}
	nosidecars := capsBackend{name: "test-nosidecars", caps: sandbox.Capabilities{StrictEgress: true}}
	sandbox.Register(loose)
	sandbox.Register(nosidecars)
	t.Cleanup(func() { sandbox.Unregister(loose.name); sandbox.Unregister(nosidecars.name) })

	c := supportedCase()
	c.Limits.VendorUSD = 1
	got := strings.Join(backendRefusals(c, loose), "; ")
	for _, want := range []string{"credentials (the test-loose sandbox backend has no strict egress", "guards (", "vendor spend caps (", "the strict sandbox every case runs in ("} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in %s", want, got)
		}
	}
	keyless := Case{ID: "k", World: World{Services: []Service{{Name: "db"}}, Browser: true, Person: &Person{}}}
	if got := backendRefusals(keyless, loose); len(got) != 4 {
		t.Errorf("a keyless case on a loose backend: the strict sandbox and its sidecars are refused: %v", got)
	}
	got = strings.Join(backendRefusals(keyless, nosidecars), "; ")
	if !strings.Contains(got, "services (the test-nosidecars sandbox backend has no sidecars)") || !strings.Contains(got, "a browser") || !strings.Contains(got, "a simulated person") {
		t.Errorf("sidecars: %s", got)
	}
	// Sidecars that aren't sealed run services, never the agent's code.
	unsealed := capsBackend{name: "test-unsealed", caps: sandbox.Capabilities{StrictEgress: true, Sidecars: true}}
	got = strings.Join(backendRefusals(keyless, unsealed), "; ")
	if strings.Contains(got, "services") || !strings.Contains(got, "a browser (the test-unsealed sandbox backend has no sealed sidecars") || !strings.Contains(got, "a simulated person (") {
		t.Errorf("unsealed sidecars: %s", got)
	}
	// A local MCP server needs isolated sidecars and the agent's address; a remote one doesn't.
	local := Case{ID: "m", World: World{MCP: []MCPServer{{Name: "notes", Cmd: []string{"x"}}, {Name: "docs", URL: "https://docs.test/mcp"}}}}
	if got := strings.Join(backendRefusals(local, unsealed), "; "); !strings.Contains(got, "a local MCP server (the test-unsealed sandbox backend has no isolated sidecars and the agent's address: the server runs in a container of its own") {
		t.Errorf("a local MCP server: %s", got)
	}
	local.World.MCP = local.World.MCP[1:]
	if got := backendRefusals(local, unsealed); len(got) > 0 {
		t.Errorf("a remote MCP server: %v", got)
	}
	// World.SetupFiles needs root exec.
	setup := Case{ID: "s", World: World{SetupFiles: "seed"}}
	if got := strings.Join(backendRefusals(setup, unsealed), "; "); !strings.Contains(got, "World.SetupFiles (the test-unsealed sandbox backend has no root exec") {
		t.Errorf("setup files: %s", got)
	}
	// So does Grade: its commands run on a snapshot only root can lock away from the agent.
	graded := Case{ID: "g", Grade: func(*Grader) {}}
	if got := strings.Join(backendRefusals(graded, unsealed), "; "); !strings.Contains(got, "Grade (the test-unsealed sandbox backend has no root exec") {
		t.Errorf("grade: %s", got)
	}
	docker, _ := sandbox.Lookup("")
	if got := backendRefusals(setup, docker); len(got) > 0 {
		t.Errorf("docker runs commands as root: %v", got)
	}
	if got := backendRefusals(graded, docker); len(got) > 0 {
		t.Errorf("docker grades: %v", got)
	}
	if got := backendRefusals(Case{ID: "m", World: World{MCP: []MCPServer{{Name: "notes", Cmd: []string{"x"}}}}}, docker); len(got) > 0 {
		t.Errorf("docker runs a local MCP server: %v", got)
	}
	if got := backendRefusals(c, docker); len(got) > 0 {
		t.Errorf("docker refuses nothing more: %v", got)
	}

	// validate reports it for the suite's backend; a run refuses before anything starts.
	rc := refCase(map[string]string{"key": "K"})
	s := NewSuite(Product{}, Cases(rc), SandboxBackend(loose.name))
	f := strings.Join(validateWith(s, nil).findings, "\n")
	if !strings.Contains(f, "refs: uses credentials (the test-loose sandbox backend has no strict egress: the agent could reach the network around the proxy): a run refuses it") {
		t.Errorf("findings:\n%s", f)
	}
	if f := strings.Join(validateOn(s, nil, "docker").findings, "\n"); strings.Contains(f, "sandbox backend") {
		t.Errorf("-sandbox docker overrides the suite's: %s", f)
	}
	_, _, err := runSuiteCase(context.Background(), s.lower(), runOptions{Case: rc.ID, RunDir: t.TempDir(), SuiteDir: t.TempDir()})
	if err == nil || !strings.Contains(err.Error(), "case refs: the sandbox can't support credentials (the test-loose sandbox backend") {
		t.Fatalf("got %v", err)
	}
	if !strings.Contains(strings.Join(validateOn(s, nil, "nope").findings, "\n"), "unknown sandbox backend \"nope\"") {
		t.Error("an unknown backend is a finding")
	}
}

// An Anthropic judge of a Claude Code run takes the harness's key; of any other harness's run,
// Anthropic's own variable, so a Codex or agy key never goes to Anthropic.
func TestJudgeKeyDefault(t *testing.T) {
	noLock := t.TempDir()
	for _, tc := range []struct{ harness, keyEnv, want string }{
		{"", "ANTHROPIC_API_KEY_RUNS", "ANTHROPIC_API_KEY_RUNS"},
		{"claude-code", "ANTHROPIC_API_KEY_RUNS", "ANTHROPIC_API_KEY_RUNS"},
		{"codex", "CODEX_API_KEY", ""},
		{"agy", "GEMINI_API_KEY", ""},
	} {
		o := runOptions{Harness: tc.harness, HarnessKeyEnv: tc.keyEnv, SuiteDir: noLock}
		if got := o.Judge(nil).KeyEnv; got != tc.want {
			t.Errorf("%q: judge key %q, want %q", tc.harness, got, tc.want)
		}
	}
	o := runOptions{Harness: "agy", HarnessKeyEnv: "GEMINI_API_KEY", JudgeKeyEnv: "MY_JUDGE_KEY", SuiteDir: noLock}
	if got := o.Judge(nil).KeyEnv; got != "MY_JUDGE_KEY" {
		t.Errorf("a given judge key: %q", got)
	}
}
