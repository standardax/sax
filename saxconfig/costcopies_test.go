package saxconfig

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// formatNest is a value: format of format of ... of "a", depth deep, with verb.
func formatNest(verb string, depth int) string {
	v := `"a"`
	for range depth {
		v = `{"format": "` + verb + `", "args": [` + v + `]}`
	}
	return v
}

// A format nested in a format, each hex-encoding the last, doubles its text at every level: the
// load builds each on the empty record it checks the checks on. The text each one builds is
// charged, and the value isn't built past its limit, so no depth allocates gigabytes.
func TestFormatNestingBounded(t *testing.T) {
	for _, verb := range []string{"%x", "% #x", "%q", "%s"} {
		for _, depth := range []int{8, 14, 22, 29} {
			var a uint64
			bounded(t, 5*time.Second, func() {
				a = allocated(func() {
					parse(t, `[{"require": {"exists": {"requests": {}}}}, {"require": {"value": `+formatNest(verb, depth)+`, "is": "x"}}]`, nil)
				})
			})
			if a > 64<<20 {
				t.Errorf("%s nested %d deep allocated %d MiB", verb, depth, a>>20)
			}
		}
	}
	// A shallow one loads.
	if _, err := parse(t, `[{"require": {"exists": {"requests": {}}}}, {"require": {"value": `+formatNest("%x", 3)+`, "is": "3336333133363331"}}]`, nil); err != nil {
		t.Fatal(err)
	}
}

// formatProblem reads a format as fmt does: a %% with a flag or width, an index that isn't one of
// the args, or a verb fmt doesn't have would make the verbs take other args than they seem to.
func TestFormatProblemStrict(t *testing.T) {
	for _, c := range []struct {
		format string
		n      int
		says   string
	}{
		{"%1%% #x", 1, "takes no arg"},
		{"%+%%s", 1, "takes no arg"},
		{"%[99]s%s%[1]s", 1, "isn't one of the 1 args"},
		{"%[0]s", 1, "isn't one of"},
		{"%[+1]s", 1, "isn't one of"},
		{"%[1s", 1, "no ]"},
		{"%[99]5s", 1, "isn't one of"},
		{"%.[99]5s", 1, "isn't one of"},
		{"%.[", 1, "no ]"},
		{"%[2]s", 1, "isn't one of"},
		{"%w", 1, "no verb fmt knows"},
		{"%[1]s%s%[1]s", 1, "used twice"},
		{"%1000s", 1, "at most 999"},
		{"%*s", 1, "(*)"},
	} {
		if got := formatProblem(c.format, c.n); !strings.Contains(got, c.says) {
			t.Errorf("%q: got %q, want %q", c.format, got, c.says)
		}
	}
	for _, f := range []string{"%s-%d", "%[2]s %[1]s", "100%%", "100%", "%5.2f", "%-8v|% x", "%#v", "%s"} {
		if got := formatProblem(f, 2); got != "" {
			t.Errorf("%q: got %q", f, got)
		}
	}
}

// credsAndCases is a config of n credentials and n cases.
func credsAndCases(n int, caseWorld string) string {
	var cr, cs []string
	for i := 0; i < n; i++ {
		cr = append(cr, fmt.Sprintf(`{"name":"c%d","scope":["@api"]}`, i))
		cs = append(cs, fmt.Sprintf(`{"id":"use/n%d","wordings":[{"id":"task","text":"Make a note."}],%s"checks":[{"require":{"exists":{"requests":{}}}}]}`, i, caseWorld))
	}
	src := strings.Replace(base, `"credentials": [`, `"credentials": [`+strings.Join(cr, ",")+",", 1)
	i := strings.Index(src, `"cases": [`)
	return src[:i] + `"cases": [` + strings.Join(cs, ",") + `]}`
}

// Every credential is in every case's world: the cases share one list, each case's copy is
// charged, and a config of many of both trips the budget.
func TestCredentialsTimesCasesCharged(t *testing.T) {
	var err error
	if a := allocated(func() { _, err = Parse([]byte(credsAndCases(800, "")), "/suite/vendor.json", nil) }); err != nil {
		t.Fatal(err)
	} else if a > 128<<20 {
		t.Errorf("800 credentials x 800 cases allocated %d MiB", a>>20)
	}
	bounded(t, 20*time.Second, func() { _, err = Parse([]byte(credsAndCases(3000, "")), "/suite/vendor.json", nil) })
	if err == nil || !strings.Contains(err.Error(), "expands past its limit") {
		t.Fatalf("3000 x 3000: got %.300v", err)
	}
	// A world naming an MCP server's credential copies the list (it deletes from it), charged too.
	mcp := `"world":{"mcp":[{"name":"m","url":"https://api.notes.example/mcp","credential":"c0"}]},`
	if _, err := Parse([]byte(credsAndCases(3000, mcp)), "/suite/vendor.json", nil); err == nil || !strings.Contains(err.Error(), "expands past its limit") {
		t.Fatalf("3000 x 3000 with an MCP server: got %.300v", err)
	}
}

// Cases share the credentials list; a case whose MCP server takes one of them leaves the others'
// lists whole.
func TestCaseCredentialsShared(t *testing.T) {
	cfg, err := Parse([]byte(credsAndCases(3, "")), "/suite/vendor.json", nil)
	if err != nil {
		t.Fatal(err)
	}
	a, b := cfg.cases["use/n0"].World.Credentials, cfg.cases["use/n1"].World.Credentials
	if len(a) != 4 || &a[0] != &b[0] || cap(a) != len(a) {
		t.Fatalf("not one shared list: %d %d", len(a), cap(a))
	}
	src := strings.Replace(credsAndCases(3, ""), `"id":"use/n1",`, `"id":"use/n1","world":{"mcp":[{"name":"m","url":"https://api.notes.example/mcp","credential":"c0"}]},`, 1)
	cfg, err = Parse([]byte(src), "/suite/vendor.json", nil)
	if err != nil {
		t.Fatal(err)
	}
	if n := len(cfg.cases["use/n1"].World.Credentials); n != 3 {
		t.Errorf("the MCP case has %d credentials, want 3", n)
	}
	for _, id := range []string{"use/n0", "use/n2"} {
		if n := len(cfg.cases[id].World.Credentials); n != 4 {
			t.Errorf("%s has %d credentials, want 4", id, n)
		}
	}
}

// Each refusal that names a host outside the credential's scope says so in a short message, a
// credential declares at most 50, and a load lists at most 200 problems.
func TestRefusalProblemsBounded(t *testing.T) {
	refusals := func(hosts, n int) string {
		var hs, rs []string
		for i := 0; i < hosts; i++ {
			hs = append(hs, fmt.Sprintf(`"h%d.example.com/*"`, i))
		}
		for i := 0; i < n; i++ {
			rs = append(rs, `{"methods":["GET"],"host":"z.test","paths":["/a"],"status":404,"body_empty":true,"placement":"header:Authorization","why":"w"}`)
		}
		src := strings.Replace(base, `"scope": ["@api"]}]`, `"scope": [`+strings.Join(hs, ",")+`], "refusals": [`+strings.Join(rs, ",")+`]}]`, 1)
		return strings.Replace(src, "CHECKS", `[{"require":{"exists":{"requests":{}}}}]`, 1)
	}
	_, err := Parse([]byte(refusals(800, 50)), "/suite/vendor.json", nil)
	if err == nil || !strings.Contains(err.Error(), "and 795 more") {
		t.Fatalf("got %.300v", err)
	}
	if len(err.Error()) > 64<<10 {
		t.Errorf("50 refusals over 800 hosts: %d bytes of problems", len(err.Error()))
	}
	_, err = Parse([]byte(refusals(1, 51)), "/suite/vendor.json", nil)
	if err == nil || !strings.Contains(err.Error(), "at most 50 refusals") {
		t.Fatalf("got %.300v", err)
	}
}

// A load lists at most maxProblems problems, each cut to maxProblemText, and says how many more.
func TestProblemsCapped(t *testing.T) {
	var cs []string
	for i := 0; i < 500; i++ {
		cs = append(cs, fmt.Sprintf(`{"require": {"exists": {"requests": {"%s%d": 1}}}}`, strings.Repeat("k", 5000), i))
	}
	_, err := parse(t, "["+strings.Join(cs, ",")+"]", nil)
	ps, ok := err.(Problems)
	if !ok {
		t.Fatalf("got %T %v", err, err)
	}
	if len(ps) != maxProblems+1 || !strings.Contains(ps[len(ps)-1].Message, "more problems weren't listed") {
		t.Fatalf("%d problems, last %q", len(ps), ps[len(ps)-1].Message)
	}
	for _, p := range ps {
		if len(p.Message) > maxProblemText+len("…") || len(p.Path) > maxProblemText+len("…") {
			t.Fatalf("a problem of %d bytes", len(p.Message))
		}
	}
}

// The address lint follows a define's use through a chain once per operand: each step is charged,
// and a chain stops at the nesting limit, so many operands naming one long chain stay quick.
func TestMatcherWordCharged(t *testing.T) {
	defs := []string{`"m0": {"only_addresses": ["a@example.com"]}`}
	for i := 1; i <= 30; i++ {
		defs = append(defs, fmt.Sprintf(`"m%d": {"use": "m%d"}`, i, i-1))
	}
	ops := strings.TrimSuffix(strings.Repeat(`{"use": "m30"},`, 20000), ",")
	cfg := strings.Replace(base, `"cases":`, `"define": {`+strings.Join(defs, ",")+`}, "cases":`, 1)
	cfg = strings.Replace(cfg, "CHECKS", `[{"require": {"exists": {"requests": {"with_body": {"to": {"all_of": [`+ops+`]}}}}}}]`, 1)
	bounded(t, 10*time.Second, func() { Parse([]byte(cfg), "/suite/vendor.json", nil) })
}
