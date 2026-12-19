package saxconfig

import (
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/standardax/sax"
	"github.com/standardax/sax/internal/pattern"
	"github.com/standardax/sax/internal/proxy"
	"github.com/standardax/sax/internal/saxhook"
)

// The real values the swap transport holds in these tests, and a token the fake token endpoint
// issues (a JWT-sized value, past the old 512-character cap).
const (
	realID     = "real-client-id-0123456789"
	realSecret = "real-client-secret-0123456789"
	realKey    = "real-api-key-0123456789"
)

var bigToken = "tok." + strings.Repeat("abcdefghij", 150)

// authVendor is a made-up API with a client-credentials token endpoint: it records each request's
// Authorization, X-Api-Key, Idempotency-Key and form, and answers the token request as mode says.
type authVendor struct {
	mu    sync.Mutex
	calls []authCall
	mode  string // "" (a bearer token), "short" (a 40-character token), "mac", "none", "401", "redirect"
	fails int    // answer the next requests to /v1/flaky with 429
}

type authCall struct {
	method, path, auth, apiKey, idem string
	form                             map[string][]string
}

func (v *authVendor) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	v.mu.Lock()
	defer v.mu.Unlock()
	r.ParseForm()
	v.calls = append(v.calls, authCall{r.Method, r.URL.Path, r.Header.Get("Authorization"), r.Header.Get("X-Api-Key"),
		r.Header.Get("Idempotency-Key"), r.PostForm})
	tok := bigToken
	if v.mode == "short" {
		tok = "tok_0123456789abcdefghijklmnopqrstuvwxyz"
	}
	switch r.URL.Path {
	case "/oauth/token":
		switch v.mode {
		case "401":
			w.WriteHeader(401)
			io.WriteString(w, `{"error": "invalid_client", "secret_echo": "`+realSecret+`"}`)
		case "redirect":
			http.Redirect(w, r, "https://elsewhere.example/token", http.StatusFound)
		case "none":
			io.WriteString(w, `{"token_type": "Bearer"}`)
		case "marker":
			io.WriteString(w, `{"access_token": "x-{{.secret}}-y-0123456789", "token_type": "Bearer"}`)
		case "tiny":
			io.WriteString(w, `{"access_token": "abc", "token_type": "Bearer"}`)
		case "spaced":
			io.WriteString(w, `{"access_token": "abc def 0123456789", "token_type": "Bearer"}`)
		case "mac":
			io.WriteString(w, `{"access_token": "`+tok+`", "token_type": "mac"}`)
		default:
			io.WriteString(w, `{"access_token": "`+tok+`", "token_type": "Bearer", "expires_in": 3600}`)
		}
	case "/v1/unauth":
		w.WriteHeader(401)
	case "/v1/echo":
		io.WriteString(w, `{"value": "`+tok+`", "id": "obj_1"}`)
	case "/v1/flaky":
		if v.fails > 0 {
			v.fails--
			w.WriteHeader(429)
			return
		}
		io.WriteString(w, `{"id": "obj_2"}`)
	default:
		io.WriteString(w, `{"id": "obj_1"}`)
	}
}

func (v *authVendor) at(t *testing.T, i int) authCall {
	t.Helper()
	if i >= len(v.calls) {
		t.Fatalf("no call %d: %d calls", i, len(v.calls))
	}
	return v.calls[i]
}

// authConfig loads a config whose one case has these setup (and cleanup) steps, with credentials
// pay (client credentials, the ID and secret Basic components), key (a bearer key) and hdr (a key
// in X-Api-Key), all scoped to the vendor at base.
func authConfig(t *testing.T, base, setup, cleanup string) (*Config, error) {
	t.Helper()
	host := strings.TrimPrefix(base, "http://")
	if cleanup == "" {
		cleanup = "[]"
	}
	src := `{
	  "product": "Acme Pay", "domains": ["pay.example"], "home": "https://pay.example/", "docs": ["https://docs.pay.example/"],
	  "credentials": [
	    {"name": "pay", "secrets": {"id": "PAY_ID", "secret": "PAY_SECRET"}, "agent_env": {"id": "PAY_ID", "secret": "PAY_SECRET"},
	     "placement": {"id": ["basic:user", "body:client_id"], "secret": ["basic:password", "body:client_secret"]},
	     "scope": ["` + host + `/v1/*"], "flow": {"client_credentials": {"token_url": "` + host + `/oauth/token"}}},
	    {"name": "wild", "secrets": {"id": "W_ID", "secret": "W_SECRET"}, "agent_env": {"id": "W_ID", "secret": "W_SECRET"},
	     "placement": {"id": ["basic:user"], "secret": ["basic:password"]},
	     "scope": ["` + host + `/v1/*"], "flow": {"client_credentials": {"token_url": "` + host + `/oauth/*"}}},
	    {"name": "dup", "secrets": {"id": "D_ID", "id2": "D_ID2", "secret": "D_SECRET"}, "agent_env": {"id": "D_ID", "id2": "D_ID2", "secret": "D_SECRET"},
	     "placement": {"id": ["basic:user"], "id2": ["basic:user"], "secret": ["basic:password"]},
	     "scope": ["` + host + `/v1/*"], "flow": {"client_credentials": {"token_url": "` + host + `/oauth/token"}}},
	    {"name": "key", "secrets": {"key": "KEY"}, "agent_env": {"key": "KEY"},
	     "placement": {"key": ["header:Authorization"]}, "scope": ["` + host + `/v1/*"]},
	    {"name": "hdr", "secrets": {"key": "HDR"}, "agent_env": {"key": "HDR"},
	     "placement": {"key": ["header:X-Api-Key"]}, "scope": ["` + host + `/v1/*"]},
	    {"name": "smtp", "scope": ["smtp.pay.example/*"]}
	  ],
	  "cases": [{"id": "use/x", "wordings": [{"id": "t", "text": "x"}], "world": {"setup": ` + setup + `, "cleanup": ` + cleanup + `},
	    "checks": [{"require": {"exists": {"requests": {}}}}]}]
	}`
	return Parse([]byte(src), "/suite/vendor.json", nil)
}

// swapSetup is fakeSetup whose client is the proxy's swap transport over the credentials' real
// values, as a run's Setup.Client is, and which keeps the step log.
type swapSetup struct {
	*fakeSetup
	tr  http.RoundTripper
	log []string
}

func (s *swapSetup) Client(sax.Credential) *http.Client { return &http.Client{Transport: s.tr} }
func (s *swapSetup) NoteStep(e saxhook.Step) {
	s.log = append(s.log, e.Name+" "+e.Method+" "+e.URL+" "+e.Error)
}

func newSwapSetup(base string) *swapSetup {
	host := strings.TrimPrefix(base, "http://")
	scope := []pattern.Spec{{Host: host, Path: "/v1/*"}}
	creds := []proxy.Credential{
		{Name: "pay", Flow: proxy.FlowClientCredentials, Scope: scope, TokenURL: &pattern.Spec{Host: host, Path: "/oauth/token"},
			Parts: map[string]proxy.Part{
				"id":     {Placeholder: "ph-id-0123456789abcdef", Real: realID, Placement: []string{"basic:user", "body:client_id"}},
				"secret": {Placeholder: "ph-secret-0123456789abcdef", Real: realSecret, Placement: []string{"basic:password", "body:client_secret"}},
			}},
		{Name: "key", Flow: proxy.FlowStatic, Scope: scope,
			Parts: map[string]proxy.Part{"key": {Placeholder: "ph-key-0123456789abcdef", Real: realKey, Placement: []string{"header:Authorization"}}}},
		{Name: "hdr", Flow: proxy.FlowStatic, Scope: scope,
			Parts: map[string]proxy.Part{"key": {Placeholder: "ph-hdr-0123456789abcdef", Real: realKey, Placement: []string{"header:X-Api-Key"}}}},
	}
	return &swapSetup{fakeSetup: newFakeSetup(), tr: &proxy.SwapTransport{Creds: func() []proxy.Credential { return creds }}}
}

func basicOf(t *testing.T, auth string) string {
	t.Helper()
	b, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(auth, "Basic "))
	if !strings.HasPrefix(auth, "Basic ") || err != nil {
		t.Fatalf("not Basic auth: %q", auth)
	}
	return string(b)
}

// Basic auth is built from the credential's parts: the step sends markers, and the swap transport
// puts the real values in the Basic components. A user with no password is "user:".
func TestStepAuthBasic(t *testing.T) {
	withLoopback(t)
	v := &authVendor{}
	srv := httptest.NewServer(v)
	defer srv.Close()
	c, err := authConfig(t, srv.URL, `[
	  {"name": "both", "credential": "pay", "method": "GET", "url": "`+srv.URL+`/v1/accounts",
	   "auth": {"basic": {"user": "id", "password": "secret"}}},
	  {"name": "user only", "credential": "pay", "method": "GET", "url": "`+srv.URL+`/v1/accounts",
	   "auth": {"basic": {"user": "id"}}}
	]`, "")
	if err != nil {
		t.Fatal(err)
	}
	// A plain client: the markers reach the Basic components as written.
	if err := runSteps(newFakeSetup(), nil, nil, c.stepsOf(t, "use/x"), false); err != nil {
		t.Fatal(err)
	}
	if got := basicOf(t, v.at(t, 0).auth); got != "{{.id}}:{{.secret}}" {
		t.Errorf("Basic %q", got)
	}
	// The swap transport: the real values.
	v.calls = nil
	if err := runSteps(newSwapSetup(srv.URL), nil, nil, c.stepsOf(t, "use/x"), false); err != nil {
		t.Fatal(err)
	}
	if got := basicOf(t, v.at(t, 0).auth); got != realID+":"+realSecret {
		t.Errorf("Basic through the swap transport: the real values didn't go in")
	}
	if got := basicOf(t, v.at(t, 1).auth); got != realID+":" {
		t.Errorf("Basic with no password: the real user didn't go in alone")
	}
	if !strings.Contains(c.Steps["use/x"][0], "(HTTP Basic: id and secret)") {
		t.Errorf("steps in words: %q", c.Steps["use/x"])
	}
}

// Bearer and custom-header schemes put the part's marker where its placement says; the swap
// transport fills it.
func TestStepAuthBearerAndHeader(t *testing.T) {
	withLoopback(t)
	v := &authVendor{}
	srv := httptest.NewServer(v)
	defer srv.Close()
	c, err := authConfig(t, srv.URL, `[
	  {"name": "bearer", "credential": "key", "method": "GET", "url": "`+srv.URL+`/v1/a", "auth": {"bearer": "key"}},
	  {"name": "header", "credential": "hdr", "method": "GET", "url": "`+srv.URL+`/v1/a", "auth": {"header": {"name": "X-Api-Key", "part": "key"}}},
	  {"name": "scheme", "credential": "key", "method": "GET", "url": "`+srv.URL+`/v1/a",
	   "auth": {"header": {"name": "Authorization", "part": "key", "scheme": "Token"}}}
	]`, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := runSteps(newSwapSetup(srv.URL), nil, nil, c.stepsOf(t, "use/x"), false); err != nil {
		t.Fatal(err)
	}
	if v.at(t, 0).auth != "Bearer "+realKey || v.at(t, 1).apiKey != realKey || v.at(t, 2).auth != "Token "+realKey {
		t.Errorf("the real key didn't go where the scheme puts it")
	}
}

// A client-credentials token is obtained once a phase, with the client's ID and secret as Basic,
// grant_type and the optional scope and audience in the form, and sent as a bearer token on the
// steps that ask for it. It's never in the state, a list, an issued part, the step log or an error.
// It may be longer than 512 characters.
func TestStepAuthClientCredentials(t *testing.T) {
	withLoopback(t)
	v := &authVendor{}
	srv := httptest.NewServer(v)
	defer srv.Close()
	c, err := authConfig(t, srv.URL, `[
	  {"name": "create", "credential": "pay", "method": "POST", "url": "`+srv.URL+`/v1/orders",
	   "auth": {"client_credentials": {"scope": "orders:write", "audience": "https://api.pay.example"}},
	   "json": {"note": "run {{runid}}"}, "save": [{"state": "order", "path": "id"}]},
	  {"name": "read", "credential": "pay", "method": "GET", "url": "`+srv.URL+`/v1/orders/{{state \"order\"}}",
	   "auth": {"client_credentials": {"scope": "orders:write", "audience": "https://api.pay.example"}}}
	]`, `[{"name": "cancel", "credential": "pay", "method": "POST", "url": "`+srv.URL+`/v1/orders/{{state \"order\"}}/cancel",
	   "auth": {"client_credentials": {"scope": "orders:write", "audience": "https://api.pay.example"}}}]`)
	if err != nil {
		t.Fatal(err)
	}
	ss := newSwapSetup(srv.URL)
	if err := runSteps(ss, nil, nil, c.stepsOf(t, "use/x"), false); err != nil {
		t.Fatal(err)
	}
	if len(v.calls) != 3 {
		t.Fatalf("%d calls, want the token request and two steps", len(v.calls))
	}
	tok := v.at(t, 0)
	if tok.method != "POST" || tok.path != "/oauth/token" || basicOf(t, tok.auth) != realID+":"+realSecret {
		t.Errorf("the token request: %s %s, or the client's real ID and secret weren't its Basic auth", tok.method, tok.path)
	}
	if tok.form["grant_type"][0] != "client_credentials" || tok.form["scope"][0] != "orders:write" || tok.form["audience"][0] != "https://api.pay.example" {
		t.Errorf("the token request's form: %v", tok.form)
	}
	for _, i := range []int{1, 2} {
		if v.at(t, i).auth != "Bearer "+bigToken {
			t.Errorf("call %d didn't carry the token", i)
		}
	}
	// Cleanup obtains its own.
	if err := runSteps(ss, nil, nil, c.cleanupOf(t, "use/x"), true); err != nil {
		t.Fatal(err)
	}
	if len(v.calls) != 5 || v.at(t, 3).path != "/oauth/token" || v.at(t, 4).auth != "Bearer "+bigToken {
		t.Errorf("cleanup's token: %d calls", len(v.calls))
	}
	// Nowhere the agent or a record could read it.
	for k, val := range ss.state {
		if strings.Contains(val, "tok.") {
			t.Errorf("the token is in state %s", k)
		}
	}
	if len(ss.issued) != 0 {
		t.Errorf("issued %d parts", len(ss.issued))
	}
	log := strings.Join(ss.log, "\n")
	if strings.Contains(log, "tok.") || strings.Contains(log, realSecret) {
		t.Errorf("the step log holds a secret")
	}
	if !strings.Contains(log, "create (token) POST "+srv.URL+"/oauth/token") {
		t.Errorf("the token request isn't in the step log:\n%s", log)
	}
	if !strings.Contains(c.Steps["use/x"][0], "a client-credentials token from "+srv.URL+"/oauth/token") {
		t.Errorf("steps in words: %q", c.Steps["use/x"])
	}
}

// What a token request refuses: a non-2xx (its body never quoted), a redirect, no access_token, a
// token type other than bearer; and a value holding the token can't be saved or issued.
func TestStepAuthClientCredentialsRefused(t *testing.T) {
	withLoopback(t)
	step := `{"name": "s", "credential": "pay", "method": "GET", "url": "URL/v1/echo", "auth": {"client_credentials": {}}`
	for _, tc := range []struct{ mode, setup, want string }{
		{"401", `[` + step + `}]`, `the token request (POST URL/oauth/token): status 401`},
		{"redirect", `[` + step + `}]`, `status 302`},
		{"none", `[` + step + `}]`, `the answer has no access_token`},
		{"mac", `[` + step + `}]`, `token_type isn't bearer`},
		{"marker", `[` + step + `}]`, `or {{ }}`},
		{"tiny", `[` + step + `}]`, `the access_token is shorter than 8 characters`},
		{"spaced", `[` + step + `}]`, `holds a space`},
		{"short", `[` + step + `, "save": [{"state": "v", "path": "value", "type": "text"}]}]`, `looks like a secret`},
		{"short", `[` + step + `, "issue": {"credential": "smtp", "parts": {"p": "value"}}}]`, `holds a client-credentials token`},
	} {
		v := &authVendor{mode: tc.mode}
		srv := httptest.NewServer(v)
		c, err := authConfig(t, srv.URL, strings.ReplaceAll(tc.setup, "URL", srv.URL), "")
		if err != nil {
			t.Fatalf("%s: %v", tc.setup, err)
		}
		err = runSteps(newSwapSetup(srv.URL), nil, nil, c.stepsOf(t, "use/x"), false)
		srv.Close()
		got := problems(err)
		if want := strings.ReplaceAll(tc.want, "URL", srv.URL); !strings.Contains(got, want) {
			t.Errorf("%s %s:\n got  %s\n want %s", tc.mode, tc.setup, got, want)
		}
		if strings.Contains(got, realSecret) || strings.Contains(got, "tok") && !strings.Contains(got, "token") {
			t.Errorf("%s: the error holds a secret: %s", tc.mode, got)
		}
	}
}

// What auth refuses at load: a part the credential doesn't have, a placement that doesn't put the
// part where the scheme does, client credentials on another flow or with a token URL pattern,
// auth beside the header it sets, two schemes, a header a step can't set, templates in a scope.
func TestStepAuthRefusedAtLoad(t *testing.T) {
	withLoopback(t)
	for _, tc := range []struct{ step, want string }{
		{`"credential": "pay", "auth": {"basic": {"user": "nope"}}`, `user "nope" isn't a part of credential "pay"`},
		{`"credential": "key", "auth": {"basic": {"user": "key"}}`, ``},
		{`"credential": "hdr", "auth": {"basic": {"user": "key"}}`, `placement doesn't put part "key" at basic:user or header:Authorization`},
		{`"credential": "pay", "auth": {"bearer": "id"}`, `placement doesn't put part "id" at header:Authorization`},
		{`"credential": "key", "auth": {"header": {"name": "X-Other", "part": "key"}}`, `placement doesn't put part "key" at header:X-Other`},
		{`"credential": "key", "auth": {"header": {"name": "Host", "part": "key"}}`, `auth header Host: a step can't set it`},
		{`"credential": "key", "auth": {"header": {"name": "Authorization", "part": "key", "scheme": "To ken"}}`, `auth header scheme: one word`},
		{`"credential": "key", "auth": {"client_credentials": {}}`, `credential "key"'s flow isn't client_credentials`},
		{`"credential": "wild", "auth": {"client_credentials": {}}`, `is a pattern: a step needs the exact URL`},
		{`"credential": "pay", "auth": {"client_credentials": {"audience": "a}}b"}}`, `no templates`},
		{`"credential": "dup", "auth": {"client_credentials": {}}`, `places several parts at basic:user or basic:password (id, id2; secret)`},
		{`"credential": "pay", "auth": {"client_credentials": {"scope": "{{runid}}"}}`, `plain text, 1 to 1000 characters, no templates`},
		{`"credential": "key", "auth": {"bearer": "key"}, "headers": {"Authorization": "Bearer {{.key}}"}`, `auth sets Authorization: leave it out of headers`},
		{`"credential": "key", "auth": {"bearer": "key", "basic": {"user": "key"}}`, `exactly one of "basic", "bearer", "header" and "client_credentials"`},
		{`"credential": "key", "auth": {"digest": "key"}`, `unknown key "digest" in auth`},
	} {
		srv := httptest.NewServer(http.NotFoundHandler())
		_, err := authConfig(t, srv.URL, `[{"name": "x", "method": "GET", "url": "`+srv.URL+`/v1/a", `+tc.step+`}]`, "")
		srv.Close()
		got := problems(err)
		if tc.want == "" {
			if err != nil {
				t.Errorf("%s: refused: %s", tc.step, got)
			}
			continue
		}
		if !strings.Contains(got, tc.want) {
			t.Errorf("%s:\n got  %s\n want %s", tc.step, got, tc.want)
		}
	}
}

var uuidRE = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

// {{uuid}} is a fresh version-4 UUID for each step and item, the same across a request's retries
// (an idempotency key names one logical request) and in the step's saves; {{runid}} and {{uuid}}
// go in headers.
func TestStepTemplateUUID(t *testing.T) {
	withLoopback(t)
	v := &authVendor{fails: 1}
	srv := httptest.NewServer(v)
	defer srv.Close()
	c, err := authConfig(t, srv.URL, `[
	  {"name": "ids", "save": [{"list": "ids", "value": "a"}, {"list": "ids", "value": "b"}]},
	  {"name": "flaky", "credential": "key", "method": "POST", "url": "`+srv.URL+`/v1/flaky",
	   "headers": {"Idempotency-Key": "{{uuid}}", "X-Run": "{{runid}}"}, "auth": {"bearer": "key"},
	   "retry": {"on_status": [429], "attempts": 2, "wait_seconds": 0}, "save": [{"state": "key_used", "value": "{{uuid}}"}]},
	  {"name": "each", "credential": "key", "for_each": [{"list": "ids"}], "method": "POST", "url": "`+srv.URL+`/v1/each/{{item}}",
	   "headers": {"Idempotency-Key": "{{uuid}}"}, "json": {"ref": "{{uuid}}"}}
	]`, "")
	if err != nil {
		t.Fatal(err)
	}
	fs := newFakeSetup()
	if err := runSteps(fs, nil, nil, c.stepsOf(t, "use/x"), false); err != nil {
		t.Fatal(err)
	}
	if len(v.calls) != 4 {
		t.Fatalf("%d calls", len(v.calls))
	}
	a, b, e1, e2 := v.calls[0].idem, v.calls[1].idem, v.calls[2].idem, v.calls[3].idem
	for _, u := range []string{a, e1, e2} {
		if !uuidRE.MatchString(u) {
			t.Errorf("not a version-4 UUID: %q", u)
		}
	}
	if a != b {
		t.Errorf("the retry sent a new key: %s then %s", a, b)
	}
	if fs.state["key_used"] != a {
		t.Errorf("the saved {{uuid}} %q isn't the one sent %q", fs.state["key_used"], a)
	}
	if e1 == e2 || e1 == a {
		t.Errorf("{{uuid}} repeated across items or steps: %s %s %s", a, e1, e2)
	}
}

// An issued part may be a token of kilobytes now (up to 8 KiB, 32 KiB in all); a saved value
// stays at 512 characters, since state is the agent's to read.
func TestStepIssuesLargeValues(t *testing.T) {
	withLoopback(t)
	big := strings.Repeat("x", 1500)
	huge := strings.Repeat("y", maxIssuedValue+1)
	for _, tc := range []struct {
		value, want string
	}{{big, ""}, {huge, "longer than 8192 characters"}} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			b, _ := json.Marshal(map[string]string{"v": tc.value})
			w.Write(b)
		}))
		c, err := authConfig(t, srv.URL, `[{"name": "i", "credential": "key", "method": "GET", "url": "`+srv.URL+`/v1/x",
		  "issue": {"credential": "smtp", "parts": {"jwt": "v"}}}]`, "")
		if err != nil {
			t.Fatal(err)
		}
		fs := newFakeSetup()
		err = runSteps(fs, nil, nil, c.stepsOf(t, "use/x"), false)
		srv.Close()
		if tc.want == "" && (err != nil || fs.issued["smtp/jwt"] != big) {
			t.Errorf("a 1,500-character part wasn't issued: %v", err)
		}
		if tc.want != "" && !strings.Contains(problems(err), tc.want) {
			t.Errorf("got %s, want %s", problems(err), tc.want)
		}
	}
}

// A token the API refuses (401) is dropped: the next step obtains a new one, even when the refused
// step's on_error lets the setup go on.
func TestStepAuthTokenRefusedIsDropped(t *testing.T) {
	withLoopback(t)
	v := &authVendor{}
	srv := httptest.NewServer(v)
	defer srv.Close()
	c, err := authConfig(t, srv.URL, `[
	  {"name": "refused", "credential": "pay", "method": "GET", "url": "`+srv.URL+`/v1/unauth", "auth": {"client_credentials": {}}, "on_error": "continue"},
	  {"name": "next", "credential": "pay", "method": "GET", "url": "`+srv.URL+`/v1/a", "auth": {"client_credentials": {}}}
	]`, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := runSteps(newSwapSetup(srv.URL), nil, nil, c.stepsOf(t, "use/x"), false); err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, call := range v.calls {
		paths = append(paths, call.path)
	}
	if got := strings.Join(paths, " "); got != "/oauth/token /v1/unauth /oauth/token /v1/a" {
		t.Errorf("calls %s, want a new token after the 401", got)
	}
}

// The token is obtained once for a step, before its items: a refused token request isn't tried per
// item under stop_after, and a step with no items asks for none.
func TestStepAuthTokenOncePerStep(t *testing.T) {
	withLoopback(t)
	v := &authVendor{mode: "401"}
	srv := httptest.NewServer(v)
	defer srv.Close()
	c, err := authConfig(t, srv.URL, `[
	  {"name": "ids", "save": [{"list": "ids", "value": "a"}, {"list": "ids", "value": "b"}, {"list": "ids", "value": "c"}]},
	  {"name": "try", "credential": "pay", "for_each": [{"list": "ids"}], "stop_after": "first_success",
	   "method": "GET", "url": "`+srv.URL+`/v1/x/{{item}}", "auth": {"client_credentials": {}}}
	]`, `[{"name": "none", "credential": "pay", "for_each": [{"state_list": "never"}], "method": "DELETE",
	   "url": "`+srv.URL+`/v1/x/{{item}}", "auth": {"client_credentials": {}}}]`)
	if err != nil {
		t.Fatal(err)
	}
	ss := newSwapSetup(srv.URL)
	if err := runSteps(ss, nil, nil, c.stepsOf(t, "use/x"), false); !strings.Contains(problems(err), "status 401") {
		t.Errorf("the refused token request: %v", err)
	}
	if len(v.calls) != 1 {
		t.Errorf("%d calls, want the one token request", len(v.calls))
	}
	v.calls = nil
	if err := runSteps(ss, nil, nil, c.cleanupOf(t, "use/x"), true); err != nil || len(v.calls) != 0 {
		t.Errorf("a step with no items: %v, %d calls", err, len(v.calls))
	}
}

// What else auth and issue refuse at load: a token URL with a port, and issue into a signing
// credential (whose values the agent holds).
func TestStepAuthRefusedAtLoadMore(t *testing.T) {
	withLoopback(t)
	allowLoopback = false
	c, err := Parse([]byte(`{
	  "product": "Acme Pay", "domains": ["pay.example"], "home": "https://pay.example/", "docs": ["https://docs.pay.example/"],
	  "credentials": [
	    {"name": "pay", "secrets": {"id": "I", "secret": "S"}, "agent_env": {"id": "I", "secret": "S"},
	     "placement": {"id": ["basic:user"], "secret": ["basic:password"]}, "scope": ["api.pay.example/*"],
	     "flow": {"client_credentials": {"token_url": "auth.pay.example:8443/token"}}},
	    {"name": "sig", "flow": "signing", "scope": ["api.pay.example/*"]}
	  ],
	  "cases": [{"id": "use/x", "wordings": [{"id": "t", "text": "x"}], "world": {"setup": [
	    {"name": "a", "credential": "pay", "method": "GET", "url": "https://api.pay.example/v1/a", "auth": {"client_credentials": {}}},
	    {"name": "b", "credential": "pay", "method": "GET", "url": "https://api.pay.example/v1/b", "auth": {"basic": {"user": "id"}},
	     "issue": {"credential": "sig", "parts": {"k": "v"}}}
	  ]}, "checks": [{"require": {"exists": {"requests": {}}}}]}]
	}`), "/suite/vendor.json", nil)
	_ = c
	got := problems(err)
	for _, want := range []string{`is a pattern: a step needs the exact URL`, `issue: "sig" is a sax.Signing`} {
		if !strings.Contains(got, want) {
			t.Errorf("got %s\nwant %s", got, want)
		}
	}
}

// A saved value that is part of a value issued earlier (8 characters or more) is refused: it would
// show the agent what the record hides.
func TestStepSaveRefusesPartOfIssued(t *testing.T) {
	withLoopback(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"v": "issued-value-0123456789abcdef", "part": "0123456789abcdef"}`)
	}))
	defer srv.Close()
	c, err := authConfig(t, srv.URL, `[{"name": "i", "credential": "key", "method": "GET", "url": "`+srv.URL+`/v1/x",
	  "issue": {"credential": "smtp", "parts": {"p": "v"}}},
	  {"name": "s", "credential": "key", "method": "GET", "url": "`+srv.URL+`/v1/x", "save": [{"state": "k", "path": "part", "type": "text"}]}]`, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := runSteps(newFakeSetup(), nil, nil, c.stepsOf(t, "use/x"), false); !strings.Contains(problems(err), "looks like a secret") {
		t.Errorf("a part of an issued value was saved: %v", err)
	}
}

// All issued parts of a setup together are at most 32 KiB: each is redacted in many forms.
func TestStepIssuedBytesBounded(t *testing.T) {
	withLoopback(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var els []map[string]string
		for i := range 5 {
			els = append(els, map[string]string{"id": string(rune('a' + i)), "v": strings.Repeat(string(rune('k'+i)), 7000)})
		}
		b, _ := json.Marshal(els)
		w.Write(b)
	}))
	defer srv.Close()
	c, err := authConfig(t, srv.URL, `[{"name": "i", "credential": "key", "method": "GET", "url": "`+srv.URL+`/v1/x",
	  "issue": {"credential": "smtp", "each": "*", "parts": {"{{each.id}}_v": "v"}}}]`, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := runSteps(newFakeSetup(), nil, nil, c.stepsOf(t, "use/x"), false); !strings.Contains(problems(err), "more than 32768 characters issued in a run") {
		t.Errorf("35,000 characters issued: %v", err)
	}
}

// A token_url that doesn't read is reported once: not again as "needs one token_url" nor at each step that asks for
// its token. Templates in v2 spelling in a step get the v1 spelling to write.
func TestStepTokenURLAndTemplatesOnce(t *testing.T) {
	withLoopback(t)
	allowLoopback = false
	_, err := Parse([]byte(`{
	  "product": "Acme Pay", "domains": ["pay.example"], "home": "https://pay.example/", "docs": ["https://docs.pay.example/"],
	  "credentials": [
	    {"name": "pay", "secrets": {"id": "I", "secret": "S"}, "agent_env": {"id": "I", "secret": "S"},
	     "placement": {"id": ["basic:user"], "secret": ["basic:password"]}, "scope": ["api.pay.example/*"],
	     "flow": {"client_credentials": {"token_url": "http://auth.pay.example/token"}}}
	  ],
	  "cases": [{"id": "use/x", "wordings": [{"id": "t", "text": "x"}], "world": {"setup": [
	    {"name": "a", "credential": "pay", "method": "POST", "url": "https://api.pay.example/v1/a/{{setup.job_id}}", "auth": {"client_credentials": {}},
	     "json": {"ref": "run-{{run.id}}", "on": "{{run.date}}"}, "headers": {"X-Job": "{{setup.job_id}}"}}
	  ]}, "checks": [{"require": {"exists": {"requests": {}}}}]}]
	}`), "/suite/vendor.json", nil)
	got := problems(err)
	for _, want := range []string{"without the scheme", `write {{state "job_id"}}`, "write {{runid}}", "write {{run_date}}", "a saved value can't go in a header"} {
		if !strings.Contains(got, want) {
			t.Errorf("got %s\nwant %s", got, want)
		}
	}
	for _, not := range []string{"needs one token_url", "is a pattern: a step needs the exact URL"} {
		if strings.Contains(got, not) {
			t.Errorf("got %s\nwant no %s", got, not)
		}
	}
}
