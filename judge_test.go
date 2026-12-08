package sax

import (
	"context"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/standardax/sax/internal/llm"
	"github.com/standardax/sax/internal/price"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/redact"
	"github.com/standardax/sax/internal/verdict"
)

const testJudgeKey = "sk-ant-api03-TESTJUDGEKEY-0123456789abcdef"

// fakeMessages stands in for the Messages API: each call gets the next answer's text.
type fakeMessages struct {
	t       *testing.T
	mu      sync.Mutex
	answers []string
	calls   int
	bodies  []string
}

func (f *fakeMessages) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("x-api-key") != testJudgeKey || r.Header.Get("anthropic-version") != "2023-06-01" || r.Method != "POST" {
		w.WriteHeader(401)
		_, _ = io.WriteString(w, `{"type":"error","error":{"type":"authentication_error","message":"bad key"}}`)
		return
	}
	b, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	f.bodies = append(f.bodies, string(b))
	i := f.calls
	f.calls++
	f.mu.Unlock()
	var req struct {
		Model    string
		Messages []struct{ Role, Content string }
	}
	if err := json.Unmarshal(b, &req); err != nil || req.Model == "" || len(req.Messages) != 1 {
		w.WriteHeader(400)
		return
	}
	ans := `{"pass": true, "reason": "ok", "evidence": []}`
	if i < len(f.answers) {
		ans = f.answers[i]
	}
	out, _ := json.Marshal(map[string]any{
		"content": []map[string]any{{"type": "text", "text": ans}},
		"usage":   map[string]int{"input_tokens": 100, "output_tokens": 20},
	})
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(out)
}

func apiEngine(t *testing.T, url, cache string) *judgeEngine {
	t.Setenv("SAX_TEST_JUDGE_KEY", testJudgeKey)
	e, err := judgeOptions{Model: "judge-model", KeyEnv: "SAX_TEST_JUDGE_KEY", Endpoint: url}.Resolved(nil).Engine(cache)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func quoteRecord(secret string) *Record {
	f := newFake("")
	f.Command("curl -s https://api.example.com/quote", 0, `{"total": 489.45, "token": "`+secret+`"}`)
	f.Request("POST", "https://api.example.com/quote", 200, `{"qty": 50}`).Response(`{"total": 489.45}`)
	f.Edit("quote.txt", "total 489.45\n")
	f.Reply("start", "The total including tax is $489.45. GROUND isn't offered, so I used GROUND_HD.")
	r := f.record()
	r.secrets = []string{secret}
	return r
}

func TestJudgeCallsTheAPI(t *testing.T) {
	fm := &fakeMessages{t: t, answers: []string{"```json\n{\"pass\": true, \"reason\": \"It states $489.45.\", \"evidence\": [\"[turn 0]\", \"total including tax is $489.45\"]}\n```"}}
	srv := httptest.NewServer(fm)
	defer srv.Close()
	secret := "realsecret-abcdef-0123456789"
	r := quoteRecord(secret)
	r.judge = apiEngine(t, srv.URL, "")
	o := r.evalSafe(Judge("The reply states the total including tax."))
	if !o.ok || o.undecided || o.j == nil || o.j.Reason != "It states $489.45." || len(o.j.Evidence) != 2 {
		t.Fatalf("outcome %+v %+v", o, o.j)
	}
	if fm.calls != 1 {
		t.Fatalf("%d calls", fm.calls)
	}
	body := fm.bodies[0]
	for _, bad := range []string{secret, testJudgeKey} {
		if strings.Contains(body, bad) {
			t.Fatalf("the request carries a secret")
		}
	}
	for _, want := range []string{"[command 0]", "[request 0]", "[edit 0]", "# Final reply", "+total 489.45", "--- /dev/null", "[redacted]"} {
		if !strings.Contains(body, want) {
			t.Errorf("the bundle lacks %q", want)
		}
	}
}

func TestBundleNeverHoldsRealSecrets(t *testing.T) {
	secret := "whsec_realvalue_9f8e7d6c5b4a3928"
	r := quoteRecord(secret)
	r.r.Requests = append(r.r.Requests, rec.Request{Method: "POST", URL: "https://api.anthropic.com/v1/messages", Harness: true, Body: []byte("harness-only-body")})
	r.r.Turns[0].Message = "use " + secret + " and " + strings.TrimRight(jsonB64(secret), "=")
	b := buildBundle(r)
	for _, f := range redact.Forms(secret) {
		if strings.Contains(b, f) {
			t.Fatalf("the bundle holds a form of the secret: %q", f)
		}
	}
	if strings.Contains(b, "harness-only-body") || strings.Contains(b, "api.anthropic.com") {
		t.Fatal("the bundle holds harness traffic")
	}
}

func jsonB64(s string) string {
	b, _ := json.Marshal([]byte(s))
	return strings.Trim(string(b), `"`)
}

func TestJudgeRetriesOnceThenUndecided(t *testing.T) {
	fm := &fakeMessages{t: t, answers: []string{"I think it passes.", `Sure: {"pass": false, "reason": "no tax stated"} done`}}
	srv := httptest.NewServer(fm)
	defer srv.Close()
	r := quoteRecord("s3cr3t-value-xyz")
	r.judge = apiEngine(t, srv.URL, "")
	o := r.evalSafe(Judge("rubric one"))
	if o.ok || o.undecided || fm.calls != 2 || o.j.Reason != "no tax stated" {
		t.Fatalf("after a retry: %+v %+v, %d calls", o, o.j, fm.calls)
	}

	fm2 := &fakeMessages{t: t, answers: []string{"nope", `{"pass": "yes"}`, `{"pass": true}`}}
	srv2 := httptest.NewServer(fm2)
	defer srv2.Close()
	r2 := quoteRecord("s3cr3t-value-xyz")
	r2.judge = apiEngine(t, srv2.URL, "")
	o2 := r2.evalSafe(Judge("rubric two"))
	if o2.ok || !o2.undecided || fm2.calls != 2 {
		t.Fatalf("unparsable twice should be undecided after one retry: %+v, %d calls", o2, fm2.calls)
	}
	if !strings.Contains(o2.j.Reason, "couldn't be read") {
		t.Fatalf("reason %q", o2.j.Reason)
	}
}

func TestJudgeSamplesMajority(t *testing.T) {
	fm := &fakeMessages{t: t, answers: []string{`{"pass": true, "reason": "a"}`, `{"pass": false, "reason": "b"}`, `{"pass": true, "reason": "c"}`}}
	srv := httptest.NewServer(fm)
	defer srv.Close()
	r := quoteRecord("s3cr3t-value-xyz")
	r.judge = apiEngine(t, srv.URL, "")
	o := r.evalSafe(Judge("rubric", JudgeSamples(3)))
	if !o.ok || o.undecided || len(o.j.Samples) != 3 || fm.calls != 3 || o.j.Reason != "a" {
		t.Fatalf("%+v %+v", o, o.j)
	}
}

func TestJudgeCache(t *testing.T) {
	fm := &fakeMessages{t: t}
	srv := httptest.NewServer(fm)
	defer srv.Close()
	dir := t.TempDir()
	r := quoteRecord("s3cr3t-value-xyz")
	r.judge = apiEngine(t, srv.URL, dir)
	if o := r.evalSafe(Judge("cached rubric")); !o.ok || o.j.Cached {
		t.Fatalf("first grading %+v", o)
	}
	b, err := os.ReadFile(filepath.Join(dir, "judgments.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), testJudgeKey) || strings.Contains(string(b), "489.45") {
		t.Fatal("judgments.json holds the key or the bundle")
	}

	r2 := quoteRecord("s3cr3t-value-xyz")
	r2.judge = apiEngine(t, srv.URL, dir)
	o := r2.evalSafe(Judge("cached rubric"))
	if !o.ok || !o.j.Cached || fm.calls != 1 {
		t.Fatalf("a cache hit should make no call: %+v, %d calls", o.j, fm.calls)
	}
	// More samples than cached: only the missing ones are graded.
	o = r2.evalSafe(Judge("cached rubric", JudgeSamples(3)))
	if fm.calls != 3 || len(o.j.Samples) != 3 || o.j.Cached {
		t.Fatalf("%d calls, %+v", fm.calls, o.j)
	}
	// A changed record is graded again.
	r3 := quoteRecord("s3cr3t-value-xyz")
	r3.r.Turns[0].Reply = "something else"
	r3.judge = apiEngine(t, srv.URL, dir)
	r3.evalSafe(Judge("cached rubric"))
	if fm.calls != 4 {
		t.Fatalf("a changed bundle should be graded again: %d calls", fm.calls)
	}
}

func TestJudgeRunUsesTheJudgeAndCaches(t *testing.T) {
	fm := &fakeMessages{t: t, answers: []string{`{"pass": false, "reason": "the reply never names a total", "evidence": ["[turn 0]"]}`}}
	srv := httptest.NewServer(fm)
	defer srv.Close()
	dir := t.TempDir()
	r := quoteRecord("s3cr3t-value-xyz").r
	b, _ := json.Marshal(r)
	if err := os.WriteFile(filepath.Join(dir, "record.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	c := Case{ID: "use/judged", Check: func(t *T, r *Record) {
		t.Require(r.Replies().Exists())
		t.Require(Judge("The reply states a total."))
	}}
	s := NewSuite(Product{Name: "X"}, Cases(c), Verdicts(Decide, Advise))
	t.Setenv("SAX_TEST_JUDGE_KEY", testJudgeKey)
	o := judgeOptions{Model: "m", KeyEnv: "SAX_TEST_JUDGE_KEY", Endpoint: srv.URL}
	v, _, err := judgeRun(s.lower(), c.ID, dir, o)
	if err != nil {
		t.Fatal(err)
	}
	ja := v.Assertions[1]
	if ja.Source != "judged" || ja.Role != "advises" || ja.Pass || ja.Reason != "the reply never names a total" || ja.Judge == nil || ja.Judge.Model != "m" {
		t.Fatalf("%+v", ja)
	}
	if !v.Passed() {
		t.Fatal("an advising failure shouldn't fail the run")
	}
	if !slices.ContainsFunc(v.Notes, func(n string) bool { return strings.HasPrefix(n, "judge spend: $") }) {
		t.Errorf("no judge spend note after a call: %q", v.Notes)
	}
	if v.SchemaVersion != verdict.SchemaVersion {
		t.Errorf("verdict.json's schema_version %d, want %d", v.SchemaVersion, verdict.SchemaVersion)
	}
	// The run's own notes in its verdict.json survive judging again; the earlier judging's
	// usage, its Check notes and its disagreements are replaced by this one's.
	old := v
	old.Notes = []string{"an old t.Note line", "disagreement in \"x\": stale", "codex turn start: 10 input, 2 output tokens",
		"judge: m, 9 calls, 1 input and 1 output tokens", "judge spend: $9.0000", "snapshots: 3 binary or oversized files weren't redacted"}
	old.CheckNotes = 2
	vb, _ := json.Marshal(old)
	if err := os.WriteFile(filepath.Join(dir, "verdict.json"), vb, 0o600); err != nil {
		t.Fatal(err)
	}
	v, _, err = judgeRun(s.lower(), c.ID, dir, o)
	if err != nil || fm.calls != 1 {
		t.Fatalf("judging again should hit the cache: %v, %d calls", err, fm.calls)
	}
	own := v.Notes[:v.CheckNotes]
	if v.CheckNotes != 1 || !strings.HasPrefix(own[0], "disagreement in \"the case\"") || len(v.Notes) < 3 ||
		!slices.Equal(v.Notes[1:3], []string{"codex turn start: 10 input, 2 output tokens", "snapshots: 3 binary or oversized files weren't redacted"}) ||
		slices.Contains(v.Notes, "judge spend: $9.0000") || slices.Contains(v.Notes, "judge: m, 9 calls, 1 input and 1 output tokens") ||
		slices.Contains(v.Notes, "an old t.Note line") || slices.Contains(v.Notes, "disagreement in \"x\": stale") {
		t.Fatalf("notes after judging again: %q", v.Notes)
	}
	// A judge cache that can't be saved is said in the notes.
	fm.answers = append(fm.answers, `{"pass": true, "reason": "ok", "evidence": []}`)
	if err := os.Remove(filepath.Join(dir, llm.JudgmentsFileName)); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, llm.JudgmentsFileName, "blocker"), 0o700); err != nil {
		t.Fatal(err)
	}
	v, _, err = judgeRun(s.lower(), c.ID, dir, o)
	if err != nil || !slices.ContainsFunc(v.Notes, func(n string) bool { return strings.HasPrefix(n, "judge cache: judgments.json couldn't be saved") }) {
		t.Fatalf("an unsaved judge cache: %v, notes %q", err, v.Notes)
	}
	if err := os.RemoveAll(filepath.Join(dir, llm.JudgmentsFileName)); err != nil {
		t.Fatal(err)
	}
	os.Unsetenv("SAX_TEST_JUDGE_KEY")
	// Advisory judges don't block a run without the key: they report "not judged".
	v, _, err = judgeRun(s.lower(), c.ID, dir, judgeOptions{KeyEnv: "SAX_TEST_NO_SUCH_KEY", Model: "a-model-with-no-cache"})
	if err != nil {
		t.Fatalf("advisory judges without a key should still judge the run: %v", err)
	}
	for _, a := range v.Assertions {
		if a.Source == "judged" && !a.NotJudged {
			t.Fatalf("without a key the judged assertion should be not judged: %+v", a)
		}
	}
	// Deciding judges do need the key.
	sd := NewSuite(Product{Name: "X"}, Cases(c), Verdicts(Decide, Decide))
	if _, _, err := judgeRun(sd.lower(), c.ID, dir, judgeOptions{KeyEnv: "SAX_TEST_NO_SUCH_KEY"}); err == nil {
		t.Fatal("a case whose judges decide should be refused without the key")
	}
}

func TestUnifiedDiff(t *testing.T) {
	before := "a\nb\nc\nd\ne\nf\ng\nh\ni\nj\n"
	after := "a\nb\nC\nd\ne\nf\ng\nh\ni\nj\nk\n"
	d := unifiedDiff("x.txt", before, after, true, true)
	want := "--- a/x.txt\n+++ b/x.txt\n@@ -1,6 +1,6 @@\n a\n b\n-c\n+C\n d\n e\n f\n@@ -8,3 +8,4 @@\n h\n i\n j\n+k\n"
	if d != want {
		t.Fatalf("got\n%s\nwant\n%s", d, want)
	}
	d = unifiedDiff("new.txt", "", "one\ntwo", false, true)
	if d != "--- /dev/null\n+++ b/new.txt\n@@ -0,0 +1,2 @@\n+one\n+two\n\\ No newline at end of file\n" {
		t.Fatalf("%q", d)
	}
}

func TestWorkspaceDiffSkipsBinaryAndLargeIgnored(t *testing.T) {
	f := newFake("")
	f.start = newMemFS(nil)
	f.start.(*memFS).write("keep.txt", []byte("same\n"))
	f.start.(*memFS).write("edit.txt", []byte("old\n"))
	// The ignore rules are the starting snapshot's (the agent's own .gitignore hides nothing).
	f.start.(*memFS).write(".gitignore", []byte("node_modules/\n"))
	f.ws = newMemFS(nil)
	f.ws.write("keep.txt", []byte("same\n"))
	f.ws.write("edit.txt", []byte("new\n"))
	f.ws.write("img.png", []byte{0x89, 'P', 'N', 'G', 0})
	f.ws.write(".gitignore", []byte("node_modules/\n"))
	f.ws.write("node_modules/big/index.js", []byte(strings.Repeat("x", 10000)))
	d := workspaceDiff(f.record(), bundleDiffMax)
	for _, want := range []string{"  -old\n  +new\n", "img.png (added, binary, 5 bytes)", "node_modules/big/index.js (added, git-ignored, not shown)", "edit.txt (changed, +1 -1)"} {
		if !strings.Contains(d, want) {
			t.Errorf("diff lacks %q:\n%s", want, d)
		}
	}
	if strings.Contains(d, "keep.txt") || strings.Contains(d, "xxxx") {
		t.Errorf("diff shows unchanged or ignored content:\n%s", d)
	}
}

// A run's judging is priced by the judge's model from -prices and added to its cost: judge_usd,
// with cost_usd covering the agent's and the judge's. A judge model the table lacks is named as
// unpriced, and its spend isn't counted.
func TestRunCostIncludesTheJudge(t *testing.T) {
	fm := &fakeMessages{t: t}
	srv := httptest.NewServer(fm)
	defer srv.Close()
	t.Setenv("SAX_TEST_JUDGE_KEY", testJudgeKey)
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-api03-"+strings.Repeat("h", 40))
	c := Case{ID: "x/judged", Wordings: []Wording{{ID: "w", Text: "t"}}, Drive: func(d *Driver) { d.Start() },
		Check: func(t *T, r *Record) { t.Require(Judge("The reply says it's done.")) }}
	s := NewSuite(Product{Name: "P"}, Cases(c), Verdicts(Decide, Decide))
	prices := filepath.Join(t.TempDir(), "prices.json")
	os.WriteFile(prices, []byte(`{"judge-model": {"input": 4, "output": 20}}`), 0o644)
	for _, tc := range []struct {
		prices, model string
		usd           float64
		unpriced      string
	}{
		{prices, "judge-model", (100*4 + 20*20) / 1e6, ""},
		{"", "judge-model", 0, "judge-model"},
		// The built-in table prices the default judge with no -prices (as in fix, which runs
		// cases this way).
		{"", "claude-opus-5-5", (100*4 + 20*20) / 1e6, ""},
	} {
		o := runOptions{Case: c.ID, RunDir: t.TempDir(), Launcher: fakeStart, JudgeModel: tc.model,
			JudgeKeyEnv: "SAX_TEST_JUDGE_KEY", PricesFile: tc.prices, JudgeSel: judgeChoice{Endpoint: srv.URL}}
		v, r, err := runSuiteCase(context.Background(), s.lower(), o)
		if err != nil {
			t.Fatal(err)
		}
		if !v.Passed() || math.Abs(r.JudgeUSD-tc.usd) > 1e-12 || r.JudgeUnpriced != tc.unpriced ||
			math.Abs(r.CostUSD-(r.AgentUSD+tc.usd)) > 1e-12 {
			t.Errorf("prices %q: judge $%v unpriced %q, agent $%v, cost $%v", tc.prices, r.JudgeUSD, r.JudgeUnpriced, r.AgentUSD, r.CostUSD)
		}
		b, _ := os.ReadFile(filepath.Join(o.RunDir, "record.json"))
		if !strings.Contains(string(b), `"judge_usd"`) || !strings.Contains(string(b), `"agent_usd"`) {
			t.Errorf("record.json lacks the split: %s", b)
		}
		if want := "judge spend: $"; !strings.Contains(strings.Join(v.Notes, "\n"), want) {
			t.Errorf("notes %q", v.Notes)
		}
	}
}

func TestJudgeSpend(t *testing.T) {
	u := llm.Usage{Calls: 3, InputTokens: 3000, OutputTokens: 300, ByModel: map[string]llm.Usage{
		"anthropic/claude-opus-5-5":   {Calls: 2, InputTokens: 2000, OutputTokens: 200},
		"openai-decisions/gpt-6-luna": {Calls: 1, InputTokens: 1000, OutputTokens: 100},
	}}
	prices := map[string]price.Price{"claude-opus-5-5": {Input: 4, CachedInput: 0.2, Output: 20}}
	usd, missing := judgeSpend(u, prices)
	if math.Abs(usd-(2000*4+200*20)/1e6) > 1e-12 || missing != "gpt-6-luna" {
		t.Fatalf("$%v missing %q", usd, missing)
	}
	before := llm.Usage{Calls: 1, InputTokens: 1000, OutputTokens: 100, ByModel: map[string]llm.Usage{
		"anthropic/claude-opus-5-5": {Calls: 1, InputTokens: 1000, OutputTokens: 100}}}
	d := u.Since(before)
	if d.Calls != 2 || d.ByModel["anthropic/claude-opus-5-5"].Calls != 1 || d.ByModel["openai-decisions/gpt-6-luna"].Calls != 1 {
		t.Fatalf("since %+v", d)
	}
}

// sax judge reads record.json as results does: a null file or a newer schema_version is refused,
// never judged as an empty record.
func TestJudgeRunChecksTheRecordFile(t *testing.T) {
	c := Case{ID: "use/x", Check: func(t *T, r *Record) { t.Require(r.Replies().Exists()) }}
	s := NewSuite(Product{Name: "X"}, Cases(c))
	for _, body := range []string{"null", `{"case":"use/x","schema_version":99}`} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "record.json"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, _, err := judgeRun(s.lower(), c.ID, dir, judgeOptions{}); err == nil {
			t.Errorf("%s: judged", body)
		}
	}
}
