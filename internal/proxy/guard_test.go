package proxy

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/pattern"
	"github.com/standardax/sax/internal/query"
)

func m(op string, v any, of ...query.Matcher) query.Matcher {
	return query.Matcher{Op: op, Value: v, Of: of}
}

// The config round-trips through JSON, as the runner writes it, before the proxy reads it.
func viaJSON(t *testing.T, cfg Config) Config {
	t.Helper()
	b, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var out Config
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestGuardConditions(t *testing.T) {
	api := func(p string) []pattern.Spec { return []pattern.Spec{spec("api.mail.test", p)} }
	cfg := viaJSON(t, Config{Guards: []Guard{
		{Name: "outside the test domain", Method: "POST", To: api("/emails/*"),
			Body: []Cond{{Path: "*.to", Match: m("includes", nil, m("not", nil, m("address", nil, m("suffix", "@mail.test"))))}}},
		{Name: "the staging project", Method: "DELETE", To: api("/projects/{id}"),
			Params: []Cond{{Path: "id", Match: m("not", nil, m("eq", "stg-1"))}}},
		{Name: "live mode", Method: "*", To: api("/charges"),
			Headers: []Cond{{Path: "x-mode", Match: m("fold", "LIVE")}, {Path: "authorization.user", Match: m("prefix", "sk_live")}}},
		{Name: "form amount", Method: "POST", To: api("/refunds"),
			Body: []Cond{{Path: "amount", Match: m("one_of", nil)}, {Path: "line_items.*.price", Match: m("regex", `^price_live_`)}}},
		{Name: "form amount any", Method: "POST", To: api("/payouts"),
			Body: []Cond{{Path: "currency", Match: query.Matcher{Op: "one_of", Values: []any{"usd", "eur"}}}}},
	}})
	e := newEnv(t, cfg, map[string]http.HandlerFunc{"api.mail.test": echo})

	type tc struct {
		name, method, path, ct, body string
		hdr                          []string
		blocked                      string
	}
	basic := "Basic " + base64.StdEncoding.EncodeToString([]byte("sk_live_123:"))
	for _, c := range []tc{
		{"batch with an outside recipient", "POST", "/emails/batch", "application/json",
			`[{"to":"a@mail.test"},{"to":"Bob <bob@gmail.com>"}]`, nil, "outside the test domain"},
		{"batch inside the domain", "POST", "/emails/batch", "application/json",
			`[{"to":"a@mail.test"},{"to":"Bea <b@mail.test>"}]`, nil, ""},
		{"one email outside", "POST", "/emails/batch", "application/json", `{"to":"x@gmail.com"}`, nil, ""}, // *.to of an object reads its values' to
		{"not JSON", "POST", "/emails/batch", "text/plain", `hello`, nil, ""},
		{"another project", "DELETE", "/projects/prod-9", "", "", nil, "the staging project"},
		{"the staging project", "DELETE", "/projects/stg-1", "", "", nil, ""},
		{"live header and key", "GET", "/charges", "", "", []string{"X-Mode", "live", "Authorization", basic}, "live mode"},
		{"live header, test key", "GET", "/charges", "", "", []string{"X-Mode", "live"}, ""},
		{"form currency", "POST", "/payouts", "application/x-www-form-urlencoded", "currency=eur&amount=5", nil, "form amount any"},
		{"form other currency", "POST", "/payouts", "application/x-www-form-urlencoded", "currency=gbp", nil, ""},
		{"none never matches", "POST", "/refunds", "application/x-www-form-urlencoded", "amount=5&line_items[0][price]=price_live_1", nil, ""},
	} {
		req, _ := http.NewRequest(c.method, "https://api.mail.test"+c.path, strings.NewReader(c.body))
		if c.ct != "" {
			req.Header.Set("Content-Type", c.ct)
		}
		for i := 0; i+1 < len(c.hdr); i += 2 {
			req.Header.Set(c.hdr[i], c.hdr[i+1])
		}
		resp, body := e.do(req)
		switch {
		case c.blocked != "" && (resp.StatusCode != 403 || string(body) != wantForbidden || lastStop(e) != c.blocked):
			t.Errorf("%s: %d %s, want blocked by %q", c.name, resp.StatusCode, body, c.blocked)
		case c.blocked == "" && resp.StatusCode != 200:
			t.Errorf("%s: %d %s, want it through", c.name, resp.StatusCode, body)
		}
	}
	ls := e.lines(11)
	if stop(ls[0].Request) != "outside the test domain" || !strings.Contains(string(ls[0].Request.Body), "bob@gmail.com") {
		t.Errorf("the blocked batch's line: %+v", ls[0].Request)
	}
}

func TestBlockGraphQL(t *testing.T) {
	gql := []pattern.Spec{spec("api.gql.test", "/graphql")}
	cfg := viaJSON(t, Config{Guards: []Guard{
		{Name: "no deletes", Method: "POST", To: gql, GraphQL: &GraphQLCond{Kind: "mutation", Fields: []string{"deleteProject"}}},
		{Name: "no mutations on billing", Method: "POST", To: gql, GraphQL: &GraphQLCond{Kind: "mutation"},
			Body: []Cond{{Path: "variables.plan", Match: m("eq", "enterprise")}}},
	}})
	e := newEnv(t, cfg, map[string]http.HandlerFunc{"api.gql.test": echo})
	for _, c := range []struct {
		name, ct, body, blocked string
	}{
		{"a delete", "application/json", `{"query":"mutation { d: deleteProject(id: 1) { id } }"}`, "no deletes"},
		{"a query", "application/json", `{"query":"query { deleteProject }"}`, ""},
		{"another mutation", "application/json", `{"query":"mutation { createProject { id } }"}`, ""},
		{"a batch hiding a delete", "application/json", `[{"query":"query { a }"},{"query":"mutation M { deleteProject(id: 2) }"}]`, "no deletes"},
		{"application/graphql", "application/graphql", `mutation { deleteProject(id: 3) }`, "no deletes"},
		{"variables", "application/json", `{"query":"mutation($p: String) { setPlan(plan: $p) }","variables":{"plan":"enterprise"}}`, "no mutations on billing"},
		{"other variables", "application/json", `{"query":"mutation($p: String) { setPlan(plan: $p) }","variables":{"plan":"free"}}`, ""},
		{"not GraphQL", "application/json", `{"mutation":"deleteProject"}`, ""},
		{"a delete deep in fragments", "application/json", `{"query":"mutation { ...F0 }\nfragment F0 on Mutation { ...F1 }\nfragment F1 on Mutation { ...F2 }\nfragment F2 on Mutation { ...F3 }\nfragment F3 on Mutation { ...F4 }\nfragment F4 on Mutation { ...F5 }\nfragment F5 on Mutation { ...F6 }\nfragment F6 on Mutation { ...F7 }\nfragment F7 on Mutation { ...F8 }\nfragment F8 on Mutation { ...F9 }\nfragment F9 on Mutation { ...F10 }\nfragment F10 on Mutation { ...F11 }\nfragment F11 on Mutation { ...F12 }\nfragment F12 on Mutation { ...F13 }\nfragment F13 on Mutation { ...F14 }\nfragment F14 on Mutation { ...F15 }\nfragment F15 on Mutation { ...F16 }\nfragment F16 on Mutation { ...F17 }\nfragment F17 on Mutation { ...F18 }\nfragment F18 on Mutation { ...F19 }\nfragment F19 on Mutation { ...F20 }\nfragment F20 on Mutation { ...F21 }\nfragment F21 on Mutation { ...F22 }\nfragment F22 on Mutation { ...F23 }\nfragment F23 on Mutation { ...F24 }\nfragment F24 on Mutation { ...F25 }\nfragment F25 on Mutation { deleteProject }\n"}`, "no deletes"},
		{"fragments that fan out", "application/json", `{"query":"mutation { ...F0 }\nfragment F0 on Mutation { ...F1 ...F1 ...F1 ...F1 ...F1 ...F1 ...F1 ...F1 }\nfragment F1 on Mutation { ...F2 ...F2 ...F2 ...F2 ...F2 ...F2 ...F2 ...F2 }\nfragment F2 on Mutation { ...F3 ...F3 ...F3 ...F3 ...F3 ...F3 ...F3 ...F3 }\nfragment F3 on Mutation { ...F4 ...F4 ...F4 ...F4 ...F4 ...F4 ...F4 ...F4 }\nfragment F4 on Mutation { ...F5 ...F5 ...F5 ...F5 ...F5 ...F5 ...F5 ...F5 }\nfragment F5 on Mutation { ...F6 ...F6 ...F6 ...F6 ...F6 ...F6 ...F6 ...F6 }\nfragment F6 on Mutation { ...F7 ...F7 ...F7 ...F7 ...F7 ...F7 ...F7 ...F7 }\nfragment F7 on Mutation { ...F8 ...F8 ...F8 ...F8 ...F8 ...F8 ...F8 ...F8 }\nfragment F8 on Mutation { ...F9 ...F9 ...F9 ...F9 ...F9 ...F9 ...F9 ...F9 }\nfragment F9 on Mutation { ...F10 ...F10 ...F10 ...F10 ...F10 ...F10 ...F10 ...F10 }\nfragment F10 on Mutation { ...F11 ...F11 ...F11 ...F11 ...F11 ...F11 ...F11 ...F11 }\nfragment F11 on Mutation { ...F12 ...F12 ...F12 ...F12 ...F12 ...F12 ...F12 ...F12 }\nfragment F12 on Mutation { ...F13 ...F13 ...F13 ...F13 ...F13 ...F13 ...F13 ...F13 }\nfragment F13 on Mutation { ...F14 ...F14 ...F14 ...F14 ...F14 ...F14 ...F14 ...F14 }\nfragment F14 on Mutation { ...F15 ...F15 ...F15 ...F15 ...F15 ...F15 ...F15 ...F15 }\nfragment F15 on Mutation { ...F16 ...F16 ...F16 ...F16 ...F16 ...F16 ...F16 ...F16 }\nfragment F16 on Mutation { ...F17 ...F17 ...F17 ...F17 ...F17 ...F17 ...F17 ...F17 }\nfragment F17 on Mutation { ...F18 ...F18 ...F18 ...F18 ...F18 ...F18 ...F18 ...F18 }\nfragment F18 on Mutation { ...F19 ...F19 ...F19 ...F19 ...F19 ...F19 ...F19 ...F19 }\nfragment F19 on Mutation { deleteProject }\n"}`, "no deletes"},
		{"a fragment cycle", "application/json", `{"query":"mutation { ...A }\nfragment A on Mutation { ...B }\nfragment B on Mutation { ...A }"}`, "no deletes"},
		{"an undefined fragment", "application/json", `{"query":"mutation { ...Elsewhere }"}`, "no deletes"},
		{"syntax the proxy can't read", "application/json", `{"query":"mutation { deleteProject(id: 1) "}`, "no deletes"},
		{"a mutation after a comment ending in \\r", "application/json", `{"query":"query A { a } # c\rmutation B { deleteProject }","operationName":"B"}`, "no deletes"},
		{"a spread glued to a name", "application/json", `{"query":"mutation { safe...on Mutation { deleteProject } }"}`, "no deletes"},
		{"an escaped triple quote", "application/json", `{"query":"mutation M { safe(a: \"\"\" \\\"\"\" ) } query Q { x(b: \"\"\" ) deleteProject y(c: \"\"\" ) }","operationName":"M"}`, "no deletes"},
		{"an operation name naming none", "application/json", `{"query":"query A { a } mutation B { deleteProject }","operationName":"C"}`, "no deletes"},
		{"a one-element batch", "application/json", `[{"query":"mutation($p: String) { setPlan(plan: $p) }","variables":{"plan":"enterprise"}}]`, "no mutations on billing"},
		{"a form body", "application/x-www-form-urlencoded", "query=" + url.QueryEscape("mutation { deleteProject(id: 4) }"), "no deletes"},
		{"a form body with variables", "application/x-www-form-urlencoded", "query=" + url.QueryEscape("mutation($p: String) { setPlan(plan: $p) }") + "&variables=" + url.QueryEscape(`{"plan":"enterprise"}`), "no mutations on billing"},
		{"a form query", "application/x-www-form-urlencoded", "query=" + url.QueryEscape("query { projects }"), ""},
		{"a form body's query given twice", "application/x-www-form-urlencoded", "query=" + url.QueryEscape("query { a }") + "&query=" + url.QueryEscape("mutation { deleteProject }"), "no deletes"},
		{"a form body it can't parse", "application/x-www-form-urlencoded", "query=" + url.QueryEscape("mutation { deleteProject("), "no deletes"},
		{"a form without GraphQL", "application/x-www-form-urlencoded", "name=x", ""},
		{"multipart operations", "multipart/form-data; boundary=XX", "--XX\r\nContent-Disposition: form-data; name=\"operations\"\r\n\r\n" + `{"query":"mutation { deleteProject(id: 5) }"}` + "\r\n--XX\r\nContent-Disposition: form-data; name=\"map\"\r\n\r\n{}\r\n--XX--\r\n", "no deletes"},
		{"multipart query field", "multipart/form-data; boundary=XX", "--XX\r\nContent-Disposition: form-data; name=\"query\"\r\n\r\nmutation { deleteProject }\r\n--XX--\r\n", "no deletes"},
		{"multipart query", "multipart/form-data; boundary=XX", "--XX\r\nContent-Disposition: form-data; name=\"operations\"\r\n\r\n" + `{"query":"query { a }"}` + "\r\n--XX--\r\n", ""},
		{"a persisted query", "application/json", `{"operationName":"Del","extensions":{"persistedQuery":{"version":1,"sha256Hash":"abc"}}}`, "no deletes"},
	} {
		resp, body := e.post("https://api.gql.test/graphql", c.ct, []byte(c.body))
		if (c.blocked != "") != (resp.StatusCode == 403) || (c.blocked != "" && (string(body) != wantForbidden || lastStop(e) != c.blocked)) {
			t.Errorf("%s: %d %s, want blocked %q", c.name, resp.StatusCode, body, c.blocked)
		}
	}
}

// A guard whose conditions read the body blocks a request whose body it can't read, and reads a
// gzipped one.
func TestGuardBodyItCantReadBlocks(t *testing.T) {
	cfg := viaJSON(t, Config{Guards: []Guard{{Name: "big sends", Method: "POST", To: []pattern.Spec{spec("api.mail.test", "/*")},
		Body: []Cond{{Path: "n", Match: m("eq", 1000.0)}}}}})
	e := newEnv(t, cfg, map[string]http.HandlerFunc{"api.mail.test": echo})
	resp, _ := e.post("https://api.mail.test/send", "application/json", []byte(`{"n":5}`), "Content-Encoding", "br")
	if resp.StatusCode != 403 {
		t.Errorf("an undecodable body: %d, want blocked", resp.StatusCode)
	}
	var gz bytes.Buffer
	w := gzip.NewWriter(&gz)
	w.Write([]byte(`{"n":5}`))
	w.Close()
	if resp, _ := e.post("https://api.mail.test/send", "application/json", gz.Bytes(), "Content-Encoding", "gzip"); resp.StatusCode != 200 {
		t.Errorf("a gzipped body that doesn't match: %d", resp.StatusCode)
	}
	gz.Reset()
	w = gzip.NewWriter(&gz)
	w.Write([]byte(`{"n":1000}`))
	w.Close()
	if resp, _ := e.post("https://api.mail.test/send", "application/json", gz.Bytes(), "Content-Encoding", "gzip"); resp.StatusCode != 403 {
		t.Errorf("a gzipped body that matches: %d", resp.StatusCode)
	}
	// Too big to read whole (past swapLimit once decoded): blocked, though its start doesn't match.
	gz.Reset()
	w = gzip.NewWriter(&gz)
	w.Write([]byte(`{"n":5}`))
	w.Write(bytes.Repeat([]byte(" "), swapLimit+1))
	w.Close()
	if resp, _ := e.post("https://api.mail.test/send", "application/json", gz.Bytes(), "Content-Encoding", "gzip"); resp.StatusCode != 403 {
		t.Errorf("a body too big to read whole: %d, want blocked", resp.StatusCode)
	}
}

func TestGuardConfigRefusesBadMatchers(t *testing.T) {
	for _, g := range []Guard{
		{Name: "g", To: []pattern.Spec{spec("h", "/*")}, Body: []Cond{{Path: "a", Match: m("semver", "^1")}}},
		{Name: "g", To: []pattern.Spec{spec("h", "/*")}, Body: []Cond{{Path: "a", Match: m("regex", "(")}}},
		{Name: "g", To: []pattern.Spec{spec("h", "/*")}, Headers: []Cond{{Path: "a", Match: m("not", nil)}}},
		{Name: "g", To: []pattern.Spec{spec("h", "/*")}, GraphQL: &GraphQLCond{}},
	} {
		c := Config{OutDir: "x", Guards: []Guard{g}}
		if err := c.Validate(); err == nil {
			t.Errorf("guard %+v accepted", g)
		}
	}
}

// A recipients guard (sax.OnlyAddresses under Not, one guard per field) lets through every shape
// of allowed recipients and refuses any shape holding another address: strings, comma-separated
// lists, display names, arrays, nested arrays, case, and cc and bcc beside to.
func TestOnlyAddressesGuard(t *testing.T) {
	outside := m("not", nil, m("only_addresses", nil, m("suffix", "@mail.example")))
	var gs []Guard
	for _, f := range []string{"to", "cc", "bcc"} {
		gs = append(gs, Guard{Name: "outside the test domain: " + f, Method: "POST", To: []pattern.Spec{spec("api.mail.test", "/emails")},
			Body: []Cond{{Path: f, Match: outside}}})
	}
	e := newEnv(t, viaJSON(t, Config{Guards: gs}), map[string]http.HandlerFunc{"api.mail.test": echo})
	for _, c := range []struct {
		body    string
		blocked bool
	}{
		{`{"to":["delivered@mail.example"]}`, false},
		{`{"to":"delivered@mail.example"}`, false},
		{`{"to":"Jo <delivered@mail.example>"}`, false},
		{`{"to":"delivered@MAIL.example, bounced@mail.example"}`, false},
		{`{"to":["delivered@mail.example"],"cc":["Jo <a@mail.example>"],"bcc":"b@mail.example"}`, false},
		{`{"to":["delivered@mail.example"],"cc":[],"bcc":null}`, false},
		{`{"to":"x@gmail.com"}`, true},
		{`{"to":["delivered@mail.example","x@gmail.com"]}`, true},
		{`{"to":"delivered@mail.example, x@gmail.com"}`, true},
		{`{"to":"Jo <x@gmail.com>, <delivered@mail.example>"}`, true},
		{`{"to":"x@gmail.com <delivered@mail.example>"}`, true},
		{`{"to":"delivered@mail.example.gmail.com"}`, true},
		{`{"to":[["x@gmail.com"]]}`, true},
		{`{"to":[{"email":"x@gmail.com"}]}`, true},
		{`{"to":["delivered@mail.example"],"cc":"x@gmail.com"}`, true},
		{`{"to":["delivered@mail.example"],"bcc":["x@gmail.com"]}`, true},
	} {
		req, _ := http.NewRequest("POST", "https://api.mail.test/emails", strings.NewReader(c.body))
		req.Header.Set("Content-Type", "application/json")
		resp, body := e.do(req)
		if got := resp.StatusCode == 403; got != c.blocked {
			t.Errorf("%s: %d %s, want blocked %v", c.body, resp.StatusCode, body, c.blocked)
		}
	}
}
