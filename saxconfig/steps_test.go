package saxconfig

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/standardax/sax"
)

// fakeSetup is a Setup for steps under test: its state, lists and issued parts in memory, and a
// plain client (a run's is the proxy's swap transport, which swaps {{.part}}; here the marker
// goes as written, so tests can see it reached the right header).
type fakeSetup struct {
	mu     sync.Mutex
	state  map[string]string
	lists  map[string][]string
	issued map[string]string
}

func newFakeSetup() *fakeSetup {
	return &fakeSetup{state: map[string]string{}, lists: map[string][]string{}, issued: map[string]string{}}
}

func (f *fakeSetup) RunID() string         { return "run7" }
func (f *fakeSetup) RunDate() string       { return "2026-03-10" }
func (f *fakeSetup) Set(k, v string)       { f.state[k] = v }
func (f *fakeSetup) State(k string) string { return f.state[k] }
func (f *fakeSetup) SetList(k string, vs ...string) {
	b, _ := json.Marshal(vs)
	f.state[k] = stateListPrefix + string(b)
	f.lists[k] = vs
}
func (f *fakeSetup) Issue(c sax.Credential, parts map[string]string) {
	for k, v := range parts {
		f.issued[c.Name+"/"+k] = v
	}
}
func (f *fakeSetup) Client(sax.Credential) *http.Client { return &http.Client{} }

// vendor is a made-up API: an inbox list with SMTP secrets, a clean that fails for one account,
// a messages list that empties on the second read, and a 429 once.
type vendor struct {
	mu    sync.Mutex
	calls []string
	reads int
	sent  int
}

func (v *vendor) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	v.mu.Lock()
	defer v.mu.Unlock()
	b, _ := io.ReadAll(r.Body)
	v.calls = append(v.calls, r.Method+" "+r.URL.RequestURI()+" auth="+r.Header.Get("Authorization")+" body="+string(b))
	switch {
	case r.URL.Path == "/api/accounts":
		io.WriteString(w, `[{"id": 11}, {"id": 12}]`)
	case r.URL.Path == "/api/accounts/11/inboxes":
		io.WriteString(w, `[{"id": 5, "username": "user5abcdefgh", "password": "pass5abcdefgh", "status": "active"}]`)
	case r.URL.Path == "/api/accounts/12/inboxes":
		io.WriteString(w, `[]`)
	case strings.HasSuffix(r.URL.Path, "/clean"):
		if strings.Contains(r.URL.Path, "/accounts/11/") {
			w.WriteHeader(404)
			return
		}
		io.WriteString(w, `{}`)
	case strings.HasSuffix(r.URL.Path, "/messages"):
		v.reads++
		if v.reads == 1 {
			io.WriteString(w, `[{"id": 900}]`)
			return
		}
		io.WriteString(w, `[]`)
	case r.URL.Path == "/send":
		v.sent++
		if v.sent == 1 {
			w.WriteHeader(429)
			return
		}
		io.WriteString(w, `{"ok": true}`)
	case r.URL.Path == "/redirect":
		http.Redirect(w, r, "https://elsewhere.example/steal", http.StatusFound)
	case r.URL.Path == "/echo-key":
		io.WriteString(w, `{"key": "abc", "value": "sk_live_0123456789abcdefghijklmn"}`)
	default:
		w.WriteHeader(404)
	}
}

// steps loads a config whose one case has these setup steps, against the vendor at base.
func steps(t *testing.T, base, setup string) (*Config, error) {
	t.Helper()
	return Parse([]byte(stepsSrc(base, setup)), "/suite/vendor.json", nil)
}

// stepsSrc is steps' config source.
func stepsSrc(base, setup string) string {
	host := strings.TrimPrefix(base, "http://")
	src := `{
	  "product": "Acme Mail", "domains": ["mail.example"], "home": "https://mail.example/", "docs": ["https://docs.mail.example/"],
	  "credentials": [
	    {"name": "token", "secrets": {"token": "ACME_TOKEN"}, "agent_env": {"token": "ACME_TOKEN"},
	     "placement": {"token": ["header:Authorization"]}, "scope": ["` + host + `/*"]},
	    {"name": "smtp", "scope": ["smtp.mail.example/*"]}
	  ],
	  "cases": [{"id": "use/x", "wordings": [{"id": "t", "text": "x"}], "world": {"setup": ` + setup + `},
	    "checks": [{"require": {"exists": {"requests": {}}}}]}]
	}`
	return src
}

// run runs the case's setup steps against a fake Setup.
func run(t *testing.T, c *Config) (*fakeSetup, error) {
	t.Helper()
	cs, _ := c.Case("use/x")
	if cs.World.Reset == nil {
		t.Fatal("no Reset")
	}
	// The case's steps, run against fakeSetup the way World.Reset runs them against sax.Setup.
	fs := newFakeSetup()
	return fs, runSteps(fs, nil, nil, c.stepsOf(t, "use/x"), false)
}

func withLoopback(t *testing.T) {
	allowLoopback = true
	t.Cleanup(func() { allowLoopback = false })
}

// The mail sandbox's reset, as steps: find the sandbox, issue every inbox's SMTP parts, empty it
// through the first account that has it, wait until it lists nothing, and list what's left.
func TestStepsReset(t *testing.T) {
	withLoopback(t)
	v := &vendor{}
	srv := httptest.NewServer(v)
	defer srv.Close()
	c, err := steps(t, srv.URL, `[
	  {"name": "accounts", "credential": "token", "method": "GET", "url": "`+srv.URL+`/api/accounts",
	   "headers": {"Authorization": "Bearer {{.token}}"}, "save": [{"list": "accounts", "path": "*.id"}]},
	  {"name": "inboxes", "credential": "token", "for_each": [{"list": "accounts"}],
	   "method": "GET", "url": "`+srv.URL+`/api/accounts/{{item}}/inboxes",
	   "headers": {"Authorization": "Bearer {{.token}}"},
	   "issue": {"credential": "smtp", "each": "*", "parts": {"{{each.id}}_username": "username", "{{each.id}}_password": "password"}}},
	  {"name": "first sandbox", "credential": "token", "method": "GET", "url": "`+srv.URL+`/api/accounts/11/inboxes",
	   "save": [{"state": "sandbox_id", "path": "#(status==active).id", "first": true, "type": "int"}]},
	  {"name": "clean", "credential": "token", "for_each": [{"list": "accounts"}], "stop_after": "first_success",
	   "method": "PATCH", "url": "`+srv.URL+`/api/accounts/{{item}}/inboxes/{{state \"sandbox_id\"}}/clean",
	   "save": [{"state": "account", "value": "{{item}}"}]},
	  {"name": "wait", "credential": "token", "method": "GET",
	   "url": "`+srv.URL+`/api/accounts/{{state \"account\"}}/inboxes/{{state \"sandbox_id\"}}/messages",
	   "poll": {"until": {"len": {"eq": 0}}, "every_seconds": 1, "max_seconds": 5},
	   "save": [{"state_list": "others", "path": "*.id"}]}
	]`)
	if err != nil {
		t.Fatal(err)
	}
	fs, err := run(t, c)
	if err != nil {
		t.Fatalf("%v\ncalls:\n%s", err, strings.Join(v.calls, "\n"))
	}
	if fs.issued["smtp/5_username"] != "user5abcdefgh" || fs.issued["smtp/5_password"] != "pass5abcdefgh" || len(fs.issued) != 2 {
		t.Errorf("issued %v", fs.issued)
	}
	if fs.state["sandbox_id"] != "5" || fs.state["account"] != "12" {
		t.Errorf("state %v", fs.state)
	}
	if got := fs.lists["others"]; len(got) != 0 {
		t.Errorf("others %v, want none (the poll waited until empty)", got)
	}
	if !strings.Contains(v.calls[0], "auth=Bearer {{.token}}") {
		t.Errorf("the marker didn't reach its header: %s", v.calls[0])
	}
	if !strings.Contains(c.Steps["use/x"][3], "stopping at the first success") {
		t.Errorf("steps in words: %q", c.Steps["use/x"])
	}
}

// A 429 is retried; the body is sent as JSON with templates filled.
func TestStepsRetryAndBody(t *testing.T) {
	withLoopback(t)
	v := &vendor{}
	srv := httptest.NewServer(v)
	defer srv.Close()
	c, err := steps(t, srv.URL, `[{"name": "send", "credential": "token", "method": "POST", "url": "`+srv.URL+`/send",
	  "json": {"to": "ada+{{runid}}@example.com"}, "retry": {"on_status": [429], "attempts": 3, "wait_seconds": 0}}]`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := run(t, c); err != nil {
		t.Fatal(err)
	}
	if v.sent != 2 || !strings.Contains(v.calls[1], `body={"to":"ada+run7@example.com"}`) {
		t.Errorf("calls: %v", v.calls)
	}
}

// What steps refuse at load: off-scope URLs, templates in the host or inside a segment, a part in
// a header its placement doesn't name, data templates in headers, a secret's place saved to
// state, issue into a credential with secrets, a record source in setup, unknown keys, bounds.
func TestStepsRefusedAtLoad(t *testing.T) {
	withLoopback(t)
	for _, tc := range []struct{ step, want string }{
		{`{"name": "x", "credential": "token", "method": "GET", "url": "https://other.example/x"}`, `isn't in credential "token"'s scope`},
		{`{"name": "x", "credential": "token", "method": "GET", "url": "https://{{state \"h\"}}/x"}`, `the scheme and host are written out`},
		{`{"name": "x", "credential": "token", "method": "GET", "url": "URL/a/id-{{item}}"}`, `a template fills a whole path segment`},
		{`{"name": "x", "credential": "token", "method": "GET", "url": "URL/a", "headers": {"X-Other": "{{.token}}"}}`, `placement doesn't put part "token" in header X-Other`},
		{`{"name": "x", "credential": "token", "method": "GET", "url": "URL/a", "headers": {"X-Id": "{{state \"k\"}}"}}`, `a header takes a credential's {{.part}}, {{runid}}, {{run_date}} and {{uuid}}`},
		{`{"name": "x", "credential": "token", "method": "GET", "url": "URL/a", "headers": {"Host": "evil.example"}}`, `header Host: a step can't set it`},
		{`{"name": "x", "credential": "token", "method": "GET", "url": "URL/a", "save": [{"state": "p", "path": "0.password"}]}`, `reads a secret's place (password)`},
		{`{"name": "x", "credential": "token", "method": "GET", "url": "URL/a", "issue": {"credential": "token", "parts": {"k": "v"}}}`, `issue only into a credential with none`},
		{`{"name": "x", "credential": "token", "for_each": [{"record": {"requests": {}}, "resp": "id"}], "where": {"prefix": "a"}, "method": "GET", "url": "URL/{{item}}"}`, `a record source is for cleanup steps`},
		{`{"name": "x", "credential": "token", "method": "GET", "url": "URL/a", "retry": {"on_status": [429], "attempts": 99}}`, `attempts from 1 to 15`},
		{`{"name": "x", "credential": "token", "method": "GET", "url": "URL/a", "poll": {"until": {"len": {"eq": 0}}, "every_seconds": 0.1, "max_seconds": 5}}`, `every_seconds at least 1`},
		{`{"name": "x", "credential": "token", "method": "GET", "url": "URL/a", "polll": {}}`, `did you mean "poll"?`},
		{`{"name": "x", "credential": "token", "method": "GET", "url": "URL/a/../b"}`, `no %, \, ;, # or . and .. segments`},
		{`{"name": "x", "credential": "token", "for_each": [{"list": "never-saved"}], "method": "GET", "url": "URL/{{item}}"}`, `no earlier step saves the list "never-saved"`},
		{`{"name": "x", "credential": "token", "on_error": "continue", "method": "GET", "url": "URL/a", "save": [{"state": "k", "path": "id"}]}`, `a setup step that saves state`},
	} {
		srv := httptest.NewServer(http.NotFoundHandler())
		_, err := steps(t, srv.URL, "["+strings.ReplaceAll(tc.step, "URL", srv.URL)+"]")
		srv.Close()
		if got := problems(err); !strings.Contains(got, tc.want) {
			t.Errorf("%s:\n got  %s\n want %s", tc.step, got, tc.want)
		}
	}
	// https only, and no http to loopback, outside tests.
	allowLoopback = false
	if _, err := steps(t, "http://127.0.0.1:1", `[{"name": "x", "credential": "token", "method": "GET", "url": "http://127.0.0.1:1/a"}]`); !strings.Contains(problems(err), "url: https only") {
		t.Errorf("http to loopback outside tests: %v", err)
	}
}

// What steps refuse as they run: a redirect isn't followed, a value that looks like a secret isn't
// saved, a value filled into a URL is an ID's characters, a short value isn't issued.
func TestStepsRefusedAtRun(t *testing.T) {
	withLoopback(t)
	v := &vendor{}
	srv := httptest.NewServer(v)
	defer srv.Close()
	for _, tc := range []struct{ setup, want string }{
		{`[{"name": "r", "credential": "token", "method": "GET", "url": "URL/redirect"}]`, `GET http://HOST/redirect: status 302`},
		{`[{"name": "e", "credential": "token", "method": "GET", "url": "URL/echo-key", "save": [{"state": "v", "path": "value", "type": "text"}]}]`, `looks like a secret`},
		{`[{"name": "s", "save": [{"state": "k", "value": "a/b"}]}, {"name": "u", "credential": "token", "method": "GET", "url": "URL/x/{{state \"k\"}}"}]`, `a value filled into a URL is 1 to 200 letters, digits, _ and -`},
		{`[{"name": "u", "credential": "token", "method": "GET", "url": "URL/x/{{state \"unset\"}}"}]`, `empty (a state or item not set)`},
		{`[{"name": "i", "credential": "token", "method": "GET", "url": "URL/echo-key", "issue": {"credential": "smtp", "parts": {"k": "key"}}}]`, `shorter than 8 characters`},
		{`[{"name": "m", "credential": "token", "method": "GET", "url": "URL/api/accounts/12/inboxes", "save": [{"state_list": "x", "path": "*.id"}]},
		   {"name": "n", "credential": "token", "method": "GET", "url": "URL/echo-key", "save": [{"state_list": "y", "path": "items.*.id"}]}]`, `the response has nothing at "items.*.id"`},
	} {
		c, err := steps(t, srv.URL, strings.ReplaceAll(tc.setup, "URL", srv.URL))
		if err != nil {
			t.Errorf("%s: load: %v", tc.setup, err)
			continue
		}
		_, err = run(t, c)
		want := strings.ReplaceAll(tc.want, "HOST", strings.TrimPrefix(srv.URL, "http://"))
		if got := problems(err); !strings.Contains(got, want) {
			t.Errorf("%s:\n got  %s\n want %s", tc.setup, got, want)
		}
	}
}

// A cleanup's for_each reads the record with the selector language, keeps what where matches, and
// fills each into the URL; a failed step doesn't stop the next.
func TestCleanupFromRecord(t *testing.T) {
	withLoopback(t)
	v := &vendor{}
	srv := httptest.NewServer(v)
	defer srv.Close()
	host := strings.TrimPrefix(srv.URL, "http://")
	src := `{
	  "product": "Acme Pay", "domains": ["pay.example"], "home": "https://pay.example/", "docs": ["https://docs.pay.example/"],
	  "credentials": [{"name": "key", "secrets": {"key": "K"}, "agent_env": {"key": "K"}, "placement": {"key": ["header:Authorization"]}, "scope": ["` + host + `/*"]}],
	  "cases": [{"id": "use/x", "wordings": [{"id": "t", "text": "x"}],
	    "world": {"cleanup": [{"name": "archive", "credential": "key",
	      "for_each": [{"record": {"requests": {"method": "POST", "to": "` + host + `/v1/products", "ok": true}}, "resp": "id"}],
	      "where": {"prefix": "prod_"},
	      "method": "POST", "url": "` + srv.URL + `/v1/products/{{item}}", "form": {"active": "false"}}]},
	    "checks": [{"require": {"exists": {"requests": {}}}}]}]
	}`
	c, err := Parse([]byte(src), "/suite/vendor.json", nil)
	if err != nil {
		t.Fatal(err)
	}
	var rec *sax.Record
	cs, _ := c.Case("use/x")
	captured := cs
	captured.Check = func(_ *sax.T, r *sax.Record) { rec = r }
	saxtestJudge(t, c, captured, func(f *sax.Fake) {
		f.Request("POST", "https://"+host+"/v1/products", 200, "name=a").Response(`{"id": "prod_A1"}`)
		f.Request("POST", "https://"+host+"/v1/products", 200, "name=b").Response(`{"id": "price_B2"}`)
		f.Request("POST", "https://"+host+"/v1/products", 200, "name=c").Response(`{"id": {"nested": "prod_C3"}}`)
	})
	err = runSteps(newFakeSetup(), nil, rec, c.cleanupOf(t, "use/x"), true)
	if len(v.calls) != 1 || !strings.Contains(v.calls[0], "POST /v1/products/prod_A1") || !strings.Contains(v.calls[0], "body=active=false") {
		t.Errorf("calls %v", v.calls)
	}
	if err == nil || !strings.Contains(err.Error(), "status 404") {
		t.Errorf("the 404 isn't reported: %v", err)
	}
}

// A run whose setup failed part way still cleans up what it made: a cleanup step naming a state
// setup never saved fails on its own, and the sweep after it still runs (cleanup's on_error is
// continue). Cleanup runs whatever the verdict (the runner's TestCleanupAfterReset).
func TestCleanupAfterPartialSetup(t *testing.T) {
	withLoopback(t)
	v := &vendor{}
	srv := httptest.NewServer(v)
	defer srv.Close()
	host := strings.TrimPrefix(srv.URL, "http://")
	src := `{
	  "product": "Acme Pay", "domains": ["pay.example"], "home": "https://pay.example/", "docs": ["https://docs.pay.example/"],
	  "credentials": [{"name": "key", "secrets": {"key": "K"}, "agent_env": {"key": "K"}, "placement": {"key": ["header:Authorization"]}, "scope": ["` + host + `/*"]}],
	  "cases": [{"id": "use/x", "wordings": [{"id": "t", "text": "x"}],
	    "world": {"cleanup": [
	      {"name": "delete the run's customer", "credential": "key", "method": "DELETE", "url": "` + srv.URL + `/v1/customers/{{state \"customer\"}}"},
	      {"name": "archive what the run made", "credential": "key",
	       "for_each": [{"record": {"requests": {"method": "POST", "to": "` + host + `/v1/products", "ok": true}}, "resp": "id"}],
	       "where": {"prefix": "prod_"},
	       "method": "POST", "url": "` + srv.URL + `/v1/products/{{item}}", "form": {"active": "false"}}]},
	    "checks": [{"require": {"exists": {"requests": {}}}}]}]
	}`
	c, err := Parse([]byte(src), "/suite/vendor.json", nil)
	if err != nil {
		t.Fatal(err)
	}
	var rec *sax.Record
	cs, _ := c.Case("use/x")
	captured := cs
	captured.Check = func(_ *sax.T, r *sax.Record) { rec = r }
	saxtestJudge(t, c, captured, func(f *sax.Fake) {
		f.Request("POST", "https://"+host+"/v1/products", 200, "name=a").Response(`{"id": "prod_A1"}`)
	})
	err = runSteps(newFakeSetup(), nil, rec, c.cleanupOf(t, "use/x"), true)
	if len(v.calls) != 1 || !strings.Contains(v.calls[0], "POST /v1/products/prod_A1") {
		t.Errorf("the sweep didn't run after the failed step: calls %v", v.calls)
	}
	if err == nil || !strings.Contains(err.Error(), "empty (a state or item not set)") {
		t.Errorf("the unset state isn't reported: %v", err)
	}
}
