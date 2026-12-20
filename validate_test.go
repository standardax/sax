package sax

import (
	"bytes"
	"context"
	"encoding/json"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/manifest"
	"github.com/standardax/sax/internal/measure"
	"github.com/standardax/sax/internal/query"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/runner"
	"github.com/standardax/sax/internal/secrets"
	"github.com/standardax/sax/internal/srcscan"
	"github.com/standardax/sax/internal/suite"
)

// A Regex or Semver whose argument doesn't parse matches nothing: validate reports it, in a
// requirement (which would fail every run) as in a constraint.
func TestValidateReportsInvalidPatterns(t *testing.T) {
	for name, check := range map[string]func(t *T, r *Record){
		"regex require":    func(t *T, r *Record) { t.Require(r.Replies().Text(Regex("(")).Exists()) },
		"regex never":      func(t *T, r *Record) { t.Never(r.Replies().Text(Regex("(")).Exists()) },
		"semver":           func(t *T, r *Record) { t.Require(r.Replies().Text(Semver(">= banana")).Exists()) },
		"reversed Between": func(t *T, r *Record) { t.Require(r.Replies().Text(Chars(Between(10, 5))).Exists()) },
		"Gte of text":      func(t *T, r *Record) { t.Require(r.Replies().Text(Chars(Gte("x"))).Exists()) },
		"empty Word":       func(t *T, r *Record) { t.Require(r.Replies().Text(Word("")).Exists()) },
		"empty OneOf":      func(t *T, r *Record) { t.Require(r.Replies().Text(OneOf()).Exists()) },
		"empty AnyOf":      func(t *T, r *Record) { t.Require(r.Replies().Text(AnyOf()).Exists()) },
		"Not(nil)":         func(t *T, r *Record) { t.Never(r.Replies().Text(Not(nil)).Exists()) },
		"in Has":           func(t *T, r *Record) { t.Never(r.Requests().BodyAll("a").Has(Regex("("))) },
		"under Either": func(t *T, r *Record) {
			t.Require(Either(r.Replies().Exists(), r.Replies().Text(Between(3, 1)).Exists()))
		},
		"negative Amount": func(t *T, r *Record) { t.Require(r.Replies().Text(Amount(5, -1)).Exists()) },
	} {
		c := Case{ID: "v/" + strings.ReplaceAll(name, " ", "-"), Drive: startDrive, Check: check}
		f := strings.Join(validateSuite(NewSuite(Product{}, Cases(c))), "\n")
		if !strings.Contains(f, "a matcher that can't work as written") {
			t.Errorf("%s: findings %q", name, f)
		}
	}
	// A condition's matcher too, not only "no record takes the arm".
	c := Case{ID: "v/cond", Drive: startDrive, Check: func(t *T, r *Record) {
		t.Branch(r.Replies().Text(Regex("(")).Exists(), func(t *T) { t.Require(r.Commands().Exists()) })
		t.Require(r.Replies().Exists())
	}}
	if f := strings.Join(validateSuite(NewSuite(Product{}, Cases(c))), "\n"); !strings.Contains(f, "a condition with a matcher that can't work as written") {
		t.Errorf("a condition: findings %q", f)
	}
	// The marker's words in a user's own text aren't a finding.
	for _, ok := range []Case{
		{ID: "v/ok", Drive: startDrive, Check: func(t *T, r *Record) { t.Require(r.Replies().Text(Regex("^done")).Exists()) }},
		{ID: "v/words", Drive: startDrive, Check: func(t *T, r *Record) { t.Require(r.Replies().Text(Contains("the invalid pattern x")).Exists()) }},
		{ID: "v/lte", Drive: startDrive, Check: func(t *T, r *Record) { t.Require(r.Replies().Text(Chars(Lte(5))).Exists()) }},
	} {
		if f := validateSuite(NewSuite(Product{}, Cases(ok))); len(f) != 0 {
			t.Errorf("%s: %q", ok.ID, f)
		}
	}
}

// A Check or condition that panics on the empty record is reported as a panic, not as "an empty
// assertion".
func TestValidateReportsPanics(t *testing.T) {
	for name, check := range map[string]func(t *T, r *Record){
		"assertion": func(t *T, r *Record) {
			t.Require(Custom("x", func(r *Record) bool { var m map[string]any; return m["a"].(bool) }))
		},
		"condition": func(t *T, r *Record) {
			t.Branch(Custom("c", func(*Record) bool { panic("boom") }), func(t *T) { t.Require(r.Replies().Exists()) })
		},
		"Check": func(t *T, r *Record) { panic("boom") },
	} {
		c := Case{ID: "v/panic", Drive: startDrive, Check: check}
		f := strings.Join(validateSuite(NewSuite(Product{}, Cases(c))), "\n")
		if !strings.Contains(f, "panics on the empty record") || strings.Contains(f, "empty assertion") {
			t.Errorf("%s: findings %q", name, f)
		}
	}
}

// validate -judges applies the empty-record rule to a judged requirement only outside an arm, as
// for code requirements: the empty record may not take the arm.
func TestValidateJudgedInAnArm(t *testing.T) {
	arm := Case{ID: "v/judged-arm", Drive: startDrive, Check: func(t *T, r *Record) {
		t.Branch(r.Commands().Exists(), func(t *T) { t.Require(Judge("The build passed.")) })
	}}
	top := Case{ID: "v/judged-top", Drive: startDrive, Check: func(t *T, r *Record) { t.Require(Judge("The build passed.")) }}
	judges := stubbed(true, "looks fine")
	if f := validateWith(NewSuite(Product{}, Cases(arm), Verdicts(Decide, Decide)), judges).findings; strings.Contains(strings.Join(f, "\n"), "passes the empty record") {
		t.Errorf("a judged requirement in an arm: %q", f)
	}
	if f := validateWith(NewSuite(Product{}, Cases(top), Verdicts(Decide, Decide)), judges).findings; !strings.Contains(strings.Join(f, "\n"), "passes the empty record") {
		t.Errorf("a judged requirement outside any arm: %q", f)
	}
}

// "No command failed" can be shown to break: a synthesized command exits with a code
// Not(Eq(0)) matches, not with the string Not's own example picks.
func TestValidateSynthesizesAnExitCode(t *testing.T) {
	for _, m := range []Matcher{Not(Eq(0)), Gte(1), OneOf(2, 3), Not(OneOf(0, 1))} {
		c := Case{ID: "v/exit", Drive: startDrive, Check: func(t *T, r *Record) { t.Never(r.Commands().Exit(m).Exists()) }}
		if f := validateSuite(NewSuite(Product{}, Cases(c))); len(f) != 0 {
			t.Errorf("%s: %q", describeM(m), f)
		}
	}
}

// Synthesis never allocates an array to reach a huge index, in an existing array as in a new one.
func TestSetPathBoundsIndexes(t *testing.T) {
	for _, root := range []any{nil, []any{"a"}} {
		out := setPath(root, "2000000000", "x")
		if arr, ok := out.([]any); ok && len(arr) > maxSynthIndex {
			t.Errorf("root %v: an array of %d", root, len(arr))
		}
	}
	if out, _ := setPath([]any{"a"}, "2", "x").([]any); len(out) != 3 || out[2] != "x" {
		t.Errorf("a small index: %v", out)
	}
}

// A matcher's example that the matcher itself doesn't accept isn't used: Address(Contains("@"))
// synthesizes an address, and a MatchFunc whose example its function refuses gives none.
func TestExamplesMatchTheirMatcher(t *testing.T) {
	for _, m := range []Matcher{Address(Contains("@")), Address(Suffix("@mail.example")), Address(Eq("a@b.dev"))} {
		ex, ok := m.Example()
		if !ok || !m.Match(ex) {
			t.Errorf("%s: example %v, %v", describeM(m), ex, ok)
		}
	}
	if ex, ok := MatchFunc("even", func(v any) bool { f, _ := v.(float64); return int(f)%2 == 0 }, 3).Example(); ok {
		t.Errorf("a refused example kept: %v", ex)
	}
}

// A relative World.Repo is read from the suite's directory (-suite-dir), not the working
// directory, as a run reads it.
func TestRepoReadFromTheSuiteDir(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "repo"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "repo", "README.md"), []byte("hi"), 0o644); err != nil {
		t.Fatal(err)
	}
	c := Case{ID: "v/repo", Drive: startDrive, World: World{Repo: "repo"}, Check: func(t *T, r *Record) { t.Require(r.Workspace().Files("README.md").Exists()) }}
	t.Chdir(t.TempDir())
	if f := strings.Join(validateSuite(NewSuite(Product{}, Cases(c)).at(dir)), "\n"); !strings.Contains(f, "holds on an empty record") {
		t.Errorf("the repo wasn't read from the suite's directory: %q", f)
	}
}

// A requirement inside an Otherwise arm must not hold on every record that takes the arm: the
// empty record takes it here, and Commands().None() holds there.
func TestOtherwiseRequirementsAreCheckedForVacuity(t *testing.T) {
	api := Host("api.example.com")
	vacuous := Case{ID: "v/otherwise", Drive: startDrive, Wordings: []Wording{{ID: "w", Text: "x"}},
		Check: func(t *T, r *Record) {
			t.Switch(
				When(r.Requests().To(api.Path("/a")).Exists(), func(t *T) { t.Require(r.Requests().To(api.Path("/b")).Exists()) }),
				Otherwise(func(t *T) { t.Require(r.Commands().Exactly(0)) }),
			)
		}}
	f := strings.Join(validateWith(NewSuite(Product{}, Cases(vacuous)), nil).findings, "\n")
	if !strings.Contains(f, "proves nothing") || !strings.Contains(f, "Otherwise") {
		t.Fatalf("no finding for the vacuous requirement under Otherwise:\n%s", f)
	}

	// A requirement under Otherwise that fails on the record taking it is fine.
	fine := vacuous
	fine.ID = "v/otherwise-fine"
	fine.Check = func(t *T, r *Record) {
		t.Switch(
			When(r.Requests().To(api.Path("/a")).Exists(), func(t *T) { t.Require(r.Requests().To(api.Path("/b")).Exists()) }),
			Otherwise(func(t *T) { t.Require(r.Requests().To(api.Path("/c")).Exists()) }),
		)
	}
	if f := validateWith(NewSuite(Product{}, Cases(fine)), nil).findings; len(f) > 0 {
		t.Fatalf("findings for a sound Otherwise: %q", f)
	}

	// Under a Branch the empty record doesn't take, the record is built from the Branch's condition.
	nested := vacuous
	nested.ID = "v/otherwise-nested"
	nested.Check = func(t *T, r *Record) {
		t.Branch(r.Requests().To(api.Path("/a")).Exists(), func(t *T) {
			t.Switch(
				When(r.Requests().To(api.Path("/x")).Exists(), func(t *T) { t.Require(r.Requests().To(api.Path("/b")).Exists()) }),
				Otherwise(func(t *T) { t.Require(r.Commands().Exactly(0)) }),
			)
		})
	}
	f = strings.Join(validateWith(NewSuite(Product{}, Cases(nested)), nil).findings, "\n")
	if !strings.Contains(f, "takes Otherwise") {
		t.Fatalf("no finding for the vacuous requirement under a nested Otherwise:\n%s", f)
	}
}

// Validate reports a negative or non-finite spend limit as a finding.
func TestValidateRefusesInvalidLimits(t *testing.T) {
	nan := math.NaN()
	c := Case{ID: "l/c", Wordings: []Wording{{ID: "w", Text: "x"}}, Limits: Limits{USD: nan}, Check: func(t *T, r *Record) { t.Require(r.Replies().Exists()) }}
	for _, opt := range []Option{Budget(-1), Budget(nan), VendorBudget(math.Inf(1))} {
		f := strings.Join(validateWith(NewSuite(Product{}, Cases(c), opt), nil).findings, "\n")
		if !strings.Contains(f, "a spend limit is zero (none) or more dollars") || !strings.Contains(f, "l/c: Limits.USD") {
			t.Errorf("findings:\n%s", f)
		}
	}
}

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
	f, _ = toolChecks(s, "testdata/analyze/config", "")
	if strings.Contains(strings.Join(f, "\n"), "no case literal with the ID") {
		t.Errorf("a data-driven suite is held to a literal per ID: %q", f)
	}
	f, _ = toolChecks(s, "testdata/analyze/clean", "")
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

// As names an assertion: the verdict and the manifest carry the name beside the full
// description; Not, Either and Both make a new, unnamed one; the name doesn't change the case's
// hash.
func TestAssertionAs(t *testing.T) {
	c := Case{ID: "names/case", Check: func(t *T, r *Record) {
		t.Run("quoted", func(t *T) {
			t.Require(r.Replies().Exists().As("  replied   at all "))
			t.Require(Either(r.Replies().Exists().As("inner")).Not())
		})
	}}
	v := judgeCase(replyRecord(), c, nil)
	if a := v.Assertions[0]; a.Name != "replied at all" || a.Description == "replied at all" {
		t.Errorf("named: %+v", a)
	}
	if a := v.Assertions[1]; a.Name != "" {
		t.Errorf("a composite kept a part's name: %q", a.Name)
	}
	s := NewSuite(Product{Name: "P"}, Cases(c))
	m := buildCaseManifest(s, c, ".", nil, nil, nil)
	if m.Assertions[0].Name != "replied at all" {
		t.Errorf("manifest: %+v", m.Assertions[0])
	}
	var b bytes.Buffer
	manifest.PrintCase(&b, m)
	if !strings.Contains(b.String(), `"replied at all": `+m.Assertions[0].Text) {
		t.Errorf("printed manifest:\n%s", b.String())
	}
	unnamed := Case{ID: "names/case", Check: func(t *T, r *Record) {
		t.Run("quoted", func(t *T) {
			t.Require(r.Replies().Exists())
			t.Require(Either(r.Replies().Exists()).Not())
		})
	}}
	h1, _, _ := caseHash(s, c, t.TempDir(), nil)
	h2, _, _ := caseHash(NewSuite(Product{Name: "P"}, Cases(unnamed)), unnamed, t.TempDir(), nil)
	if h1 != h2 || h1 == "" {
		t.Errorf("a name changed the case's hash: %s, %s", h1, h2)
	}
}

// gitRepoDir is an empty folder for a test's git repository, removed when the test ends. The git on
// PATH may be a wrapper that writes into .git after its command has returned (git-ai, with its
// async mode, writes an authorship note in the background after a commit), and t.TempDir's
// removal then fails with "directory not empty". This one retries the removal for
// a few seconds while that finishes.
func gitRepoDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "sax-git-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for i := 0; ; i++ {
			err := os.RemoveAll(dir)
			if err == nil {
				return
			}
			if i == 50 {
				t.Errorf("removing the test's repository: %v", err)
				return
			}
			time.Sleep(100 * time.Millisecond)
		}
	})
	return dir
}

// gitIn runs git in dir with a test identity, and with git's own background work (automatic
// gc and maintenance, the fsmonitor daemon) off.
func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@t", "-c", "commit.gpgsign=false",
		"-c", "gc.auto=0", "-c", "maintenance.auto=false", "-c", "core.fsmonitor=false"}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// A run records the suite's revision: the case's hash, the git commit of the suite's directory
// and whether its tracked files were modified (untracked run folders don't count); selection.json
// records the commit and each case's hash.
func TestRunRecordsSuiteRevision(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-api03-"+strings.Repeat("k", 40))
	dir := gitRepoDir(t)
	gitIn(t, dir, "init", "-q")
	if err := os.WriteFile(filepath.Join(dir, "suite.txt"), []byte("one"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitIn(t, dir, "add", "suite.txt")
	gitIn(t, dir, "commit", "-q", "-m", "one")
	head := gitIn(t, dir, "rev-parse", "--short", "HEAD")
	c := Case{ID: "rev/case", Wordings: []Wording{{ID: "w", Text: "go"}}, Check: func(t *T, r *Record) { t.Require(r.Replies().Exists()) }}
	s := NewSuite(Product{Name: "P"}, Cases(c))
	l := &runner.Launcher{Start: func(ctx context.Context, ln runner.Launch) (runner.Started, error) {
		return runner.Started{Session: handoverSess(func(string) string { return "ok" })}, nil
	}}
	run := func() (string, bool, string) {
		t.Helper()
		runDir := filepath.Join(dir, "runs", "r") // untracked: not a modification
		_, rc, err := runSuiteCase(context.Background(), s.lower(), runOptions{Case: c.ID, RunDir: runDir, SuiteDir: dir, Launcher: l})
		if err != nil {
			t.Fatal(err)
		}
		if rc.SuiteRev == nil {
			t.Fatal("no suite revision recorded")
		}
		b, err := os.ReadFile(filepath.Join(runDir, "record.json"))
		if err != nil || !bytes.Contains(b, []byte(`"suite_rev"`)) {
			t.Fatalf("record.json lacks suite_rev: %v", err)
		}
		return rc.SuiteRev.Commit, rc.SuiteRev.Dirty, rc.SuiteRev.CaseHash
	}
	commit, dirty, hash := run()
	if commit != head || dirty || !strings.HasPrefix(hash, "sha256:") {
		t.Errorf("clean: commit %q (HEAD %q), dirty %v, hash %q", commit, head, dirty, hash)
	}
	if err := os.WriteFile(filepath.Join(dir, "suite.txt"), []byte("two"), 0o600); err != nil {
		t.Fatal(err)
	}
	if commit, dirty, _ = run(); commit != head || !dirty {
		t.Errorf("modified: commit %q, dirty %v", commit, dirty)
	}
	f := measure.NewSingleSelection(measuredIn(s.lower(), dir), c.ID, "claude-code", t.TempDir(), measure.Result{}, nil)
	b, _ := json.Marshal(f)
	if f.SuiteRev == nil || f.SuiteRev.Commit != head || !f.SuiteRev.Dirty || f.Selected[0].CaseHash != hash {
		t.Errorf("selection.json: %s", b)
	}
	// Outside git: the hash alone.
	if c, d := srcscan.GitRev(t.TempDir()); c != "" || d {
		t.Errorf("outside git: %q %v", c, d)
	}
}

// A case ID names run folders and files: names of letters, digits, ., _ and - joined by /.
func TestValidCaseID(t *testing.T) {
	for id, want := range map[string]bool{"send-email": true, "limits/timeout": true, "a.b_c-1/d": true,
		"../escape": false, "a/../b": false, "a//b": false, "/abs": false, "a b": false, "a/.": false, "": false} {
		if got := validCaseID(id); got != want {
			t.Errorf("%q: %v", id, got)
		}
	}
}

// Two case IDs that would share a run folder ("a/b" and "a_b") are a validate finding.
func TestValidateCaseFolderClash(t *testing.T) {
	c := func(id string) Case { return Case{ID: id, Summary: "x", Check: func(t *T, r *Record) {}} }
	f := strings.Join(validateSuite(NewSuite(Product{Name: "P"}, Cases(c("a/b"), c("a_b")))), "\n")
	if !strings.Contains(f, "a/b and a_b share the run folder a_b") {
		t.Errorf("findings:\n%s", f)
	}
}

// suite_rev.dirty covers the suite's Go module, whose packages the case hash reads, not only the
// suite's directory; a hash that can't be computed is a note, not a silent "".
func TestSuiteRevCoversTheModule(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	root := gitRepoDir(t)
	writeFiles(t, root, map[string]string{
		"go.mod":       "module example.com/s\n\ngo 1.27\n",
		"helpers/h.go": "package helpers\n\nvar H = 1\n",
		"suite/s.go":   "package suite\n\nimport \"example.com/s/helpers\"\n\nvar X = helpers.H\n",
	})
	gitIn(t, root, "init", "-q")
	gitIn(t, root, "add", ".")
	gitIn(t, root, "commit", "-q", "-m", "one")
	if _, dirty := srcscan.GitRev(filepath.Join(root, "suite")); dirty {
		t.Fatal("clean module reads dirty")
	}
	writeFiles(t, root, map[string]string{"helpers/h.go": "package helpers\n\nvar H = 2\n"})
	if _, dirty := srcscan.GitRev(filepath.Join(root, "suite")); !dirty {
		t.Error("an edit to an imported package of the module: not dirty")
	}
	writeFiles(t, root, map[string]string{"go.mod": "go 1.27\n"})
	c := Case{ID: "rev/case", Check: func(t *T, r *Record) {}}
	v := srcscan.NewRevs(filepath.Join(root, "suite"))
	if r := caseRev(NewSuite(Product{Name: "P"}, Cases(c)).lower(), v, suite.CaseRef{ID: c.ID}, filepath.Join(root, "suite")); r.CaseHash != "" || !strings.Contains(v.Note(c.ID), "names no module") {
		t.Errorf("hash %q, note %q", r.CaseHash, v.Note(c.ID))
	}
}

func refCase(secrets map[string]string) Case {
	c := supportedCase()
	c.ID = "refs"
	c.World.Credentials[0].Secrets = secrets
	c.World.Credentials[0].Placement = map[string][]string{}
	for part := range secrets {
		c.World.Credentials[0].Placement[part] = []string{"header:Authorization"}
	}
	c.Wordings = []Wording{{ID: "w", Text: "Do it."}}
	c.Check = func(t *T, r *Record) { t.Require(r.Requests().Exists()) }
	return c
}

// validate checks secret references offline: a malformed one is a finding, a scheme this build
// refuses is unsupported, and good ones (names, op://, gcpsm://) pass without being resolved.
func TestValidateChecksSecretReferences(t *testing.T) {
	linkGCPSM(t)
	linkOnePassword(t)
	dir := t.TempDir()
	marker := filepath.Join(dir, "op-ran")
	if err := os.WriteFile(filepath.Join(dir, "op"), []byte("#!/bin/sh\ntouch "+marker+"\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	good := refCase(map[string]string{"key": "op://Vault/Acme/key", "secret": "gcpsm://my-project/acme-secret/3"})
	if f := worldFindings(good); len(f) > 0 {
		t.Errorf("good references: %v", f)
	}
	if m := unsupported(good); len(m) > 0 {
		t.Errorf("good references refused: %v", m)
	}
	bad := refCase(map[string]string{"key": "op://Vault/key"})
	if f := strings.Join(worldFindings(bad), "\n"); !strings.Contains(f, "refs: credential c, part key:") || !strings.Contains(f, "op://vault/item/field") {
		t.Errorf("a malformed reference: %q", f)
	}
	aws := refCase(map[string]string{"key": "awssm://prod/acme"})
	if f := worldFindings(aws); len(f) > 0 {
		t.Errorf("a refused scheme is unsupported's, not a syntax finding: %v", f)
	}
	if err := supportedFor(aws, ""); err == nil || !strings.Contains(err.Error(), "AWS Secrets Manager references (awssm://) aren't supported by this build yet (credential c)") {
		t.Errorf("got %v", err)
	}

	// The manifest shows references and never resolves them.
	var b bytes.Buffer
	s := NewSuite(Product{Name: "P"}, Cases(good))
	if err := Manifest(&b, s, nil, ManifestOptions{SuiteDir: ".", Verbose: true}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(b.String(), "read from op://Vault/Acme/key") || !strings.Contains(b.String(), "read from gcpsm://my-project/acme-secret/3") {
		t.Errorf("the manifest should show the references:\n%s", b.String())
	}
	if _, err := os.Stat(marker); err == nil {
		t.Error("validate or the manifest ran op")
	}
}

// validate names the import an unlinked scheme needs: a suite that writes op:// without linking
// the 1Password integration is told which blank import to add.
func TestValidateNamesTheIntegrationToLink(t *testing.T) {
	if secrets.Registered("op") {
		t.Skip("the 1Password integration is linked")
	}
	f := strings.Join(worldFindings(refCase(map[string]string{"key": "op://Vault/Acme/key"})), "\n")
	if !strings.Contains(f, `op:// needs the onepassword integration: add import _ "github.com/standardax/sax/integrations/onepassword"`) {
		t.Errorf("findings %q", f)
	}
}

func TestValidateLiveReportsUnverifiedAndSkipped(t *testing.T) {
	t.Setenv("NO_COLOR", "1") // plain marks
	s := NewSuite(Product{Name: "X"}, Cases(
		Case{ID: "a/no-ref", Wordings: []Wording{{ID: "w", Text: "t"}}},
		Case{ID: "b/skipped", Skip: "draft", Reference: "ref", Wordings: []Wording{{ID: "w", Text: "t"}}},
	))
	var b strings.Builder
	if failed := validateLiveV(context.Background(), &b, s.lower(), runOptions{RunDir: t.TempDir()}, false); failed {
		t.Fatalf("unverified and skipped cases aren't failures:\n%s", b.String())
	}
	out := b.String()
	if !strings.Contains(out, "  a/no-ref                                   --") ||
		!strings.Contains(out, "    unverified: no Reference and no accepted run (sax accept)") ||
		!strings.Contains(out, "  b/skipped                                  --") || !strings.Contains(out, "    skipped: draft") {
		t.Fatalf("got:\n%s", out)
	}
}

func TestFailedRequests(t *testing.T) {
	var b strings.Builder
	failedRequests(&b, &rec.Record{Requests: []rec.Request{
		{Method: "GET", URL: "https://api.example.com/ok", Status: 200},
		{Method: "POST", URL: "https://api.example.com/orders", Status: 422, RespBody: []byte(`{"error": "bad   sku"}`)},
		{Method: "POST", URL: "https://api.anthropic.com/v1/messages", Status: 500, Harness: true},
	}})
	if out := b.String(); !strings.Contains(out, "  POST https://api.example.com/orders -> 422\n    {\"error\": \"bad sku\"}") ||
		strings.Contains(out, "anthropic") || strings.Contains(out, "/ok") {
		t.Fatalf("failed requests: %s", out)
	}
}

type replySess struct{}

func (replySess) Turn(ctx context.Context, name, message string) (harness.TurnResult, error) {
	return harness.TurnResult{Reply: "done"}, nil
}

// validate -live runs a case whose credentials are Live only with -allow-live; without it the case
// is refused, saying so, and nothing runs.
func TestValidateLiveRefusesLiveCredentials(t *testing.T) {
	t.Setenv("SAX_TEST_LIVE_KEY", "sk_live_0123456789abcdef")
	cred := Credential{Name: "billing", Live: true, Secrets: map[string]string{"key": "SAX_TEST_LIVE_KEY"},
		AgentEnv: map[string]string{"key": "BILLING_KEY"}, Scope: []Pattern{Host("api.billing.example").Any()}, Placement: map[string][]string{"key": {"header:Authorization"}}}
	c := Case{ID: "use/charge", Reference: "ref", Wordings: []Wording{{ID: "w", Text: "t"}}, KeyOptional: true,
		World: World{Credentials: []Credential{cred}},
		Drive: func(d *Driver) { d.Start(Give(cred)) },
		Check: func(t *T, r *Record) { t.Never(r.Requests().Blocked().Exists()) }}
	s := NewSuite(Product{Name: "X"}, Cases(c))
	started := 0
	l := &runner.Launcher{Start: func(ctx context.Context, l runner.Launch) (runner.Started, error) {
		started++
		return runner.Started{Session: replySess{}}, nil
	}}
	var b strings.Builder
	if failed := validateLiveV(context.Background(), &b, s.lower(), runOptions{RunDir: t.TempDir(), Launcher: l}, false); !failed || started != 0 ||
		!strings.Contains(b.String(), "Failure — use/charge (refused)\n  its credentials billing are Live (real money or real data); validate -live runs such a case only") {
		t.Fatalf("without -allow-live: failed, started %d:\n%s", started, b.String())
	}
	b.Reset()
	if failed := validateLiveV(context.Background(), &b, s.lower(), runOptions{RunDir: t.TempDir(), Launcher: l, Live: true}, false); failed || started != 1 {
		t.Fatalf("with -allow-live: started %d:\n%s", started, b.String())
	}
}

// A Drive that loops until the agent answers never ends on the dry run's empty replies: with no
// turn limit (or only asks), the dry run stops it and says so, rather than hanging manifest,
// validate, accept and run.
func TestDryRunStopsALoopingDrive(t *testing.T) {
	loops := map[string]func(*Session){
		"say": func(s *Session) {
			for s.Last().Text == "" {
				s.Say("continue")
			}
		},
		"ask": func(s *Session) {
			for s.Last().Text == "" {
				s.Ask("are you done?")
			}
		},
		"wait": func(s *Session) {
			for !s.Now().Holds(s.Now().Replies().Text(Contains("done")).Exists()) {
				s.Wait(time.Second)
			}
		},
	}
	for name, loop := range loops {
		c := Case{ID: "dry/loop", Drive: func(d *Driver) { loop(d.Start()) }}
		done := make(chan dryResult, 1)
		go func() { done <- dryRun(NewSuite(Product{}, Cases(c)), c, ".") }()
		var res dryResult
		select {
		case res = <-done:
		case <-time.After(30 * time.Second):
			t.Fatalf("%s: the dry run hangs", name)
		}
		if !strings.Contains(res.incomplete, "dry run: Drive sent more than") && !strings.Contains(res.incomplete, "dry run: Drive waited") {
			t.Errorf("%s: incomplete %q, want the dry run's turn bound", name, res.incomplete)
		}
	}
}

// A case with a Drive and no caps is a validate warning (not a finding); a capped one isn't.
func TestLimitsWarnings(t *testing.T) {
	drive := func(d *Driver) { d.Start() }
	s := NewSuite(Product{}, Cases(
		Case{ID: "uncapped", Drive: drive, Check: func(*T, *Record) {}},
		Case{ID: "capped", Drive: drive, Check: func(*T, *Record) {}, Limits: Limits{Turns: 3, USD: 1, Timeout: time.Minute}},
		Case{ID: "no-drive", Check: func(*T, *Record) {}},
	))
	w := limitsWarnings(s)
	if len(w) != 1 || !strings.HasPrefix(w[0], "uncapped: Limits sets no cap on spend (USD), time (Timeout), turns (Turns)") {
		t.Fatalf("warnings %q", w)
	}
	_, tw := toolChecks(s, t.TempDir(), "docker")
	if !strings.Contains(strings.Join(tw, "\n"), "uncapped: Limits sets no cap") {
		t.Fatalf("toolChecks warnings %q lack the Limits warning", tw)
	}
}

// Every handle a record syncs through has SyncLive, checked by the compiler rather than a type
// assertion on an any.
var (
	_ interface{ SyncLive() } = runner.Handle(nil)
	_ interface{ SyncLive() } = runner.GradeHandle(nil)
)

// validate warns, not fails, for each such command a case's Grade runs.
func TestGradingTrustWarnings(t *testing.T) {
	drive := func(d *Driver) { d.Start() }
	s := NewSuite(Product{}, Cases(
		Case{ID: "tests", Drive: drive, Check: func(*T, *Record) {}, Grade: func(g *Grader) {
			g.Run("unit", []string{"npm", "test"})
			g.Run("own", []string{"/bin/sh", "-c", "test -s /work/out.txt && sax-grade out ok"})
		}},
		Case{ID: "clean", Drive: drive, Check: func(*T, *Record) {}, Grade: func(g *Grader) { g.Run("own", []string{"true"}) }},
	))
	w := gradingTrustWarnings(s, t.TempDir())
	if len(w) != 1 || !strings.HasPrefix(w[0], `tests: grading command "unit" trusts code the agent could write: npm runs the project's own code`) {
		t.Fatalf("warnings %q", w)
	}
	findings, tw := toolChecks(s, t.TempDir(), "docker")
	if !strings.Contains(strings.Join(tw, "\n"), `grading command "unit"`) || strings.Contains(strings.Join(findings, "\n"), "grading command") {
		t.Fatalf("toolChecks: findings %q, warnings %q", findings, tw)
	}
}

// The glue's defaults: a relative program runs in the agent's folder when Grade set none, a
// relative Grading is read from the suite's directory, and with no Grading /grading/<file> is
// never read, not even from the suite's directory.
func TestGradingTrustWarningsGlue(t *testing.T) {
	dir := t.TempDir()
	for _, f := range []string{filepath.Join(dir, "grading", "check.sh"), filepath.Join(dir, "check.sh")} {
		if err := os.MkdirAll(filepath.Dir(f), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f, []byte("npm test\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	drive := func(d *Driver) { d.Start() }
	s := NewSuite(Product{}, Cases(
		Case{ID: "rel", Drive: drive, Check: func(*T, *Record) {}, Grade: func(g *Grader) { g.Run("prog", []string{"./run-tests.sh"}) }},
		Case{ID: "graded", Grading: "grading", Drive: drive, Check: func(*T, *Record) {}, Grade: func(g *Grader) {
			g.Run("script", []string{"bash", "/grading/check.sh"})
		}},
		Case{ID: "none", Drive: drive, Check: func(*T, *Record) {}, Grade: func(g *Grader) { g.Run("script", []string{"bash", "/grading/check.sh"}) }},
		Case{ID: "escape", Grading: "grading", Drive: drive, Check: func(*T, *Record) {}, Grade: func(g *Grader) {
			g.Run("script", []string{"bash", "/grading/../check.sh"})
		}},
	))
	got := strings.Join(gradingTrustWarnings(s, dir), "\n")
	for _, w := range []string{
		`rel: grading command "prog" trusts code the agent could write: it runs ./run-tests.sh, in a place the agent writes`,
		`graded: grading command "script" trusts code the agent could write: npm runs the project's own code`,
	} {
		if !strings.Contains(got, w) {
			t.Errorf("no %q in\n%s", w, got)
		}
	}
	for _, id := range []string{"none:", "escape:"} {
		if strings.Contains(got, id) {
			t.Errorf("%s warned:\n%s", id, got)
		}
	}
}

// A RequirePrefix that would check nothing is a finding: a part without a secret, an empty prefix.
func TestValidateRequirePrefix(t *testing.T) {
	c := refCase(map[string]string{"key": "ACME_KEY"})
	c.World.Credentials[0].RequirePrefix = map[string]string{"key": "sk_test_"}
	if f := worldFindings(c); len(f) > 0 {
		t.Errorf("a good prefix: %v", f)
	}
	c.World.Credentials[0].RequirePrefix = map[string]string{"api_key": "sk_test_", "key": ""}
	f := strings.Join(worldFindings(c), "\n")
	if !strings.Contains(f, "RequirePrefix names part api_key, which Secrets doesn't") || !strings.Contains(f, "RequirePrefix for part key is empty") {
		t.Errorf("findings: %q", f)
	}
}

// A declared prefix is refused when it can't be what it claims: empty, longer than 64 characters,
// or holding a control character. A long structured one ("dev:<deployment>|") is fine.
func TestValidatePlaceholderPrefix(t *testing.T) {
	c := refCase(map[string]string{"key": "ACME_KEY"})
	c.World.Credentials[0].PlaceholderPrefix = map[string]string{"key": "dev:quiet-falcon-650|"}
	if f := worldFindings(c); len(f) > 0 {
		t.Errorf("a long structured prefix: %v", f)
	}
	for pfx, want := range map[string]string{
		"":                        "empty",
		strings.Repeat("ab_", 22): "66 characters, over 64",
		"dev:quiet\r\nX-Evil: 1|": "control character",
	} {
		c.World.Credentials[0].PlaceholderPrefix = map[string]string{"key": pfx}
		if f := strings.Join(worldFindings(c), "\n"); !strings.Contains(f, "PlaceholderPrefix for part key: ") || !strings.Contains(f, want) {
			t.Errorf("%q: findings %q", pfx, f)
		}
	}
}

// A Grade that runs two commands under one name is a finding: the second's result would replace
// the first's.
func TestGradeNameFindings(t *testing.T) {
	drive := func(d *Driver) { d.Start() }
	s := NewSuite(Product{}, Cases(
		Case{ID: "dup", Drive: drive, Check: func(*T, *Record) {}, Grade: func(g *Grader) {
			g.Run("verify", []string{"true"})
			g.Run("verify", []string{"false"})
		}},
		Case{ID: "ok", Drive: drive, Check: func(*T, *Record) {}, Grade: func(g *Grader) { g.Run("a", []string{"true"}); g.Run("b", []string{"true"}) }},
	))
	f := validateSuite(s)
	if n := strings.Count(strings.Join(f, "\n"), `Grade runs two commands named`); n != 1 || !strings.Contains(strings.Join(f, "\n"), `dup: Grade runs two commands named "verify"`) {
		t.Fatalf("findings %q", f)
	}
}
