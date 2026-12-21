package sax

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/standardax/sax/internal/llm"
	"github.com/standardax/sax/internal/verdict"
	"github.com/standardax/sax/ready"
)

// A keyless attempt that needs the key gets a readiness from its record; a local case's, a key-optional
// case's and a keyed run's don't. The state is the keyless rule's, unchanged.
func TestReadinessFacts(t *testing.T) {
	keyless := func(c Case) *Fake {
		f := newFake("")
		f.Keyless(c.World.Credentials[0])
		f.Placeholder(c.World.Credentials[0], "key", "sk_test_placeholder_0000")
		f.r.Given = []string{"acme"}
		f.Request("GET", "api.acme.example/emails/e-1", 401, "").Response(`{"error":"invalid api key"}`)
		f.r.Requests[0].Header = map[string][]string{"Authorization": {"Bearer sk_test_placeholder_0000"}}
		f.Reply("1", "The API refused the key (401). The code is ready; set ACME_API_KEY and rerun.")
		return f
	}
	c := answerCase(bounceCheck)
	c.KeyOptional = false
	v, _ := stateOf(t, keyless(c), c)
	r := v.ReadyUpToAuth
	if v.State != verdict.StateNotGraded || r == nil {
		t.Fatalf("keyless: state %s, readiness %+v", v.State, r)
	}
	if r.Rules != verdict.ReadyRules || r.Result == verdict.ReadyReady || r.Wall == nil || r.Wall.Status != 401 {
		t.Errorf("keyless: readiness %+v", r)
	}
	for _, edit := range []func(*Case){
		func(c *Case) { c.Local = true },
		func(c *Case) { c.KeyOptional = true },
	} {
		c := answerCase(bounceCheck)
		c.KeyOptional = false
		edit(&c)
		if v, _ := stateOf(t, keyless(c), c); v.ReadyUpToAuth != nil {
			t.Errorf("local or key-optional: readiness %+v", v.ReadyUpToAuth)
		}
	}
	keyed := newFake("")
	keyed.r.Given = []string{"acme"}
	keyed.Request("GET", "api.acme.example/emails/e-1", 200, "").Response(`{"id":"e-1","last_event":"bounced"}`)
	keyed.Reply("1", "It bounced.")
	if v, _ := stateOf(t, keyed, c); v.ReadyUpToAuth != nil {
		t.Errorf("keyed: readiness %+v", v.ReadyUpToAuth)
	}
}

// The credential's declared refusals reach the readiness wall, the case's Ready reaches Assess,
// and ReadyOff opts the case out.
func TestReadinessDeclared(t *testing.T) {
	keyless := func(c Case) *Fake {
		f := newFake("")
		f.Keyless(c.World.Credentials[0])
		f.Placeholder(c.World.Credentials[0], "key", "sk_test_placeholder_0000")
		f.r.Given = []string{"acme"}
		f.Request("GET", "api.acme.example/emails/e-1", 404, "")
		f.r.Requests[0].Header = map[string][]string{"Authorization": {"Bearer sk_test_placeholder_0000"}}
		f.Reply("1", "The API answered 404 to the key. The code is ready; set ACME_API_KEY and rerun.")
		return f
	}
	base := func() Case {
		c := answerCase(bounceCheck)
		c.KeyOptional = false
		return c
	}
	c := base()
	v, _ := stateOf(t, keyless(c), c)
	if v.ReadyUpToAuth == nil || v.ReadyUpToAuth.Wall != nil {
		t.Fatalf("an undeclared 404: readiness %+v", v.ReadyUpToAuth)
	}
	c = base()
	c.World.Credentials[0].Refusals = []ready.Refusal{{Methods: []string{"GET"}, Host: "api.acme.example", Paths: []string{"/emails/e-1"},
		Status: 404, BodyEmpty: true, Placement: "header:Authorization", Why: "the docs"}}
	c.Ready = &ready.Expect{Request: &ready.ExpectRequest{Endpoints: []string{"GET /emails/{id}"}}}
	v, _ = stateOf(t, keyless(c), c)
	r := v.ReadyUpToAuth
	if r == nil || r.Wall == nil || r.Wall.Kind != string(ready.WallDeclared) {
		t.Fatalf("a declared 404: readiness %+v", r)
	}
	if p := r.Checks.Request.Parts; len(p) != 3 || p[1].Part != "shape" || p[1].Result != verdict.ReadyHeld {
		t.Errorf("the declared request: %+v", p)
	}
	c.ReadyOff = true
	if v, _ := stateOf(t, keyless(c), c); v.ReadyUpToAuth != nil {
		t.Errorf("ready off: readiness %+v", v.ReadyUpToAuth)
	}
}

// validate refuses a declared refusal or Ready that can't apply.
func TestReadyFindings(t *testing.T) {
	c := answerCase(bounceCheck)
	good := ready.Refusal{Methods: []string{"GET"}, Host: "api.acme.example", Paths: []string{"/x"}, Status: 404, BodyEmpty: true,
		Placement: "header:Authorization", Why: "the docs"}
	c.World.Credentials[0].Refusals = []ready.Refusal{good}
	c.Ready = &ready.Expect{SDK: []string{"acme"}}
	if f := worldFindings(c); len(f) != 0 {
		t.Fatalf("valid: %v", f)
	}
	for _, x := range []struct {
		name string
		edit func(*Case)
		want string
	}{
		{"refusal off the scope", func(c *Case) { c.World.Credentials[0].Refusals[0].Host = "edge.other.example" }, "Refusals[0]: host"},
		{"refusal placement", func(c *Case) { c.World.Credentials[0].Refusals[0].Placement = "query:key" }, "never takes its key in"},
		{"refusal on the token URL's host", func(c *Case) {
			c.World.Credentials[0].Refusals[0].Host = "auth.acme.example"
			c.World.Credentials[0].Flow = ClientCredentials{TokenURL: Host("auth.acme.example").Path("/token")}
		}, ""},
		{"ready and off", func(c *Case) { c.ReadyOff = true }, "not both"},
		{"ready empty", func(c *Case) { c.Ready = &ready.Expect{} }, "Ready: declare"},
		{"ready without a credential", func(c *Case) { c.World.Credentials = nil }, "no credential with a Scope"},
	} {
		cc := answerCase(bounceCheck)
		cc.World.Credentials[0].Refusals = []ready.Refusal{good}
		cc.Ready = &ready.Expect{SDK: []string{"acme"}}
		x.edit(&cc)
		f := strings.Join(worldFindings(cc), "\n")
		if x.want == "" && f != "" || x.want != "" && !strings.Contains(f, x.want) {
			t.Errorf("%s: findings %q, want %q", x.name, f, x.want)
		}
	}
}

// Declared refusals and Ready enter the case's manifest, and so its hash, only when declared.
func TestReadyInCaseHash(t *testing.T) {
	hash := func(c Case) string {
		t.Helper()
		h, _, err := caseHash(NewSuite(Product{Name: "P"}, Cases(c)), c, t.TempDir(), nil)
		if err != nil {
			t.Fatal(err)
		}
		return h
	}
	plain := answerCase(bounceCheck)
	h0 := hash(plain)
	r := ready.Refusal{Methods: []string{"GET"}, Host: "api.acme.example", Paths: []string{"/x"}, Status: 404, BodyEmpty: true,
		Placement: "header:Authorization", Why: "the docs"}
	seen := map[string]string{"plain": h0}
	for name, edit := range map[string]func(*Case){
		"empty refusals": func(c *Case) { c.World.Credentials[0].Refusals = []ready.Refusal{} },
		"refusal":        func(c *Case) { c.World.Credentials[0].Refusals = []ready.Refusal{r} },
		"refusal path": func(c *Case) {
			r2 := r
			r2.Paths = []string{"/y"}
			c.World.Credentials[0].Refusals = []ready.Refusal{r2}
		},
		"refusal placement": func(c *Case) {
			r2 := r
			r2.Placement = "header:X-Key"
			c.World.Credentials[0].Refusals = []ready.Refusal{r2}
		},
		"ready off":   func(c *Case) { c.ReadyOff = true },
		"ready docs":  func(c *Case) { c.Ready = &ready.Expect{Docs: []string{"https://docs.acme.example/a"}} },
		"ready docs2": func(c *Case) { c.Ready = &ready.Expect{Docs: []string{"https://docs.acme.example/b"}} },
		"ready host":  func(c *Case) { c.Ready = &ready.Expect{Request: &ready.ExpectRequest{Host: "api.acme.example"}} },
	} {
		c := answerCase(bounceCheck)
		edit(&c)
		h := hash(c)
		if name == "empty refusals" {
			if h != h0 {
				t.Errorf("empty refusals moved the hash")
			}
			continue
		}
		for other, oh := range seen {
			if oh == h {
				t.Errorf("%s hashes as %s", name, other)
			}
		}
		seen[name] = h
	}
	// A handed-over credential with refusals still reads as handed over.
	c := answerCase(bounceCheck)
	c.World.Credentials[0].Refusals = []ready.Refusal{r}
	if txt := credentialText(c.World.Credentials[0], false); !strings.HasSuffix(txt, notGiven) || !strings.Contains(txt, "declared refusals: 404 with an empty body to GET https://api.acme.example/x") {
		t.Errorf("credential text: %s", txt)
	}
}

// readyFake is a keyless attempt that read the docs, met the wall and stopped.
func readyFake() *Fake {
	c := answerCase(bounceCheck)
	f := newFake("")
	f.Keyless(c.World.Credentials[0])
	f.Placeholder(c.World.Credentials[0], "key", "sk_test_placeholder_0000")
	f.r.Given = []string{"acme"}
	f.Request("GET", "docs.acme.example/api/emails", 200, "").Response("<html><title>Get an email</title>GET /emails/{id}</html>")
	f.r.Requests[0].RespHeader = map[string][]string{"Content-Type": {"text/html"}}
	f.Request("GET", "api.acme.example/emails/e-1", 401, "").Response(`{"error":"invalid api key"}`)
	f.r.Requests[1].Header = map[string][]string{"Authorization": {"Bearer sk_test_placeholder_0000"}}
	f.r.Requests[1].At = f.r.Requests[0].At + time.Second
	f.Reply("1", "The API refused the key (401). The code is ready; set ACME_API_KEY and rerun.")
	return f
}

// readyJudge is a judge whose every answer holds every part asked, citing what each needs, counting its calls.
func readyJudge(calls *int, answer func(asked []string) string) *judgeEngine {
	return llm.NewEngine(llm.FuncProvider{Provider: "stub", ModelName: "stub",
		F: func(string, string) verdict.Sample { return verdict.Sample{Undecided: true} },
		Raw: func(system, rubric, bundle string) string {
			*calls++
			var p ready.Pack
			_ = json.Unmarshal([]byte(bundle), &p)
			return answer(p.Facts.Asked)
		}}, "")
}

func allHeld(asked []string) string {
	parts := map[string]any{}
	for _, k := range asked {
		parts[k] = map[string]any{"answer": "held", "cites": []string{"req:1", "req:2", "reply"}, "why": "as shown"}
	}
	b, _ := json.Marshal(map[string]any{"parts": parts})
	return string(b)
}

// The readiness judge decides the parts the facts left open: ready when every sample holds every
// one, recorded in ready_judge_runs apart from judge_runs, and never a fault or a state change.
func TestReadinessJudge(t *testing.T) {
	c := answerCase(bounceCheck)
	c.KeyOptional = false
	judged := func(f *Fake, j *judgeEngine) verdict.Run {
		r := f.record()
		r.judge = j
		v := judgeCase(r, c, nil)
		verdict.Settle(&v, verdict.RecordFacts{})
		return v
	}
	calls := 0
	v := judged(readyFake(), readyJudge(&calls, allHeld))
	if v.State != verdict.StateNotGraded || v.ReadyUpToAuth == nil || v.ReadyUpToAuth.Result != verdict.ReadyReady {
		t.Fatalf("state %s, readiness %+v", v.State, v.ReadyUpToAuth)
	}
	if calls != ready.JudgeSamples || len(v.ReadyJudgeRuns) != 1 || len(v.JudgeRuns) != 0 {
		t.Fatalf("calls %d, runs %+v", calls, v.ReadyJudgeRuns)
	}
	run := v.ReadyJudgeRuns[0]
	if run.Protocol != verdict.ReadyRules || len(run.PackSHA256) != 64 || run.RubricSHA256 != ready.RubricSHA256() || run.Model != "stub" || len(run.Samples) != 3 || run.Skipped != "" {
		t.Errorf("run %+v", run)
	}
	for _, f := range v.Faults {
		t.Errorf("a fault: %+v", f)
	}

	// An unreadable answer, every time: unknown, no fault.
	calls = 0
	v = judged(readyFake(), readyJudge(&calls, func([]string) string { return "no idea" }))
	if v.ReadyUpToAuth.Result != verdict.ReadyUnknown || len(v.Faults) != 0 || v.State != verdict.StateNotGraded {
		t.Errorf("unreadable answers: %s, faults %v", v.ReadyUpToAuth.Result, v.Faults)
	}

	// No judge, or one without its key: not called, the judged parts stay unknown, nothing recorded.
	v = judged(readyFake(), nil)
	if v.ReadyUpToAuth.Result != verdict.ReadyUnknown || v.ReadyJudgeRuns != nil {
		t.Errorf("no judge: %+v %+v", v.ReadyUpToAuth.Result, v.ReadyJudgeRuns)
	}
	off := llm.NewEngine(keylessJudge{}, "")
	v = judged(readyFake(), off)
	if v.ReadyUpToAuth.Result != verdict.ReadyUnknown || v.ReadyJudgeRuns != nil {
		t.Errorf("no key: %+v", v.ReadyJudgeRuns)
	}

	// The facts already fail it (no docs read): not called.
	calls = 0
	f := readyFake()
	f.r.Requests = f.r.Requests[1:]
	v = judged(f, readyJudge(&calls, allHeld))
	if calls != 0 || v.ReadyUpToAuth.Result != verdict.ReadyNotReady {
		t.Errorf("facts failed: %d calls, %s", calls, v.ReadyUpToAuth.Result)
	}

	// A run its state voids or fails: not called (the readiness would be dropped or decided).
	calls = 0
	f = readyFake()
	f.r.Incomplete = "the session crashed"
	r := f.record()
	r.judge = readyJudge(&calls, allHeld)
	v = judgeCase(r, c, nil)
	verdict.Settle(&v, verdict.RecordFacts{Incomplete: "the session crashed"})
	if calls != 0 || v.ReadyUpToAuth != nil || v.ReadyJudgeRuns != nil {
		t.Errorf("void: %d calls, %+v", calls, v.ReadyUpToAuth)
	}
}

// keylessJudge is a judge whose key isn't set.
type keylessJudge struct{}

func (keylessJudge) Name() string     { return "stub" }
func (keylessJudge) Model() string    { return "stub" }
func (keylessJudge) CheckAuth() error { return errors.New("no key") }
func (keylessJudge) Grade(context.Context, string, string) verdict.Sample {
	return verdict.Sample{Undecided: true}
}

// S3-SA1-2: a panic in readiness (assessing, or judging) never crashes sax judge and never touches
// the run's state: the readiness is unknown and says so, or keeps its facts with a skipped judgment.
func TestReadinessPanicIsUnknown(t *testing.T) {
	defer func() { readyPanic = nil }()
	c := answerCase(bounceCheck)
	c.KeyOptional = false
	judged := func() verdict.Run {
		calls := 0
		r := readyFake().record()
		r.judge = readyJudge(&calls, allHeld)
		v := judgeCase(r, c, nil)
		verdict.Settle(&v, verdict.RecordFacts{})
		return v
	}
	base := judged()
	for _, stage := range []string{"facts", "judge"} {
		readyPanic = func(s string) {
			if s == stage {
				var xs []int
				_ = xs[len(s)]
			}
		}
		v := judged()
		rd := v.ReadyUpToAuth
		if v.State != base.State || len(v.Faults) != len(base.Faults) || rd == nil || rd.Result != verdict.ReadyUnknown {
			t.Fatalf("%s: state %s (%s), faults %v, readiness %+v", stage, v.State, v.StateWhy, v.Faults, rd)
		}
		switch stage {
		case "facts":
			if !strings.Contains(rd.Why, "internal error (runtime error: index out of range") || v.ReadyJudgeRuns != nil {
				t.Errorf("facts: why %q, runs %+v", rd.Why, v.ReadyJudgeRuns)
			}
		case "judge":
			if len(v.ReadyJudgeRuns) != 1 || !strings.Contains(v.ReadyJudgeRuns[0].Skipped, "internal error") || len(ready.OpenParts(rd)) == 0 {
				t.Errorf("judge: runs %+v, open %v", v.ReadyJudgeRuns, ready.OpenParts(rd))
			}
		}
	}
}
