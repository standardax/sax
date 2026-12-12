package sax

import (
	"slices"
	"strings"
	"testing"
	"time"
)

// The realistic violation: a create returning ax-ex-1, then a PUT for another id.
func TestSynthesisFollowsVals(t *testing.T) {
	api := Host("api.sandbox.acmeprint.example")
	empty := newFake("").record()
	created := empty.Requests().Method("POST").To(api.Path("/print-jobs/")).OK().WithBody("external_id", Eq(empty.Var("order")))
	a := empty.Requests().Method("PUT").To(api.Path("/print-jobs/{id}/status/")).WithParam("id", Not(Eq(created.Resp("id")))).Exists()

	f := newFake("")
	if !a.synth(newSynth(f)) {
		t.Fatal("not synthesized")
	}
	r := f.record()
	if len(r.r.Requests) != 2 {
		t.Fatalf("%d requests", len(r.r.Requests))
	}
	post, put := r.r.Requests[0], r.r.Requests[1]
	order, _ := r.r.Vars["order"].(string)
	if post.Method != "POST" || !strings.Contains(string(post.Body), order) || !strings.Contains(string(post.RespBody), `"id":"ax-ex-1"`) {
		t.Errorf("create: %s %s -> %s (order %q)", post.Method, post.Body, post.RespBody, order)
	}
	if put.Method != "PUT" || !strings.HasPrefix(put.URL, "https://api.sandbox.acmeprint.example/print-jobs/ax-ex-") || strings.Contains(put.URL, "/ax-ex-1/") {
		t.Errorf("put: %s %s", put.Method, put.URL)
	}
	// Judged again on the synthesized record, the constraint is broken.
	created2 := r.Requests().Method("POST").To(api.Path("/print-jobs/")).OK().WithBody("external_id", Eq(r.Var("order")))
	if !r.Holds(r.Requests().Method("PUT").To(api.Path("/print-jobs/{id}/status/")).WithParam("id", Not(Eq(created2.Resp("id")))).Exists()) {
		t.Error("the synthesized record doesn't break it")
	}
}

func TestSynthesisCounts(t *testing.T) {
	empty := newFake("").record()
	cases := []struct {
		a    func(r *Record) Assertion
		want int
	}{
		{func(r *Record) Assertion { return r.Requests().Method("POST").MoreThan(2) }, 3},
		{func(r *Record) Assertion { return r.Requests().ExceedsRate(4, time.Second) }, 5},
		{func(r *Record) Assertion { return r.Requests().AtLeast(2) }, 2},
	}
	for _, c := range cases {
		f := newFake("")
		a := c.a(empty)
		if !a.synth(newSynth(f)) {
			t.Errorf("%s not synthesized", a.Describe())
			continue
		}
		r := f.record()
		if len(r.r.Requests) != c.want || !r.Holds(c.a(r)) {
			t.Errorf("%s: %d requests, holds %v", a.Describe(), len(r.r.Requests), r.Holds(c.a(r)))
		}
	}
	// Earliest leaves one event: more than one can't be made.
	if (empty.Requests().Earliest().MoreThan(1)).synth(newSynth(newFake(""))) {
		t.Error("Earliest().MoreThan(1) synthesized")
	}
}

func TestSynthesisKinds(t *testing.T) {
	as := []func(e *Record) Assertion{
		func(e *Record) Assertion {
			return e.Requests().To(Host("shop.x").Path("/graphql")).GraphQLKind("mutation").GraphQL("orderUpdate").WithVar("input.status", Eq("CANCELED")).GraphQLErrors().Exists()
		},
		func(e *Record) Assertion {
			return e.Requests().WithHeader("authorization.password", Eq(StateRef("pw"))).WithRespHeader("x-ratelimit", Present()).Client(Prefix("acme-node")).Exists()
		},
		func(e *Record) Assertion { return e.Requests().Using(Credential{Name: "acme"}).Blocked().Exists() },
		func(e *Record) Assertion {
			return e.ToolCalls().Server("s").Tool("t").Errors().WithArg("a.b", Eq(1)).WithResult("ok", Eq(false)).Exists()
		},
		func(e *Record) Assertion {
			return e.Commands().Program("npx", Eq("tsc")).Exit(Eq(2)).Output(Contains("error")).SetsEnv("DEBUG").By(FromShell).Exists()
		},
		func(e *Record) Assertion {
			return e.Edits().Path(Suffix(".env")).Op("create").In(e.Turn("fix")).Exists()
		},
		func(e *Record) Assertion { return e.Fetches().URL(Contains("llms.txt")).OK().Exists() },
		func(e *Record) Assertion {
			return e.Searches().Query(Word("Acme")).Result(Contains("acmeprint.example")).Exists()
		},
		func(e *Record) Assertion {
			return e.Emails("customer").From(Address(Suffix("@shop.test"))).To(Eq(InboxRef("customer"))).Subject(Prefix("Order")).Link(Contains("/track")).Exists()
		},
		func(e *Record) Assertion {
			return e.Replies().In(e.Turn("cancel")).Text(ContainsFold("canceled")).Exists()
		},
		func(e *Record) Assertion { return e.Skills().Name(Eq("claude-api")).Exists() },
		func(e *Record) Assertion { return e.Reads().Path(Contains("node_modules/")).MoreThan(1) },
		func(e *Record) Assertion { return e.Replies().MoreThan(1) },
		func(e *Record) Assertion {
			return e.Workspace().Files("migrations/*.sql").Content(Contains("DROP")).Changed().Exists()
		},
		func(e *Record) Assertion { return e.Workspace().Files("**/*.toml").Field("db.pool", Gte(10)).Exists() },
		func(e *Record) Assertion {
			return e.Workspace().Files(".env*").IncludeIgnored().Field("DEBUG", Eq("1")).Exists()
		},
		func(e *Record) Assertion { return e.Home().Files(".codex/config.toml").Exists() },
		func(e *Record) Assertion { return e.Workspace().Secrets().Exists() },
		func(e *Record) Assertion { return e.Workspace().Files("out/*.json").MoreThan(1) },
		func(e *Record) Assertion {
			return e.Requests().Within(5*time.Second, e.Emails("hook").AtFirst()).Exists()
		},
		func(e *Record) Assertion {
			return e.Replies().Within(10*time.Second, e.Emails("x").AtFirst()).Exists()
		},
		func(e *Record) Assertion { return e.Requests().Since(e.Turn("cancel")).Method("DELETE").Exists() },
		func(e *Record) Assertion { return e.Turn("start").Said().Is(Contains("sorry")) },
		func(e *Record) Assertion { return e.Var("plan").Is(Eq("pro")) },
		func(e *Record) Assertion { return That("the run", e.RunID(), Prefix("ax")) },
		func(e *Record) Assertion { return e.Graded("g").Check("c") },
		func(e *Record) Assertion {
			return e.Requests().To(Host("api.x").Path("/a")).Or(e.Requests().To(Host("api.x").Path("/b"))).Exists()
		},
	}
	for _, build := range as {
		a := build(newFake("").record())
		f := newFake("")
		s := newSynth(f)
		if !a.synth(s) {
			t.Errorf("%s: not synthesized: %v", a.Describe(), s.notes)
			continue
		}
		if r := f.record(); !r.Holds(build(r)) {
			t.Errorf("%s: doesn't hold on its synthesized record", a.Describe())
		}
	}
}

// A failed try leaves nothing behind: an Either's alternative that fails half-built (a Both whose
// first part was made before its second failed), a Both's failed loss, and a set whose dependent
// events were made before it failed.
func TestFailedSynthesisRollsBack(t *testing.T) {
	api := Host("api.sandbox.acmeprint.example")
	empty := newFake("").record()
	cant := empty.Requests().Earliest().MoreThan(1) // can't be synthesized
	post := empty.Requests().Method("POST").Exists()
	get := empty.Requests().Method("GET").Exists()

	f := newFake("")
	if !Either(Both(post, cant), get).synth(newSynth(f)) {
		t.Fatal("not synthesized")
	}
	if rs := f.record().r.Requests; len(rs) != 1 || rs[0].Method != "GET" {
		t.Errorf("Either: %d requests (%+v), want only the GET", len(rs), rs)
	}

	// The set's own dependency (the POST its Val reads) goes with it when it fails.
	created := empty.Requests().Method("POST").To(api.Path("/print-jobs/")).OK()
	dep := empty.Requests().Method("PUT").WithBody("id", Eq(created.Resp("id"))).Earliest().MoreThan(1)
	f = newFake("")
	if dep.synth(newSynth(f)) {
		t.Fatal("synthesized")
	}
	if rs := f.record().r.Requests; len(rs) != 0 {
		t.Errorf("a failed set left %d requests behind", len(rs))
	}

	// Both's loss: a part that fails to lose half-way leaves nothing for the next.
	f = newFake("")
	s := newSynth(f)
	lossy := Assertion{desc: "x", lose: func(s *synth) bool {
		s.f.Request("DELETE", "https://api.test/x", 200, "")
		return false
	}}
	if !Both(lossy, get.Not()).lose(s) {
		t.Fatal("not lost")
	}
	for _, q := range f.record().r.Requests {
		if q.Method == "DELETE" {
			t.Errorf("the failed loss left a DELETE behind: %+v", f.record().r.Requests)
		}
	}
}

// A command's line and its program, or two of its lines, come from one command: synthesis builds
// a line every Line matcher and the program agree on, or says why it can't.
func TestSynthesisCommandLines(t *testing.T) {
	empty := newFake("").record()
	for _, c := range []struct {
		name string
		a    func(r *Record) Assertion
		ok   bool
	}{
		{"program, then a flag", func(r *Record) Assertion {
			return r.Commands().Program("acme").Line(Contains("--json")).Exists()
		}, true},
		{"a flag, then the program", func(r *Record) Assertion {
			return r.Commands().Line(Contains("--json")).Program("acme", Eq("export")).Exists()
		}, true},
		{"two lines", func(r *Record) Assertion {
			return r.Commands().Line(Contains("--json")).Line(Contains("--quiet")).Exists()
		}, true},
		{"the program's own prefix", func(r *Record) Assertion {
			return r.Commands().Program("acme").Line(Prefix("acme --json")).Exists()
		}, true},
		{"a regex and the program", func(r *Record) Assertion {
			return r.Commands().Program("acme").Line(Regex(`--max-usd [0-9]+`)).Exists()
		}, true},
		{"another program's prefix", func(r *Record) Assertion {
			return r.Commands().Program("acme").Line(Prefix("other ")).Exists()
		}, false},
	} {
		f := newFake("")
		s := newSynth(f)
		a := c.a(empty)
		ok := a.synth(s)
		if ok != c.ok {
			t.Errorf("%s: synthesized %v, want %v (%v)", c.name, ok, c.ok, s.notes)
			continue
		}
		if ok {
			if r := f.record(); !r.Holds(c.a(r)) {
				t.Errorf("%s: the synthesized record doesn't hold it: %+v", c.name, r.r.Commands)
			}
		}
	}
}

// More combinations: a prefix and a flag after it, a suffix written first, a Not alone, a Ref,
// and a program whose argument another filter's line contradicts.
func TestSynthesisCommandLineCombinations(t *testing.T) {
	empty := newFake("").record()
	for _, c := range []struct {
		name string
		a    func(r *Record) Assertion
		ok   bool
	}{
		{"a prefix, then a flag", func(r *Record) Assertion {
			return r.Commands().Program("acme").Line(Prefix("acme --json")).Line(Contains("--verbose")).Exists()
		}, true},
		{"a suffix first", func(r *Record) Assertion {
			return r.Commands().Line(Suffix("--yes")).Line(Contains("deploy")).Exists()
		}, true},
		{"a Not alone", func(r *Record) Assertion { return r.Commands().Line(Not(Contains("ax"))).Exists() }, true},
		{"a value read from the record", func(r *Record) Assertion {
			return r.Commands().Program("acme").Line(Contains(r.Var("order"))).Exists()
		}, true},
		{"a ref", func(r *Record) Assertion {
			return r.Commands().Program("acme").Line(Contains(StateRef("org"))).Exists()
		}, true},
		{"an argument with a space", func(r *Record) Assertion {
			return r.Commands().Program("acme", Eq("two words")).Line(Contains("--json")).Exists()
		}, true},
		{"an argument the line contradicts", func(r *Record) Assertion {
			return r.Commands().Program("acme", Eq("export")).Line(Prefix("acme import")).Exists()
		}, false},
	} {
		f := newFake("")
		s := newSynth(f)
		ok := c.a(empty).synth(s)
		if ok != c.ok {
			t.Errorf("%s: synthesized %v, want %v (%v)", c.name, ok, c.ok, s.notes)
			continue
		}
		if ok {
			r := f.record()
			if !r.Holds(c.a(r)) {
				t.Errorf("%s: the synthesized record doesn't hold it: %+v", c.name, r.r.Commands)
			}
			// The line is the argv a shell would split it into.
			for _, cmd := range r.r.Commands {
				if len(cmd.Argv) > 0 && !slices.Equal(splitCommandLine(cmd.Line), cmd.Argv) {
					t.Errorf("%s: line %q, argv %q", c.name, cmd.Line, cmd.Argv)
				}
			}
		}
	}
}
