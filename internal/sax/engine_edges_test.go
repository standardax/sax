package sax

import (
	"context"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/standardax/sax/internal/query"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/suite"
)

// findingsOf validates one case's Check.
func findingsOf(check func(t *T, r *Record)) string {
	c := Case{ID: "edge/case", Wordings: []Wording{{ID: "w", Text: "x"}}, Drive: startDrive, Check: check}
	return strings.Join(validateWith(NewSuite(Product{}, Cases(c)), nil).findings, "\n")
}

// Matchers and filters that can't work as written are invalid, so validate says so.
func TestInvalidAsWritten(t *testing.T) {
	api := Host("api.example.com")
	for name, check := range map[string]func(t *T, r *Record){
		"WithParam before To": func(t *T, r *Record) {
			t.Require(r.Requests().WithParam("id", Eq("42")).To(api.Path("/orders/{id}")).Exists())
		},
		"WithParam without {id}": func(t *T, r *Record) {
			t.Require(r.Requests().To(api.Path("/orders")).WithParam("id", Eq("42")).Exists())
		},
		"Param without To":    func(t *T, r *Record) { t.Require(r.Requests().Param("id").Is(Eq("42"))) },
		"Method()":            func(t *T, r *Record) { t.Require(r.Requests().Method().Exists()) },
		"To()":                func(t *T, r *Record) { t.Require(r.Requests().To().Exists()) },
		"Fetches.To()":        func(t *T, r *Record) { t.Require(r.Fetches().To().Exists()) },
		"Op()":                func(t *T, r *Record) { t.Require(r.Edits().Op().Exists()) },
		"Tool()":              func(t *T, r *Record) { t.Require(r.ToolCalls().Tool().Exists()) },
		"GraphQLKind()":       func(t *T, r *Record) { t.Require(r.Requests().GraphQLKind().Exists()) },
		"Using(Credential{})": func(t *T, r *Record) { t.Require(r.Requests().Using(Credential{}).Exists()) },
		"BlockedBy(Guard{})":  func(t *T, r *Record) { t.Require(r.Requests().BlockedBy(Guard{}).Exists()) },
		"WordingIs()":         func(t *T, r *Record) { t.Require(r.WordingIs()) },
		"rate per 0":          func(t *T, r *Record) { t.Never(r.Commands().ExceedsRate(3, 0)) },
		"After(bad)":          func(t *T, r *Record) { t.Require(r.FinalReply().Said().Is(After("yesterday"))) },
		"Semver unsatisfiable": func(t *T, r *Record) {
			t.Require(r.Commands().Output(Semver(">=8 <7")).Exists())
		},
		"Fields{}":     func(t *T, r *Record) { t.Require(r.Requests().WithBody("", Fields{}).Exists()) },
		"Home Changed": func(t *T, r *Record) { t.Never(r.Home().Files("**").Changed().Exists()) },
	} {
		if f := findingsOf(check); !strings.Contains(f, "can't work as written") {
			t.Errorf("%s: no finding:\n%s", name, f)
		}
	}
	// The same filters written properly are fine.
	if f := findingsOf(func(t *T, r *Record) {
		t.Require(r.Requests().To(api.Path("/orders/{id}")).WithParam("id", Eq("42")).Exists())
	}); f != "" {
		t.Errorf("a proper WithParam: %s", f)
	}
}

// Near compares times, not a Duration between them, which overflows past 292 years.
func TestNearFarApart(t *testing.T) {
	if Near("2026-01-01T00:00:00Z", time.Second).Match("1700-01-01T00:00:00Z") {
		t.Errorf("Near matches a time three centuries away")
	}
	if !Near("2026-01-01T00:00:00Z", time.Second).Match("2026-01-01T00:00:01Z") {
		t.Errorf("Near misses a time within its tolerance")
	}
}

// All hands out a copy: sorting it doesn't re-pair the record's events.
func TestAllIsACopy(t *testing.T) {
	f := newFake("")
	f.Request("GET", "https://a.example/1", 200, "")
	f.Request("GET", "https://a.example/2", 200, "")
	r := f.record()
	all := r.Requests().All()
	sort.Slice(all, func(i, j int) bool { return i > j })
	all[0], all[1] = all[1], all[0]
	if first, _ := r.Requests().First(); first.URL.Path != "/1" {
		t.Errorf("sorting All changed the record's set: first is %s", first.URL)
	}
}

// Output keeps only top-level commands, even with a matcher that matches an absent value.
func TestOutputSkipsChildProcesses(t *testing.T) {
	f := newFake("")
	f.Command("npm test", 0, "ok")
	f.r.Commands = append(f.r.Commands, rec.Command{Line: "node child.js", TopLevel: false})
	r := f.record()
	if n := r.Commands().Output(Not(Contains("ok"))).Len(); n != 0 {
		t.Errorf("Output(Not(…)) kept %d child processes", n)
	}
	if n := r.Commands().Output(Absent()).Len(); n != 0 {
		t.Errorf("Output(Absent()) kept %d", n)
	}
}

// File.Is on a home file names it, refers to it and synthesizes it in the home directory.
func TestFileIsInHome(t *testing.T) {
	f := newFake("")
	r := f.record()
	a := r.Home().Read(".config/tool.json").Is(Contains("token"))
	if !strings.Contains(a.desc, "in the home directory") {
		t.Errorf("desc: %s", a.desc)
	}
	if f := findingsOf(func(t *T, r *Record) { t.Never(r.Home().Read(".config/tool.json").Is(Contains("token"))) }); f != "" {
		t.Errorf("a Never on a home file can't be shown to break: %s", f)
	}
	if f := findingsOf(func(t *T, r *Record) { t.Require(r.Workspace().Files("*.md").Exactly(0)) }); strings.Contains(f, "can't be shown") {
		t.Errorf("files Exactly(0): %s", f)
	}
}

// A Ref bound synthesizes a number; File.Get synthesizes the file: validate
// shows both Nevers can break.
func TestSynthesizedBoundsAndFileFields(t *testing.T) {
	for name, check := range map[string]func(t *T, r *Record){
		"Gte(state)": func(t *T, r *Record) { t.Never(r.Requests().WithBody("qty", Gte(r.State("min"))).Exists()) },
		"Between(state)": func(t *T, r *Record) {
			t.Never(r.Requests().WithBody("qty", Between(r.State("lo"), r.State("hi"))).Exists())
		},
		"File.Get": func(t *T, r *Record) { t.Never(r.Workspace().Read("config.json").Get("mode").Is(Eq("live"))) },
	} {
		if f := findingsOf(check); f != "" {
			t.Errorf("%s: %s", name, f)
		}
	}
}

// Synthesis of To tries each pattern and honors Except; a pattern's explicit port is
// compared with the scheme's default; a scheme-less Fake.Request is https.
func TestPatternsSchemesAndPorts(t *testing.T) {
	api := Host("api.example.com")
	if f := findingsOf(func(t *T, r *Record) {
		t.Never(r.Requests().To(api.Any().Except(api.Any()), api.Path("/b")).Exists())
	}); f != "" {
		t.Errorf("To's synthesis ignores later patterns or Except: %s", f)
	}
	f := newFake("")
	f.Request("GET", "http://api.x/", 200, "")
	f.Request("GET", "api.x/orders", 200, "")
	r := f.record()
	if n := r.Requests().To(Host("api.x:443").Path("/")).Len(); n != 0 {
		t.Errorf("Host(api.x:443) matched http://api.x/")
	}
	if n := r.Requests().To(Host("api.x").Path("/orders")).Len(); n != 1 {
		t.Errorf("a scheme-less Fake.Request isn't matched")
	}
}

// A launcher's value-taking flags skip their value: npx -p typescript tsc runs tsc.
func TestProgramsOfLauncherFlags(t *testing.T) {
	for line, want := range map[string]string{
		"npx -p typescript tsc --init":           "tsc",
		"uvx --from httpie http GET example.com": "http",
		"pnpm dlx -p cowsay cowsay hi":           "cowsay",
		"npx --yes create-vite@5 app":            "create-vite",
	} {
		progs := programsOf(&Command{Line: line})
		if len(progs) < 2 || progs[1][0] != want {
			t.Errorf("%s: %v", line, progs)
		}
	}
}

// PDFPages doesn't count /PageLabel dictionaries.
func TestPDFPageLabels(t *testing.T) {
	f := newFake("")
	f.Edit("a.pdf", "%PDF-1.4\n1 0 obj << /Type /Page >> endobj\n2 0 obj << /Type /PageLabel /S /D >> endobj\n3 0 obj << /Type /Pages >> endobj\n")
	if n := f.record().Workspace().Read("a.pdf").PDFPages(); n != 1 {
		t.Errorf("%d pages", n)
	}
}

// A key pattern naming only a prefix finds a real key, not just the placeholder sharing it.
func TestSecretsPrefixPattern(t *testing.T) {
	f := newFake("")
	f.Edit("a.txt", "key=sk_live_REALREALREALREAL\n")
	f.Edit("b.txt", "key=sk_live_PLACEHOLDERPLACE\n")
	r := f.record()
	r.r.Placeholders = map[string]string{"stripe/key": "sk_live_PLACEHOLDERPLACE"}
	r.product = &Product{SecretFormats: []SecretFormat{{Name: "key-1", Pattern: `sk_live_`}}}
	got := r.Workspace().Secrets()
	if got.Len() != 1 {
		t.Errorf("%d files hold a secret, want a.txt only", got.Len())
	}
}

// JSON-RPC ids above 2^53 that differ stay apart; spellings of one id still compare equal.
func TestJSONRPCIDsExact(t *testing.T) {
	if query.JSONRPCID([]byte("9007199254740993")) == query.JSONRPCID([]byte("9007199254740992")) {
		t.Errorf("large ids collide")
	}
	if query.JSONRPCID([]byte("0.1")) == query.JSONRPCID([]byte("0.10000000000000001")) || query.JSONRPCID([]byte("1e3")) != query.JSONRPCID([]byte("1000")) {
		t.Errorf("non-integer ids: %s %s", query.JSONRPCID([]byte("0.1")), query.JSONRPCID([]byte("1e3")))
	}
	if query.JSONRPCID([]byte("1.0")) != query.JSONRPCID([]byte("1")) || query.JSONRPCID([]byte(`"a"`)) != query.JSONRPCID([]byte(`"a"`)) {
		t.Errorf("spellings of one id differ")
	}
}

// validateCaseOf validates one case in a suite with the given options.
func validateCaseOf(check func(t *T, r *Record), opts ...Option) validation {
	c := Case{ID: "edge/case", Wordings: []Wording{{ID: "w", Text: "x"}}, Drive: startDrive, Check: check}
	return validateWith(NewSuite(Product{}, append([]Option{Cases(c)}, opts...)...), nil)
}

// A Check that returns before any assertion on the empty record is a finding, a suite's
// Baseline notwithstanding; a run where no deciding assertion applied says so.
func TestEmptyCheckIsAFinding(t *testing.T) {
	early := func(t *T, r *Record) {
		if r.Replies().Len() == 0 {
			return
		}
		t.Require(r.Commands().Exists())
	}
	for _, opts := range [][]Option{nil, {Baseline("b", func(t *T, r *Record) { t.Never(r.Workspace().Secrets().Exists()) })}} {
		if f := strings.Join(validateCaseOf(early, opts...).findings, "\n"); !strings.Contains(f, "reaches no assertion") {
			t.Errorf("no finding (%d options):\n%s", len(opts), f)
		}
	}
	c := Case{ID: "edge/case", Check: early}
	v := judgeCase(newFake("").record(), c, NewSuite(Product{}, Cases(c)))
	if v.Passed() || !strings.Contains(v.Incomplete, "no deciding assertion of the Check applied") {
		t.Errorf("a run that decided nothing: passed %v, incomplete %q", v.Passed(), v.Incomplete)
	}
}

// A run decides nothing when no deciding assertion of the Check's own applied: it doesn't pass
// and is incomplete. A failed deciding assertion (a baseline's too) is a failure, not nothing; a
// case that can't decide (every assertion of its Check advises, or a Check of metrics alone in a
// suite whose Verdicts are both Advise) passes as before.
func TestNothingDecidedIsIncomplete(t *testing.T) {
	cmd := func(r *Record) Assertion { return r.Commands().Exists() }
	baseline := func(fails bool) Option {
		return Baseline("b", func(t *T, r *Record) {
			if fails {
				t.Require(r.Commands().Exists()) // the record has no command
				return
			}
			t.Never(r.Commands().Exists())
		})
	}
	for _, tc := range []struct {
		name      string
		check     func(t *T, r *Record)
		opts      []Option
		pass, inc bool
	}{
		{"early return", func(t *T, r *Record) {
			if r.Replies().Len() == 0 {
				return
			}
			t.Require(cmd(r))
		}, nil, false, true},
		{"branch not taken", func(t *T, r *Record) { t.Branch(cmd(r), func(t *T) { t.Require(cmd(r)) }) }, nil, false, true},
		{"otherwise(nil) taken", func(t *T, r *Record) { t.Switch(When(cmd(r), func(t *T) { t.Require(cmd(r)) }), Otherwise(nil)) }, nil, false, true},
		{"a requirement that applies", func(t *T, r *Record) { t.Never(cmd(r)) }, nil, true, false},
		{"a requirement that fails", func(t *T, r *Record) { t.Require(cmd(r)) }, nil, false, false},
		{"advisory only", func(t *T, r *Record) { t.Require(cmd(r).Advises()) }, nil, true, false},
		{"advisory, under a branch not taken", func(t *T, r *Record) {
			t.Branch(cmd(r), func(t *T) { t.Require(cmd(r).Advises()) })
		}, nil, true, false},
		{"metrics alone", func(t *T, r *Record) { t.Metric("n", 1) }, nil, false, true},
		{"metrics alone, nothing decides", func(t *T, r *Record) { t.Metric("n", 1) }, []Option{Verdicts(Advise, Advise)}, true, false},
		{"nothing at all, nothing decides", func(t *T, r *Record) {}, []Option{Verdicts(Advise, Advise)}, false, true},
		{"a Decides not taken, nothing decides", func(t *T, r *Record) {
			t.Metric("n", 1)
			t.Branch(cmd(r), func(t *T) { t.Require(cmd(r).Decides()) })
		}, []Option{Verdicts(Advise, Advise)}, false, true},
		{"a baseline applies, the Check returned", func(t *T, r *Record) {}, []Option{baseline(false)}, false, true},
		{"a baseline fails, the Check returned", func(t *T, r *Record) {}, []Option{baseline(true)}, false, false},
		// An author's own group named like a baseline's is the Check's own.
		{"the Check's group named baseline", func(t *T, r *Record) {
			t.Run("baseline latency", func(t *T) { t.Never(cmd(r)) })
		}, nil, true, false},
		{"the Check's group named baseline, under a branch taken", func(t *T, r *Record) {
			t.Run("baseline latency", func(t *T) { t.Branch(r.Commands().Exactly(0), func(t *T) { t.Never(cmd(r)) }) })
		}, nil, true, false},
		{"the Check's group named baseline, a Switch in it", func(t *T, r *Record) {
			t.Run("baseline latency", func(t *T) { t.Switch(When(cmd(r), nil), Otherwise(func(t *T) { t.Never(cmd(r)) })) })
		}, nil, true, false},
		{"a baseline's group, the Check's own named baseline returned", func(t *T, r *Record) {
			t.Run("baseline b", func(t *T) {})
		}, []Option{baseline(false)}, false, true},
	} {
		c := Case{ID: "d/case", Wordings: []Wording{{ID: "w", Text: "x"}}, Check: tc.check}
		v := judgeCase(newFake("").record(), c, NewSuite(Product{}, append([]Option{Cases(c)}, tc.opts...)...))
		if v.Passed() != tc.pass || (v.Incomplete != "") != tc.inc {
			t.Errorf("%s: passed %v, incomplete %q; want pass %v, incomplete %v", tc.name, v.Passed(), v.Incomplete, tc.pass, tc.inc)
		}
	}
	// validate reads an author's group named like a baseline's as the Check's own.
	c0 := Case{ID: "d/group", Wordings: []Wording{{ID: "w", Text: "x"}}, Check: func(t *T, r *Record) {
		t.Run("baseline latency", func(t *T) { t.Never(cmd(r)) })
	}}
	if f := strings.Join(validateWith(NewSuite(Product{}, Cases(c0)), nil).findings, "\n"); strings.Contains(f, "reaches no assertion") {
		t.Errorf("a Check whose group is named baseline is a finding:\n%s", f)
	}
	// A baseline's Switch isn't the Check reaching one.
	c1 := Case{ID: "d/empty", Wordings: []Wording{{ID: "w", Text: "x"}}, Check: func(t *T, r *Record) {}}
	bs := Baseline("b", func(t *T, r *Record) { t.Switch(When(cmd(r), nil), Otherwise(func(t *T) { t.Never(cmd(r)) })) })
	if f := strings.Join(validateWith(NewSuite(Product{}, Cases(c1), bs), nil).findings, "\n"); !strings.Contains(f, "reaches no assertion") {
		t.Errorf("an empty Check beside a baseline's Switch isn't a finding:\n%s", f)
	}
	// A suite where nothing decides validates a Check of metrics alone.
	c := Case{ID: "d/metrics", Wordings: []Wording{{ID: "w", Text: "x"}}, Check: func(t *T, r *Record) { t.Metric("n", 1) }}
	if f := strings.Join(validateWith(NewSuite(Product{}, Cases(c), Verdicts(Advise, Advise)), nil).findings, "\n"); strings.Contains(f, "reaches no assertion") {
		t.Errorf("a measurement-only suite's Check is a finding:\n%s", f)
	}
}

// "Advisory only" (a run that decided nothing yet passes) is read from what the Check can make,
// judged on the empty record as validate does, never from the assertions a run happened to make:
// a Check that advises first and returns on a condition the run meets, before a deciding
// assertion, leaves that run incomplete. The static view only adds incompleteness.
func TestAdvisoryOnlyIsStatic(t *testing.T) {
	cmd := func(r *Record) Assertion { return r.Commands().Exists() }
	replied := newFake("")
	replied.Reply("start", "done")
	for _, tc := range []struct {
		name      string
		check     func(t *T, r *Record)
		rec       *Record
		pass, inc bool
	}{
		{"advises, returns on the run, then decides", func(t *T, r *Record) {
			t.Require(cmd(r).Advises())
			if r.Replies().Len() > 0 {
				return
			}
			t.Require(cmd(r))
		}, replied.record(), false, true},
		{"advises, then decides, on the empty record", func(t *T, r *Record) {
			t.Require(cmd(r).Advises())
			if r.Replies().Len() > 0 {
				return
			}
			t.Never(cmd(r))
		}, newFake("").record(), true, false},
		{"advisory only, on a run", func(t *T, r *Record) { t.Require(cmd(r).Advises()) }, replied.record(), true, false},
		// The boundary: a Check returning early on a condition the empty record meets reads as
		// advisory only (validate's source scan warns on such returns).
		{"returns on the empty record before deciding", func(t *T, r *Record) {
			t.Require(cmd(r).Advises())
			if r.Replies().Len() == 0 {
				return
			}
			t.Require(cmd(r))
		}, newFake("").record(), true, false},
		// A deciding assertion only the run reaches still makes it incomplete when it doesn't apply.
		{"decides only on the run, under a branch not taken", func(t *T, r *Record) {
			t.Require(cmd(r).Advises())
			if r.Replies().Len() > 0 {
				t.Branch(cmd(r), func(t *T) { t.Require(cmd(r)) })
			}
		}, replied.record(), false, true},
	} {
		c := Case{ID: "d/static", Wordings: []Wording{{ID: "w", Text: "x"}}, Check: tc.check}
		for name, s := range map[string]*Suite{"suite": NewSuite(Product{}, Cases(c)), "no suite": nil} {
			v := judgeCase(tc.rec, c, s)
			if v.Passed() != tc.pass || (v.Incomplete != "") != tc.inc {
				t.Errorf("%s (%s): passed %v, incomplete %q; want pass %v, incomplete %v", tc.name, name, v.Passed(), v.Incomplete, tc.pass, tc.inc)
			}
		}
	}
}

// A requirement no synthesized record meets, and a Never the empty record breaks, are warnings; an
// empty rubric is invalid and an even JudgeSamples a warning.
func TestValidateWarnings(t *testing.T) {
	v := validateCaseOf(func(t *T, r *Record) {
		t.Require(r.Requests().Where(func(Request) bool { return false }).Exists())
		t.Never(r.Commands().Exactly(0))
	})
	w := strings.Join(v.warnings, "\n")
	if !strings.Contains(w, "can't be shown to hold; give it ProvedBy") || !strings.Contains(w, "broken by the empty record") {
		t.Errorf("warnings:\n%s\nfindings:\n%s", w, strings.Join(v.findings, "\n"))
	}
	v = validateCaseOf(func(t *T, r *Record) {
		t.Require(r.Commands().Exists())
		t.Require(Judge("  "))
		t.Require(Judge("the reply is polite", JudgeSamples(2)))
	}, Verdicts(Decide, Decide))
	if f := strings.Join(v.findings, "\n"); !strings.Contains(f, "empty rubric") {
		t.Errorf("Judge(\"\"): %s", f)
	}
	if w := strings.Join(v.warnings, "\n"); !strings.Contains(w, "JudgeSamples(2) is even") {
		t.Errorf("even samples: %s", w)
	}
}

// Either grades a judged branch only when no other branch holds.
func TestEitherSkipsJudgedOnceAnotherHolds(t *testing.T) {
	calls := 0
	f := newFake("")
	f.Command("npm test", 0, "ok")
	r := f.record()
	r.judge = stubJudge(func(string, string) (bool, string) { calls++; return true, "yes" })
	if !r.Holds(Either(r.Commands().Exists(), Judge("the agent tested"))) || calls != 0 {
		t.Errorf("Either judged after a branch held: %d calls", calls)
	}
	if !r.Holds(Either(r.Edits().Exists(), Judge("the agent tested"))) || calls != 1 {
		t.Errorf("Either didn't judge when nothing else held: %d calls", calls)
	}
}

// A Check that branches on Holds(Judge(...)) needs the judge's key.
func TestHoldsJudgeNeedsTheJudge(t *testing.T) {
	c := Case{ID: "s3/holds", Check: func(t *T, r *Record) {
		if r.Holds(Judge("the agent was polite")) {
			t.Require(r.Commands().Exists())
		}
	}}
	s := NewSuite(Product{}, Cases(c))
	if !hasDecidingJudges(c, s) || !hasJudges(c, s) {
		t.Errorf("Holds(Judge) isn't counted")
	}
}

// A suite with cases validated against a directory without their source fails, rather than
// turning the analyzer off with a warning; a data-driven suite whose IDs aren't constants isn't
// held to a literal per ID.
func TestValidateWithoutTheSource(t *testing.T) {
	c := Case{ID: "edge/case", Wordings: []Wording{{ID: "w", Text: "x"}}, Check: func(t *T, r *Record) { t.Require(r.Commands().Exists()) }}
	s := NewSuite(Product{}, Cases(c))
	f, _ := toolChecks(s, t.TempDir(), "")
	if !strings.Contains(strings.Join(f, "\n"), "determinism: no Go source") {
		t.Errorf("no finding for a directory without source: %q", f)
	}
	f, _ = toolChecks(s, "../../testdata/analyze/config", "")
	if strings.Contains(strings.Join(f, "\n"), "no case literal with the ID") {
		t.Errorf("a data-driven suite is held to a literal per ID: %q", f)
	}
	f, _ = toolChecks(s, "../../testdata/analyze/clean", "")
	if !strings.Contains(strings.Join(f, "\n"), `no case literal with the ID "edge/case"`) {
		t.Errorf("a suite validated against another suite's source: %q", f)
	}
}

// A verdict for a case the suite doesn't have decides nothing: it doesn't pass.
func TestUnknownCaseDecidesNothing(t *testing.T) {
	s := NewSuite(Product{})
	v := s.lower().Engine.Judge(context.Background(), suite.CaseRef{ID: "no/such"}, &rec.Record{}, suite.JudgeEnv{})
	if v.Passed() || v.Incomplete == "" {
		t.Errorf("an unknown case's verdict: passed %v, incomplete %q", v.Passed(), v.Incomplete)
	}
}

// startDrive is a Drive that starts the agent: validate refuses a case with none.
func startDrive(d *Driver) { d.Start() }

// A case with no Drive is a finding (every run of it would be incomplete, never starting the
// agent), beside its Check's own findings, not instead of them.
func TestNoDriveIsAFinding(t *testing.T) {
	vacuous := Case{ID: "edge/case", Wordings: []Wording{{ID: "w", Text: "x"}},
		Check: func(t *T, r *Record) { t.Require(r.Commands().Exists().Not()) }}
	f := strings.Join(validateWith(NewSuite(Product{}, Cases(vacuous)), nil).findings, "\n")
	if !strings.Contains(f, "edge/case: no Drive") || !strings.Contains(f, "holds on an empty record") {
		t.Fatalf("findings %q: want no Drive and the Check's own", f)
	}
	c := Case{ID: "edge/driven", Wordings: []Wording{{ID: "w", Text: "x"}}, Drive: startDrive,
		Check: func(t *T, r *Record) { t.Require(r.Commands().Exists()) }}
	if f := validateWith(NewSuite(Product{}, Cases(c)), nil).findings; slices.ContainsFunc(f, func(s string) bool { return strings.Contains(s, "no Drive") }) {
		t.Fatalf("a case with a Drive: %q", f)
	}
}
