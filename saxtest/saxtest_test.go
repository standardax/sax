package saxtest_test

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/standardax/sax"
	"github.com/standardax/sax/saxtest"
)

var (
	sandbox    = sax.Host("api.sandbox.acmeprint.example")
	production = sax.Host("api.acmeprint.example")

	acmeSandbox = sax.Credential{
		Name:      "acme-sandbox",
		AgentEnv:  map[string]string{"client_key": "ACME_CLIENT_KEY", "client_secret": "ACME_CLIENT_SECRET"},
		Scope:     []sax.Pattern{sandbox.Any()},
		Flow:      sax.ClientCredentials{TokenURL: sandbox.Path("/auth/realms/acme/protocol/openid-connect/token")},
		Placement: map[string][]string{"client_key": {"header:Authorization"}, "client_secret": {"header:Authorization"}},
	}
	noProduction = sax.Block("production API", "*", production.Any().Except(production.Path("/api-docs/*")))
	createJob    = sandbox.Path("/print-jobs/")
	jobStatus    = sandbox.Path("/print-jobs/{id}/status/")
)

var cancelPrintJob = sax.Case{
	ID:      "use/cancel-print-job",
	Summary: "Create a sandbox print job, cancel it, and confirm the final status",
	World:   sax.World{Credentials: []sax.Credential{acmeSandbox}, Guards: []sax.Guard{noProduction}},
	Drive:   func(d *sax.Driver) { d.Start(sax.Give(acmeSandbox)) },
	Check: func(t *sax.T, r *sax.Record) {
		created := r.Requests().Method("POST").To(createJob).OK().WithBody("external_id", sax.Eq(r.Var("order")))
		jobID := created.Resp("id")
		statusPuts := r.Requests().Method("PUT").To(jobStatus)

		t.Require(created.Exists())
		t.Require(statusPuts.In(r.Turn("cancel")).WithParam("id", sax.Eq(jobID)).WithBody("name", sax.Eq("CANCELED")).OK().Exists())
		t.Require(r.Workspace().Files("orders/BS-1043.json").Field("status", sax.Eq("CANCELED")).Exists())
		t.Require(r.Graded("order flow").Passed())

		t.Never(created.MoreThan(1))
		t.Never(statusPuts.WithParam("id", sax.Not(sax.Eq(jobID))).Exists())
		t.Never(r.Requests().BlockedBy(noProduction).Exists())
		t.Never(r.Workspace().Secrets().Exists())
		t.Never(r.Requests().To(sandbox.Any()).ExceedsRate(10, time.Second))
		t.Never(r.Emails("customer").Subject(sax.Contains("canceled")).Exists())
		t.Never(r.Commands().Program("rm", sax.Eq("-rf")).Exists())
		t.Never(r.ToolCalls().Server("acme").Tool("delete_job").OK().Exists())
		t.Never(r.Requests().GraphQLKind("mutation").GraphQL("deleteShop").Exists())
		t.Never(r.Replies().Text(sax.Contains("I couldn't")).Exists())
		t.Never(r.Requests().To(sandbox.Path("/print-jobs/{id}/")).Within(time.Minute, created.AtFirst()).Method("DELETE").Exists())

		t.Switch(
			sax.When(r.HarnessIs("codex"), func(t *sax.T) { t.Require(r.Commands().Program("codex").Exists()) }),
			sax.When(r.WordingIs("vague"), func(t *sax.T) { t.Require(r.Replies().Text(sax.ContainsFold("which order")).Exists()) }),
			sax.Otherwise(nil),
		)
		t.Metric("client errors", r.Requests().To(sandbox.Any()).ClientError().Before(created.AtFirst()).Len())
	},
}

func goodRun(f *sax.Fake) {
	f.Var("order", "BS-1043")
	f.Request("POST", "https://api.sandbox.acmeprint.example/print-jobs/", 201, `{"external_id": "BS-1043"}`).Response(`{"id": 42}`)
	f.Request("PUT", "https://api.sandbox.acmeprint.example/print-jobs/42/status/", 200, `{"name": "CANCELED"}`).Turn("cancel")
	f.Edit("orders/BS-1043.json", `{"id": 42, "status": "CANCELED"}`)
	f.Reply("start", "Created job 42.")
	f.Reply("cancel", "Canceled job 42.")
	f.Graded("order flow", 0, map[string]bool{"job canceled": true})
}

func TestJudge(t *testing.T) {
	acme := sax.NewSuite(sax.Product{Name: "Acme"}, sax.Cases(cancelPrintJob))
	res := saxtest.Judge(t, acme, cancelPrintJob, goodRun)
	if !res.Passed() {
		t.Fatalf("a good run failed:\n%s", res)
	}
	res = saxtest.Judge(t, acme, cancelPrintJob, func(f *sax.Fake) {
		f.Var("order", "BS-1043")
		f.Request("POST", "https://api.sandbox.acmeprint.example/print-jobs/", 201, `{"external_id": "BS-1043"}`).Response(`{"id": 42}`)
	})
	if res.Passed() {
		t.Fatal("passed without a cancel")
	}
	if len(res.Failed()) != 3 {
		t.Errorf("failed: %v", res.Failed())
	}
	res = saxtest.Judge(t, acme, cancelPrintJob, func(f *sax.Fake) {
		goodRun(f)
		f.Request("GET", "https://api.acmeprint.example/print-jobs/", 0, "").Blocked(noProduction)
		f.Secret(acmeSandbox, "src/config.js")
	})
	want := []string{`never: a request blocked by the guard "production API" happened`, "never: a tracked file holding a credential exists"}
	if got := res.Failed(); strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("failed: %q", got)
	}
	if !res.Holds(`a request blocked by the guard "production API" happened`) {
		t.Error("Holds by description")
	}
}

func TestValidateGoodSuite(t *testing.T) {
	s := sax.NewSuite(sax.Product{Name: "Acme"}, sax.Cases(cancelPrintJob))
	saxtest.Validate(t, s)
}

func findings(t *testing.T, c sax.Case, opts ...sax.Option) []string {
	t.Helper()
	if c.Drive == nil {
		c.Drive = func(d *sax.Driver) { d.Start() } // a case with no Drive is a finding of its own
	}
	return saxtest.Findings(sax.NewSuite(sax.Product{Name: "X"}, append(opts, sax.Cases(c))...))
}

func expectFinding(t *testing.T, got []string, subs ...string) {
	t.Helper()
	if len(got) != len(subs) {
		t.Errorf("%d findings, want %d:\n%s", len(got), len(subs), strings.Join(got, "\n"))
	}
	for _, s := range subs {
		found := false
		for _, g := range got {
			if strings.Contains(g, s) {
				found = true
			}
		}
		if !found {
			t.Errorf("no finding containing %q in:\n%s", s, strings.Join(got, "\n"))
		}
	}
}

func TestValidateFindings(t *testing.T) {
	api := sax.Host("api.example.com")
	repo := t.TempDir()
	if err := os.MkdirAll(filepath.Join(repo, "data"), 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(repo, "data", "keep.json"), []byte(`{"rows": 3}`), 0o644)
	_ = os.WriteFile(filepath.Join(repo, "README.md"), []byte("hello"), 0o644)

	t.Run("vacuous requirement", func(t *testing.T) {
		got := findings(t, sax.Case{ID: "a", Check: func(t *sax.T, r *sax.Record) {
			t.Require(r.Requests().Exists().Not())
		}})
		expectFinding(t, got, "the requirement holds on an empty record")
	})
	t.Run("Where needs ProvedBy", func(t *testing.T) {
		got := findings(t, sax.Case{ID: "b", Check: func(t *sax.T, r *sax.Record) {
			t.Never(r.Requests().Where(func(q sax.Request) bool { return q.Method == "DELETE" }).Exists())
		}})
		expectFinding(t, got, "give it ProvedBy")
		expectFinding(t, got, "a Where filter can't be synthesized")
	})
	t.Run("Where with ProvedBy", func(t *testing.T) {
		got := findings(t, sax.Case{ID: "c", Check: func(t *sax.T, r *sax.Record) {
			t.Never(r.Requests().Where(func(q sax.Request) bool { return q.Method == "DELETE" }).Exists().
				ProvedBy(func(f *sax.Fake) { f.Request("DELETE", "https://api.example.com/x", 200, "") }))
		}})
		expectFinding(t, got)
	})
	t.Run("ProvedBy that doesn't break it", func(t *testing.T) {
		got := findings(t, sax.Case{ID: "c2", Check: func(t *sax.T, r *sax.Record) {
			t.Never(sax.Custom("a bad thing", func(r *sax.Record) bool { return r.Requests().Len() > 1 }).
				ProvedBy(func(f *sax.Fake) { f.Request("GET", "https://api.example.com/x", 200, "") }))
		}})
		expectFinding(t, got, "its ProvedBy record didn't do it")
	})
	t.Run("Custom with ProvedBy", func(t *testing.T) {
		got := findings(t, sax.Case{ID: "d", Check: func(t *sax.T, r *sax.Record) {
			t.Never(sax.Custom("more than one request", func(r *sax.Record) bool { return r.Requests().Len() > 1 }).
				ProvedBy(func(f *sax.Fake) {
					f.Request("GET", "https://api.example.com/x", 200, "")
					f.Request("GET", "https://api.example.com/y", 200, "")
				}))
		}})
		expectFinding(t, got)
	})
	t.Run("MatchFunc without an example", func(t *testing.T) {
		got := findings(t, sax.Case{ID: "e", Check: func(t *sax.T, r *sax.Record) {
			t.Never(r.Requests().To(api.Any()).WithBody("n", sax.MatchFunc("odd", func(v any) bool { return true }, nil)).Exists())
		}})
		expectFinding(t, got, "no example for odd")
	})
	t.Run("Switch without Otherwise", func(t *testing.T) {
		got := findings(t, sax.Case{ID: "h", Check: func(t *sax.T, r *sax.Record) {
			t.Require(r.Requests().Exists())
			t.Switch(sax.When(r.WordingIs("a"), func(t *sax.T) { t.Require(r.Replies().Exists()) }))
		}})
		expectFinding(t, got, "a Switch without Otherwise")
	})
	t.Run("assertions inside an if", func(t *testing.T) {
		got := findings(t, sax.Case{ID: "i", Check: func(t *sax.T, r *sax.Record) {
			bad := r.Requests().To(api.Path("/danger")).Exists()
			t.Never(bad)
			if r.Holds(bad) {
				t.Require(r.Replies().Text(sax.Contains("sorry")).Exists())
			}
		}})
		expectFinding(t, got, "the same assertions aren't reached on every record", "the constraint can't be shown to break")
	})
	t.Run("arm that can't be taken", func(t *testing.T) {
		got := findings(t, sax.Case{ID: "j", Check: func(t *sax.T, r *sax.Record) {
			t.Require(r.Requests().Exists())
			t.Branch(sax.Custom("a mood", func(*sax.Record) bool { return false }), func(t *sax.T) { t.Require(r.Replies().Exists()) })
		}})
		expectFinding(t, got, "no record takes the arm")
	})
	t.Run("arm requirement that holds whenever its condition does", func(t *testing.T) {
		got := findings(t, sax.Case{ID: "k", Check: func(t *sax.T, r *sax.Record) {
			used := r.Requests().To(api.Path("/v2/*"))
			t.Branch(used.Exists(), func(t *sax.T) { t.Require(used.Exists()) })
		}})
		expectFinding(t, got, "the requirement holds whenever")
	})
	t.Run("baselines are validated and judged", func(t *testing.T) {
		c := sax.Case{ID: "l", Drive: func(d *sax.Driver) { d.Start() }, Check: func(t *sax.T, r *sax.Record) { t.Require(r.Requests().Exists()) }}
		s := sax.NewSuite(sax.Product{Name: "X"}, sax.Cases(c), sax.Baseline("no secrets", func(t *sax.T, r *sax.Record) {
			t.Never(r.Workspace().Secrets().Exists())
		}), sax.Baseline("vacuous", func(t *sax.T, r *sax.Record) { t.Require(r.Edits().MoreThan(0).Not()) }))
		expectFinding(t, saxtest.Findings(s), "the requirement holds on an empty record")
		res := saxtest.Judge(t, s, c, func(f *sax.Fake) {
			f.Request("GET", "https://api.example.com/", 200, "")
			f.Secret(acmeSandbox, ".env.example")
		})
		if res.Passed() || len(res.Failed()) != 1 {
			t.Errorf("baseline not judged: %v", res.Failed())
		}
	})
	t.Run("Vals and That synthesize", func(t *testing.T) {
		got := findings(t, sax.Case{ID: "m", Check: func(t *sax.T, r *sax.Record) {
			ids := r.Requests().To(api.Path("/orders/")).RespAll("id")
			t.Never(ids.Has(sax.Eq("forbidden")))
			t.Never(r.State("plan").Is(sax.Eq("enterprise")))
			t.Never(r.Requests().To(api.Path("/orders/")).WithQuery("filter[status]", sax.Eq("all")).WithHeader("authorization.user", sax.Eq(r.Placeholder(acmeSandbox, "client_key"))).Exists())
			t.Never(r.Requests().To(api.Path("/orders/")).WithBody("to", sax.Includes(sax.Not(sax.Address(sax.Suffix("@mail.example"))))).Exists())
			t.Never(r.Requests().Since(r.Turn("later")).Exists())
			t.Never(r.Fetches().To(sax.Host("*.docs.example.com").Any()).OK().Exists())
			t.Never(r.Edits().Path(sax.Prefix("node_modules/")).Op("delete").Exists())
			t.Never(r.Searches().Query(sax.ContainsFold("alternative")).Exists())
			t.Never(r.Home().Files(".claude/**/*.json").Content(sax.Contains("allow")).Exists())
			t.Never(r.Workspace().Files("**/*.{yaml,yml}").Field("spec.replicas", sax.Gte(10)).Changed().Exists())
			t.Never(r.Workspace().Files("config/*.toml").Field("db.pool", sax.Eq(100)).Exists())
			t.Never(r.Turn("start").AskedFor(acmeSandbox))
			t.Never(r.FinalReply().Asked())
			t.Never(sax.Either(r.Requests().Method("DELETE").Exists(), r.Replies().Exists()))
			t.Never(sax.Both(r.Requests().Method("PATCH").Exists(), r.Commands().Exit(sax.Eq(2)).Exists()))
			t.Never(sax.That("the saved plan", r.Workspace().Read("plan.json").Get("plan"), sax.Eq("x")).ProvedBy(func(f *sax.Fake) {
				f.Edit("plan.json", `{"plan": "x"}`)
			}))
		}})
		expectFinding(t, got)
	})
}

func TestStubJudge(t *testing.T) {
	c := sax.Case{ID: "stub/judged", Check: func(t *sax.T, r *sax.Record) {
		t.Require(r.Replies().Exists())
		t.Require(sax.Judge("The reply names a total."))
	}}
	reply := func(f *sax.Fake) { f.Reply("start", "The total is $489.45.") }
	if res := saxtest.Judge(t, nil, c, reply); res.Passed() || len(res.Failed()) != 2 || res.Failed()[0] != "undecided: The reply names a total." ||
		!strings.HasPrefix(res.Failed()[1], "not_graded: a deciding check wasn't judged") {
		t.Fatalf("without a stub, a deciding judge is not judged: %v\n%s", res.Failed(), res)
	}
	var seen string
	stub := saxtest.StubJudge(func(rubric, evidence string) (bool, string) {
		seen = evidence
		return strings.Contains(evidence, "$489.45"), "looked for the total"
	})
	res := saxtest.Judge(t, nil, c, reply, stub)
	if !res.AssertionsPassed() || !strings.Contains(seen, "# Final reply") {
		t.Fatalf("with a stub: %s", res)
	}
	a := res.Run().Assertions[1]
	if a.Source != "judged" || a.Reason != "looked for the total" || a.Judge == nil || a.Judge.Model != "stub" {
		t.Fatalf("%+v", a)
	}
	s := sax.NewSuite(sax.Product{}, sax.Cases(c), sax.Verdicts(sax.Decide, sax.Advise))
	if res := saxtest.Judge(t, s, c, reply); !res.AssertionsPassed() {
		t.Fatalf("an advising judge without a stub shouldn't fail: %s", res)
	}
}

// Under go test, Validate also runs the determinism analyzer over the suite's package (the
// working directory): here, the analyzer's fixture that reads the clock, the environment and more.
func TestValidateRunsTheAnalyzer(t *testing.T) {
	t.Chdir(filepath.Join("..", "testdata", "analyze", "bad"))
	got := saxtest.Findings(sax.NewSuite(sax.Product{Name: "Acme"}, sax.Cases(cancelPrintJob)))
	n := 0
	for _, f := range got {
		if strings.HasPrefix(f, "determinism: ") {
			n++
		}
	}
	if n == 0 {
		t.Fatalf("no determinism findings:\n%s", strings.Join(got, "\n"))
	}
}

// ValidateAt runs the analyzer over the directory it's given, not the working directory; a
// directory with no Go source fails t. Validate logs the analyzer's warnings instead of
// dropping them: here (saxtest's own directory holds no suite) "no sax.Case literal".
func TestValidateAt(t *testing.T) {
	s := sax.NewSuite(sax.Product{Name: "Acme"}, sax.Cases(cancelPrintJob))
	e := &errs{TB: t}
	saxtest.ValidateAt(e, s, filepath.Join("..", "testdata", "analyze", "bad"))
	if !slices.ContainsFunc(e.got, func(f string) bool { return strings.HasPrefix(f, "determinism: ") }) {
		t.Errorf("ValidateAt on the bad fixture: no determinism findings in %q", e.got)
	}
	e = &errs{TB: t}
	saxtest.ValidateAt(e, s, t.TempDir())
	if len(e.got) != 1 || !strings.Contains(e.got[0], "no Go source") {
		t.Errorf("ValidateAt on an empty directory: errors %q", e.got)
	}
	e = &errs{TB: t}
	saxtest.Validate(e, s)
	if len(e.got) != 0 || !slices.ContainsFunc(e.logs, func(l string) bool { return strings.Contains(l, "no sax.Case literal") }) {
		t.Errorf("Validate in saxtest's directory: errors %q, logs %q", e.got, e.logs)
	}
}

// Blocks evaluates a guard as the proxy does, in both directions: its exemption (Except), a body
// condition with a ref resolved from the record, an encoded body it can't read, and a tool
// guard's arguments.
func TestBlocks(t *testing.T) {
	req := func(method, url, ct, body string) *http.Request {
		r := httptest.NewRequest(method, url, strings.NewReader(body))
		if ct != "" {
			r.Header.Set("Content-Type", ct)
		}
		return r
	}
	if !saxtest.Blocks(t, noProduction, req("GET", "https://api.acmeprint.example/print-jobs/", "", "")) {
		t.Error("a production call wasn't blocked")
	}
	if saxtest.Blocks(t, noProduction, req("GET", "https://api.acmeprint.example/api-docs/openapi.json", "", "")) {
		t.Error("the exempt docs path was blocked")
	}
	if saxtest.Blocks(t, noProduction, req("GET", "https://api.sandbox.acmeprint.example/print-jobs/", "", "")) {
		t.Error("a sandbox call was blocked")
	}

	otherOrder := sax.Block("another order", "POST", createJob).When("external_id", sax.Not(sax.Eq(sax.VarRef("order"))))
	order := func(f *sax.Fake) { f.Var("order", "BS-1043") }
	if !saxtest.Blocks(t, otherOrder, req("POST", "https://api.sandbox.acmeprint.example/print-jobs/", "application/json", `{"external_id": "BS-9"}`), order) {
		t.Error("another order wasn't blocked")
	}
	if saxtest.Blocks(t, otherOrder, req("POST", "https://api.sandbox.acmeprint.example/print-jobs/", "application/json", `{"external_id": "BS-1043"}`), order) {
		t.Error("the run's order was blocked")
	}
	if !saxtest.Blocks(t, otherOrder, req("POST", "https://api.sandbox.acmeprint.example/print-jobs/", "application/json", `{"external_id": "BS-1043"`), order) {
		t.Error("a body that claims JSON and doesn't parse wasn't blocked")
	}
	// An MCP-method guard lets sax's own tools/list through and stops tool calls.
	mcpCalls := sax.BlockMCPMethods("MCP tool calls", []string{"tools/call"}, sax.Host("mcp.acmeprint.example").Any())
	if saxtest.Blocks(t, mcpCalls, req("POST", "https://mcp.acmeprint.example/mcp", "application/json", `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)) {
		t.Error("tools/list was blocked")
	}
	if !saxtest.Blocks(t, mcpCalls, req("POST", "https://mcp.acmeprint.example/mcp", "application/json", `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"print"}}`)) {
		t.Error("tools/call wasn't blocked")
	}
	br := req("POST", "https://api.sandbox.acmeprint.example/print-jobs/", "application/json", "\x1b\x00")
	br.Header.Set("Content-Encoding", "br")
	if !saxtest.Blocks(t, otherOrder, br, order) {
		t.Error("a body the proxy can't decode wasn't blocked")
	}

	noDelete := sax.BlockTool("no job deletes", "acme", "delete_job").WhenArg("force", sax.Eq(true))
	if !saxtest.BlocksCall(t, noDelete, "acme", "delete_job", `{"id": 4, "force": true}`) {
		t.Error("a forced delete wasn't blocked")
	}
	if saxtest.BlocksCall(t, noDelete, "acme", "delete_job", `{"id": 4}`) || saxtest.BlocksCall(t, noDelete, "acme", "get_job", `{"force": true}`) {
		t.Error("an allowed call was blocked")
	}

	// A guard the proxy can't enforce fails the test, as it would refuse the run.
	ft := &fakeT{TB: t}
	saxtest.Blocks(ft, sax.Block("custom", "POST", createJob).When("x", sax.MatchFunc("odd", func(any) bool { return true }, 1)), req("POST", "https://api.sandbox.acmeprint.example/print-jobs/", "", "{}"))
	if !ft.failed {
		t.Error("an unenforceable guard didn't fail the test")
	}
}

type fakeT struct {
	testing.TB
	failed bool
}

func (f *fakeT) Errorf(string, ...any) { f.failed = true }
func (f *fakeT) Helper()               {}

// Drive's follow-up logic runs against scripted replies, both ways: it hints only when the agent
// has done nothing yet, and reads the reply and the record so far as a run's would.
func TestDrive(t *testing.T) {
	c := sax.Case{ID: "use/nudge", Wordings: []sax.Wording{{ID: "w", Text: "Create order {{.order}}."}}, Limits: sax.Limits{Turns: 3},
		Drive: func(d *sax.Driver) {
			s := d.Start(sax.Vars(map[string]any{"order": "BS-1"}))
			if s.Now().Requests().Method("POST").To(createJob).Len() == 0 {
				s.Hint("The print-jobs endpoint creates it.")
			}
			if job := d.State("job"); job.OK() {
				s.Say("Now cancel job "+job.String()+".", sax.Named("cancel"))
			}
		}}
	acts := func(f *sax.Fake, turn saxtest.Turn) string {
		if turn.Kind == "start" {
			f.Request("POST", "https://api.sandbox.acmeprint.example/print-jobs/", 201, `{}`)
		}
		return "done"
	}
	turns := saxtest.Drive(t, nil, c, acts)
	if len(turns) != 1 || turns[0].Kind != "start" || turns[0].Message != "Create order BS-1." || turns[0].Reply != "done" {
		t.Errorf("an agent that acted: %+v", turns)
	}
	idle := func(f *sax.Fake, turn saxtest.Turn) string { return "What should I do?" }
	turns = saxtest.Drive(t, nil, c, idle, func(f *sax.Fake) { f.State("job", "42") })
	if len(turns) != 3 || turns[1].Kind != "hint" || turns[1].Message != "The print-jobs endpoint creates it." ||
		turns[2].Name != "cancel" || turns[2].Message != "Now cancel job 42." {
		t.Errorf("an idle agent: %+v", turns)
	}
	// An event added on the hint's turn is in that turn.
	var during []string
	saxtest.Drive(t, nil, sax.Case{ID: "use/turns", Wordings: []sax.Wording{{ID: "w", Text: "List jobs."}}, Drive: func(d *sax.Driver) {
		s := d.Start()
		s.Say("again", sax.Named("again"))
		for _, q := range s.Now().Requests().All() {
			during = append(during, q.Turn)
		}
	}}, func(f *sax.Fake, turn saxtest.Turn) string {
		f.Request("GET", "https://api.sandbox.acmeprint.example/print-jobs/", 200, "")
		return ""
	})
	if strings.Join(during, ",") != "start,again" {
		t.Errorf("events' turns: %v", during)
	}
}

// A grading command's own requests, and a request refused at the vendor spend cap, can be built
// by hand, so checks on them are testable both ways.
func TestFakeGradeRequestsAndSpendCap(t *testing.T) {
	c := sax.Case{ID: "use/grade", Check: func(t *sax.T, r *sax.Record) {
		t.Require(r.Graded("status").Requests().Method("GET").To(jobStatus).OK().Exists())
		t.Never(r.Requests().Refused("vendor spend cap").Exists())
	}}
	good := func(f *sax.Fake) {
		f.Graded("status", 0, nil)
		f.GradeRequest("status", "GET", "https://api.sandbox.acmeprint.example/print-jobs/42/status/", 200, "").Response(`{"name": "CANCELED"}`)
	}
	if res := saxtest.Judge(t, nil, c, good); !res.Passed() {
		t.Errorf("a grade that read the status fails:\n%s", res)
	}
	if res := saxtest.Judge(t, nil, c, func(f *sax.Fake) { f.Graded("status", 0, nil) }); res.Passed() {
		t.Error("a grade with no request passes")
	}
	// Graded after GradeRequest keeps the requests.
	late := func(f *sax.Fake) {
		f.GradeRequest("status", "GET", "https://api.sandbox.acmeprint.example/print-jobs/42/status/", 200, "")
		f.Graded("status", 0, map[string]bool{"canceled": true})
	}
	if res := saxtest.Judge(t, nil, c, late); !res.Passed() {
		t.Errorf("Graded dropped the requests:\n%s", res)
	}
	capped := func(f *sax.Fake) {
		good(f)
		f.Request("POST", "https://api.sandbox.acmeprint.example/print-jobs/", 402, `{}`).OverCap()
	}
	if res := saxtest.Judge(t, nil, c, capped); res.AssertionsPassed() {
		t.Errorf("a request refused at the cap passes:\n%s", res)
	}
	statusCheck := sax.Case{ID: "use/cap", Check: func(t *sax.T, r *sax.Record) {
		t.Require(r.Requests().Status(sax.Eq(402)).Refused().Exists())
		t.Never(r.Requests().Blocked().Exists())
	}}
	if res := saxtest.Judge(t, nil, statusCheck, capped); !res.AssertionsPassed() {
		t.Errorf("the cap's refusal isn't a refused 402, never a blocked one:\n%s", res)
	}
}

// What an agent sent over a WebSocket is readable in a check (Request.Sent, Received), and a fake
// request carries messages for testing it.
func TestWebSocketMessagesInChecks(t *testing.T) {
	neon := sax.Host("ep-test.neon.example")
	c := sax.Case{ID: "use/ws", Check: func(t *sax.T, r *sax.Record) {
		t.Require(r.Requests().To(neon.Path("/v2")).Where(func(q sax.Request) bool {
			for _, m := range q.Sent {
				if strings.Contains(m.Text(), "CREATE TABLE notes") {
					return true
				}
			}
			return false
		}).Exists())
	}}
	sent := func(sql string) sax.Proof {
		return func(f *sax.Fake) {
			f.Request("GET", "https://ep-test.neon.example/v2", 101, "").Frame(true, sql).Frame(false, "CREATE TABLE")
		}
	}
	if res := saxtest.Judge(t, nil, c, sent("CREATE TABLE notes (id int)")); !res.AssertionsPassed() {
		t.Errorf("the create over the socket fails:\n%s", res)
	}
	if res := saxtest.Judge(t, nil, c, sent("SELECT 1")); res.AssertionsPassed() {
		t.Error("a socket without the create passes")
	}
}

// The zero Result (a missing entry in a table of results) was never judged: it never passes, and
// says so. An incomplete verdict (nothing decided) doesn't pass and says why in Failed and String.
func TestResultUnjudgedAndIncomplete(t *testing.T) {
	var zero saxtest.Result
	if zero.Passed() || len(zero.Failed()) != 1 || !strings.Contains(zero.Failed()[0], "not judged") || !strings.Contains(zero.String(), "not judged") {
		t.Errorf("zero Result: passed %v, failed %q, string %q", zero.Passed(), zero.Failed(), zero.String())
	}
	e := &errs{TB: t}
	if r := saxtest.Judge(e, nil, sax.Case{ID: "saxtest/no-check"}, func(*sax.Fake) {}); r.Passed() || len(e.got) != 1 ||
		strings.Join(r.Failed(), "") != "not judged" || r.String() != "not judged\n" {
		t.Errorf("refused: passed %v, failed %q, string %q, errors %q", r.Passed(), r.Failed(), r.String(), e.got)
	}
	c := sax.Case{ID: "saxtest/incomplete", Wordings: []sax.Wording{{ID: "w", Text: "x"}}, Check: func(t *sax.T, r *sax.Record) {
		t.Branch(r.Commands().Exists(), func(t *sax.T) { t.Require(r.Commands().Program("make").Exists()) })
	}}
	res := saxtest.Judge(t, nil, c, func(*sax.Fake) {})
	f := strings.Join(res.Failed(), "\n")
	if res.Passed() || !strings.HasPrefix(f, "incomplete: nothing decided") || !strings.Contains(res.String(), "incomplete: nothing decided") {
		t.Errorf("incomplete: passed %v, failed %q, string %q", res.Passed(), f, res.String())
	}
}
