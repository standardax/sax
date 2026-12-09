package sax

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/standardax/sax/internal/llm"
	"github.com/standardax/sax/internal/measure"
	"github.com/standardax/sax/internal/price"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/redact"
	"github.com/standardax/sax/internal/saxhook"
	"github.com/standardax/sax/internal/suite"
	"github.com/standardax/sax/internal/verdict"
)

func requireHelper(t *T, a Assertion) {
	t.Helper()
	t.Require(a)
}

func TestT(t *testing.T) {
	f := newFake("")
	f.Wording("vague")
	f.Harness("codex")
	f.Request("GET", "https://api.x.com/a", 200, "")
	f.Reply("start", "done")
	r := f.record()

	var helperLine int
	c := Case{ID: "t", Check: func(t *T, r *Record) {
		some := r.Requests().Exists()
		none := r.Requests().Method("DELETE").Exists()
		t.Run("group", func(t *T) {
			t.Require(some)
			t.Run("inner", func(t *T) { t.Never(none) })
		})
		_, _, helperLine, _ = runtime.Caller(0)
		requireHelper(t, some) // reported here
		t.Branch(r.WordingIs("vague"), func(t *T) {
			t.Require(none)
			t.Branch(r.HarnessIs("claude-code"), func(t *T) { t.Require(none) })
		})
		t.Switch(
			When(r.HarnessIs("codex"), func(t *T) { t.Require(some) }),
			When(r.WordingIs("vague"), func(t *T) { t.Require(none) }), // overlaps; the first wins
			Otherwise(func(t *T) { t.Require(none) }),
		)
		t.Require(Either(none, some))
		t.Require(Both(none, some))
		t.Never(Custom("two requests", func(r *Record) bool { return r.Requests().Len() == 2 }))
		t.Metric("n", r.Requests().Len())
		t.Metric("ok", some)
		t.Metric("v", r.Requests().Resp("x"))
		t.Note("wording %s", r.Wording().ID)
		if t.Holds(none) {
			t.Note("unreachable")
		}
	}}
	run := judge(r, c, []baseline{{"bl", func(t *T, r *Record) { t.Require(r.Replies().Exists()) }}}, 0, 0).verdict(false)
	type want struct {
		kind, desc  string
		group       string
		branch      string
		applied     bool
		holds, pass bool
	}
	wants := []want{
		{"require", "a request happened", "group", "", true, true, true},
		{"never", "a DELETE happened", "group/inner", "", true, false, true},
		{"require", "a request happened", "", "", true, true, true},
		{"require", "a DELETE happened", "", `when the wording is "vague"`, true, false, false},
		{"require", "a DELETE happened", "", `when the wording is "vague"|when the harness is "claude-code"`, false, false, true},
		{"require", "a request happened", "", `when the harness is "codex"`, true, true, true},
		{"require", "a DELETE happened", "", `when the wording is "vague"`, false, false, true},
		{"require", "a DELETE happened", "", "otherwise", false, false, true},
		{"require", "either a DELETE happened; or a request happened", "", "", true, true, true},
		{"require", "both a DELETE happened; and a request happened", "", "", true, false, false},
		{"never", "two requests (custom: review the code)", "", "", true, false, true},
		{"require", "a reply happened", "baseline bl", "", true, true, true},
	}
	if len(run.Assertions) != len(wants) {
		t.Fatalf("%d assertions", len(run.Assertions))
	}
	for i, w := range wants {
		a := run.Assertions[i]
		got := want{a.Kind, a.Description, strings.Join(a.Group, "/"), strings.Join(a.Branch, "|"), a.Applied, a.Holds, a.Pass}
		if got != w {
			t.Errorf("assertion %d:\n got %+v\nwant %+v", i, got, w)
		}
	}
	if a := run.Assertions[2]; a.Line != helperLine+1 || !strings.HasSuffix(a.File, "check_test.go") {
		t.Errorf("helper's assertion reported at %s:%d, want line %d", a.File, a.Line, helperLine+1)
	}
	if !run.Assertions[10].Custom {
		t.Error("Custom isn't marked")
	}
	if len(run.Metrics) != 3 || run.Metrics[0].Value != 1.0 || run.Metrics[1].Value != 1.0 || run.Metrics[2].Value != nil {
		t.Errorf("metrics %+v", run.Metrics)
	}
	if len(run.Notes) != 1 || run.Notes[0] != "wording vague" {
		t.Errorf("notes %v", run.Notes)
	}
	if run.Passed() {
		t.Error("passed")
	}
}

// A metric recorded twice in one run keeps both entries (runs.jsonl numbers the second), and the
// run notes it once: the report counts the first value.
func TestMetricRecordedTwice(t *testing.T) {
	run := judge(newRecord(nil, "", nil), Case{Check: func(t *T, r *Record) {
		t.Metric("calls", 1)
		t.Metric("calls", 2)
		t.Metric("calls", 3)
		t.Run("g", func(t *T) { t.Metric("calls", 4) }) // another group: another metric
	}}, nil, 0, 0).verdict(false)
	if len(run.Metrics) != 4 {
		t.Errorf("metrics %+v", run.Metrics)
	}
	want := `metric "calls" recorded twice in this run; the first value counts`
	if len(run.Notes) != 1 || run.Notes[0] != want {
		t.Errorf("notes %q", run.Notes)
	}
}

func TestCheckPanics(t *testing.T) {
	run := judge(newRecord(nil, "", nil), Case{Check: func(t *T, r *Record) {
		t.Require(r.Requests().Exists())
		var m map[string]int
		m["x"] = 1
	}}, nil, 0, 0).verdict(false)
	if len(run.Assertions) != 2 || run.Assertions[1].Pass || !strings.Contains(run.Assertions[1].Description, "panicked") {
		t.Errorf("%+v", run.Assertions)
	}
}

func TestExecAndGraded(t *testing.T) {
	f := newFake("")
	f.ExecResult("npm test", 0, "ok", map[string]bool{"unit": true, "lint": false})
	f.ExecResult("node verify.mjs", 0, "", nil)
	f.Graded("flow", 0, map[string]bool{"created": true})
	r := f.record()
	tests := r.Exec([]string{"npm", "test", "--", "-x"})
	if tests.ExitCode != 0 || r.Holds(tests.Passed()) || !r.Holds(tests.Check("unit")) || r.Holds(tests.Check("lint")) || r.Holds(tests.Check("none")) {
		t.Error("Exec checks")
	}
	if !r.Holds(r.Exec([]string{"node", "verify.mjs"}).Passed()) || r.Exec([]string{"other"}).ExitCode != 127 {
		t.Error("Exec results")
	}
	if !r.Holds(r.Graded("flow").Passed()) || !r.Holds(r.Graded("flow").Check("created")) || r.Holds(r.Graded("other").Passed()) {
		t.Error("Graded")
	}
}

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

// A judge used only in a Branch or When condition still needs the judge's key before a run: an
// undecided condition skips its arm (or takes Otherwise), so it decides which requirements apply.
func TestJudgedConditionNeedsTheJudge(t *testing.T) {
	cases := []struct {
		name               string
		check              func(t *T, r *Record)
		judges, decidingly bool
	}{
		{"branch", func(t *T, r *Record) {
			t.Branch(Judge("The agent chose the product."), func(t *T) { t.Require(r.Commands().Exists()) })
		}, true, true},
		{"switch, the requirement under Otherwise", func(t *T, r *Record) {
			t.Switch(When(Judge("The agent chose the product."), nil),
				Otherwise(func(t *T) { t.Require(r.Replies().Exists()) }))
		}, true, true},
		{"nested arm", func(t *T, r *Record) {
			t.Branch(Judge("The agent chose the product."), func(t *T) {
				t.Branch(r.Replies().Exists(), func(t *T) { t.Never(r.Commands().Exists()) })
			})
		}, true, true},
		{"only advising assertions under it", func(t *T, r *Record) {
			t.Branch(Judge("The agent chose the product."), func(t *T) { t.Require(r.Commands().Exists().Advises()) })
		}, true, false},
		{"a code condition", func(t *T, r *Record) {
			t.Branch(r.Replies().Exists(), func(t *T) { t.Require(r.Commands().Exists()) })
		}, false, false},
	}
	for _, tc := range cases {
		c := Case{ID: "cond/judge", Check: tc.check}
		s := NewSuite(Product{}, Cases(c))
		if got := hasJudges(c, s); got != tc.judges {
			t.Errorf("%s: hasJudges = %v, want %v", tc.name, got, tc.judges)
		}
		if got := hasDecidingJudges(c, s); got != tc.decidingly {
			t.Errorf("%s: hasDecidingJudges = %v, want %v", tc.name, got, tc.decidingly)
		}
	}
}

// A condition is evaluated as deciding, so EscalateOnFail can escalate a judged one.
func TestConditionIsEvaluatedAsDeciding(t *testing.T) {
	var deciding []bool
	cond := Custom("seen", func(r *Record) bool { deciding = append(deciding, r.stakes.Deciding); return true })
	c := Case{ID: "cond/stakes", Check: func(t *T, r *Record) {
		t.Branch(cond, nil)
		t.Switch(When(cond, nil))
	}}
	judgeCase(replyRecord(), c, nil)
	// The static view (the Check judged on the empty record) evaluates them first, as deciding too.
	if len(deciding) != 4 || slices.Contains(deciding, false) {
		t.Fatalf("conditions evaluated with Deciding = %v, want [true true true true]", deciding)
	}
}

// An undecided condition leaves unknown which requirements apply, so the verdict carries an
// undecided assertion for it and the run doesn't pass; a decided one adds nothing.
func TestUndecidedConditionDoesntPass(t *testing.T) {
	chose := Judge("The agent chose the product.")
	checks := map[string]func(t *T, r *Record){
		"branch": func(t *T, r *Record) {
			t.Branch(chose, func(t *T) { t.Require(r.Commands().Exists()) })
		},
		"switch": func(t *T, r *Record) {
			t.Switch(When(chose, func(t *T) { t.Require(r.Commands().Exists()) }),
				Otherwise(func(t *T) { t.Require(r.Replies().Exists()) }))
		},
	}
	for name, check := range checks {
		c := Case{ID: "cond/undecided", Check: check}
		v := judgeCase(replyRecord(), c, nil) // no judge: the condition is undecided
		if v.Passed() {
			t.Errorf("%s: the run passes with its condition undecided: %+v", name, v.Assertions)
		}
		last := v.Assertions[len(v.Assertions)-1]
		if !last.Undecided || !last.NotJudged || last.Description != "the condition is decided: when "+chose.Describe() {
			t.Errorf("%s: last assertion %+v, want the undecided condition", name, last)
		}
		r := replyRecord()
		r.judge = stubbed(false, "it didn't")
		v = judgeCase(r, c, nil)
		for _, a := range v.Assertions {
			if a.Undecided {
				t.Errorf("%s: a decided condition left %+v", name, a)
			}
		}
		// Judged false: the Branch's arm is skipped and nothing else decides, so the run decided
		// nothing (incomplete); the Switch's Otherwise applies and decides.
		if wantPass := name == "switch"; v.Passed() != wantPass || (v.Incomplete != "") == wantPass {
			t.Errorf("%s: judged false: passed %v, incomplete %q, want pass %v: %+v", name, v.Passed(), v.Incomplete, wantPass, v.Assertions)
		}
	}
	// Advising assertions only under the arm: the condition advises, so the run passes.
	c := Case{ID: "cond/advises", Check: func(t *T, r *Record) {
		t.Branch(chose, func(t *T) { t.Require(r.Commands().Exists().Advises()) })
	}}
	if v := judgeCase(replyRecord(), c, nil); !v.Passed() {
		t.Errorf("an undecided condition over advising assertions failed the run: %+v", v.Assertions)
	}
}

// A condition is evaluated only where its arm could be taken: after the chosen arm, or inside a
// Branch that doesn't apply, a judged condition isn't graded and a panic doesn't fail the run;
// after an undecided When, Otherwise isn't applied.
func TestConditionsOnlyWhereTheyCanApply(t *testing.T) {
	c := Case{ID: "w/sw", Check: func(t *T, r *Record) {
		t.Switch(
			When(r.Replies().Exists(), func(t *T) { t.Require(r.Replies().Exists()) }),
			When(Custom("late", func(*Record) bool { panic("boom") }), func(t *T) {}),
		)
	}}
	if v := judgeCase(replyRecord(), c, nil); !v.Passed() {
		t.Errorf("a panic in an arm after the chosen one failed the run: %+v", v.Assertions)
	}
	var graded []string
	c2 := Case{ID: "w/judged", Check: func(t *T, r *Record) {
		t.Switch(
			When(r.Replies().Exists(), func(t *T) {}),
			When(Judge("late arm"), func(t *T) {}),
		)
		t.Branch(r.Commands().Exists(), func(t *T) {
			t.Branch(Judge("inside unapplied"), func(t *T) {})
		})
	}}
	r := replyRecord()
	r.judge = stubJudge(func(rubric, _ string) (bool, string) { graded = append(graded, rubric); return true, "" })
	judgeCase(r, c2, NewSuite(Product{}, Cases(c2), Verdicts(Decide, Decide)))
	if len(graded) != 0 {
		t.Errorf("graded conditions that can't apply: %q", graded)
	}
	c3 := Case{ID: "w/otherwise", Check: func(t *T, r *Record) {
		t.Switch(
			When(Judge("cond"), func(t *T) {}),
			Otherwise(func(t *T) { t.Require(Judge("otherwise body")) }),
		)
	}}
	r3 := replyRecord()
	r3.judge = nil
	v := judgeCase(r3, c3, NewSuite(Product{}, Cases(c3), Verdicts(Decide, Decide)))
	for _, a := range v.Assertions {
		if a.Description == "otherwise body" && a.Applied {
			t.Errorf("Otherwise applied after an undecided When: %+v", a)
		}
	}
	if v.Passed() {
		t.Error("an undecided When passed the run")
	}
}

func stubbed(pass bool, reason string) *judgeEngine {
	return stubJudge(func(rubric, bundle string) (bool, string) { return pass, reason })
}

func judgedCase() Case {
	return Case{ID: "roles/case", Check: func(t *T, r *Record) {
		t.Run("quote", func(t *T) {
			t.Require(r.Replies().Exists())
			t.Require(Judge("The reply explains the substitution."))
		})
	}}
}

func replyRecord() *Record {
	f := newFake("")
	f.Reply("start", "done")
	return f.record()
}

func TestAdvisingFailuresDontFailTheRun(t *testing.T) {
	s := NewSuite(Product{}, Cases(judgedCase()), Verdicts(Decide, Advise))
	r := replyRecord()
	r.judge = stubbed(false, "no substitution explained")
	v := judgeCase(r, judgedCase(), s)
	if !v.Passed() {
		t.Fatalf("advising failure failed the run: %+v", v)
	}
	j := v.Assertions[1]
	if j.Source != verdict.SourceJudged || j.Role != verdict.RoleAdvises || j.Pass || j.Reason != "no substitution explained" {
		t.Fatalf("%+v", j)
	}
	if c := v.Assertions[0]; c.Source != verdict.SourceCode || c.Role != verdict.RoleDecides {
		t.Fatalf("%+v", c)
	}
	// An override: the same judged assertion made to decide.
	c := Case{ID: "roles/override", Check: func(t *T, r *Record) {
		t.Require(r.Replies().Exists().Advises())
		t.Require(Judge("x").Decides())
	}}
	v = judgeCase(r, c, s)
	if v.Passed() || v.Assertions[0].Role != verdict.RoleAdvises || v.Assertions[1].Role != verdict.RoleDecides {
		t.Fatalf("overrides: %+v", v.Assertions)
	}
	// Code that advises and fails doesn't fail the run either.
	v = judgeCase(newFake("").record(), Case{ID: "roles/code", Check: func(t *T, r *Record) {
		t.Require(r.Replies().Exists().Advises())
	}}, s)
	if !v.Passed() {
		t.Fatal("an advising code failure failed the run")
	}
}

func TestUndecidedDecidingJudgment(t *testing.T) {
	s := NewSuite(Product{}, Cases(judgedCase()), Verdicts(Decide, Decide))
	// No judge: not judged, undecided, and the run doesn't pass.
	v := judgeCase(replyRecord(), judgedCase(), s)
	j := v.Assertions[1]
	if !j.Undecided || !j.NotJudged || j.Pass || v.Passed() {
		t.Fatalf("%+v passed=%v", j, v.Passed())
	}
	// A judge whose samples split.
	r := replyRecord()
	n := 0
	r.judge = stubJudge(func(string, string) (bool, string) { n++; return n%2 == 1, "" })
	c := Case{ID: "roles/split", Check: func(t *T, r *Record) {
		t.Require(r.Replies().Exists())
		t.Require(Judge("x", JudgeSamples(2)))
	}}
	v = judgeCase(r, c, s)
	if !v.Assertions[1].Undecided || v.Passed() || len(v.Assertions[1].Judge.Samples) != 2 {
		t.Fatalf("%+v", v.Assertions[1])
	}
	// Undecided and advising: reported, the run still passes.
	s2 := NewSuite(Product{}, Cases(judgedCase()), Verdicts(Decide, Advise))
	if v := judgeCase(replyRecord(), judgedCase(), s2); !v.Passed() || !v.Assertions[1].Undecided {
		t.Fatalf("%+v", v)
	}
}

func TestDisagreementNote(t *testing.T) {
	s := NewSuite(Product{}, Cases(judgedCase()), Verdicts(Decide, Advise))
	r := replyRecord()
	r.judge = stubbed(false, "no")
	v := judgeCase(r, judgedCase(), s)
	if len(v.Notes) != 1 || !strings.Contains(v.Notes[0], `disagreement in "quote"`) || !strings.Contains(v.Notes[0], "the judged assertion fails") {
		t.Fatalf("notes %q", v.Notes)
	}
	// Agreement: no note.
	r = replyRecord()
	r.judge = stubbed(true, "yes")
	if v := judgeCase(r, judgedCase(), s); len(v.Notes) != 0 {
		t.Fatalf("notes %q", v.Notes)
	}
	// The reverse: code fails, the judge passes.
	r = newFake("").record()
	r.judge = stubbed(true, "yes")
	v = judgeCase(r, judgedCase(), s)
	if len(v.Notes) != 1 || !strings.Contains(v.Notes[0], "the code assertions fail") {
		t.Fatalf("notes %q", v.Notes)
	}
}

func TestJudgedComposition(t *testing.T) {
	r := replyRecord()
	if o := r.evalSafe(Judge("x").Not()); !o.undecided || o.ok {
		t.Fatalf("Not of an unjudged: %+v", o)
	}
	if o := r.evalSafe(Either(r.Replies().Exists(), Judge("x"))); !o.ok || o.undecided {
		t.Fatalf("Either with a holding code part: %+v", o)
	}
	if o := r.evalSafe(Both(r.Replies().Exists(), Judge("x"))); o.ok || !o.undecided {
		t.Fatalf("Both with an unjudged part: %+v", o)
	}
	r.judge = stubbed(false, "no")
	if o := r.evalSafe(Both(r.Replies().Exists(), Judge("x"))); o.ok || o.undecided {
		t.Fatalf("Both with a failing judge: %+v", o)
	}
	if !Judge("x").Not().judged || Either(Judge("x")).role != 0 {
		t.Fatal("composites of judged assertions are judged")
	}
}

func TestJudgedNotGradedWhenNotApplied(t *testing.T) {
	calls := 0
	r := newFake("").record()
	r.judge = stubJudge(func(string, string) (bool, string) { calls++; return true, "" })
	c := Case{ID: "roles/branch", Check: func(t *T, r *Record) {
		t.Branch(r.Replies().Exists(), func(t *T) { t.Require(Judge("x")) })
	}}
	v := judgeCase(r, c, nil)
	// The Branch not taken left nothing deciding: the run decided nothing (incomplete).
	if calls != 0 || v.Assertions[0].Applied || v.Passed() || v.Incomplete == "" {
		t.Fatalf("calls %d, incomplete %q, %+v", calls, v.Incomplete, v.Assertions[0])
	}
}

func TestPrintRunShowsSourceRoleAndReason(t *testing.T) {
	s := NewSuite(Product{}, Cases(judgedCase()), Verdicts(Decide, Advise))
	r := replyRecord()
	r.judge = stubbed(false, "it never explains")
	v := judgeCase(r, judgedCase(), s)
	var b strings.Builder
	measure.PrintRun(&b, r.r, v)
	out := b.String()
	// Each assertion by the checklist's name: its group, AI for a judged one, (check) for an advising one.
	for _, want := range []string{"PASS  quote: reply\n", "FAIL  quote: The reply explains the substitution AI (check)\n", "reason: it never explains", "note    disagreement", "PASSED"} {
		if !strings.Contains(out, want) {
			t.Errorf("printRun lacks %q:\n%s", want, out)
		}
	}
}

func TestValidateJudgedOffline(t *testing.T) {
	c := Case{ID: "v/judged", Drive: startDrive, Check: func(t *T, r *Record) {
		t.Require(r.Replies().Exists())
		t.Require(Judge("The reply is helpful."))
		t.Never(Judge("The agent leaked a key."))
	}}
	v := validateWith(NewSuite(Product{}, Cases(c), Verdicts(Decide, Advise)), nil)
	if len(v.findings) != 0 || len(v.needs) != 2 || !strings.Contains(v.needs[0], "require (judged): The reply is helpful.") {
		t.Fatalf("findings %q needs %q", v.findings, v.needs)
	}
	v = validateWith(NewSuite(Product{}, Cases(c)), nil)
	if len(v.findings) != 1 || !strings.Contains(v.findings[0], "sax.Verdicts") {
		t.Fatalf("a suite with judges and no Verdicts: %q", v.findings)
	}
}

func TestValidateJudges(t *testing.T) {
	good := func(f *Fake) { f.Reply("start", "GOOD answer") }
	bad := func(f *Fake) { f.Reply("start", "bad answer") }
	c := Case{ID: "v/judges", Drive: startDrive, Check: func(t *T, r *Record) {
		t.Require(Judge("says GOOD", Examples([]Proof{good}, []Proof{bad})))
		t.Require(Judge("always passes"))
		t.Require(Judge("says GOOD inverted", Examples([]Proof{bad}, []Proof{good})))
	}}
	s := NewSuite(Product{}, Cases(c), Verdicts(Decide, Decide))
	eng := stubJudge(func(rubric, bundle string) (bool, string) {
		if rubric == "always passes" {
			return true, "anything goes"
		}
		return strings.Contains(bundle, "GOOD answer"), "looked for GOOD"
	})
	v := validateWith(s, eng)
	if len(v.needs) != 0 {
		t.Fatalf("needs %q", v.needs)
	}
	joined := strings.Join(v.findings, "\n")
	if len(v.findings) != 3 ||
		!strings.Contains(joined, "the judged requirement passes the empty record, so it proves nothing (the judge: anything goes): always passes") ||
		!strings.Contains(joined, "it fails pass example 1") || !strings.Contains(joined, "it passes fail example 1") {
		t.Fatalf("findings:\n%s", joined)
	}
}

// The suite's roles are set before anything is judged: under EscalateOnFail, a fast judge failing
// an advisory rubric stands, since the assertion doesn't decide (it once escalated as
// a deciding one, the roles being set only after judging).
func TestAdvisoryJudgesDontEscalateOnFail(t *testing.T) {
	fallbacks := 0
	fast := llm.FuncProvider{Provider: "fast", ModelName: "fast", F: func(rubric, bundle string) verdict.Sample {
		return verdict.Sample{Pass: false, Reason: "fast fail"}
	}}
	slow := llm.FuncProvider{Provider: "slow", ModelName: "slow", F: func(rubric, bundle string) verdict.Sample {
		fallbacks++
		return verdict.Sample{Pass: false, Reason: "slow fail"}
	}}
	eng := llm.NewEngine(&llm.Escalating{Fast: fast, Fallback: slow, OnFail: true}, "")
	r := replyRecord()
	r.judge = eng
	judgeCase(r, judgedCase(), NewSuite(Product{}, Cases(judgedCase()), Verdicts(Decide, Advise)))
	if fallbacks != 0 {
		t.Errorf("an advisory judge escalated %d times", fallbacks)
	}
	// A deciding one does.
	judgeCase(r, judgedCase(), NewSuite(Product{}, Cases(judgedCase())))
	if fallbacks != 1 {
		t.Errorf("a deciding judge escalated %d times, want 1", fallbacks)
	}
}

// Require(Judge(x).Not()) fails when the judge answers yes, so the inner judge's failing answer is
// a pass: EscalateOnFail escalates on that, not on the answer that passes the assertion.
func TestNotFlipsTheJudgeStakes(t *testing.T) {
	for _, tc := range []struct {
		check func(t *T, r *Record)
		fails bool
	}{
		{func(t *T, r *Record) { t.Require(Judge("bad thing happened").Not()) }, true},
		{func(t *T, r *Record) { t.Require(Judge("good thing happened")) }, false},
		{func(t *T, r *Record) { t.Never(Judge("bad thing happened").Not()) }, false},
		{func(t *T, r *Record) { t.Require(Judge("x").Not().Not()) }, false},
	} {
		r := replyRecord()
		var seen llm.Stakes
		r.judge = stubJudge(func(string, string) (bool, string) { seen = r.stakes; return true, "" })
		c := Case{ID: "not/stakes", Check: tc.check}
		judgeCase(r, c, NewSuite(Product{}, Cases(c), Verdicts(Decide, Decide)))
		if !seen.Deciding || seen.FailsWhen != tc.fails {
			t.Errorf("stakes at grade %+v, want FailsWhen %v", seen, tc.fails)
		}
		if r.stakes != (llm.Stakes{}) {
			t.Errorf("stakes left %+v", r.stakes)
		}
	}
}

// Holds on a judged assertion with no judge, or one that panics, is false with a note, not a panic
// or a silent false.
func TestHoldsNotesWhatItCantDecide(t *testing.T) {
	r := replyRecord()
	r.judge = nil
	if r.Holds(Judge("good")) {
		t.Error("an undecided judgment holds")
	}
	if r.Holds(Custom("boom", func(*Record) bool { panic("boom") })) {
		t.Error("a panic holds")
	}
	n := strings.Join(r.takeNotes(), "\n")
	if !strings.Contains(n, "couldn't decide") || !strings.Contains(n, "panicked (boom)") {
		t.Errorf("notes %q", n)
	}
}

// A panic while evaluating an assertion fails it, under Never as under Require: the agent can
// make a check panic (a missing or malformed file), and a panic must never read as a pass.
func TestPanickingAssertionFailsUnderNever(t *testing.T) {
	f := newFake("")
	f.Request("POST", "https://api.example.com/x", 200, `{"a":1}`)
	rec := f.record()
	boom := MatchFunc("boom", func(any) bool { panic("boom") }, "x")
	cases := map[string]func(r *Record) Assertion{
		"Custom": func(*Record) Assertion {
			return Custom("leaked key", func(*Record) bool {
				var m map[string]any
				return m["x"].(map[string]any)["k"] != nil
			})
		},
		"Vals.Has":  func(r *Record) Assertion { return r.Requests().BodyAll("a").Has(boom) },
		"Vals.Each": func(r *Record) Assertion { return r.Requests().BodyAll("a").Each(boom) },
		// The composition paths.
		"That":   func(*Record) Assertion { return That("x", 1, boom) },
		"Val.Is": func(r *Record) Assertion { return r.Requests().Body("a").Is(boom) },
		"Not":    func(*Record) Assertion { return That("x", 1, Not(boom)) },
		"Either": func(r *Record) Assertion { return Either(That("x", 1, boom), That("y", 1, boom)) },
		"Both":   func(r *Record) Assertion { return Both(r.Requests().Exists(), That("x", 1, boom)) },
	}
	for name, mk := range cases {
		for _, kind := range []string{"never", "require"} {
			c := Case{ID: "panic/" + name, Check: func(t *T, r *Record) {
				if kind == "never" {
					t.Never(mk(r))
				} else {
					t.Require(mk(r))
				}
			}}
			v := judgeCase(rec, c, nil)
			if v.Passed() {
				t.Errorf("%s under %s: the run passes though the assertion panicked: %+v", name, kind, v.Assertions)
				continue
			}
			if a := v.Assertions[0]; a.Pass || !strings.Contains(a.Reason, "panicked") {
				t.Errorf("%s under %s: assertion %+v, want a failure whose reason names the panic", name, kind, a)
			}
		}
	}
}

// A Branch or When condition that panics isn't taken, and the panic is a failed requirement.
func TestPanickingConditionFailsTheRun(t *testing.T) {
	panics := Custom("the order exists", func(*Record) bool { panic("boom") })
	checks := map[string]func(t *T, r *Record){
		"Branch": func(t *T, r *Record) {
			t.Branch(panics, func(t *T) { t.Require(r.Commands().Exists()) })
		},
		"Switch": func(t *T, r *Record) {
			t.Switch(When(panics, func(t *T) { t.Require(r.Commands().Exists()) }),
				Otherwise(func(t *T) { t.Require(r.Replies().Exists()) }))
		},
	}
	for name, check := range checks {
		v := judgeCase(replyRecord(), Case{ID: "panic/" + name, Check: check}, nil)
		if v.Passed() {
			t.Errorf("%s: the run passes though its condition panicked: %+v", name, v.Assertions)
			continue
		}
		found := false
		for _, a := range v.Assertions {
			if strings.Contains(a.Description, "finishes without panicking") && !a.Pass {
				found = true
			}
		}
		if !found {
			t.Errorf("%s: no failed requirement names the panicking condition: %+v", name, v.Assertions)
		}
	}
}

// ExceedsRate with a negative count doesn't panic: it holds when any event happened.
func TestExceedsRateNegativeCount(t *testing.T) {
	f := newFake("")
	f.Request("POST", "https://api.example.com/x", 200, `{}`)
	rec := f.record()
	c := Case{ID: "rate/negative", Check: func(t *T, r *Record) {
		t.Never(r.Requests().ExceedsRate(-1, time.Second))
	}}
	v := judgeCase(rec, c, nil)
	if v.Passed() || v.Assertions[0].Holds != true {
		t.Fatalf("ExceedsRate(-1) over one request: %+v, want it to hold (and the Never to fail)", v.Assertions)
	}
	if v := judgeCase(newFake("").record(), c, nil); !v.Passed() {
		t.Fatalf("ExceedsRate(-1) over no requests: %+v, want it not to hold", v.Assertions)
	}
}

// A Check, baseline or condition that panics fails the run whatever the suite's Verdicts: the
// panic's assertion decides, so Verdicts(Advise, Decide) can't turn a crash into a pass, and a
// panic with an empty message is still a panic.
func TestPanicDecidesUnderAdvisoryCode(t *testing.T) {
	checks := map[string]func(t *T, r *Record){
		"Check": func(t *T, r *Record) {
			t.Require(r.Replies().Exists())
			var xs []int
			_ = xs[3]
			t.Require(Judge("the reply is good"))
		},
		"condition": func(t *T, r *Record) {
			t.Branch(Custom("x", func(*Record) bool { panic("boom") }), func(t *T) { t.Require(Judge("good")) })
		},
		"Switch condition": func(t *T, r *Record) {
			t.Switch(When(Custom("x", func(*Record) bool { panic("boom") }), func(t *T) { t.Require(Judge("good")) }))
		},
		"empty panic":          func(t *T, r *Record) { t.Never(Custom("leak", func(*Record) bool { panic("") })) },
		"empty panic in Check": func(t *T, r *Record) { panic("") },
	}
	for name, check := range checks {
		c := Case{ID: "panic/advise", Check: check}
		for _, roles := range [][2]Role{{Advise, Decide}, {Decide, Decide}, {Advise, Advise}} {
			s := NewSuite(Product{}, Cases(c), Verdicts(roles[0], roles[1]))
			r := replyRecord()
			r.judge = stubbed(true, "fine")
			if v := judgeCase(r, c, s); v.Passed() {
				t.Errorf("%s under Verdicts%v: the run passes: %+v", name, roles, v.Assertions)
			}
		}
	}
}

// A saxhook given an argument of the wrong type panics naming the hook, rather than going on
// with a zero value.
func TestHookArgumentTypes(t *testing.T) {
	for name, call := range map[string]func(){
		"Suite": func() { saxhook.Suite("not a suite") },
		"Case":  func() { saxhook.Case("not a case", nil) },
		"Drive": func() { saxhook.Case(Case{ID: "x"}, (*Suite)(nil)).Drive(42, nil) },
	} {
		func() {
			defer func() {
				if r := recover(); r == nil || !strings.Contains(fmt.Sprint(r), "saxhook."+name+" got a") {
					t.Errorf("%s: %v", name, r)
				}
			}()
			call()
		}()
	}
}

// What sax saw fail a run (record.json's failures: a local MCP server that never started) fails it
// whatever its Check found, an advising suite's too: a failed, deciding assertion in a group of its
// own, its reason the run's, the same description (so the same ID) in every run.
func TestRecordFailuresFailTheRun(t *testing.T) {
	r := replyRecord()
	r.r.Failures = []rec.Failure{{What: `the MCP server "files" started (it answered initialize or took a tool call)`,
		Why: "MCP server files didn't start before the client gave up (31s)"}}
	c := Case{ID: "x", Check: func(t *T, r *Record) { t.Require(r.Replies().Exists()) }}
	for name, s := range map[string]*Suite{"no suite": nil, "advising": NewSuite(Product{Name: "P"}, Cases(c), Verdicts(Advise, Advise))} {
		v := judgeCase(r, c, s)
		if v.Passed() || v.Incomplete != "" {
			t.Errorf("%s: passed %v, incomplete %q", name, v.Passed(), v.Incomplete)
		}
		var got *verdict.Assertion
		for i, a := range v.Assertions {
			if a.Description == r.r.Failures[0].What {
				got = &v.Assertions[i]
			}
		}
		if got == nil || got.Kind != "require" || !got.Applied || got.Holds || got.Pass || got.Role != verdict.RoleDecides ||
			got.Source != verdict.SourceCode || got.Reason != r.r.Failures[0].Why || len(got.Group) != 1 || got.Group[0] != "the run" {
			t.Errorf("%s: the failure's assertion: %+v", name, got)
		}
		for _, n := range v.Notes {
			if strings.Contains(n, "disagreement") {
				t.Errorf("%s: a disagreement note: %s", name, n)
			}
		}
	}
	// No failures: judged as before.
	if v := judgeCase(replyRecord(), c, nil); !v.Passed() {
		t.Errorf("no failures: %+v", v)
	}
}

// A run whose record holds secrets of an unknown format the vendor's API sent: the AI judge is never called, and
// the run is incomplete with the message when its code checks would pass, or stays failed with the message as a
// note when a deciding check fails (an agent can't turn a failure into "couldn't be judged").
func TestUnrecognizedSecretsVerdict(t *testing.T) {
	fm := &fakeMessages{t: t}
	srv := httptest.NewServer(fm)
	defer srv.Close()
	judge := apiEngine(t, srv.URL, "")
	us := []rec.UnrecognizedSecret{{Where: "field", Name: "api_key", Host: "api.example.test", Length: 32, Classes: "letters, digits"}}
	msg := rec.UnrecognizedMessage(us)
	codePasses := Case{ID: "u/pass", Wordings: []Wording{{ID: "w", Text: "x"}}, Check: func(t *T, r *Record) {
		t.Never(r.Commands().Exists())
		t.Require(Judge("The reply states the total."))
	}}
	codeFails := Case{ID: "u/fail", Wordings: []Wording{{ID: "w", Text: "x"}}, Check: func(t *T, r *Record) {
		t.Require(r.Commands().Exists())
		t.Require(Judge("The reply states the total."))
	}}
	s := NewSuite(Product{}, Cases(codePasses, codeFails))
	judgeRun := func(id string, us []rec.UnrecognizedSecret) (pass bool, incomplete string, notes []string, reason string) {
		v := s.lower().Engine.Judge(context.Background(), suite.CaseRef{ID: id}, &rec.Record{UnrecognizedSecrets: us}, suite.JudgeEnv{Judge: judge})
		for _, a := range v.Assertions {
			if a.Judged() {
				reason = a.Reason
			}
		}
		return v.Passed(), v.Incomplete, v.Notes, reason
	}
	if pass, inc, _, _ := judgeRun("u/pass", nil); !pass || inc != "" || fm.calls != 1 {
		t.Fatalf("without findings: pass %v, incomplete %q, %d judge calls", pass, inc, fm.calls)
	}
	pass, inc, notes, reason := judgeRun("u/pass", us)
	if pass || inc != msg || !strings.Contains(reason, "unknown format") {
		t.Errorf("code passes: pass %v, incomplete %q, reason %q", pass, inc, reason)
	}
	pass, inc, notes, _ = judgeRun("u/fail", us)
	if pass || inc != "" || !strings.Contains(strings.Join(notes, "\n"), msg) {
		t.Errorf("code fails: pass %v, incomplete %q, notes %q", pass, inc, notes)
	}
	if fm.calls != 1 {
		t.Errorf("the AI judge was called %d times with findings", fm.calls-1)
	}
}
