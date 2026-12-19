package configv2

import (
	"fmt"
	"strings"
	"testing"
)

// A literal segment is unescaped once, and must still be one plain segment.
func TestEndpointEscapes(t *testing.T) {
	for p, bad := range map[string]bool{
		"/emails/%2A":      true,
		"/emails/%2F":      true,
		"/emails/%7Bid%7D": true,
		"/emails/%2e%2e":   true,
		"/emails/..":       true,
		"/emails/%zz":      true,
		"/emails/a%20b":    false,
		"/emails/e1":       false,
	} {
		_, ds := load(t, one(`    verify:
      - calls: 'POST `+p+`'
        body: {id: {regex: '^e'}}
`))
		if hasCode(ds, "V-ENDPOINT") != bad {
			t.Errorf("%s: %v", p, ds)
		}
	}
}

// A path joins api.base's host alone; another API host is written host/path.
func TestPathJoinsBaseHost(t *testing.T) {
	cfg := strings.Replace(base, "  key: ACME_MAIL_API_KEY", "  hosts: [api.acme-mail.example, uploads.acme-mail.example]\n  key: ACME_MAIL_API_KEY", 1) + `cases:
  - id: a
    docs: [https://acme-mail.example/d]
    task: x
    verify:
      - calls: POST /emails
        body: {id: {regex: '^e'}}
`
	exp, ds := load(t, cfg)
	if exp == nil {
		t.Fatal(ds)
	}
	def := jsonOf(caseDoc(t, exp)["define"])
	if !strings.Contains(def, `"api.acme-mail.example/emails"`) || strings.Contains(def, "uploads.acme-mail.example/emails") {
		t.Errorf("a path's hosts: %s", def)
	}
}

// Key scopes are kept as written: read-only guards *.h, an allow entry on a host under it keeps
// its exception, a host key's scope must be within the API's hosts, and a named pattern is refused.
func TestWildcardScopes(t *testing.T) {
	cfg := base + `keys:
  - {name: hooks, role: agent, class: test, secrets: {key: HOOKS}, agent_env: {key: HOOKS_KEY}, placement: {key: ['header:X-Hook-Key']}, scope: [SCOPE]}
guards: [read-only]
allow:
  - {method: POST, endpoint: hooks.acme-mail.example/search}
cases:
  - id: a
    docs: [https://acme-mail.example/d]
    keys: [hooks, key]
    task: x
    verify:
      - calls: POST hooks.acme-mail.example/search
        body: {hits: {gte: 1}}
      - reply_mentions: [x]
`
	exp, ds := load(t, strings.Replace(base, "domains: [acme-mail.example]", "domains: [acme-mail.example]", 1)+strings.TrimPrefix(strings.Replace(cfg, "SCOPE", "'*.acme-mail.example/*'", 1), base))
	if exp == nil {
		t.Fatal(ds)
	}
	doc := string(exp.Document)
	for _, want := range []string{`"url": "*.acme-mail.example/*"`, `"hooks.acme-mail.example/search"`} {
		if !strings.Contains(doc, want) {
			t.Errorf("no %s in the guards", want)
		}
	}
	if hasCode(ds, "V-READONLY-WRITE") {
		t.Errorf("the allowed write: %v", ds)
	}
	if _, ds := load(t, strings.Replace(cfg, "SCOPE", "api", 1)); !hasCode(ds, "V-KEY") {
		t.Errorf("a named pattern as scope: %v", ds)
	}
	host := base + `keys:
  - {name: admin, role: host, class: test, secrets: {key: ADMIN}, placement: {key: ['header:X-Admin-Key']}, scope: [SCOPE]}
cases:
` + strings.TrimPrefix(one(`    verify:
      - calls: POST /emails
        body: {id: {regex: '^e'}}
`), base+"cases:\n")
	if _, ds := load(t, strings.Replace(host, "SCOPE", "'*.acme-mail.example/*'", 1)); !hasCode(ds, "V-KEY") {
		t.Errorf("a host key's wildcard scope over a literal API host: %v", ds)
	}
	if exp, ds := load(t, strings.Replace(host, "SCOPE", "'api.acme-mail.example/*'", 1)); exp == nil {
		t.Errorf("a host key on the API's host: %v", ds)
	}
}

// allow_real_value is true or left out; api.graphql is one literal https URL on an API host.
func TestKeyAndAPIValues(t *testing.T) {
	if _, ds := load(t, base+`keys:
  - {name: s, role: agent, class: test, secrets: {key: S}, flow: signing, allow_real_value: false, scope: ['api.acme-mail.example/*']}
cases:
`+strings.TrimPrefix(one("    verify:\n      - {calls: POST /emails, body: {id: {regex: '^e'}}}\n"), base+"cases:\n")); !hasCode(ds, "V-REAL-VALUE") {
		t.Errorf("allow_real_value: false: %v", ds)
	}
	for g, bad := range map[string]bool{
		"https://api.acme-mail.example/graphql":        false,
		"https://api.acme-mail.example/*":              true,
		"https://api.acme-mail.example/graphql?x=1":    true,
		"https://api.acme-mail.example:8443/graphql":   true,
		"https://docs.acme-mail.example/graphql":       true,
		"http://api.acme-mail.example/graphql":         true,
		"https://api.acme-mail.example/{name}/graphql": true,
	} {
		cfg := strings.Replace(base, "  class: test\n", "  class: test\n  graphql: '"+g+"'\n", 1) + "cases:\n" + good
		if _, ds := load(t, cfg); hasCode(ds, "V-API") != bad {
			t.Errorf("%s: %v", g, ds)
		}
	}
}

// v2 guards are HTTP guards: tool and mcp_methods are refused.
func TestNoToolGuards(t *testing.T) {
	for _, g := range []string{`{name: t, tool: {server: x}}`, `{name: t, mcp_methods: [tools/call]}`} {
		if _, ds := load(t, base+"guards:\n  - "+g+"\ncases:\n"+good); !hasCode(ds, "V-GUARD") {
			t.Errorf("%s: %v", g, ds)
		}
	}
}

// no-production entries merge into one guard; a host that covers a key's host is refused.
func TestNoProduction(t *testing.T) {
	exp, ds := load(t, base+`guards:
  - no-production: {hosts: [live.acme-mail.example]}
  - no-production: {hosts: [prod.acme-mail.example]}
cases:
`+good)
	if exp == nil {
		t.Fatal(ds)
	}
	doc := string(exp.Document)
	if strings.Count(doc, `"production hosts"`) != 1 || !strings.Contains(doc, "prod.acme-mail.example/*") {
		t.Errorf("one guard: %s", doc)
	}
	for _, h := range []string{"acme-mail.example", "api.acme-mail.example"} {
		if _, ds := load(t, base+"guards:\n  - no-production: {hosts: ["+h+"]}\ncases:\n"+good); !hasCode(ds, "V-GUARD") {
			t.Errorf("%s: %v", h, ds)
		}
	}
	// A key scoped to a wildcard goes to every host under it.
	wild := base + "keys:\n  - {name: hooks, role: agent, class: test, secrets: {key: H}, agent_env: {key: HK}, placement: {key: ['header:X-Hook-Key']}, scope: ['*.acme-mail.example/*']}\n"
	if _, ds := load(t, wild+"guards:\n  - no-production: {hosts: [prod.acme-mail.example]}\ncases:\n"+good); !hasCode(ds, "V-GUARD") {
		t.Errorf("under a wildcard scope: %v", ds)
	}
}

// A state read names one object and uses the api's key or a host key.
func TestStateReadTarget(t *testing.T) {
	if _, ds := load(t, one(`    verify:
      - {state: 'GET /*', before: {status: 404}, after: {status: 200}}
`)); !hasCode(ds, "V-FACT") {
		t.Errorf("state on /*: %v", ds)
	}
	if _, ds := load(t, base+`keys:
  - {name: hooks, role: agent, class: test, secrets: {key: HOOKS}, agent_env: {key: HOOKS_KEY}, placement: {key: ['header:Authorization']}, scope: ['api.acme-mail.example/*']}
cases:
`+strings.TrimPrefix(one(`    verify:
      - {state: GET /emails/e1, before: {status: 404}, after: {status: 200}, key: hooks}
`), base+"cases:\n")); !hasCode(ds, "V-FACT") {
		t.Errorf("state with the agent's key: %v", ds)
	}
}

// api may name no key when keys lists the credentials; a key, secret and class come together.
func TestAPIWithoutKey(t *testing.T) {
	noKey := "version: 2\nproduct: Acme Mail\ndomains: [acme-mail.example]\ndocs: [https://acme-mail.example/docs]\napi: {base: 'https://api.acme-mail.example'}\n"
	keys := `keys:
  - {name: pair, role: agent, class: test, secrets: {user: U, password: P}, agent_env: {user: AU, password: AP}, placement: {user: ['basic:user'], password: ['basic:password']}, scope: ['api.acme-mail.example/*']}
`
	cs := "cases:\n  - id: a\n    docs: [https://acme-mail.example/d]\n    keys: [pair]\n    task: x\n    verify:\n      - {calls: POST /emails, body: {id: {regex: '^e'}}}\n"
	if exp, ds := load(t, noKey+keys+cs); exp == nil {
		t.Errorf("api without a key, keys with one: %v", ds)
	}
	if _, ds := load(t, noKey+strings.Replace(cs, "    keys: [pair]\n", "", 1)); !hasCode(ds, "V-REQUIRED") {
		t.Errorf("no key anywhere: %v", ds)
	}
	if _, ds := load(t, strings.Replace(base, "  class: test\n", "", 1)+"cases:\n"+good); !hasCode(ds, "V-CLASS") {
		t.Errorf("key and secret without class: %v", ds)
	}
}

// key_left_except is compared with the key's text case-folded, and never echoes it.
func TestKeyLeftExceptFolded(t *testing.T) {
	_, ds := load(t, base+"cases:\n"+good+"    standard: {key_left_except: ['acme_mail_test_key-x']}\n")
	if !hasCode(ds, "V-STANDARD") {
		t.Errorf("a case-folded key reference: %v", ds)
	}
}

// A case whose agent holds no key writes its credentials as [], never null.
func TestEmptyCredentials(t *testing.T) {
	exp, ds := load(t, one(`    keys: []
    local: true
    exercise:
      run:
        start: [npm, start]
        ready: {get: 'http://localhost:3000/health'}
        requests:
          - {id: signup, post: 'http://localhost:3000/signup', body: {email: '{{run.token}}@x.example'}}
    criteria: The app signs the user up.
    verify:
      - response: signup
        http_status: 200
`))
	if exp == nil {
		t.Fatal(ds)
	}
	if !strings.Contains(string(exp.Document), `"credentials": []`) {
		t.Errorf("credentials: %s", exp.Document)
	}
}

// An app manifest anywhere in the setup files makes the case a build; a tree too big to look
// through is refused, as is one with a manifest the list names by suffix.
func TestSetupFilesWalk(t *testing.T) {
	_, ds := load(t, setupCase("seed"), "seed/data/app/web/package.json", "{}", "seed/notes.txt", "x")
	if !hasCode(ds, "V-REPO-EXERCISE") {
		t.Errorf("a nested manifest: %v", ds)
	}
	files := []string{"seed/a.txt", "x"}
	deep := "seed"
	for i := 0; i < 9; i++ {
		deep += "/d"
	}
	files = append(files, deep+"/f.txt", "x")
	if _, ds := load(t, setupCase("seed"), files...); !hasCode(ds, "V-SETUP-FILES") || hasCode(ds, "V-REPO-EXERCISE") {
		t.Errorf("a deep tree: %v", ds)
	}
	for _, m := range []string{"Cargo.toml", "pom.xml", "Pipfile", "api/Acme.Api.csproj"} {
		if _, ds := load(t, setupCase("seed"), "seed/x/"+m, "x"); !hasCode(ds, "V-REPO-EXERCISE") {
			t.Errorf("%s: %v", m, ds)
		}
	}
}

// A state read's path holds only segments sax's own reads send as written.
func TestStateReadPlainSegments(t *testing.T) {
	if _, ds := load(t, one(`    verify:
      - {state: GET /emails/a%20b, before: {status: 404}, after: {status: 200}}
`)); !hasCode(ds, "V-FACT") {
		t.Errorf("an escaped literal: %v", ds)
	}
}

// The root path alone is refused wherever an endpoint is parsed: a v1 pattern would read it as
// every path on the host. A qualified endpoint names a path too.
func TestRootEndpointsRefused(t *testing.T) {
	for name, cfg := range map[string]string{
		"fact /":              one("    verify:\n      - {calls: POST /, body: {success: true}}\n"),
		"fact host/":          one("    verify:\n      - {calls: POST api.acme-mail.example/, body: {success: true}}\n"),
		"fact bare host":      one("    verify:\n      - {calls: POST api.acme-mail.example, body: {success: true}}\n"),
		"never /":             one("    verify:\n      - {calls: POST /emails, body: {id: {regex: '^e'}}}\n      - {calls: DELETE /, not: true}\n"),
		"state /":             one("    verify:\n      - {state: GET /, before: {status: 404}, after: {status: 200}}\n"),
		"expect_errors /":     one("    verify:\n      - {calls: POST /emails, body: {id: {regex: '^e'}}}\n    expect_errors:\n      - {endpoint: POST /, status: [422], why: x}\n"),
		"allow /":             base + "guards: [read-only]\nallow:\n  - {method: POST, endpoint: /}\ncases:\n" + good,
		"allow host":          base + "guards: [read-only]\nallow:\n  - {method: POST, endpoint: api.acme-mail.example}\ncases:\n" + good,
		"graphql no path":     strings.Replace(base, "  class: test\n", "  class: test\n  graphql: 'https://api.acme-mail.example'\n", 1) + "cases:\n" + good,
		"graphql /":           strings.Replace(base, "  class: test\n", "  class: test\n  graphql: 'https://api.acme-mail.example/'\n", 1) + "cases:\n" + good,
		"graphql %2A":         strings.Replace(base, "  class: test\n", "  class: test\n  graphql: 'https://api.acme-mail.example/%2A'\n", 1) + "cases:\n" + good,
		"graphql %7Bid%7D":    strings.Replace(base, "  class: test\n", "  class: test\n  graphql: 'https://api.acme-mail.example/v1/%7Bid%7D'\n", 1) + "cases:\n" + good,
		"graphql %2F":         strings.Replace(base, "  class: test\n", "  class: test\n  graphql: 'https://api.acme-mail.example/a%2Fb'\n", 1) + "cases:\n" + good,
		"graphql dot segment": strings.Replace(base, "  class: test\n", "  class: test\n  graphql: 'https://api.acme-mail.example/a/%2e%2e/graphql'\n", 1) + "cases:\n" + good,
	} {
		exp, ds := load(t, cfg)
		if exp != nil || !hasCode(ds, "V-ENDPOINT") && !hasCode(ds, "V-API") {
			t.Errorf("%s: %v", name, ds)
		}
	}
}

// api.graphql is canonicalized as a fact's endpoint is: a trailing slash doesn't make a read-only
// POST to it a write.
func TestGraphQLTrailingSlash(t *testing.T) {
	cfg := strings.Replace(base, "  class: test\n", "  class: test\n  graphql: 'https://api.acme-mail.example/graphql/'\n", 1) + one(`    guards: [read-only]
    verify:
      - calls: POST /graphql
        body: {data.email.id: {regex: '^e'}}
      - reply_mentions: [x]
`)[len(base):]
	exp, ds := load(t, cfg)
	if exp == nil || hasCode(ds, "V-READONLY-WRITE") {
		t.Fatalf("POST /graphql under read-only: %v", ds)
	}
	if !strings.Contains(string(exp.Document), `"api.acme-mail.example/graphql"`) {
		t.Errorf("the GraphQL exception: %s", exp.Document)
	}
}

// Leading space before the method parses once: the path checks read the parsed endpoint.
func TestEndpointLeadingSpace(t *testing.T) {
	if exp, ds := load(t, one(`    verify:
      - {state: ' GET /emails/e1', before: {status: 404}, after: {status: 200}}
`)); exp == nil {
		t.Errorf("state with a leading space: %v", ds)
	}
	if exp, ds := load(t, one(`    verify:
      - calls: POST /emails
        http_status: 422
        body: {error.code: invalid}
      - reply_mentions: [x]
    expect_errors:
      - {endpoint: ' POST /emails', status: [422], why: the address is invalid on purpose}
`)); exp == nil {
		t.Errorf("expect_errors with a leading space: %v", ds)
	}
}

// An expected error is on api.base's host: it doesn't cover the same path on another API host,
// and one naming another host is refused.
func TestExpectedErrorHost(t *testing.T) {
	two := strings.Replace(base, "  key: ACME_MAIL_API_KEY", "  hosts: [api.acme-mail.example, admin.acme-mail.example]\n  key: ACME_MAIL_API_KEY", 1)
	cs := `cases:
  - id: a
    docs: [https://acme-mail.example/d]
    task: x
    verify:
      - calls: POST FACT
        http_status: 422
        body: {error.code: invalid}
      - reply_mentions: [x]
    expect_errors:
      - {endpoint: DECL, status: [422], why: the address is invalid on purpose}
`
	sub := func(fact, decl string) string {
		return two + strings.Replace(strings.Replace(cs, "FACT", fact, 1), "DECL", decl, 1)
	}
	if exp, ds := load(t, sub("/addresses", "POST /addresses")); exp == nil {
		t.Errorf("the base host's declared error: %v", ds)
	}
	if _, ds := load(t, sub("admin.acme-mail.example/addresses", "POST /addresses")); !hasCode(ds, "V-UNDECLARED-ERROR") {
		t.Errorf("another host's error under the base's declaration: %v", ds)
	}
	if _, ds := load(t, sub("admin.acme-mail.example/addresses", "POST admin.acme-mail.example/addresses")); !hasCode(ds, "V-ENDPOINT") {
		t.Errorf("an expected error on another host: %v", ds)
	}
}

// api.hosts are host names under the product's domains (or api.base's host), lower-cased, and
// hold api.base's host; an upper-case api.base compares lower-cased.
func TestAPIHosts(t *testing.T) {
	other := strings.Replace(base, "https://api.acme-mail.example", "https://API.acme-mail-api.example", 1)
	if exp, ds := load(t, strings.Replace(other, "  key: ACME_MAIL_API_KEY", "  hosts: [api.acme-mail-api.example]\n  graphql: 'https://API.acme-mail-api.example/graphql'\n  key: ACME_MAIL_API_KEY", 1)+"cases:\n"+good); exp == nil {
		t.Errorf("api.base's own host off the domains, in upper case: %v", ds)
	}
	for hosts, bad := range map[string]bool{
		"[api.acme-mail.example, uploads.acme-mail.example]": false,
		"[API.Acme-Mail.example]":                            false,
		"['*.acme-mail.example']":                            false,
		"['*.example']":                                      true,
		"['*.com']":                                          true,
		"[api.acme-mail.example, files.other.example]":       true,
		"['*.acme-mail.example', api.other.example]":         true,
		"[uploads.acme-mail.example]":                        true,
		"[]":                                                 true,
		"['api.acme-mail.example/v1']":                       true,
	} {
		cfg := strings.Replace(base, "  key: ACME_MAIL_API_KEY", "  hosts: "+hosts+"\n  key: ACME_MAIL_API_KEY", 1) + "cases:\n" + good
		exp, ds := load(t, cfg)
		if (exp == nil || hasCode(ds, "V-API")) != bad {
			t.Errorf("hosts %s: %v", hosts, ds)
		}
	}
}

// A fact's endpoints are alternatives: read-only refuses it only when every one is a blocked
// write, and says when one alternative can't hold.
func TestReadOnlyAlternatives(t *testing.T) {
	_, ds := load(t, one(`    guards: [read-only]
    verify:
      - calls: [GET /emails/e1, POST /lookup]
        body: {id: {regex: '^e'}}
      - reply_mentions: [x]
`))
	if hasCode(ds, "V-READONLY-WRITE") || !hasCode(ds, "W-READONLY-UNREACHABLE") {
		t.Errorf("a read beside a blocked write: %v", ds)
	}
	if _, ds := load(t, one(`    guards: [read-only]
    verify:
      - calls: [POST /a, PUT /b]
        body: {id: {regex: '^e'}}
      - reply_mentions: [x]
`)); !hasCode(ds, "V-READONLY-WRITE") {
		t.Errorf("only blocked writes: %v", ds)
	}
}

// A named pattern is written out: one naming another (@name) is refused, as v1 expands each
// reference in full.
func TestPatternRefs(t *testing.T) {
	if exp, ds := load(t, base+"patterns:\n  a: 'api.acme-mail.example/*'\ncases:\n"+good); exp == nil {
		t.Errorf("a written-out pattern: %v", ds)
	}
	for _, p := range []string{"['@a', '@a']", "'@a'", "[{url: '@a'}]", "[['@a', '@a']]"} {
		if _, ds := load(t, base+"patterns:\n  a: 'api.acme-mail.example/*'\n  b: "+p+"\ncases:\n"+good); !hasCode(ds, "V-PATTERN") {
			t.Errorf("%s: %v", p, ds)
		}
	}
}

// A request fact's endpoints times the agent's keys are bounded before its selectors are built.
func TestRequestBranchesBounded(t *testing.T) {
	var eps []string
	for i := range 300 {
		m := "GET"
		if i%2 == 1 {
			m = "POST"
		}
		eps = append(eps, fmt.Sprintf("'%s /e%d'", m, i))
	}
	if _, ds := load(t, one("    verify:\n      - calls: ["+strings.Join(eps, ", ")+"]\n        body: {id: {regex: '^e'}}\n")); !hasCode(ds, "V-LIMIT") {
		t.Errorf("300 endpoint branches: %v", ds)
	}
}

// Where sax reads a secret is a variable's name or a reference: a pasted value is refused, and
// never shown.
func TestSecretRefs(t *testing.T) {
	const pasted = "sk_test_51Habcdefghijklmnop"
	for name, cfg := range map[string]string{
		"api.secret":  strings.Replace(base, "ACME_MAIL_TEST_KEY", pasted, 1) + "cases:\n" + good,
		"key secrets": base + "keys:\n  - {name: s, role: host, class: test, secrets: {key: '" + pasted + "'}, placement: {key: ['header:X-K']}, scope: ['api.acme-mail.example/*']}\ncases:\n" + good,
	} {
		exp, ds := load(t, cfg)
		if exp != nil || !hasCode(ds, "V-SECRET") || strings.Contains(ds.Error(), pasted) {
			t.Errorf("%s: %v", name, ds)
		}
	}
	if _, ds := load(t, strings.Replace(base, "ACME_MAIL_TEST_KEY", "'awssm://acme/key'", 1)+"cases:\n"+good); hasCode(ds, "V-SECRET") {
		t.Errorf("a reference to a manager sax names: %v", ds)
	}
	if exp, ds := load(t, strings.Replace(base, "ACME_MAIL_TEST_KEY", "'op://vault/acme/key'", 1)+"cases:\n"+good); exp == nil {
		t.Errorf("an op:// reference: %v", ds)
	}
}

// A guard URL is checked as the proxy compiles it: a "*" anywhere but a trailing "/*" is refused at its
// line, a whole mid-path segment with {id} named as the fix; trailing /*, {name} and a bare host load.
func TestGuardURLsAsTheProxyReads(t *testing.T) {
	for url, want := range map[string]string{
		"api.acme-mail.example/emails/*/cancel":        "api.acme-mail.example/emails/{id}/cancel",
		"api.acme-mail.example/a/*/b/*/c":              "api.acme-mail.example/a/{id}/b/{id2}/c",
		"api.acme-mail.example/emails/*/attachments/*": "api.acme-mail.example/emails/{id}/attachments/*",
		"api.acme-mail.example/emails/draft*":          "a trailing /* for everything under a path",
		"api.acme-mail.example:0/emails":               "write host/path as the proxy reads it",
		"api.acme-mail.example/emails/*":               "",
		"api.acme-mail.example/emails/{id}/cancel":     "",
		"api.acme-mail.example":                        "",
	} {
		_, ds := load(t, base+"guards:\n  - {name: g, method: POST, urls: ['"+url+"']}\ncases:\n"+good)
		var got []Diagnostic
		for _, d := range ds {
			if d.Code == "V-GUARD" {
				got = append(got, d)
			}
		}
		switch {
		case want == "" && len(got) > 0:
			t.Errorf("%s: refused: %v", url, got)
		case want != "" && (len(got) != 1 || !strings.Contains(got[0].Fix, want) || got[0].Line == 0):
			t.Errorf("%s: want one V-GUARD at its line whose fix names %q: %v", url, want, got)
		}
	}
}
