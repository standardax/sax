package configv2

import (
	"strings"
	"testing"
)

// exerciseCase is a build case whose app sends an email the exercise's request names; verify is appended.
const exerciseCase = `  - id: a
    docs: [https://acme-mail.example/d]
    repo: taskly
    prepare: [[npm, ci]]
    task: x
    exercise:
      run:
        start: [npm, start]
        ready: {get: 'http://localhost:3000/health'}
        requests: [{id: signup, post: 'http://localhost:3000/signup', body: {email: 'a+{{run.token}}@example.com'}}]
    verify:
`

// diag is the first diagnostic with code, or a zero one.
func diag(ds Diagnostics, code string) Diagnostic {
	for _, d := range ds {
		if d.Code == code {
			return d
		}
	}
	return Diagnostic{}
}

// An address that may carry a name, matched by address: inside includes:, ties an app call to the exercise as the
// bare value does; its correlation hint names no field the request may not have.
func TestAddressCarriesTheToken(t *testing.T) {
	for _, sent := range []string{
		`{body: {to: {includes: {address: {contains: '{{run.token}}'}}}}}`,
		`{body: {to: {has: {address: {fold: 'a+{{run.token}}@example.com'}}}}}`,
		`{body: {to: {address: {contains: '{{run.token}}'}}}}`,
	} {
		_, ds := load(t, base+"cases:\n"+exerciseCase+"      - app_calls: POST /emails\n        sent: "+sent+"\n        body: {id: {regex: '^e'}}\n")
		if hasCode(ds, "V-UNCORRELATED") || hasCode(ds, "V-NO-PROOF") {
			t.Errorf("%s: %v", sent, ds)
		}
	}
	// An address matcher without the token ties nothing.
	_, ds := load(t, base+"cases:\n"+exerciseCase+"      - app_calls: POST /emails\n        sent: {body: {to: {includes: {address: {contains: '@example.com'}}}}}\n        body: {id: {regex: '^e'}}\n")
	if !hasCode(ds, "V-UNCORRELATED") {
		t.Errorf("an address without the token: %v", ds)
	}
	_, ds = load(t, base+"cases:\n"+exerciseCase+"      - app_calls: POST /emails\n        body: {id: {regex: '^e'}}\n")
	d := diag(ds, "V-UNCORRELATED")
	if d.Code == "" || strings.Contains(d.Fix, "email:") || !strings.Contains(d.Fix, "<field>") || !strings.Contains(d.Fix, "address:") {
		t.Errorf("the hint: %+v", d)
	}
}

// A map of fields where a matcher goes says to wrap them in fields:, and what follows from the dropped fact doesn't
// mislead: a template naming its id says the fact has an error, and no V-NO-PROOF or V-WEAK-ANSWER is added.
func TestFieldsHintAndNoFollowOns(t *testing.T) {
	cfg := base + `cases:
  - id: a
    docs: [https://acme-mail.example/d]
    task: Make a contact for Ana.
    verify:
      - calls: POST /contacts
        id: created
        body: {data: {has: {name: Ana, email: a@x.example}}}
      - reply_mentions: ['{{facts.created.id}}']
`
	_, ds := load(t, cfg)
	m := diag(ds, "V-MATCHER")
	if !strings.Contains(m.Fix, "{fields: {name: …, email: …}}") {
		t.Errorf("V-MATCHER's fix: %+v", m)
	}
	if tm := diag(ds, "V-TEMPLATE"); !strings.Contains(tm.Message, "has an error above") || strings.Contains(tm.Message, "names no fact") {
		t.Errorf("V-TEMPLATE: %+v", tm)
	}
	for _, code := range []string{"V-NO-PROOF", "V-WEAK-ANSWER", "V-VENDOR-OPEN", "V-READ-NEEDS-REPLY"} {
		if hasCode(ds, code) {
			t.Errorf("a follow-on %s:\n%v", code, ds)
		}
	}
	// Fixed with fields:, it's clean.
	_, ds = load(t, strings.Replace(cfg, "{has: {name: Ana, email: a@x.example}}", "{has: {fields: {name: Ana, email: a@x.example}}}", 1))
	if ds.HasErrors() {
		t.Errorf("with fields: %v", ds)
	}
	// A template naming an id no fact has still says so.
	_, ds = load(t, strings.Replace(cfg, "{{facts.created.id}}", "{{facts.other.id}}", 1))
	if tm := diag(ds, "V-TEMPLATE"); !strings.Contains(tm.Message, "names no fact") {
		t.Errorf("an unknown id: %+v", tm)
	}
}

// V-WEAK-ANSWER's fix names the fact's own endpoint, never another product's field.
func TestWeakAnswerFixIsTheFacts(t *testing.T) {
	_, ds := load(t, base+`cases:
  - id: a
    docs: [https://acme-mail.example/d]
    task: Order a print job.
    verify:
      - calls: POST /print-jobs
`)
	d := diag(ds, "V-WEAK-ANSWER")
	if !strings.Contains(d.Fix, "POST /print-jobs's answer") || strings.Contains(d.Fix, "bounced") {
		t.Errorf("%+v", d)
	}
}

// W-TASK-NAMES quotes the URL the task names without the sentence's punctuation after it.
func TestTaskNamesTrimsPunctuation(t *testing.T) {
	for task, want := range map[string]string{
		"Read the guide (https://docs.acme-mail.example/guide).":      "https://docs.acme-mail.example/guide:",
		"See https://acme-mail.example/a_(b) for it.":                 "https://acme-mail.example/a_(b):",
		"Call `/v1/orders/list` to see them.":                         "/v1/orders/list:",
		"The site is https://acme-mail.example/start, so look there.": "https://acme-mail.example/start:",
	} {
		_, ds := load(t, base+"cases:\n  - id: a\n    docs: [https://acme-mail.example/d]\n    task: '"+strings.ReplaceAll(task, "'", "''")+"'\n    verify:\n      - reads: 'GET /emails/{id}'\n        body: {last_event: bounced}\n      - reply_mentions: [bounced]\n")
		if d := diag(ds, "W-TASK-NAMES"); !strings.Contains(d.Message, "names "+want) {
			t.Errorf("%q: %+v", task, d)
		}
	}
}

// trimURLEnd keeps a URL's own closing bracket and drops the sentence's.
func TestTrimURLEnd(t *testing.T) {
	for in, want := range map[string]string{
		"https://x.example/a).": "https://x.example/a", "https://x.example/a_(b)": "https://x.example/a_(b)",
		"https://x.example/a,": "https://x.example/a", "https://x.example/a]": "https://x.example/a", "": "",
	} {
		if got := trimURLEnd(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}
