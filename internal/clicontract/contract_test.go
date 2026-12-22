package clicontract

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
)

var update = flag.Bool("update", false, "rewrite testdata/contract's goldens")

// golden compares got with testdata/contract/name, or writes it under -update.
func golden(t *testing.T, name string, got []byte) {
	t.Helper()
	path := filepath.Join("testdata", "contract", name)
	if *update {
		if err := os.WriteFile(path, got, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (go test ./internal/clicontract -run TestContractGolden -update writes it)", err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("%s differs from its golden (-update rewrites it once the change is intended):\n--- got\n%s", name, got)
	}
}

func render(t *testing.T, o Output, m Mode, s Style) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := Render(&b, o, m, s); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// TestContractGolden: every fixture rendered compact, -v and JSON, byte for byte, so the contract
// can't drift; and each is a valid Output.
func TestContractGolden(t *testing.T) {
	names := make([]string, 0, len(fixtures))
	for n := range fixtures {
		names = append(names, n)
	}
	sort.Strings(names)
	plain := Style{Width: DefaultWidth}
	files := map[string]bool{}
	check := func(name string, got []byte) {
		files[name] = true
		golden(t, name, got)
	}
	for _, name := range names {
		o := fixtures[name]()
		if err := Validate(o); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		check(name+".txt", render(t, o, Compact, plain))
		check(name+".v.txt", render(t, o, Verbose, plain))
		check(name+".json", render(t, o, JSON, plain))
	}
	check("quick.color.txt", render(t, fixtureQuick(), Compact, Style{Color: true, Width: DefaultWidth}))
	check("use-full.v.w72.txt", render(t, fixtureUseFull(), Verbose, Style{Width: 72}))
	es, _ := os.ReadDir(filepath.Join("testdata", "contract"))
	for _, e := range es {
		if !files[e.Name()] {
			t.Errorf("testdata/contract/%s isn't a golden any fixture writes", e.Name())
		}
	}
}

// TestEnvelopeShape: every envelope decodes into the types with no field left over, facts is an
// array wherever it appears, every list is present, no case ID holds "*", and a preflight
// failure's data is null.
func TestEnvelopeShape(t *testing.T) {
	for name, f := range fixtures {
		o := f()
		b := render(t, o, JSON, Style{})
		if bytes.Count(b, []byte("\n{")) != 0 || !json.Valid(b) {
			t.Errorf("%s: not one JSON object", name)
		}
		dec := json.NewDecoder(bytes.NewReader(b))
		dec.DisallowUnknownFields()
		var e Envelope
		if err := dec.Decode(&e); err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if dec.More() {
			t.Errorf("%s: more than one JSON value", name)
		}
		if e.OK != (e.Error == nil && e.Exit == 0) {
			t.Errorf("%s: ok %v with exit %d and error %v", name, e.OK, e.Exit, e.Error)
		}
		if o.Preflight != (e.Data == nil) {
			t.Errorf("%s: preflight %v, data %v", name, o.Preflight, e.Data)
		}
		var raw any
		if err := json.Unmarshal(b, &raw); err != nil {
			t.Fatal(err)
		}
		walkJSON(t, name, "", raw)
		reencoded := render(t, Output{Schema: e.Schema, Command: e.Command, Version: e.SaxVersion, Exit: e.Exit, Data: e.Data, Preflight: e.Data == nil,
			Error: e.Error, Warnings: e.Warnings, Next: e.Next}, JSON, Style{})
		if !bytes.Equal(reencoded, b) {
			t.Errorf("%s: the envelope doesn't survive decoding and encoding again:\n%s", name, reencoded)
		}
	}
}

// walkJSON checks every key of v: facts, evidence, hints, warnings, next and not_tested are
// arrays; a case is never a roll-up.
func walkJSON(t *testing.T, name, path string, v any) {
	switch x := v.(type) {
	case map[string]any:
		for k, c := range x {
			p := path + "." + k
			switch k {
			case "facts", "evidence", "hints", "warnings", "next", "required_flags", "codes", "not_tested":
				if _, ok := c.([]any); !ok && (k != "not_tested" || p == ".data.not_tested") {
					t.Errorf("%s: %s is %T, not an array", name, p, c)
				}
			case "case":
				if s, _ := c.(string); strings.Contains(s, "*") {
					t.Errorf("%s: %s is a roll-up (%q): JSON has one row per real check", name, p, s)
				}
			case "basis":
				if s, ok := c.(string); ok && strings.Contains(s, " ") {
					t.Errorf("%s: %s is text (%q), not structured", name, p, s)
				}
			}
			walkJSON(t, name, p, c)
		}
	case []any:
		for i, c := range x {
			walkJSON(t, name, path+"["+strconv.Itoa(i)+"]", c)
		}
	}
}

// TestTextHasNoControlBytes: no text golden holds a NUL or another control byte but a newline.
func TestTextHasNoControlBytes(t *testing.T) {
	for name, f := range fixtures {
		for _, m := range []Mode{Compact, Verbose} {
			for i, b := range render(t, f(), m, Style{Width: DefaultWidth}) {
				if b < 0x20 && b != '\n' {
					t.Fatalf("%s (mode %d) holds byte %#x at %d", name, m, b, i)
				}
			}
		}
	}
}

// TestTextHidesBasis: human output never shows a basis or a rate of fact-backed passes, and
// never color without Style.Color.
func TestTextHidesBasis(t *testing.T) {
	for name, f := range fixtures {
		for _, m := range []Mode{Compact, Verbose} {
			s := string(render(t, f(), m, Style{Width: DefaultWidth}))
			for _, w := range []string{"basis", "judge-dependent", "judge_dependent", "judge-only", "fact_pass", "fact pass", "judged)", "\x1b["} {
				if strings.Contains(s, w) {
					t.Errorf("%s (mode %d) prints %q", name, m, w)
				}
			}
		}
	}
}

// TestVerboseFactsBelowRows: -v prints facts and evidence indented under their row, never as a
// table column, wrapped at the width; compact prints neither.
func TestVerboseFactsBelowRows(t *testing.T) {
	o := fixtureUseFull()
	for _, width := range []int{72, DefaultWidth} {
		v := string(render(t, o, Verbose, Style{Width: width}))
		if strings.Contains(v, "│ facts") || strings.Contains(v, "│ evidence") {
			t.Fatalf("facts or evidence as a column:\n%s", v)
		}
		for _, l := range strings.Split(v, "\n") {
			if len([]rune(l)) > width && strings.HasPrefix(l, "    ") && !strings.Contains(l, "│") {
				t.Errorf("width %d: a detail line is %d columns: %q", width, len([]rune(l)), l)
			}
		}
		i := strings.Index(v, "  └ codex")
		j := strings.Index(v, "codex-2: POST …/void")
		if i < 0 || j < i || !strings.Contains(v[i:j], "\n      ") {
			t.Fatalf("codex's fact isn't indented under its row:\n%s", v)
		}
	}
	c := string(render(t, o, Compact, Style{}))
	if strings.Contains(c, "codex-2: POST") || strings.Contains(c, "evidence:") {
		t.Fatalf("compact prints facts or evidence:\n%s", c)
	}
}

// TestCompactRollsUpJSONNever: compact rolls the passing and the not-tested find checks into a
// line each; -v and JSON list every check.
func TestCompactRollsUpJSONNever(t *testing.T) {
	o := fixtureQuick()
	c := string(render(t, o, Compact, Style{}))
	for _, want := range []string{"find/* (25 passing)", "find/* (3 not tested)", "find/ai-catalog", "-v adds facts and evidence and every check"} {
		if !strings.Contains(c, want) {
			t.Errorf("compact lacks %q:\n%s", want, c)
		}
	}
	if strings.Contains(c, "find/tls") {
		t.Errorf("compact lists a passing check")
	}
	v := string(render(t, o, Verbose, Style{}))
	if strings.Contains(v, "find/*") || !strings.Contains(v, "find/tls") {
		t.Errorf("-v rolls up")
	}
	j := string(render(t, o, JSON, Style{}))
	if strings.Contains(j, `"find/*`) || strings.Count(j, `"case": "find/`) != 33 {
		t.Errorf("JSON doesn't have one row per check")
	}
}

func TestStyleFor(t *testing.T) {
	env := map[string]string{}
	get := func(k string) string { return env[k] }
	if s := StyleFor(true, get, 0); !s.Color || s.Width != DefaultWidth {
		t.Errorf("a terminal: %+v", s)
	}
	if s := StyleFor(false, get, 80); s.Color || s.Width != 80 {
		t.Errorf("not a terminal: %+v", s)
	}
	env["NO_COLOR"] = "1"
	if s := StyleFor(true, get, 0); s.Color {
		t.Errorf("NO_COLOR: %+v", s)
	}
}

func TestElapsed(t *testing.T) {
	for sec, want := range map[float64]string{0: "0 s", 0.4: "0.4 s", 4: "4 s", 59.6: "1 min", 372: "6 min 12 s", 2460: "41 min",
		5520: "1 h 32 min", 3600: "1 h"} {
		if got := Elapsed(sec); got != want {
			t.Errorf("Elapsed(%v) = %q, want %q", sec, got, want)
		}
	}
}

func TestCountJSON(t *testing.T) {
	for _, c := range []struct {
		count Count
		text  string
	}{{NA, "null"}, {N(3), "3"}, {Cmp(1, 2), `{"older":1,"newer":2}`}} {
		b, err := json.Marshal(c.count)
		if err != nil || string(b) != c.text {
			t.Errorf("%+v marshals as %s, %v", c.count, b, err)
		}
		var back Count
		if err := json.Unmarshal(b, &back); err != nil || back != c.count {
			t.Errorf("%s reads back as %+v, %v", b, back, err)
		}
	}
	var c Count
	if err := json.Unmarshal([]byte(`{"older":1,"newer":2,"x":3}`), &c); err == nil {
		t.Errorf("a pair with an unknown field read")
	}
}

func TestValidateRefuses(t *testing.T) {
	cases := map[string]func(o *Output){
		"a number for --max-usd": func(o *Output) {
			o.Next = append(o.Next, Next{Command: "sax fix x --max-usd 26", Cost: Range(1, 2)})
		},
		"a roll-up in JSON":      func(o *Output) { o.Data.Cases = append(o.Data.Cases, CaseRow{Case: "find/* (3 checks)"}) },
		"an unregistered code":   func(o *Output) { o.Exit, o.Error = 2, &Error{Type: TypeUsage, Code: "U-NOPE", Exit: 2} },
		"a code's wrong exit":    func(o *Output) { o.Exit, o.Error = 3, &Error{Type: TypeUsage, Code: "U-FLAG", Exit: 3} },
		"exit without an error":  func(o *Output) { o.Exit = 1 },
		"an unknown schema":      func(o *Output) { o.Schema = "sax.other.v1" },
		"preflight with data ok": func(o *Output) { o.Preflight = true },
		"approval code's codes": func(o *Output) {
			o.Data.Approval = &Approval{Kind: ApprovalApprovalCode, Notice: "n", Answer: AnswerAll, Codes: []string{"a1b2"}, CapFlag: CapFlag}
		},
		"an est without its amount": func(o *Output) { o.Next = append(o.Next, Next{Command: "sax test", Cost: Cost{Kind: CostEst}}) },
		"a paid run without <cap>":  func(o *Output) { o.Next = append(o.Next, Next{Command: "sax test use --full", Cost: Est(5)}) },
		"an approval code's code in a flag": func(o *Output) {
			o.Data.Approval = &Approval{Kind: ApprovalApprovalCode, Notice: "n", RequiredFlags: []string{"-approve a1b2c3"}, Answer: AnswerAll, CapFlag: CapFlag}
		},
		"a live notice answered by any one flag": func(o *Output) {
			o.Data.Approval = &Approval{Kind: ApprovalLiveNotice, Notice: "n", RequiredFlags: []string{"-allow-live", "-live-notice <code>"}, Answer: AnswerAnyOne, CapFlag: CapFlag}
		},
		"an approval that doesn't say how its flags answer it": func(o *Output) {
			o.Data.Approval = &Approval{Kind: ApprovalSpend, Notice: "n", RequiredFlags: []string{"-yes"}, CapFlag: CapFlag}
		},
		"observed_state not JSON": func(o *Output) { o.Data.Stages[0].Facts[0].ObservedState = []byte("{") },
		"an infinite e-value":     func(o *Output) { o.Data.Pairs = []PairRow{{Pair: 1, E: math.Inf(1)}} },
	}
	for name, mutate := range cases {
		o := fixtureQuick()
		mutate(&o)
		if Validate(o) == nil {
			t.Errorf("%s: valid", name)
		}
	}
}

// TestCodesRegistered: every code is registered once with a known type and an exit; a V- code is
// a config error, exit 2; NewError takes its type and exit from the registry and panics on a code
// that isn't registered.
func TestCodesRegistered(t *testing.T) {
	seen := map[string]bool{}
	codeRE := regexp.MustCompile(`^[EURT]-[A-Z]+(?:-[A-Z]+)*$`)
	for _, c := range Codes {
		if seen[c.Code] || !codeRE.MatchString(c.Code) || !slices.Contains(Types, c.Type) || c.Exit < 1 || c.Meaning == "" {
			t.Errorf("code %+v", c)
		}
		seen[c.Code] = true
	}
	if c, ok := LookupCode("V-UNCORRELATED"); !ok || c.Type != TypeConfig || c.Exit != 2 {
		t.Errorf("V- code: %+v %v", c, ok)
	}
	for _, bad := range []string{"V-", "W-TASK-NAMES", "E-NOPE", "fail-on", ""} {
		if _, ok := LookupCode(bad); ok {
			t.Errorf("%q is registered", bad)
		}
	}
	if e := NewError("T-UNJUDGED", "m", ""); e.Type != TypeThreshold || e.Exit != 5 {
		t.Errorf("NewError: %+v", e)
	}
	defer func() {
		if recover() == nil {
			t.Errorf("NewError took an unregistered code")
		}
	}()
	NewError("U-NOPE", "m", "")
}

// codeLitRE is a string literal that is an E-, U-, R- or T- error code.
var codeLitRE = regexp.MustCompile(`^"([EURT]-[A-Z][A-Z0-9]*(?:-[A-Z0-9]+)*)"$`)

// TestCodesUsedAreRegistered: every E-, U-, R- or T- code a Go file of the module writes as a
// string is registered (codes.go), so no command can carry a code docs/check/errors.md doesn't
// list.
func TestCodesUsedAreRegistered(t *testing.T) {
	root := filepath.Join("..", "..")
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if p != root && (strings.HasPrefix(d.Name(), ".") || d.Name() == "testdata") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(token.NewFileSet(), p, nil, 0)
		if err != nil {
			return err
		}
		ast.Inspect(f, func(n ast.Node) bool {
			if lit, ok := n.(*ast.BasicLit); ok && lit.Kind == token.STRING {
				if m := codeLitRE.FindStringSubmatch(lit.Value); m != nil {
					if _, ok := LookupCode(m[1]); !ok {
						t.Errorf("%s uses the error code %s, which codes.go doesn't register", p, m[1])
					}
				}
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// errorsDocRow is one row of docs/check/errors.md's table: | `CODE` | type | exit | meaning |.
var errorsDocRow = regexp.MustCompile("(?m)^\\| `([A-Z]-[A-Z0-9*-]+)` \\| ([a-z]+) \\| ([0-9]+) \\| (.+?) \\|$")

// TestErrorsDocListsEveryCode: docs/check/errors.md has one row per registered code (and V-*),
// with its type, exit and meaning, and no other.
func TestErrorsDocListsEveryCode(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", "docs", "check", "errors.md"))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]Code{ConfigCode.Code: ConfigCode}
	for _, c := range Codes {
		want[c.Code] = c
	}
	got := map[string]bool{}
	for _, m := range errorsDocRow.FindAllStringSubmatch(string(b), -1) {
		c, ok := want[m[1]]
		switch {
		case !ok:
			t.Errorf("errors.md lists %s, which codes.go doesn't register", m[1])
		case m[2] != c.Type || m[3] != strconv.Itoa(c.Exit) || m[4] != c.Meaning:
			t.Errorf("errors.md's %s row is %s, exit %s, %q; codes.go has %s, exit %d, %q", m[1], m[2], m[3], m[4], c.Type, c.Exit, c.Meaning)
		}
		got[m[1]] = true
	}
	for code := range want {
		if !got[code] {
			t.Errorf("errors.md doesn't list %s", code)
		}
	}
}

// A compare reads its rows together: among many unchanged use rows, one whose own interval leaves
// out 0 by chance reads no clear change, while a clear change still reads up; alone it reads up.
// A row with no runs on a side stays out of the family with no p; a case's only harness row takes
// its case's reading without counting twice; a stage row's tested text follows its reading; find's
// checks (no interval) aren't touched.
func TestSettleReadingsManyRows(t *testing.T) {
	row := func(c string, k1, n1, k2, n2 int, hs ...CaseRow) CaseRow {
		iv := NewInterval(k1, n1, k2, n2)
		return CaseRow{Case: c, Stage: "use", Change: iv.Reading, Interval: iv, Harnesses: hs}
	}
	harness := func(h string, k1, n1, k2, n2 int) CaseRow {
		iv := NewInterval(k1, n1, k2, n2)
		return CaseRow{Harness: h, Change: iv.Reading, Interval: iv}
	}
	chance := row("use/chance", 2, 10, 8, 10)
	if chance.Change != ReadingUp {
		t.Fatalf("alone, the chance row reads %s", chance.Change)
	}
	d := &Data{Stages: []StageRow{{Stage: "find", Sub: []StageRow{{Stage: "named", Tested: "named in 2 of 10 → 8 of 10 unbranded answers · up",
		Interval: NewInterval(2, 10, 8, 10)}}}}}
	d.Cases = append(d.Cases, CaseRow{Case: "find/sitemap", Stage: "find", Change: "resolved"}, chance,
		row("use/clear", 0, 20, 20, 20, harness("codex", 0, 20, 20, 20)), row("use/no-runs", 0, 0, 3, 3))
	for i := 0; i < 16; i++ {
		d.Cases = append(d.Cases, row(fmt.Sprintf("use/same-%d", i), 5, 10, 5, 10))
	}
	if n := SettleReadings(d); n != 19 {
		t.Fatalf("%d rows compared, want 19 (named, 18 use cases; not the twin harness, the no-runs row or find)", n)
	}
	got := map[string]CaseRow{}
	for _, c := range d.Cases {
		got[c.Case] = c
	}
	if c := got["use/chance"]; c.Change != ReadingNoClearChange || c.Interval.Reading != ReadingNoClearChange || *c.Interval.PAdjusted <= 0.05 {
		t.Errorf("the chance row: %+v", c.Interval)
	}
	if c := got["use/clear"]; c.Change != ReadingUp || c.Harnesses[0].Change != ReadingUp || c.Harnesses[0].Interval.PAdjusted == nil {
		t.Errorf("the clear change: %+v %+v", c, c.Harnesses[0])
	}
	if c := got["use/no-runs"]; c.Change != ReadingNoClearChange || c.Interval.PAdjusted != nil {
		t.Errorf("no runs on a side: %+v", c.Interval)
	}
	if c := got["find/sitemap"]; c.Change != "resolved" {
		t.Errorf("a find check: %+v", c)
	}
	if s := d.Stages[0].Sub[0]; s.Tested != "named in 2 of 10 → 8 of 10 unbranded answers · no clear change" {
		t.Errorf("the named row: %q", s.Tested)
	}
	if ComparedWords(0) == ComparedWords(2) || !strings.Contains(ComparedWords(1), "the 1 row") {
		t.Errorf("%q %q", ComparedWords(0), ComparedWords(1))
	}
}
