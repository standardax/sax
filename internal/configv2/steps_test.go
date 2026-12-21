package configv2

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

// withKeys is base with keys and one case of the given lines.
func withKeys(keys, lines string) string {
	return base + "keys:\n" + keys + strings.TrimPrefix(one(lines), base)
}

// A short step sends a named key only when it's one part placed one unambiguous way.
func TestStepCredentials(t *testing.T) {
	step := "    setup:\n      - {post: /emails, key: k}\n    verify:\n      - {calls: POST /emails, body: {id: {regex: '^e'}}}\n"
	for name, c := range map[string]struct {
		key string
		ok  bool
	}{
		"header":       {`  - {name: k, role: host, class: test, secrets: {key: K}, placement: {key: ['header:X-Admin-Key']}, scope: ['api.acme-mail.example/*']}` + "\n", true},
		"bearer":       {`  - {name: k, role: host, class: test, secrets: {key: K}, placement: {key: ['header:Authorization']}, scope: ['api.acme-mail.example/*']}` + "\n", true},
		"basic pair":   {`  - {name: k, role: host, class: test, secrets: {user: U, password: P}, placement: {user: ['basic:user'], password: ['basic:password']}, scope: ['api.acme-mail.example/*']}` + "\n", false},
		"query":        {`  - {name: k, role: host, class: test, secrets: {key: K}, placement: {key: ['query:api_key']}, scope: ['api.acme-mail.example/*']}` + "\n", false},
		"token scheme": {`  - {name: k, role: host, class: test, secrets: {key: K}, agent_template: {ACME_AUTH: 'Token {{.key}}'}, placement: {key: ['header:Authorization']}, scope: ['api.acme-mail.example/*']}` + "\n", false},
	} {
		exp, ds := load(t, withKeys(c.key, step))
		if (exp != nil) != c.ok || !c.ok && !hasCode(ds, "V-STEP") {
			t.Errorf("%s: %v", name, ds)
		}
	}
}

// A step's URL keeps its query after the path; a literal {{ is refused in steps and exercise
// requests alike.
func TestStepURLAndBraces(t *testing.T) {
	exp, ds := load(t, one(`    setup:
      - get: 'https://api.acme-mail.example?limit=1'
    verify:
      - {calls: POST /emails, body: {id: {regex: '^e'}}}
`))
	if exp == nil {
		t.Fatal(ds)
	}
	if !strings.Contains(string(exp.Document), `"url": "https://api.acme-mail.example/?limit=1"`) {
		t.Errorf("the URL: %s", exp.Document)
	}
	for name, lines := range map[string]string{
		"body":  "    setup:\n      - {post: /emails, body: {note: '{{{{x}}}}'}}\n    verify:\n      - {calls: POST /emails, body: {id: {regex: '^e'}}}\n",
		"url":   "    setup:\n      - {get: '/emails/{{{{x}}}}'}\n    verify:\n      - {calls: POST /emails, body: {id: {regex: '^e'}}}\n",
		"query": "    setup:\n      - {get: '/emails?q={{{{x}}}}'}\n    verify:\n      - {calls: POST /emails, body: {id: {regex: '^e'}}}\n",
	} {
		if _, ds := load(t, one(lines)); !hasCode(ds, "V-TEMPLATE") {
			t.Errorf("%s: %v", name, ds)
		}
	}
	if _, ds := load(t, one("    setup:\n      - {get: '/items#detail'}\n    verify:\n      - {calls: POST /emails, body: {id: {regex: '^e'}}}\n")); !hasCode(ds, "V-STEP") {
		t.Errorf("a fragment: %v", ds)
	}
	if _, ds := load(t, one(`    repo: taskly
    prepare: [[npm, ci]]
    exercise:
      run:
        start: [npm, start]
        ready: {get: 'http://localhost:3000/health'}
        requests:
          - {id: signup, post: 'http://localhost:3000/signup', body: {email: '{{{{run.token}}}}'}}
    verify:
      - app_calls: POST /emails
        sent: {body: {to: {contains: '{{run.token}}'}}}
        body: {id: {regex: '^e'}}
`)); !hasCode(ds, "V-TEMPLATE") {
		t.Errorf("an exercise request's literal {{: %v", ds)
	}
}

// idempotency never replaces what the step sets itself.
func TestIdempotencyCollision(t *testing.T) {
	for _, s := range []string{
		"{post: /emails, body: {request_id: r1}, idempotency: 'body:request_id'}",
		"{post: /emails, headers: {idempotency-key: k1}, idempotency: 'header:Idempotency-Key'}",
	} {
		if _, ds := load(t, one("    setup:\n      - "+s+"\n    verify:\n      - {calls: POST /emails, body: {id: {regex: '^e'}}}\n")); !hasCode(ds, "V-STEP") {
			t.Errorf("%s: %v", s, ds)
		}
	}
}

// A step set a short step uses contributes its saved values and credentials.
func TestStepSetUse(t *testing.T) {
	cfg := strings.Replace(base, "cases:", "", 1) + `keys:
  - {name: admin, role: host, class: test, secrets: {key: A}, placement: {key: ['header:X-Admin-Key']}, scope: ['api.acme-mail.example/*']}
step_sets:
  seed:
    - {use: inner}
  inner:
    - {name: make, credential: admin, method: POST, url: 'https://api.acme-mail.example/emails', save: [{state: email_id, path: id}]}
    - {use: seed}
cases:
  - id: a
    docs: [https://acme-mail.example/d]
    task: Did {{setup.email_id}} bounce?
    setup:
      - {use: seed}
    verify:
      - {calls: POST /emails, body: {id: {regex: '^e'}}}
`
	exp, ds := load(t, cfg)
	if exp == nil {
		t.Fatal(ds)
	}
	doc := string(exp.Document)
	if !strings.Contains(doc, `"credentials": [`+"\n"+`          "key",`+"\n"+`          "admin"`) {
		t.Errorf("the set's credential isn't the world's: %s", doc)
	}
}

// Wording vars of each namespace are apart; key_hint and follow_up add theirs to the case's.
func TestWordingVars(t *testing.T) {
	exp, ds := load(t, one(`    setup:
      - {get: /emails, save: {run_id: data.0.id, first: data.0.id}}
    key_hint: The key for {{setup.first}} is in the usual place.
    follow_up: And {{setup.run_id}} in run {{run.id}}?
    verify:
      - {calls: POST /emails, body: {id: {regex: '^e'}}}
`))
	if exp == nil {
		t.Fatal(ds)
	}
	drive := jsonOf(caseDoc(t, exp)["drive"])
	for _, want := range []string{`"_v2_s_first":{"state":"first"}`, `"_v2_s_run_id":{"state":"run_id"}`, `"_v2_r_id":{"run_id":true}`} {
		if !strings.Contains(drive, want) {
			t.Errorf("no %s in %s", want, drive)
		}
	}
}

// go_ahead: a case's is checked like the top level's; true is the default text; a YAML 1.1 word
// is refused.
func TestGoAheadValues(t *testing.T) {
	exp, ds := load(t, base+"go_ahead: true\ncases:\n"+good)
	if exp == nil || !strings.Contains(string(exp.Document), defaultGoAhead) {
		t.Errorf("go_ahead: true: %v", ds)
	}
	for _, v := range []string{"'no'", "'off'", "''", "{a: b}"} {
		if _, ds := load(t, base+"cases:\n"+good+"    go_ahead: "+v+"\n"); !hasCode(ds, "V-TYPE") {
			t.Errorf("case go_ahead %s: %v", v, ds)
		}
	}
}

// A hand-written drive is checked against v1's keys.
func TestDriveKeys(t *testing.T) {
	for _, d := range []string{"{thne: []}", "{start: {wording: x}}", "{start: {give: [key]}}", "{start: {vars: {_x: 1}}}"} {
		if _, ds := load(t, base+"cases:\n"+good+"    drive: "+d+"\n"); !ds.HasErrors() {
			t.Errorf("%s loaded", d)
		}
	}
	if exp, ds := load(t, base+"cases:\n"+good+"    drive: {start: {vars: {who: Ada}}}\n"); exp == nil {
		t.Errorf("a start var: %v", ds)
	}
}

// expect_errors needs why; limits.parallel is the top level's alone.
func TestExpectWhyAndParallel(t *testing.T) {
	if _, ds := load(t, one(`    verify:
      - {calls: POST /emails, body: {id: {regex: '^e'}}}
    expect_errors:
      - {endpoint: 'POST /emails', status: [422], why: ' '}
`)); !hasCode(ds, "V-FACT") {
		t.Errorf("a blank why: %v", ds)
	}
	exp, ds := load(t, base+"limits: {parallel: 2}\ncases:\n"+good)
	if exp == nil {
		t.Fatal(ds)
	}
	var top struct {
		Limits map[string]any `json:"limits"`
	}
	if err := json.Unmarshal(exp.Document, &top); err != nil || fmt.Sprint(top.Limits) != "map[parallel:2]" ||
		strings.Count(string(exp.Document), `"parallel"`) != 1 {
		t.Errorf("parallel: %v %s", err, exp.Document)
	}
	if _, ds := load(t, base+"cases:\n"+good+"    limits: {parallel: 2}\n"); !hasCode(ds, "V-LIMITS") {
		t.Errorf("a case's parallel: %v", ds)
	}
}

// The packages fact's patterns see quoted names, versions and inline comments.
func TestPackagePatterns(t *testing.T) {
	exp, ds := load(t, one(`    verify:
      - {calls: POST /emails, body: {id: {regex: '^e'}}}
      - {packages: ['npm:left-pad', 'pypi:acme_sdk', 'go:example.com/acme/sdk'], not: true}
`))
	if exp == nil {
		t.Fatal(ds)
	}
	var decoded any
	if err := json.Unmarshal(exp.Document, &decoded); err != nil {
		t.Fatal(err)
	}
	doc := fmt.Sprint(decoded)
	for _, want := range []string{`["']?left-pad(@[^\s"';&|)<>]*)?["']?`, `[=<>!~;\[@#]`, `["']?example\.com/acme/sdk`} {

		if !strings.Contains(doc, want) {
			t.Errorf("no %s", want)
		}
	}
}

// regexesIn collects every regex operand in a decoded document.
func regexesIn(v any, out *[]*regexp.Regexp) {
	switch x := v.(type) {
	case map[string]any:
		for k, y := range x {
			if s, ok := y.(string); ok && k == "regex" {
				if re, err := regexp.Compile(s); err == nil {
					*out = append(*out, re)
				}
			}
			regexesIn(y, out)
		}
	case []any:
		for _, y := range x {
			regexesIn(y, out)
		}
	}
}

// The packages fact sees an install however it's quoted, versioned or commented.
func TestPackageInstallsSeen(t *testing.T) {
	exp, ds := load(t, one(`    verify:
      - {calls: POST /emails, body: {id: {regex: '^e'}}}
      - {packages: ['npm:left-pad', 'pypi:acme_sdk', 'go:example.com/acme/sdk'], not: true}
`))
	if exp == nil {
		t.Fatal(ds)
	}
	var decoded any
	if err := json.Unmarshal(exp.Document, &decoded); err != nil {
		t.Fatal(err)
	}
	var res []*regexp.Regexp
	regexesIn(decoded, &res)
	for _, line := range []string{
		`npm install "left-pad@1.3.0" --no-save`,
		`npm i --no-save 'left-pad'`,
		`pip install 'acme-sdk==1.2'`,
		`uv pip install "acme_sdk@https://x.example/a.whl"`,
		"acme-sdk  # pinned for the demo",
		`go get "example.com/acme/sdk@v1.2.0"`,
		`npm install --no-save left-pad; node app.js`,
		`npm i left-pad&&node app.js`,
		`(npm i "left-pad")`,
		`pip install acme-sdk||true`,
		`pip install "acme_sdk";python app.py`,
		`pip install acme-sdk>/dev/null`,
		`go get example.com/acme/sdk@v1.2.0;go run .`,
	} {
		if !slices.ContainsFunc(res, func(re *regexp.Regexp) bool { return re.MatchString(line) }) {
			t.Errorf("not seen: %s", line)
		}
	}
	for _, line := range []string{`npm install left-padding`, `pip install acme-sdk-extra`, `npm install foo # left-pad`, `go get example.com/acme/sdk/v2`} {
		if slices.ContainsFunc(res, func(re *regexp.Regexp) bool { return re.MatchString(line) && !strings.Contains(re.String(), "^e") }) {
			t.Errorf("seen: %s", line)
		}
	}
}

// Many cases each using a long chain of step sets, many times: each case reads each set once, every
// step read is charged, and past the limit the load stops with V-LIMIT, quickly.
func TestStepSetWalkBounded(t *testing.T) {
	chain := func(depth, uses, cases int) string {
		var b strings.Builder
		b.WriteString(strings.Replace(base, "cases:", "", 1))
		b.WriteString("keys:\n  - {name: admin, role: host, class: test, secrets: {key: A}, placement: {key: ['header:X-Admin-Key']}, scope: ['api.acme-mail.example/*']}\nstep_sets:\n")
		b.WriteString("  s0:\n" + strings.Repeat("    - {name: make, credential: admin, method: POST, url: 'https://api.acme-mail.example/emails', save: [{state: email_id, path: id}]}\n", 200))
		for i := 1; i <= depth; i++ {
			fmt.Fprintf(&b, "  s%d:\n    - {use: s%d}\n", i, i-1)
		}
		b.WriteString("cases:\n")
		for c := 0; c < cases; c++ {
			fmt.Fprintf(&b, "  - id: c%d\n    docs: [https://acme-mail.example/d]\n    task: Did it bounce?\n    setup:\n", c)
			b.WriteString(strings.Repeat(fmt.Sprintf("      - {use: s%d}\n", depth), uses))
			b.WriteString("    verify:\n      - {calls: POST /emails, body: {id: {regex: '^e'}}}\n")
		}
		return b.String()
	}
	start := time.Now()
	_, ds := load(t, chain(30, 100, 60))
	if d := time.Since(start); d > 20*time.Second {
		t.Fatalf("took %v", d)
	}
	// 100 uses of a 30-deep chain in each of 60 cases: each case reads the chain once (230 steps),
	// not 100 times.
	if hasCode(ds, "V-LIMIT") {
		t.Fatalf("refused a config the walk reads once a case: %v", ds)
	}
	if ds.HasErrors() {
		t.Fatalf("diagnostics: %v", ds[:min(len(ds), 3)])
	}
	stepped := &expander{root: &Node{Kind: Map}, d: &diags{}}
	if !stepped.stepWork(1_999_999) || stepped.stepWork(2) || !hasCode(stepped.d.result(), "V-LIMIT") {
		t.Fatal("the step limit didn't trip once past it")
	}
}
