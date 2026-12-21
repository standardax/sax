package configv2

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// one is a config with base's product and one case, its lines indented under "  - id: a".
func one(lines string) string {
	return base + "cases:\n  - id: a\n    docs: [https://acme-mail.example/d]\n    task: x\n" + lines
}

// caseDoc is the expansion's first case, as JSON.
func caseDoc(t *testing.T, exp *Expansion) map[string]any {
	t.Helper()
	var doc struct {
		Cases []map[string]any `json:"cases"`
	}
	if err := json.Unmarshal(exp.Document, &doc); err != nil || len(doc.Cases) == 0 {
		t.Fatalf("%v: %s", err, exp.Document)
	}
	return doc.Cases[0]
}

func jsonOf(v any) string { b, _ := json.Marshal(v); return string(b) }

// Generated defines have their own namespace: an author's id can't take one, a define is never set
// twice, and every fact's id is reserved, whatever its kind.
func TestDefineNames(t *testing.T) {
	exp, ds := load(t, one(`    verify:
      - calls: POST /emails
        body: {id: {regex: '^e'}}
        id: f1
      - calls: POST /emails/batch
        body: {id: {regex: '^e'}}
      - reply_mentions: [sent]
      - reply_mentions: [done]
`))
	if exp == nil {
		t.Fatal(ds)
	}
	def := jsonOf(caseDoc(t, exp)["define"])
	for _, want := range []string{`"_v2_f1":`, `"_v2__f1":`, `"_v2__reply":`} {
		if !strings.Contains(def, want) {
			t.Errorf("no %s in %s", want, def)
		}
	}
	for name, cfg := range map[string]string{
		"last_reply": `    verify:
      - calls: POST /emails
        body: {id: {regex: '^e'}}
        id: last_reply
      - reply_mentions: [sent]
`,
		"two kinds": `    verify:
      - calls: POST /emails
        body: {id: {regex: '^e'}}
        id: sent
      - reply_mentions: [sent]
        id: sent
`,
		"in a branch": `    verify:
      - calls: POST /emails
        body: {id: {regex: '^e'}}
        id: sent
      - any:
          - [{calls: POST /emails/batch, body: {id: {regex: '^e'}}, id: sent}]
          - [{calls: POST /emails/x, body: {id: {regex: '^e'}}}]
      - reply_mentions: [sent]
`,
		"underscore": `    verify:
      - calls: POST /emails
        body: {id: {regex: '^e'}}
        id: _v2_x
`,
	} {
		if _, ds := load(t, one(cfg)); !hasCode(ds, "V-FACT") || hasCode(ds, "V-INTERNAL") {
			t.Errorf("%s: %v", name, ds)
		}
	}
}

// Every fact kind under an any either lowers to a branch's assertion or is refused: none vanishes.
func TestEveryKindUnderAny(t *testing.T) {
	proving := `{calls: POST /emails, body: {id: {regex: '^e'}}}`
	for kind, f := range map[string]string{
		"reads":          `{reads: GET /emails, body: {x: y}}`,
		"calls":          proving,
		"reply_mentions": `{reply_mentions: [sent]}`,
		"state":          `{state: GET /emails/e1, before: {status: 404}, after: {status: 200}}`,
		"deliverable":    `{deliverable: report.py, checks: [{require: {judge: It prints one number.}}]}`,
		"any":            `{any: [[` + proving + `], [` + proving + `]]}`,
		"packages":       `{packages: ['npm:left-pad'], not: true}`,
		"endpoints":      `{endpoints: ['DELETE /emails/*'], not: true}`,
		"hosts":          `{hosts: [other.example], not: true}`,
		"criteria":       `{criteria: It says so.}`,
		"expr":           `{expr: [{metric: m, value: 1}]}`,
		"metric":         `{metric: m, value: 1}`,
		"app_calls":      `{app_calls: POST /emails, body: {id: {regex: '^e'}}}`,
		"app_state":      `{app_state: data/x.json}`,
		"response":       `{response: signup}`,
	} {
		cfg := one(`    verify:
      - any:
          - [` + f + `, ` + proving + `]
          - [` + proving + `]
      - reply_mentions: [x]
`)
		exp, ds := load(t, cfg)
		if hasCode(ds, "V-INTERNAL") {
			t.Errorf("%s: %v", kind, ds)
		}
		if exp == nil {
			if !ds.HasErrors() {
				t.Errorf("%s: no expansion and no error", kind)
			}
			continue
		}
		checks := jsonOf(caseDoc(t, exp)["checks"])
		if !strings.Contains(checks, `"either":[{"both":[`) {
			t.Errorf("%s: the branch lost a fact: %s", kind, checks)
		}
	}
	// A deliverable is refused there by name.
	if _, ds := load(t, one(`    verify:
      - any:
          - [{deliverable: report.py, checks: [{require: {judge: x}}]}]
          - [`+proving+`]
`)); !hasCode(ds, "V-FACT") {
		t.Errorf("deliverable under any: %v", ds)
	}
}

// An any inside an any is refused; an any as a metric's holds isn't; a metric inside either is.
func TestNestedAny(t *testing.T) {
	p := `{calls: POST /emails, body: {id: {regex: '^e'}}}`
	if _, ds := load(t, one(`    verify:
      - any:
          - [{any: [[`+p+`], [`+p+`]]}]
          - [`+p+`]
`)); !hasCode(ds, "V-FACT") {
		t.Errorf("nested any: %v", ds)
	}
	exp, ds := load(t, one(`    verify:
      - `+p+`
      - reply_mentions: [x]
    advise:
      - metric: either way
        holds: {any: [[`+p+`], [{reads: GET /emails, body: {x: y}}]]}
`))
	if exp == nil {
		t.Errorf("any in holds: %v", ds)
	}
	if _, ds := load(t, one(`    verify:
      - `+p+`
    advise:
      - metric: m
        holds: {metric: n, value: 1}
`)); !hasCode(ds, "V-FACT") {
		t.Errorf("metric in holds: %v", ds)
	}
}

// A calls list is a write only when every endpoint is; under read-only an allowed write is a read.
func TestWriteClassification(t *testing.T) {
	_, ds := load(t, one(`    verify:
      - calls: [POST /emails, GET /emails]
        body: {id: {regex: '^e'}}
      - reply_mentions: [x]
`))
	if !hasCode(ds, "W-NO-CHANGE") {
		t.Errorf("a list with a read is a write: %v", ds)
	}
	_, ds = load(t, one(`    verify:
      - calls: '* /emails'
        body: {id: {regex: '^e'}}
`))
	if !hasCode(ds, "V-READ-NEEDS-REPLY") {
		t.Errorf("a * method is a write: %v", ds)
	}
	cfg := base + `allow:
  - {method: POST, endpoint: '/search/{index}'}
cases:
  - id: a
    docs: [https://acme-mail.example/d]
    guards: [read-only]
    task: x
    verify:
      - calls: POST /search/{{run.id}}
        body: {hits: {gte: 1}}
`
	_, ds = load(t, cfg)
	if hasCode(ds, "V-READONLY-WRITE") || !hasCode(ds, "V-READ-NEEDS-REPLY") {
		t.Errorf("an allowed write under read-only: %v", ds)
	}
	_, ds = load(t, strings.Replace(cfg, "POST /search/{{run.id}}", "POST /search/*", 1))
	if !hasCode(ds, "V-READONLY-WRITE") {
		t.Errorf("an allow entry covers /*: %v", ds)
	}
}

// final takes the last request to the endpoint first, then the key, the gate and the answer.
func TestFinal(t *testing.T) {
	exp, ds := load(t, one(`    guards: [read-only]
    verify:
      - reads: GET /emails
        body: {data.0.last_event: bounced}
        final: true
      - reply_mentions: [bounced]
`))
	if exp == nil {
		t.Fatal(ds)
	}
	c := caseDoc(t, exp)
	def := c["define"].(map[string]any)
	last := jsonOf(def["_v2__f1_last"])
	if !strings.Contains(last, `"latest":true`) || strings.Contains(last, "using") || strings.Contains(last, `"ok"`) || strings.Contains(last, "with_resp") {
		t.Errorf("the last request: %s", last)
	}
	sel := jsonOf(def["_v2__f2"])
	for _, want := range []string{`"from":{"from":"_v2__f1_last","using":"key"}`, `"ok":true`, `"with_resp"`} {
		if !strings.Contains(sel, want) {
			t.Errorf("no %s in %s", want, sel)
		}
	}
	if _, ds := load(t, one(`    verify:
      - calls: POST /emails
        body: {id: {regex: '^e'}}
        final: true
        count: {max: 2}
`)); !hasCode(ds, "V-FACT") {
		t.Errorf("final with count: %v", ds)
	}
}

// A case whose agent holds other keys than the api's is keyed: its requests carry one of them.
func TestKeyedByAnyKey(t *testing.T) {
	cfg := base + `keys:
  - {name: second, role: agent, class: test, secrets: {key: SECOND_KEY}, agent_env: {key: SECOND}, placement: {key: ['header:Authorization']}, scope: ['api.acme-mail.example/*']}
cases:
  - id: a
    docs: [https://acme-mail.example/d]
    task: x
    keys: [KEYS]
    verify:
      - calls: POST /emails
        body: {id: {regex: '^e'}}
        key: true
`
	exp, ds := load(t, strings.Replace(cfg, "KEYS", "second", 1))
	if exp == nil {
		t.Fatal(ds)
	}
	if def := jsonOf(caseDoc(t, exp)["define"]); !strings.Contains(def, `"using":"second"`) {
		t.Errorf("one key: %s", def)
	}
	exp, ds = load(t, strings.Replace(cfg, "KEYS", "key, second", 1))
	if exp == nil {
		t.Fatal(ds)
	}
	if def := jsonOf(caseDoc(t, exp)["define"]); !strings.Contains(def, `"or":[`) || !strings.Contains(def, `"using":"key"`) || !strings.Contains(def, `"using":"second"`) {
		t.Errorf("two keys: %s", def)
	}
}

// Only a matcher that says what a value is makes an answer positive.
func TestPositiveMatchers(t *testing.T) {
	for m, positive := range map[string]bool{
		`bounced`:                              true,
		`0`:                                    true,
		`false`:                                true,
		`''`:                                   false,
		`'  '`:                                 false,
		`['', '']`:                             false,
		`[a, b]`:                               true,
		`{eq: ''}`:                             false,
		`{eq: 0}`:                              true,
		`{contains: ' '}`:                      false,
		`{regex: '.*'}`:                        false,
		`{regex: 'x?'}`:                        false,
		`{regex: '^e'}`:                        true,
		`{regex: '.'}`:                         false,
		`{regex: '.+'}`:                        false,
		`{regex: '\S+'}`:                       false,
		`{regex: '[a-z]'}`:                     true,
		`{gte: 0}`:                             false,
		`{gte: -3}`:                            false,
		`{gte: 1}`:                             true,
		"{gte: '0'}":                           false,
		`{regex: '^\S+$'}`:                     false,
		`{regex: '\w+'}`:                       false,
		`{regex: '.{2,}'}`:                     false,
		`{regex: '^e_'}`:                       true,
		`{one_of: [true, false]}`:              false,
		`{lte: 999999999}`:                     false,
		`{between: [1, 5]}`:                    true,
		`{one_of: ['']}`:                       false,
		`{only_addresses: {eq: x}}`:            false,
		`{present: true}`:                      false,
		`{not: {eq: x}}`:                       false,
		`{len: {gte: 1}}`:                      false,
		`{semver: '>=1.2'}`:                    true,
		`{not_after: '2026-01-01'}`:            true,
		`{has: {eq: x}}`:                       true,
		`{any_of: [{eq: x}, {present: true}]}`: false,
		`{all_of: [{present: true}, {eq: x}]}`: true,
	} {
		_, ds := load(t, one(`    verify:
      - reads: GET /emails
        body: {x: `+m+`}
      - reply_mentions: [x]
`))
		if hasCode(ds, "V-WEAK-ANSWER") == positive {
			t.Errorf("%s: positive %v, got %v", m, positive, ds)
		}
	}
	// A generic header, written with a leading = or in another case, says nothing.
	if _, ds := load(t, one(`    verify:
      - reads: GET /emails
        headers: {'=Content-Type': application/json}
      - reply_mentions: [x]
`)); !hasCode(ds, "V-WEAK-ANSWER") {
		t.Errorf("a generic header: %v", ds)
	}
}

// V-WEAK-ANSWER is said only on a way to pass where the weak fact was the only candidate.
func TestWeakAnswerPerPath(t *testing.T) {
	_, ds := load(t, one(`    verify:
      - calls: DELETE /emails/e1
        http_status: 204
      - state: GET /emails/e1
        before: {status: 200}
        after: {status: 404}
`))
	if hasCode(ds, "V-WEAK-ANSWER") {
		t.Errorf("a 204 beside a proving state: %v", ds)
	}
	_, ds = load(t, one(`    verify:
      - any:
          - [{calls: DELETE /emails/e1, http_status: 204}]
          - [{calls: POST /emails, body: {id: {regex: '^e'}}}]
`))
	if !hasCode(ds, "V-WEAK-ANSWER") {
		t.Errorf("a branch's only candidate is weak: %v", ds)
	}
}

// near and amount take their companion keys; operands are lowered recursively.
func TestMatcherOperands(t *testing.T) {
	exp, ds := load(t, one(`    setup:
      - get: /emails
        save: {first: data.0.id}
    verify:
      - calls: POST /emails
        body: {sent_at: {near: '{{run.date}}', within_seconds: 600}, total: {amount: '10.00', tolerance: 0.01}, id: {one_of: ['{{setup.first}}', e2]}}
`))
	if exp == nil {
		t.Fatal(ds)
	}
	def := jsonOf(caseDoc(t, exp)["define"])
	for _, want := range []string{`"within_seconds":600`, `"tolerance":0.01`, `"one_of":[{"state":"first"},"e2"]`} {
		if !strings.Contains(def, want) {
			t.Errorf("no %s in %s", want, def)
		}
	}
}

// Declared errors are matched structurally; only2xx reads eq and one_of.
func TestDeclaredErrorsMatched(t *testing.T) {
	cfg := one(`    verify:
      - reads: GET /jobs/FACT
        http_status: 404
        body: {error.code: not_found}
      - reply_mentions: [gone]
    expect_errors:
      - {endpoint: 'GET /jobs/{job}', status: [404], why: the job is gone on purpose}
`)
	if exp, ds := load(t, strings.Replace(cfg, "FACT", "{id}", 1)); exp == nil {
		t.Errorf("{id} under {job}: %v", ds)
	}
	if _, ds := load(t, strings.Replace(cfg, "FACT", "*", 1)); !hasCode(ds, "V-UNDECLARED-ERROR") {
		t.Errorf("/* under {job}: %v", ds)
	}
	exp, ds := load(t, one(`    verify:
      - calls: POST /emails
        http_status: {one_of: [200, 201]}
        body: {id: {regex: '^e'}}
`))
	if exp == nil {
		t.Fatal(ds)
	}
	if def := jsonOf(caseDoc(t, exp)["define"]); !strings.Contains(def, `"ok":true`) {
		t.Errorf("one_of 2xx without ok: %s", def)
	}
}

// state is refused under advise and with not; a generated verify step name skips an author's.
func TestStateGuards(t *testing.T) {
	st := `{state: GET /emails/e1, before: {status: 404}, after: {status: 200}}`
	for name, cfg := range map[string]string{
		"advise": "    verify:\n      - {calls: POST /emails, body: {id: {regex: '^e'}}}\n    advise:\n      - " + st + "\n",
		"holds":  "    verify:\n      - {calls: POST /emails, body: {id: {regex: '^e'}}}\n    advise:\n      - {metric: m, holds: " + st + "}\n",
		"not":    "    verify:\n      - {calls: POST /emails, body: {id: {regex: '^e'}}}\n      - {state: GET /emails/e1, before: {status: 404}, after: {status: 200}, not: true}\n",
	} {
		if _, ds := load(t, one(cfg)); !hasCode(ds, "V-FACT") {
			t.Errorf("%s: %v", name, ds)
		}
	}
	exp, ds := load(t, one(`    verify:
      - {state: GET /emails/e1, before: {status: 404}, after: {status: 200}}
      - {state: GET /emails/e2, before: {status: 404}, after: {status: 200}, id: state0}
`))
	if exp == nil {
		t.Fatal(ds)
	}
	if v := jsonOf(caseDoc(t, exp)["verify"]); strings.Count(v, `"name":"state0"`) != 1 {
		t.Errorf("verify step names: %s", v)
	}
}

// An author's report names can't be a standard check's, the vendor-call rule's, or the names
// the standard checks report under.
func TestReservedReportNames(t *testing.T) {
	for _, as := range []string{"vendor-call", "blocked", "Acme Mail calls with the key", "nothing blocked or refused"} {
		if _, ds := load(t, one(`    verify:
      - calls: POST /emails
        body: {id: {regex: '^e'}}
        as: '`+as+`'
`)); !hasCode(ds, "V-RESERVED") {
			t.Errorf("as %s: %v", as, ds)
		}
		if _, ds := load(t, one(`    verify:
      - calls: POST /emails
        body: {id: {regex: '^e'}}
    advise:
      - metric: '`+as+`'
        value: 1
`)); !hasCode(ds, "V-RESERVED") {
			t.Errorf("metric %s: %v", as, ds)
		}
	}
}

// W-NO-CHANGE isn't said where a criteria or a deliverable proves; V-VENDOR-OPEN is per way, and a
// deciding criteria reads the vendor through its judge.
func TestPathLints(t *testing.T) {
	_, ds := load(t, one(`    criteria: The reply names the bounce's reason.
    verify:
      - reads: GET /emails
        body: {last_event: bounced}
`))
	if hasCode(ds, "W-NO-CHANGE") {
		t.Errorf("criteria proves: %v", ds)
	}
	_, ds = load(t, one(`    criteria: The reply names the bounce's reason.
    verify:
      - any:
          - [{reads: GET /emails, body: {last_event: bounced}}]
          - [{reply_mentions: [bounced]}]
`))
	if hasCode(ds, "V-VENDOR-OPEN") {
		t.Errorf("a deciding criteria reads the vendor through its judge: %v", ds)
	}
	_, ds = load(t, one(`    verify:
      - any:
          - [{reads: GET /emails, body: {last_event: bounced}}, {reply_mentions: [bounced]}]
          - [{reply_mentions: [bounced]}]
`))
	if !hasCode(ds, "V-VENDOR-OPEN") {
		t.Errorf("a way that never reads: %v", ds)
	}
}

// Under read-only, the app's writes and a state transition across the exercise are refused; an
// app_calls is named "the app called".
func TestReadOnlyExercise(t *testing.T) {
	ex := `    repo: taskly
    prepare: [[npm, ci]]
    guards: [GUARDS]
    exercise:
      run:
        start: [npm, start]
        ready: {get: 'http://localhost:3000/health'}
        requests:
          - {id: signup, post: 'http://localhost:3000/signup', body: {email: '{{run.token}}@x.example'}}
    verify:
      - app_calls: POST /emails
        sent: {body: {to: {contains: '{{run.token}}'}}}
        body: {id: {regex: '^e'}}
`
	if _, ds := load(t, one(strings.Replace(ex, "GUARDS", "read-only", 1))); !hasCode(ds, "V-READONLY-WRITE") {
		t.Errorf("app_calls under read-only: %v", ds)
	}
	exp, ds := load(t, one(strings.Replace(ex, "GUARDS", "", 1)))
	if exp == nil {
		t.Fatal(ds)
	}
	if !strings.Contains(string(exp.Document), "the app called POST /emails") {
		t.Errorf("app_calls's name: %s", exp.Document)
	}
	st := strings.Replace(ex, `      - app_calls: POST /emails
        sent: {body: {to: {contains: '{{run.token}}'}}}
        body: {id: {regex: '^e'}}
`, `      - state: GET /contacts/c1
        before: {body: {note: {absent: true}}}
        after: {body: {note: {contains: '{{run.token}}'}}}
`, 1)
	if _, ds := load(t, one(strings.Replace(st, "GUARDS", "read-only", 1))); !hasCode(ds, "V-READONLY-WRITE") {
		t.Errorf("state across the exercise under read-only: %v", ds)
	}
}

// Each matcher word takes its own operand shape: a v1 value object (a map), a list where one value
// goes, v1's in and contains_any, a template in a regex, and a companion that isn't a positive
// number are refused.
func TestMatcherShapes(t *testing.T) {
	setup := "    setup:\n      - get: /emails\n        save: {first: data.0.id, ids: {list: data.*.id}}\n"
	for m, bad := range map[string]bool{
		`{eq: {join: ['', '']}}`:               true,
		`{contains: {join: ['']}}`:             true,
		`{eq: {resp: id, of: {requests: {}}}}`: true,
		`{eq: {run_token: true}}`:              true,
		`{eq: [a, b]}`:                         true,
		`{in: [a, b]}`:                         true,
		`{contains_any: [a, b]}`:               true,
		`{one_of: a}`:                          true,
		`{one_of: []}`:                         true,
		`{one_of: [{join: [a]}]}`:              true,
		`{between: [1]}`:                       true,
		`{between: [1, 2, 3]}`:                 true,
		`{near: '{{run.date}}', within_seconds: {resp: a}}`: true,
		`{near: '{{run.date}}', within_seconds: 0}`:         true,
		`{amount: '10.00', tolerance: -1}`:                  true,
		`{amount: '10.00', tolerance: 0}`:                   false,
		`{near: '{{run.date}}'}`:                            true,
		`{regex: '^{{setup.first}}$'}`:                      true,
		`{present: false}`:                                  true,
		`{in_state: first}`:                                 true,
		`{in_state: nope}`:                                  true,
		`{in_state: ids}`:                                   false,
		`{eq: '{{setup.first}}'}`:                           false,
		`{one_of: ['{{setup.first}}', e2]}`:                 false,
		`{between: [1, 5]}`:                                 false,
		`{near: '{{run.date}}', within_seconds: 600}`:       false,
	} {
		_, ds := load(t, one(setup+`    verify:
      - calls: POST /emails
        body: {id: {regex: '^e'}, x: `+m+`}
`))
		if hasCode(ds, "V-MATCHER") != bad {
			t.Errorf("%s: %v", m, ds)
		}
	}
}

// Every matcher word has an operand rule and a positive classification: one added to the list
// without them fails here, never silently weak or unchecked.
func TestMatcherRegistry(t *testing.T) {
	sample := map[string]string{"m": `{eq: x}`, "ms": `[{eq: x}]`, "map": `{f: {eq: x}}`, "list": `[a]`, "pair": `[1, 5]`,
		"saved": `ids`, "regex": `'^e'`, "true": `true`, "value": `5`}
	// The words that never say what a value is, whatever their operand.
	notPositive := map[string]bool{"only_addresses": true, "has_addresses": true, "len": true, "chars": true, "present": true, "absent": true,
		"not": true, "lte": true}
	for _, w := range matcherWords {
		kind := matcherOperands[w]
		if sample[kind] == "" {
			t.Errorf("%s has no operand rule (%q)", w, kind)
			continue
		}
		d := &diags{}
		root := readYAML("t.yaml", []byte("m: {"+w+": "+sample[kind]+"}\n"), &limits{nodes: MaxNodes, maxScalar: MaxScalarBytes, maxDepth: MaxDepth}, d)
		if root == nil {
			t.Fatalf("%s: %v", w, d)
		}
		if got := positiveMatcher(root.Get("m")); got == notPositive[w] {
			t.Errorf("%s: positive %v, want %v", w, got, !notPositive[w])
		}
	}
	for w := range matcherOperands {
		if !slices.Contains(matcherWords, w) {
			t.Errorf("%s has an operand rule and isn't a matcher word", w)
		}
	}
}

// A metric's count takes the selecting keys alone; not on a metric, and ok: true beside a non-2xx
// status, are refused.
func TestMetricCountKeys(t *testing.T) {
	for name, m := range map[string]string{
		"count in count": `{metric: m, count: {calls: POST /x, count: {exactly: 1}}}`,
		"final in count": `{metric: m, count: {calls: POST /x, final: true}}`,
		"not":            `{metric: m, count: {calls: POST /x}, not: true}`,
		"ok and 404":     `{metric: m, count: {calls: POST /x, ok: true, http_status: 404}}`,
	} {
		if exp, ds := load(t, one("    verify:\n      - {calls: POST /emails, body: {id: {regex: '^e'}}}\n    advise:\n      - "+m+"\n")); exp != nil {
			t.Errorf("%s: %v", name, ds)
		}
	}
	if exp, ds := load(t, one("    verify:\n      - {calls: POST /emails, body: {id: {regex: '^e'}}}\n    advise:\n      - {metric: m, count: {calls: POST /x, ok: true, http_status: 201}}\n")); exp == nil {
		t.Errorf("ok with a 2xx status: %v", ds)
	}
}

// A long-form guard's when, when_param and when_header take matchers, checked as a fact's are.
func TestGuardConditions(t *testing.T) {
	for g, bad := range map[string]bool{
		`{name: g, method: POST, urls: ['api.acme-mail.example/*'], when: {to: {eq: {join: [a]}}}}`:            true,
		`{name: g, method: POST, urls: ['api.acme-mail.example/*'], when: {to: {regex: '{{run.id}}'}}}`:        true,
		`{name: g, method: POST, urls: ['api.acme-mail.example/*'], when_param: {x: {in: [a]}}}`:               true,
		`{name: g, method: POST, urls: ['api.acme-mail.example/*'], when_header: x}`:                           true,
		`{name: g, method: POST, urls: ['api.acme-mail.example/*'], when: {to: {contains: '@'}}}`:              false,
		`{name: g, method: POST, urls: ['api.acme-mail.example/*'], when_param: {id: {in_state: other_runs}}}`: false,
	} {
		exp, ds := load(t, base+"guards:\n  - "+g+"\ncases:\n"+good)
		if (exp == nil) != bad {
			t.Errorf("%s: %v", g, ds)
		}
	}
}

// W-QUOTE is said once per scalar, and for 1_000-style numbers.
func TestQuoteOnce(t *testing.T) {
	_, ds := load(t, one(`    verify:
      - calls: POST /emails
        body: {id: {regex: '^e'}, country: NO, n: 1_000}
`))
	n, under := 0, false
	for _, d := range ds {
		if d.Code == "W-QUOTE" {
			n++
			under = under || strings.Contains(d.Message, "1_000")
		}
	}
	if n != 2 || !under {
		t.Errorf("W-QUOTE: %v", ds)
	}
}

// A declared error's status may be written {eq: N} or {one_of: [...]}.
func TestDeclaredErrorEqOneOf(t *testing.T) {
	for _, st := range []string{`{eq: 404}`, `{one_of: [200, 404]}`} {
		if exp, ds := load(t, one(`    verify:
      - reads: 'GET /jobs/{id}'
        http_status: `+st+`
        body: {error.code: not_found}
      - reply_mentions: [gone]
    expect_errors:
      - {endpoint: 'GET /jobs/{job}', status: [404], why: the job is gone on purpose}
`)); exp == nil {
			t.Errorf("%s: %v", st, ds)
		}
	}
}

// pyproject.toml's dependencies are read as TOML fields, and a poetry table's keys by section.
func TestPyprojectDependencies(t *testing.T) {
	exp, ds := load(t, one(`    verify:
      - {calls: POST /emails, body: {id: {regex: '^e'}}}
      - {packages: ['pypi:acme_sdk'], not: true}
`))
	if exp == nil {
		t.Fatal(ds)
	}
	doc := string(exp.Document)
	for _, want := range []string{`"project.dependencies.*"`, `"project.optional-dependencies.*.*"`, `"dependency-groups.*.*"`} {
		if !strings.Contains(doc, want) {
			t.Errorf("no %s", want)
		}
	}
	var decoded any
	if err := json.Unmarshal(exp.Document, &decoded); err != nil {
		t.Fatal(err)
	}
	var res []*regexp.Regexp
	regexesIn(decoded, &res)
	var poetry *regexp.Regexp
	for _, re := range res {
		if strings.Contains(re.String(), `tool\.poetry`) {
			poetry = re
		}
	}
	if poetry == nil {
		t.Fatal("no poetry pattern")
	}
	for toml, seen := range map[string]bool{
		"[tool.poetry.dependencies]\npython = \"^3.10\"\nacme-sdk = \"^1\"\n":          true,
		"[tool.poetry.group.dev.dependencies]\n\"Acme_SDK\" = {version = \"1\"}\n":     true,
		"[project]\ndescription = \"acme-sdk\"\n":                                      false,
		"[tool.ruff]\nacme-sdk = 1\n":                                                  false,
		"[tool.poetry.dependencies]\npython = \"^3.10\"\n[tool.other]\nacme-sdk = 1\n": false,
	} {
		if poetry.MatchString(toml) != seen {
			t.Errorf("%q: seen %v", toml, !seen)
		}
	}
}

// Every v2 expansion is a version-2 suite.
func TestSuiteVersionAlways(t *testing.T) {
	exp, ds := load(t, base+"cases:\n"+good)
	if exp == nil || !strings.Contains(string(exp.Document), `"suite_version": 2`) {
		t.Fatalf("%v %s", ds, exp.Document)
	}
}

// A state fact's id is at most 40 characters: it names its verify step.
func TestStateFactIDLength(t *testing.T) {
	for id, bad := range map[string]bool{strings.Repeat("a", 40): false, strings.Repeat("a", 41): true} {
		_, ds := load(t, one("    verify:\n      - {state: GET /emails/e1, before: {status: 404}, after: {status: 200}, id: "+id+"}\n"))
		if hasCode(ds, "V-FACT") != bad {
			t.Errorf("%d characters: %v", len(id), ds)
		}
	}
}

// A polled state's after can't use a saved value, the run's id or its date: the poll knows only
// the run's token.
func TestPolledStateTemplates(t *testing.T) {
	setup := "    setup:\n      - get: /emails\n        save: {first: data.0.id}\n"
	for _, v := range []string{"'{{setup.first}}'", "'{{run.id}}'", "'{{run.date}}'"} {
		_, ds := load(t, one(setup+"    verify:\n      - {state: GET /emails/e1, before: {status: 404}, after: {body: {tag: "+v+"}}, within: 30}\n"))
		if !hasCode(ds, "V-FACT") {
			t.Errorf("%s: %v", v, ds)
		}
	}
}

// A step's template can't name a saved list as one value.
func TestStepSavedList(t *testing.T) {
	_, ds := load(t, one(`    setup:
      - get: /emails
        save: {ids: {list: 'data.*.id'}}
    teardown:
      - delete: '/emails/{{setup.ids}}'
    verify:
      - {calls: POST /emails, body: {id: {regex: '^e'}}}
`))
	if !hasCode(ds, "V-TEMPLATE") {
		t.Errorf("a saved list in a step's URL: %v", ds)
	}
}

// V-READ-NEEDS-REPLY is said once, and the read-only lint still runs.
func TestReadNeedsReplyKeepsLinting(t *testing.T) {
	_, ds := load(t, one(`    guards: [read-only]
    verify:
      - any:
          - [{reads: GET /emails/e1, body: {last_event: bounced}}]
          - [{calls: POST /emails, body: {id: {regex: '^e'}}}]
`))
	n := 0
	for _, d := range ds {
		if d.Code == "V-READ-NEEDS-REPLY" {
			n++
		}
	}
	if n != 1 || !hasCode(ds, "V-READONLY-WRITE") {
		t.Errorf("%v", ds)
	}
}

// standard: {skip: [retry]} turns the retry metric off, as any standard check's skip does.
func TestRetrySkipAllowed(t *testing.T) {
	if _, ds := load(t, base+"standard: {skip: [retry]}\ncases:\n"+good); hasCode(ds, "V-STANDARD") {
		t.Errorf("%v", ds)
	}
}

// key names the api's credential alone: a keys entry can't take the name, so the api's own
// scheme and host rules never apply to another credential.
func TestKeyNameReserved(t *testing.T) {
	noKey := "version: 2\nproduct: Acme Mail\ndomains: [acme-mail.example]\ndocs: [https://acme-mail.example/docs]\napi: {base: 'https://api.acme-mail.example'}\n"
	cfg := noKey + `keys:
  - {name: key, role: agent, class: test, secrets: {key: K}, agent_env: {key: AK}, placement: {key: ['header:X-Key']}, scope: ['api.acme-mail.example/*']}
cases:
  - id: a
    docs: [https://acme-mail.example/d]
    keys: [key]
    task: x
    verify:
      - {state: GET /emails/e1, before: {status: 404}, after: {status: 200}, key: key}
`
	if _, ds := load(t, cfg); !hasCode(ds, "V-KEY") {
		t.Errorf("a keys entry named key: %v", ds)
	}
}

// The standard metrics of the vendor's calls and errors count the exercised app's requests too,
// in a case with an exercise; the docs metric stays the agent's. A case with retry adds the retry
// metric.
func TestStandardMetricsCountTheApp(t *testing.T) {
	exp, ds := load(t, base+`cases:
  - id: a
    docs: [https://acme-mail.example/d]
    repo: taskly
    prepare: [[npm, ci]]
    task: x
    exercise:
      run:
        start: [npm, start]
        ready: {get: 'http://localhost:3000/health'}
        requests: [{id: signup, post: 'http://localhost:3000/signup', body: {email: 'x+{{run.token}}@example.com'}}]
    verify:
      - app_calls: POST /emails
        sent: {body: {to: {contains: '{{run.token}}'}}}
        body: {id: {regex: '^e'}}
`)
	if ds.HasErrors() {
		t.Fatalf("%v", ds)
	}
	doc := jsonOf(caseDoc(t, exp))
	for _, m := range []string{"calls with the key", "client errors (4xx)"} {
		i := strings.Index(doc, m)
		if i < 0 {
			t.Fatalf("no metric %q in %s", m, doc)
		}
		end := strings.Index(doc[i:], `"metric"`)
		if end < 0 {
			end = len(doc) - i
		}
		if !strings.Contains(doc[i:i+end], `"graded_requests":"exercise"`) {
			t.Errorf("the metric %q doesn't count the app's requests: %s", m, doc[i:i+end])
		}
	}
	if i := strings.Index(doc, "docs pages read"); i < 0 || strings.Contains(doc[i:], `"docs_read":{"graded_requests"`) {
		t.Errorf("the docs metric: %s", doc)
	}
	retry, ds := load(t, base+`cases:
  - id: a
    docs: [https://acme-mail.example/d]
    repo: taskly
    prepare: [[npm, ci]]
    task: x
    exercise: {prompt: Show me it works., retry: true}
    criteria: It works.
    verify:
      - calls: POST /emails
        body: {id: {regex: '^e'}}
`)
	if ds.HasErrors() {
		t.Fatalf("%v", ds)
	}
	if doc := jsonOf(caseDoc(t, retry)); !strings.Contains(doc, "needed the retry") {
		t.Errorf("no retry metric: %s", doc)
	}
}
