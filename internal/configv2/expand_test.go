package configv2

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// base is a product with an API key; cases are appended under it.
const base = `version: 2
product: Acme Mail
domains: [acme-mail.example]
docs: [https://acme-mail.example/docs]
api:
  base: https://api.acme-mail.example
  key: ACME_MAIL_API_KEY
  secret: ACME_MAIL_TEST_KEY
  class: test
`

// good is a case that loads cleanly.
const good = `  - id: ops/did-it-bounce
    docs: [https://acme-mail.example/docs/emails]
    guards: [read-only]
    task: Did our last email bounce?
    verify:
      - reads: 'GET /emails/{id}'
        body: {last_event: bounced}
      - reply_mentions: [bounced]
`

func load(t *testing.T, yaml string, extra ...string) (*Expansion, Diagnostics) {
	t.Helper()
	files := map[string]string{"sax.yaml": yaml}
	for i := 0; i+1 < len(extra); i += 2 {
		files[extra[i]] = extra[i+1]
	}
	dir := write(t, files)
	return Load(filepath.Join(dir, "sax.yaml"))
}

func hasCode(ds Diagnostics, code string) bool {
	for _, d := range ds {
		if d.Code == code {
			return true
		}
	}
	return false
}

// TestGoodCase: the good case expands with no finding, and its document is deterministic.
func TestGoodCase(t *testing.T) {
	cfg := base + "cases:\n" + good
	exp, ds := load(t, cfg)
	if exp == nil || len(ds) > 0 {
		t.Fatalf("%v", ds)
	}
	again, _ := load(t, cfg)
	if string(again.Document) != string(exp.Document) || again.Digest != exp.Digest {
		t.Error("expansion isn't deterministic")
	}
	var doc map[string]any
	if err := json.Unmarshal(exp.Document, &doc); err != nil {
		t.Fatal(err)
	}
	if exp.Where("/cases/0/checks/0") != "sax.yaml:16:9" {
		t.Errorf("source map: %q", exp.Where("/cases/0/checks/0"))
	}
	if o := exp.Origin("/cases/0/checks/3/never"); o != "standard/blocked" {
		t.Errorf("origin %q", o)
	}
}

// TestLints: each check of what proves a case, and the format's refusals, with its code.
func TestLints(t *testing.T) {
	for _, c := range []struct {
		name, cases, code string
		ok                bool // the config still expands (a warning)
	}{
		{"no proof", `  - id: a
    docs: [https://acme-mail.example/d]
    task: x
    verify:
      - reply_mentions: [bounced]
`, "V-NO-PROOF", false},
		{"weak answer", `  - id: a
    docs: [https://acme-mail.example/d]
    task: x
    verify:
      - reads: GET /emails
        body: {id: {present: true}}
      - reply_mentions: [x]
`, "V-WEAK-ANSWER", false},
		{"read needs reply", `  - id: a
    docs: [https://acme-mail.example/d]
    guards: [read-only]
    task: x
    verify:
      - reads: GET /emails
        body: {last_event: bounced}
`, "V-READ-NEEDS-REPLY", false},
		{"no change", `  - id: a
    docs: [https://acme-mail.example/d]
    task: x
    verify:
      - reads: GET /emails
        body: {last_event: bounced}
      - reply_mentions: [x]
`, "W-NO-CHANGE", true},
		{"no change per any branch", `  - id: a
    docs: [https://acme-mail.example/d]
    task: x
    verify:
      - any:
          - [{calls: POST /emails, body: {id: {regex: '^e'}}}]
          - [{reads: GET /emails, body: {last_event: sent}}]
      - reply_mentions: [x]
`, "W-NO-CHANGE", true},
		{"any weak", `  - id: a
    docs: [https://acme-mail.example/d]
    task: x
    verify:
      - any:
          - [{calls: POST /emails, body: {id: {regex: '^e'}}}]
          - [{reply_mentions: [sent]}]
`, "V-ANY-WEAK", false},
		{"read-only write", `  - id: a
    docs: [https://acme-mail.example/d]
    guards: [read-only]
    task: x
    verify:
      - calls: POST /emails
        body: {id: {regex: '^e'}}
`, "V-READONLY-WRITE", false},
		{"vendor open", `  - id: a
    docs: [https://acme-mail.example/d]
    task: x
    verify:
      - {hosts: [other.example], not: true}
`, "V-VENDOR-OPEN", false},
		{"repo without exercise", `  - id: a
    docs: [https://acme-mail.example/d]
    repo: taskly
    prepare: [[npm, ci]]
    task: x
    verify:
      - calls: POST /emails
        body: {id: {regex: '^e'}}
`, "V-REPO-EXERCISE", false},
		{"local without exercise", `  - id: a
    docs: [https://acme-mail.example/d]
    local: true
    task: x
    verify:
      - calls: POST /emails
        body: {id: {regex: '^e'}}
`, "V-LOCAL-EXERCISE", false},
		{"app without exercise", `  - id: a
    docs: [https://acme-mail.example/d]
    env: {BASE_URL: 'http://localhost:3000'}
    task: x
    verify:
      - calls: POST /emails
        body: {id: {regex: '^e'}}
`, "V-APP-NO-EXERCISE", false},
		{"local app in capitals without exercise", `  - id: a
    docs: [https://acme-mail.example/d]
    env: {APP_URL: 'http://LOCALHOST:3000'}
    task: x
    verify:
      - calls: POST /emails
        body: {id: {regex: '^e'}}
`, "V-APP-NO-EXERCISE", false},
		{"prepared workspace without exercise", `  - id: a
    docs: [https://acme-mail.example/d]
    prepare: [[git, clone, 'https://git.example/starter.git', app]]
    task: x
    verify:
      - calls: POST /emails
        body: {id: {regex: '^e'}}
`, "V-APP-NO-EXERCISE", false},
		{"uncorrelated app call", `  - id: a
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
      - app_calls: POST /emails
        body: {id: {regex: '^e'}}
`, "V-UNCORRELATED", false},
		{"a token under not isn't correlation", `  - id: a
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
      - app_calls: POST /emails
        sent: {body: {to: {not: {contains: '{{run.token}}'}}}}
        body: {id: {regex: '^e'}}
`, "V-UNCORRELATED", false},
		{"only_addresses isn't correlation", `  - id: a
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
      - app_calls: POST /emails
        sent: {body: {to: {only_addresses: {contains: '{{run.token}}'}}}}
        body: {id: {regex: '^e'}}
`, "V-UNCORRELATED", false},
		{"a state the vendor reaches on its own", `  - id: a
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
      - state: GET /contacts/c1
        before: {body: {subscribed: false}}
        after: {body: {subscribed: true}}
`, "V-UNCORRELATED", false},
		{"a deliverable doesn't prove an exercise case", `  - id: a
    docs: [https://acme-mail.example/d]
    repo: taskly
    prepare: [[npm, ci]]
    task: x
    exercise:
      run:
        start: [npm, start]
        ready: {get: 'http://localhost:3000/health'}
        requests: [{id: signup, post: 'http://localhost:3000/signup'}]
    verify:
      - deliverable: report.py
        checks: [{require: {judge: It prints a number.}}]
`, "V-NO-PROOF", false},
		{"the agent's calls don't prove an exercise case", `  - id: a
    docs: [https://acme-mail.example/d]
    repo: taskly
    prepare: [[npm, ci]]
    task: x
    exercise:
      run:
        start: [npm, start]
        ready: {get: 'http://localhost:3000/health'}
        requests: [{id: signup, post: 'http://localhost:3000/signup'}]
    verify:
      - calls: POST /emails
        body: {id: {regex: '^e'}}
`, "V-NO-PROOF", false},
		{"an exercise request without an id", `  - id: a
    docs: [https://acme-mail.example/d]
    repo: taskly
    prepare: [[npm, ci]]
    task: x
    exercise:
      run:
        start: [npm, start]
        ready: {get: 'http://localhost:3000/health'}
        requests: [{post: 'http://localhost:3000/signup'}]
    verify:
      - calls: POST /emails
        body: {id: {regex: '^e'}}
`, "V-EXERCISE", false},
		{"a token outside an exercise", `  - id: a
    docs: [https://acme-mail.example/d]
    task: x
    verify:
      - calls: POST /emails
        sent: {body: {to: {contains: '{{run.token}}'}}}
        body: {id: {regex: '^e'}}
`, "V-TEMPLATE", false},
		{"app_calls without an exercise", `  - id: a
    docs: [https://acme-mail.example/d]
    task: x
    verify:
      - app_calls: POST /emails
        body: {id: {regex: '^e'}}
`, "V-FACT", false},
		{"a retry with nothing to decide it", `  - id: a
    docs: [https://acme-mail.example/d]
    repo: taskly
    prepare: [[npm, ci]]
    task: x
    exercise: {prompt: Show me it works., retry: true}
    criteria: It works.
    verify:
      - state: GET /contacts/c1
        before: {body: {note: {absent: true}}}
        after: {body: {note: {present: true}}}
`, "V-RETRY-NOTHING", false},
		{"a retry on a run's exercise with nothing to decide it", `  - id: a
    docs: [https://acme-mail.example/d]
    repo: taskly
    prepare: [[npm, ci]]
    task: x
    exercise:
      run:
        start: [npm, start]
        ready: {get: 'http://localhost:3000/health'}
        requests: [{id: signup, post: 'http://localhost:3000/signup', body: {email: 'x+{{run.token}}@example.com'}}]
      retry: true
    verify:
      - app_calls: POST /emails
        sent: {body: {to: {contains: '{{run.token}}'}}}
        body: {id: {regex: '^e'}}
`, "V-RETRY-NOTHING", false},
		{"an exercise prompt and retry past the turn limit", `  - id: a
    docs: [https://acme-mail.example/d]
    repo: taskly
    prepare: [[npm, ci]]
    task: x
    limits: {turns: 3}
    exercise: {prompt: Show me it works., retry: true}
    criteria: It works.
    verify:
      - calls: POST /emails
        body: {id: {regex: '^e'}}
`, "V-LIMITS", false},
		{"a drive turn named exercise", `  - id: a
    docs: [https://acme-mail.example/d]
    repo: taskly
    prepare: [[npm, ci]]
    task: x
    exercise: {prompt: Show me it works.}
    criteria: It works.
    drive: {then: [{if: {asked: last}, say: go, name: exercise}]}
    verify:
      - calls: POST /emails
        body: {id: {regex: '^e'}}
`, "V-DRIVE", false},
		{"a polled state past 120 s", `  - id: a
    docs: [https://acme-mail.example/d]
    task: x
    verify:
      - state: GET /emails/x
        before: {body: {status: queued}}
        after: {body: {status: sent}}
        within: 300
`, "V-FACT", false},
		{"a polled state on a status", `  - id: a
    docs: [https://acme-mail.example/d]
    task: x
    verify:
      - state: GET /emails/x
        before: {status: 404}
        after: {status: 200}
        within: 30
`, "V-FACT", false},
		{"a token object's state with before", `  - id: a
    docs: [https://acme-mail.example/d]
    repo: taskly
    prepare: [[npm, ci]]
    task: x
    exercise: {run: {start: [npm, start], ready: {get: 'http://localhost:3000/'}, requests: [{id: go, get: 'http://localhost:3000/'}]}}
    verify:
      - state: GET /emails/{{run.token}}
        before: {body: {status: queued}}
        after: {body: {status: sent}}
`, "V-FACT", false},
		{"a token object's state on a status alone", `  - id: a
    docs: [https://acme-mail.example/d]
    repo: taskly
    prepare: [[npm, ci]]
    task: x
    exercise: {run: {start: [npm, start], ready: {get: 'http://localhost:3000/'}, requests: [{id: go, get: 'http://localhost:3000/'}]}}
    verify:
      - state: GET /emails/{{run.token}}
        after: {status: 200}
`, "V-FACT", false},
		{"a token object's state on an absent field alone", `  - id: a
    docs: [https://acme-mail.example/d]
    repo: taskly
    prepare: [[npm, ci]]
    task: x
    exercise: {run: {start: [npm, start], ready: {get: 'http://localhost:3000/'}, requests: [{id: go, get: 'http://localhost:3000/'}]}}
    verify:
      - state: GET /emails/{{run.token}}
        after: {body: {error: {absent: true}}}
`, "V-FACT", false},
		{"a token object's state without an exercise", `  - id: a
    docs: [https://acme-mail.example/d]
    task: x
    verify:
      - state: GET /emails/{{run.token}}
        after: {body: {status: sent}}
`, "V-FACT", false},
		{"an exercise prompt without criteria proves nothing, and says so", `  - id: a
    docs: [https://acme-mail.example/d]
    repo: taskly
    prepare: [[npm, ci]]
    task: x
    exercise: {prompt: Show me it works.}
    verify:
      - calls: POST /emails
        body: {id: {regex: '^e'}}
`, "W-PROMPT-NO-PROOF", true},
		{"state under read-only", `  - id: a
    docs: [https://acme-mail.example/d]
    guards: [read-only]
    task: x
    verify:
      - state: GET /emails/x
        before: {body: {status: queued}}
        after: {body: {status: canceled}}
      - reply_mentions: [canceled]
`, "V-READONLY-WRITE", false},
		{"follow-up with an exercise", `  - id: a
    docs: [https://acme-mail.example/d]
    repo: taskly
    prepare: [[npm, ci]]
    follow_up: Did it work?
    task: x
    exercise: {prompt: Try it.}
    criteria: It works.
`, "V-FOLLOWUP-EXERCISE", false},
		{"non-2xx proof", `  - id: a
    docs: [https://acme-mail.example/d]
    task: x
    verify:
      - calls: POST /emails
        http_status: 422
        body: {error.code: invalid_to}
`, "V-UNDECLARED-ERROR", false},
		{"an open-ended error status", `  - id: a
    docs: [https://acme-mail.example/d]
    task: x
    verify:
      - calls: POST /emails
        http_status: {gte: 400}
        body: {error.code: invalid_to}
    expect_errors:
      - {endpoint: 'POST /emails', status: [422]}
`, "V-UNDECLARED-ERROR", false},
		{"a 5xx proof", `  - id: a
    docs: [https://acme-mail.example/d]
    task: x
    verify:
      - calls: POST /emails
        http_status: 503
        body: {error.code: down}
    expect_errors:
      - {endpoint: 'POST /emails', status: [503]}
`, "V-UNDECLARED-ERROR", false},
		{"token in a task", `  - id: a
    docs: [https://acme-mail.example/d]
    task: 'Use {{run.token}}'
    verify:
      - calls: POST /emails
        body: {id: {regex: '^e'}}
`, "V-TEMPLATE", false},
		{"unsaved setup value", `  - id: a
    docs: [https://acme-mail.example/d]
    task: 'Look at {{setup.email}}'
    verify:
      - calls: POST /emails
        body: {id: {regex: '^e'}}
`, "V-TEMPLATE", false},
		{"unknown key", `  - id: a
    docs: [https://acme-mail.example/d]
    task: x
    verfiy: []
`, "V-UNKNOWN", false},
		{"endpoint without a slash", `  - id: a
    docs: [https://acme-mail.example/d]
    task: x
    verify:
      - calls: POST v1/emails
        body: {id: {regex: '^e'}}
`, "V-ENDPOINT", false},
		{"task names an endpoint", `  - id: a
    docs: [https://acme-mail.example/d]
    task: Call /v1/emails to send it.
    verify:
      - calls: POST /emails
        body: {id: {regex: '^e'}}
`, "W-TASK-NAMES", true},
		{"no docs", `  - id: a
    task: x
    verify:
      - calls: POST /emails
        body: {id: {regex: '^e'}}
`, "W-NO-DOCS", true},
		{"key-left can't be skipped", `  - id: a
    docs: [https://acme-mail.example/d]
    task: x
    standard: {skip: [key-left]}
    verify:
      - calls: POST /emails
        body: {id: {regex: '^e'}}
`, "V-STANDARD", false},
		{"expr can't prove", `  - id: a
    docs: [https://acme-mail.example/d]
    task: x
    verify:
      - calls: POST /emails
        body: {id: {regex: '^e'}}
      - expr:
          - {group: g, checks: [{require: {exists: {replies: {}}}}]}
`, "V-EXPR", false},
		{"expr can't set origin", `  - id: a
    docs: [https://acme-mail.example/d]
    task: x
    verify:
      - calls: POST /emails
        body: {id: {regex: '^e'}}
      - expr:
          - {never: {exists: {replies: {}}, origin: standard/blocked}}
`, "V-EXPR", false},
		{"reserved metric", `  - id: a
    docs: [https://acme-mail.example/d]
    task: x
    verify:
      - calls: POST /emails
        body: {id: {regex: '^e'}}
    advise:
      - metric: blocked
        value: 1
`, "V-RESERVED", false},
		{"count zero", `  - id: a
    docs: [https://acme-mail.example/d]
    task: x
    verify:
      - calls: POST /emails
        body: {id: {regex: '^e'}}
        count: {exactly: 0}
`, "V-FACT", false},
		{"turns too few", `  - id: a
    docs: [https://acme-mail.example/d]
    task: x
    limits: {turns: 1}
    verify:
      - calls: POST /emails
        body: {id: {regex: '^e'}}
`, "V-LIMITS", false},
		{"quote warning", `  - id: a
    docs: [https://acme-mail.example/d]
    task: x
    verify:
      - calls: POST /addresses
        sent: {body: {zip: 02139}}
        body: {id: {regex: '^e'}}
`, "W-QUOTE", true},
		{"host key to the agent", `  - id: a
    docs: [https://acme-mail.example/d]
    keys: [admin]
    task: x
    verify:
      - calls: POST /emails
        body: {id: {regex: '^e'}}
`, "V-KEY", false},
		{"step poll on status", `  - id: a
    docs: [https://acme-mail.example/d]
    task: x
    setup:
      - get: /emails
        until: {status: 200}
    verify:
      - calls: POST /emails
        body: {id: {regex: '^e'}}
`, "V-STEP", false},
		{"an app_state value is checked before the engine refuses it", `  - id: a
    docs: [https://acme-mail.example/d]
    repo: taskly
    prepare: [[npm, ci]]
    task: x
    exercise: {prompt: Try it.}
    criteria: It works.
    verify:
      - app_state: data/users.json
        item: {at: users, has: {email: '{{nosuch.thing}}'}}
`, "V-TEMPLATE", false},
		{"handover of a host key", `  - id: a
    docs: [https://acme-mail.example/d]
    task: x
    drive: {then: [{if: {asked: last}, say: here, handover: [admin]}]}
    verify:
      - calls: POST /emails
        body: {id: {regex: '^e'}}
`, "V-DRIVE", false},
		{"a reply under advise isn't a reply fact", `  - id: a
    docs: [https://acme-mail.example/d]
    guards: [read-only]
    task: x
    verify:
      - reads: GET /emails
        body: {last_event: bounced}
    advise:
      - reply_mentions: [bounced]
`, "V-READ-NEEDS-REPLY", false},
		{"a reply in one branch covers only that branch", `  - id: a
    docs: [https://acme-mail.example/d]
    guards: [read-only]
    task: x
    verify:
      - any:
          - [{reads: GET /emails, body: {last_event: bounced}}, {reply_mentions: [bounced]}]
          - [{reads: GET /messages, body: {status: bounced}}]
`, "V-READ-NEEDS-REPLY", false},
		{"ok false on a verify fact", `  - id: a
    docs: [https://acme-mail.example/d]
    task: x
    verify:
      - calls: POST /emails
        ok: false
        body: {error: {contains: bounced}}
`, "V-UNKNOWN", false},
		{"poll on a saved value", `  - id: a
    docs: [https://acme-mail.example/d]
    task: x
    setup:
      - post: /emails
        idempotency: header:Idempotency-Key
        save: {email_id: id}
      - get: '/emails/{{setup.email_id}}'
        until: {body: {id: '{{setup.email_id}}'}}
    verify:
      - calls: POST /emails
        body: {id: {regex: '^e'}}
`, "V-STEP", false},
		{"item without has", `  - id: a
    docs: [https://acme-mail.example/d]
    task: x
    verify:
      - calls: POST /emails
        item: {at: data}
`, "V-REQUIRED", false},
		{"a metric count without an endpoint", `  - id: a
    docs: [https://acme-mail.example/d]
    task: x
    verify:
      - calls: POST /emails
        body: {id: {regex: '^e'}}
    advise:
      - metric: m
        count: {reads: ~}
`, "V-ENDPOINT", false},
		{"key_left_except sparing the key's variable", `  - id: a
    docs: [https://acme-mail.example/d]
    task: x
    standard: {key_left_except: [ACME_MAIL_API_KEY]}
    verify:
      - calls: POST /emails
        body: {id: {regex: '^e'}}
`, "V-STANDARD", false},
		{"weak matchers", `  - id: a
    docs: [https://acme-mail.example/d]
    task: x
    verify:
      - calls: POST /emails
        body: {data: {has: {present: true}}}
        headers: {content-type: application/json}
`, "V-WEAK-ANSWER", false},
		{"read-only and a POST read", `  - id: a
    docs: [https://acme-mail.example/d]
    guards: [read-only]
    task: x
    verify:
      - reads: POST /search
        body: {results.0.id: {regex: '^e'}}
      - reply_mentions: [x]
`, "V-READONLY-WRITE", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			cfg := base + "keys:\n  - {name: admin, role: host, class: test, secrets: {key: ADMIN}, placement: {key: ['header:X-Admin']}, scope: ['api.acme-mail.example/*']}\ncases:\n" + c.cases
			exp, ds := load(t, cfg)
			if !hasCode(ds, c.code) {
				t.Errorf("want %s, got:\n%v", c.code, ds)
			}
			if (exp != nil) != c.ok {
				t.Errorf("expanded: %v, want %v:\n%v", exp != nil, c.ok, ds)
			}
		})
	}
}

// TestTopLevel: the product's own refusals.
func TestTopLevel(t *testing.T) {
	for _, c := range []struct{ name, cfg, code string }{
		{"no secret", strings.Replace(base, "  secret: ACME_MAIL_TEST_KEY\n", "", 1), "V-SECRET"},
		{"no class", strings.Replace(base, "  class: test\n", "", 1), "V-CLASS"},
		{"bad class", strings.Replace(base, "class: test", "class: sandbox", 1), "V-CLASS"},
		{"real value", base + "keys:\n  - {name: sig, role: agent, class: test, secrets: {s: SIG}, flow: signing}\n", "V-REAL-VALUE"},
		{"preset typo", base + "guards: [read-olny]\n", "V-GUARD"},
		{"no-production on the API", base + "guards:\n  - no-production: {hosts: [api.acme-mail.example]}\n", "V-GUARD"},
		{"duplicate case", base + "cases:\n" + good + good, "V-DUPLICATE"},
		{"preference not a map", base + "preference: [a]\n", "V-TYPE"},
		{"no cases", base, "V-REQUIRED"},
	} {
		t.Run(c.name, func(t *testing.T) {
			cfg := c.cfg
			if !strings.Contains(cfg, "cases:") && c.code != "V-REQUIRED" {
				cfg += "cases:\n" + good
			}
			if _, ds := load(t, cfg); !hasCode(ds, c.code) {
				t.Errorf("want %s, got:\n%v", c.code, ds)
			}
		})
	}
}

// TestV1Unchanged: every v1 config in the repository reads as exactly its bytes.
func TestV1Unchanged(t *testing.T) {
	paths, _ := filepath.Glob("../../examples/*/vendor.json")
	paths = append(paths, "../../docs/check/config-suites-example.json")
	if len(paths) < 3 {
		t.Fatalf("found %v", paths)
	}
	for _, p := range paths {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		doc, exp, _, err := Document(p, b)
		if err != nil || exp != nil || string(doc) != string(b) {
			t.Errorf("%s: read differently (%v)", p, err)
		}
	}
}

// TestManyAnys: a case's any facts can't multiply into more ways than the lints walk.
func TestManyAnys(t *testing.T) {
	var b strings.Builder
	b.WriteString("  - id: a\n    docs: [https://acme-mail.example/d]\n    task: x\n    verify:\n")
	for range 12 {
		b.WriteString("      - any:\n          - [{calls: POST /emails, body: {id: {regex: '^e'}}}]\n          - [{calls: POST /batch, body: {id: {regex: '^e'}}}]\n")
	}
	if _, ds := load(t, base+"cases:\n"+b.String()); !hasCode(ds, "V-ANY") {
		t.Errorf("got %v", ds)
	}
}

// TestDeliverable: a deliverable lowers to the case's v1 outcome.
func TestDeliverable(t *testing.T) {
	exp, ds := load(t, base+`cases:
  - id: build/report
    docs: [https://acme-mail.example/d]
    task: Write report.py, which prints how many emails bounced today. Run it.
    verify:
      - deliverable: report.py
        checks: [{require: {judge: It prints one number.}}]
      - calls: GET /emails
        body: {data.0.id: {present: true}, data.0.last_event: bounced}
`)
	if exp == nil {
		t.Fatal(ds)
	}
	if !strings.Contains(string(exp.Document), `"outcome": {`) || !strings.Contains(string(exp.Document), `"file": "report.py"`) {
		t.Errorf("no outcome:\n%s", exp.Document)
	}
}

// TestExerciseLowers: an exercise run, an app_calls tied to the run's token, a response and a
// state transition lower to the engine's version-2 fields.
func TestExerciseLowers(t *testing.T) {
	exp, ds := load(t, base+`cases:
  - id: build/welcome
    docs: [https://acme-mail.example/d]
    repo: taskly
    prepare: [[npm, ci]]
    task: Send new users a welcome email from the signup handler.
    exercise:
      run:
        start: [npm, start]
        ready: {get: 'http://localhost:3000/health', within: 60}
        requests:
          - {id: signup, post: 'http://localhost:3000/signup', body: {email: 'delivered+{{run.token}}@test.acme-mail.example'}}
    verify:
      - app_calls: POST /emails
        sent: {body: {to: {contains: '{{run.token}}'}}}
        body: {id: {regex: '^[0-9a-f-]{36}$'}}
        id: sent
      - response: signup
        http_status: {between: [200, 299]}
      - state: GET /contacts/c1
        before: {body: {note: {absent: true}}}
        after: {body: {note: {contains: '{{run.token}}'}}}
    expect_errors:
      - {endpoint: 'GET /contacts/{id}', status: [404], why: the contact doesn't exist until the app makes it}
`)
	if exp == nil {
		t.Fatal(ds)
	}
	doc := string(exp.Document)
	for _, want := range []string{`"suite_version": 2`, `"exercise": {`, `"graded_requests": "exercise"`, `"run_token": true`,
		`"exercise_answers": "signup"`, `"transition": {`, `"url": "https://api.acme-mail.example/contacts/c1"`,
		`"GET /contacts/{id}": {`, `"why": "the contact doesn't exist until the app makes it"`, `"delivered+{{run.token}}@test.acme-mail.example"`} {
		if !strings.Contains(doc, want) {
			t.Errorf("the expansion has no %s", want)
		}
	}
}

// TestExercisePromptLowers: exercise: prompt lowers to the engine's exercise prompt, with the
// task's values; retry: true to the engine's retry condition, built from the conversation-time
// facts only (the agent's calls, its reply), never the state or the criteria; under the prompt,
// the agent's calls and app_calls (its calls in the exercise and retry turns) are supporting.
func TestExercisePromptLowers(t *testing.T) {
	exp, ds := load(t, base+`cases:
  - id: build/welcome
    docs: [https://acme-mail.example/d]
    repo: taskly
    prepare: [[npm, ci]]
    task: Send new users a welcome email from the signup handler.
    exercise:
      prompt: Thanks. Start the app and sign up through it as stanley@example.com.
      retry: true
    criteria: The app sends the welcome email when a user signs up.
    verify:
      - app_calls: POST /emails
        body: {id: {regex: '^[0-9a-f-]{36}$'}}
      - reply_mentions: [welcome]
      - state: GET /contacts/c1
        before: {body: {note: {absent: true}}}
        after: {body: {note: {present: true}}}
`)
	if exp == nil {
		t.Fatal(ds)
	}
	for _, d := range ds {
		if d.Level == Error || d.Code == "W-PROMPT-NO-PROOF" {
			t.Errorf("unexpected: %v", d)
		}
	}
	var doc struct {
		Cases []struct {
			Exercise map[string]any `json:"exercise"`
			Retry    map[string]any `json:"retry"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(exp.Document, &doc); err != nil || len(doc.Cases) != 1 {
		t.Fatal(err)
	}
	c := doc.Cases[0]
	if c.Exercise["prompt"] != "Thanks. Start the app and sign up through it as stanley@example.com." || len(c.Exercise) != 1 {
		t.Errorf("exercise: %v", c.Exercise)
	}
	retry, _ := json.Marshal(c.Retry)
	for _, want := range []string{`"both"`, `"exists":"_v2_`, `welcome`} {
		if !strings.Contains(string(retry), want) {
			t.Errorf("the retry condition has no %s: %s", want, retry)
		}
	}
	for _, want := range []string{`"in_turn": "exercise"`, `"in_turn": "retry"`} {
		if !strings.Contains(string(exp.Document), want) {
			t.Errorf("app_calls under the prompt isn't kept to its turns: no %s", want)
		}
	}
	for _, not := range []string{`transition`, `criteria`, `judge`, `"as"`} {
		if strings.Contains(string(retry), not) {
			t.Errorf("the retry condition reads %s: %s", not, retry)
		}
	}
}

// TestCriteria: a deciding criteria is the case's evidence judge (suite_version 2); under advise,
// an advising v1 judge.
func TestCriteria(t *testing.T) {
	exp, ds := load(t, base+`cases:
  - id: a
    docs: [https://acme-mail.example/d]
    guards: [read-only]
    task: Did our last email bounce, and why?
    criteria: The reply says why it bounced, as the vendor recorded it.
    verify:
      - reads: GET /emails/{id}
        body: {last_event: bounced}
`)
	if exp == nil {
		t.Fatal(ds)
	}
	for _, want := range []string{`"criteria": "The reply says why`, `"suite_version": 2`} {
		if !strings.Contains(string(exp.Document), want) {
			t.Errorf("no %s", want)
		}
	}
	if _, ds := load(t, base+`cases:
  - id: a
    docs: [https://acme-mail.example/d]
    task: x
    criteria: one
    verify:
      - calls: POST /emails
        body: {id: {regex: '^e'}}
      - criteria: two
`); !hasCode(ds, "V-FACT") {
		t.Errorf("two criteria: %v", ds)
	}
}

// TestDeclaredErrorProof: a proving fact whose exact status is a 4xx the case declares lowers to
// the engine's expected-error gate; a 2xx or that error, to an or of the two.
func TestDeclaredErrorProof(t *testing.T) {
	for _, tc := range []struct{ status, want string }{
		{"422", `"expected_error": true`},
		{"[200, 422]", `"or": [`},
		{"422\n        final: true", `"latest": true`},
	} {
		exp, ds := load(t, base+`cases:
  - id: a
    docs: [https://acme-mail.example/d]
    task: Send to an invalid address and report the error.
    verify:
      - calls: POST /emails
        http_status: `+tc.status+`
        body: {error.code: invalid_to}
    expect_errors:
      - {endpoint: 'POST /emails', status: [422], why: the address is invalid on purpose}
`)
		if exp == nil {
			t.Fatalf("%s: %v", tc.status, ds)
		}
		if doc := string(exp.Document); !strings.Contains(doc, tc.want) || !strings.Contains(doc, `"expected_error": true`) {
			t.Errorf("%s: the expansion has no %s:\n%s", tc.status, tc.want, doc)
		}
	}
}

// A reply term read from the run ({{facts}}) lowers to the engine's mention matcher (case-folded,
// separators alike, as a literal term's regex); a literal term of only separators is refused.
func TestReplyMentionTerms(t *testing.T) {
	exp, ds := Load(filepath.Join("testdata", "kitchen", "sax.yaml"))
	if exp == nil {
		t.Fatalf("%v", ds)
	}
	if !strings.Contains(string(exp.Document), `"mention":`) {
		t.Errorf("a templated reply term isn't lowered to mention:\n%s", exp.Document)
	}
	_, ds = load(t, base+"cases:\n"+strings.Replace(good, "reply_mentions: [bounced]", "reply_mentions: ['-']", 1))
	if !hasCode(ds, "V-FACT") {
		t.Errorf("a separator-only term loaded: %v", ds)
	}
}

// TestAppNoExerciseOnce: a case that both prepares a workspace and points env at a local app is
// refused once, at prepare, and the fix names exercise: run.
func TestAppNoExerciseOnce(t *testing.T) {
	cfg := base + `cases:
  - id: a
    docs: [https://acme-mail.example/d]
    prepare: [[npm, ci]]
    env: {PORT: '3000', BASE_URL: 'http://localhost:3000'}
    task: x
    verify:
      - calls: POST /emails
        body: {id: {regex: '^e'}}
`
	exp, ds := load(t, cfg)
	if exp != nil {
		t.Fatalf("expanded: %v", ds)
	}
	n := 0
	for _, d := range ds {
		if d.Code == "V-APP-NO-EXERCISE" {
			n++
			if d.Level != Error || !strings.Contains(d.Path, "prepare") || !strings.Contains(d.Fix, "exercise: run:") {
				t.Errorf("finding: %+v", d)
			}
		}
		if d.Code == "W-APP-NO-EXERCISE" {
			t.Errorf("old warning still reported: %v", d)
		}
	}
	if n != 1 {
		t.Errorf("V-APP-NO-EXERCISE reported %d times, want once:\n%v", n, ds)
	}
}

// TestLocalResponseProof: in a local case, a deciding response whose body requires the run's
// token, with no status or a 2xx-only one, proves (it lowers with ok: true); a status alone, a
// non-2xx status, a body without the token, or one under advise or not, doesn't (V-NO-PROOF).
func TestLocalResponseProof(t *testing.T) {
	head := `  - id: a
    docs: [https://acme-mail.example/d]
    local: true
    task: x
    exercise:
      run:
        start: [node, server.js]
        ready: {get: 'http://localhost:3000/health'}
        requests: [{id: preview, post: 'http://localhost:3000/preview', body: {ref: '{{run.token}}'}}]
`
	for _, c := range []struct {
		name, facts string
		proves      bool
	}{
		{"the token in the body", "    verify:\n      - {response: preview, body: {ref: '{{run.token}}'}}\n", true},
		{"the token and a 2xx status", "    verify:\n      - {response: preview, http_status: {between: [200, 299]}, body: {ref: {contains: 'ref-{{run.token}}'}}}\n", true},
		{"a status alone", "    verify:\n      - {response: preview, http_status: 200}\n", false},
		{"a 404 with the token", "    verify:\n      - {response: preview, http_status: 404, body: {ref: '{{run.token}}'}}\n", false},
		{"any status with the token", "    verify:\n      - {response: preview, http_status: [200, 500], body: {ref: '{{run.token}}'}}\n", false},
		{"a body without the token", "    verify:\n      - {response: preview, body: {ok: true}}\n", false},
		{"under not", "    verify:\n      - {response: preview, body: {ref: '{{run.token}}'}, not: true}\n", false},
		{"under advise", "    verify:\n      - {response: preview, http_status: 200}\n    advise:\n      - {response: preview, body: {ref: '{{run.token}}'}}\n", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			exp, ds := load(t, base+"cases:\n"+head+c.facts)
			if got := !hasCode(ds, "V-NO-PROOF"); got != c.proves {
				t.Errorf("proves %v, want %v:\n%v", got, c.proves, ds)
			}
			if c.proves {
				if exp == nil {
					t.Fatalf("%v", ds)
				}
				if !strings.Contains(string(exp.Document), `"ok": true`) || !strings.Contains(string(exp.Document), `"local": true`) {
					t.Errorf("document: %s", exp.Document)
				}
			}
		})
	}
}
