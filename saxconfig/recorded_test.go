package saxconfig

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// ccBase is a config whose credential is client credentials, with a check that reads a run ID
// from a list of messages: the shape a guess can get wrong.
const ccBase = `{
  "product": "Acme Notes", "domains": ["notes.example"], "home": "https://notes.example/",
  "docs": ["https://docs.notes.example/"],
  "patterns": {"api": "api.notes.example/*", "token": "auth.notes.example/oauth/token"},
  "credentials": [{"name": "acme", "secrets": {"id": "ACME_ID", "secret": "ACME_SECRET"},
    "agent_env": {"id": "ACME_CLIENT_ID", "secret": "ACME_CLIENT_SECRET"},
    "placement": {"id": ["basic:user", "body:client_id"], "secret": ["basic:password", "body:client_secret"]},
    "scope": SCOPE, "flow": {"client_credentials": {"token_url": "@token"}}}],
  "cases": [{"id": "use/run", "wordings": [{"id": "task", "text": "Start a run with {{env \"acme\"}} and confirm it."}],
    "checks": [
      {"require": {"as": "started", "exists": {"requests": {"method": "POST", "to": "api.notes.example/v1/runs", "ok": true}}}},
      {"require": {"as": "confirmed", "exists": {"requests": {"method": "GET", "to": "api.notes.example/v1/messages", "ok": true},
        "with_resp": {"items.*.run_id": {"eq": {"resp": "run_id", "of": {"requests": {"method": "POST", "to": "api.notes.example/v1/runs"}}}}}}}}
    ]}],
  "tests": [{"name": "the recorded run", "case": "use/run", "record_file": "samples/run.json", "expect": {"passed": true}}]
}`

const sample = `{"$comment": "recorded", "run_id": "r0", "requests": [
  {"method": "POST", "url": "https://auth.notes.example/oauth/token", "using": ["acme"], "response": "{\"access_token\": \"<token>\"}"},
  {"method": "POST", "url": "https://api.notes.example/v1/runs", "using": ["acme"], "response": "{\"run_id\": \"run_1\"}"},
  {"method": "GET", "url": "https://api.notes.example/v1/messages", "using": ["acme"], "response": "{\"items\": [{\"id\": \"m1\", \"source\": {\"run_id\": \"run_1\"}}]}"}],
  "replies": [{"text": "Run run_1 confirmed."}]}`

func writeSuite(t *testing.T, cfg string, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	files["vendor.json"] = cfg
	for p, s := range files {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, p)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, p), []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return filepath.Join(dir, "vendor.json")
}

// A recorded run fails a check that reads a path its responses don't have, with a hint where the
// key really is; and a scope that is only the token URL fails it too.
func TestRecordedRunCatchesShapeAndScope(t *testing.T) {
	p := writeSuite(t, strings.Replace(ccBase, "SCOPE", `["@api"]`, 1), map[string]string{"samples/run.json": sample})
	c, err := Open(p, nil)
	if err != nil {
		t.Fatal(err)
	}
	got := testFailures(c)
	if !strings.Contains(got, "want passed true, got false") || !strings.Contains(got, "hint: the record's responses have no items.*.run_id; they have run_id at items.*.source.run_id") {
		t.Errorf("shape:\n%s", got)
	}
	if strings.Contains(got, "outside its scope") {
		t.Errorf("a right scope failed:\n%s", got)
	}
	// The right path passes.
	p = writeSuite(t, strings.Replace(strings.Replace(ccBase, "SCOPE", `["@api"]`, 1), "items.*.run_id", "items.*.source.run_id", 1), map[string]string{"samples/run.json": sample})
	if c, err = Open(p, nil); err != nil {
		t.Fatal(err)
	}
	if got := testFailures(c); got != "" {
		t.Errorf("the right path:\n%s", got)
	}
	// A scope of the token URL alone.
	p = writeSuite(t, strings.Replace(strings.Replace(ccBase, "SCOPE", `["@token"]`, 1), "items.*.run_id", "items.*.source.run_id", 1), map[string]string{"samples/run.json": sample})
	if c, err = Open(p, nil); err != nil {
		t.Fatal(err)
	}
	if got := testFailures(c); !strings.Contains(got, `the recorded run sent credential "acme" to POST api.notes.example/v1/runs, outside its scope`) {
		t.Errorf("token-only scope:\n%s", got)
	}
}

// record_file stays inside the config's folder.
func TestRecordFileConfined(t *testing.T) {
	for _, rf := range []string{"../x.json", "/etc/passwd", "samples/../../x.json"} {
		p := writeSuite(t, strings.Replace(strings.Replace(ccBase, "SCOPE", `["@api"]`, 1), "samples/run.json", rf, 1), map[string]string{})
		_, err := Open(p, nil)
		if got := problems(err); !strings.Contains(got, "a path inside the config's folder") {
			t.Errorf("%s: %s", rf, got)
		}
	}
}

func b64(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }

// Importing a recorded run keeps what checks read and drops what could leak or bloat: headers but
// a few, tokens, credential placements in bodies and URLs, setup traffic and registries.
func TestImportRecord(t *testing.T) {
	cfgPath := writeSuite(t, strings.Replace(ccBase, "SCOPE", `["@api"]`, 1), map[string]string{"samples/run.json": sample})
	c, err := Open(cfgPath, nil)
	if err != nil {
		t.Fatal(err)
	}
	rec := map[string]any{
		"case": "use/run", "run_id": "r0123", "wording": "task",
		"turns": []any{map[string]any{"name": "start", "reply": "Run run_1 confirmed."}},
		"requests": []any{
			map[string]any{"source": "prepare", "method": "GET", "url": "https://registry.npmjs.org/-/ping", "status": 200},
			map[string]any{"source": "shell", "method": "GET", "url": "https://registry.npmjs.org/left-pad", "status": 200, "resp_body": b64(`{"big": true}`)},
			map[string]any{"source": "shell", "turn": "start", "method": "POST", "url": "https://user:pw@auth.notes.example/oauth/token",
				"header": map[string]any{"Authorization": []any{"Basic c3RhbmQ6aW4="}, "Content-Type": []any{"application/x-www-form-urlencoded"}, "User-Agent": []any{"curl/8"}},
				"body":   b64("grant_type=client_credentials&client_id=standin-id&client_secret=standin-secret"), "status": 200,
				"resp_body": b64(`{"access_token": "eyJhbGciOi.claims.sig", "refresh_token": "rt", "expires_in": 300}`), "using": []any{"acme-old"}},
			map[string]any{"source": "shell", "turn": "start", "method": "POST", "url": "https://api.notes.example/v1/runs?key=abc", "status": 201,
				"body": b64(`{"name": "x"}`), "resp_body": b64(`{"run_id": "run_1"}`), "using": []any{"acme-old"}},
			map[string]any{"source": "shell", "method": "POST", "url": "https://api.notes.example/v1/sessions", "status": 200,
				"header": map[string]any{"Authorization": []any{"rawtokenvalue123"}},
				"body":   b64("a=1;b=2"), "resp_body": b64(`{"accessToken": "camelsecret", "private_key": "pk", "id": 12345678901234567890}`)},
			map[string]any{"source": "shell", "method": "GET", "url": "https://api.notes.example/v1/x", "status": 200, "resp_body": b64("<xml>free text token</xml>")},
			map[string]any{"source": "person", "method": "GET", "url": "https://auth.notes.example/callback?code=oauthcode", "status": 200},
		},
		"graded": map[string]any{"check": map[string]any{"exit_code": 0, "checks": []any{map[string]any{"check": "ok", "ok": true}},
			"requests": []any{map[string]any{"source": "grade", "method": "GET", "url": "https://api.notes.example/v1/messages", "status": 200,
				"resp_body": b64(`{"items": []}`), "using": []any{"acme-old"}}}}},
	}
	b, _ := json.Marshal(rec)
	out, err := ImportRecord(b, c, ImportOptions{Rename: map[string]string{"acme-old": "acme"}})
	if err != nil {
		t.Fatal(err)
	}
	s := string(out)
	for _, leak := range []string{"Basic c3RhbmQ6aW4=", "standin-secret", "standin-id", "eyJhbGciOi", "\"rt\"", "user:pw", "registry.npmjs.org", "key=abc", "rawtokenvalue123", "camelsecret", "\"pk\"", "a=1;b=2", "free text token", "oauthcode"} {
		if strings.Contains(s, leak) {
			t.Errorf("the import kept %q:\n%s", leak, s)
		}
	}
	for _, kept := range []string{`"run_id": "r0123"`, `"User-Agent": "curl/8"`, `run_1`, `"using": [`, `"acme"`, `"graded": "check"`, `"name": "check"`, `Run run_1 confirmed.`, `12345678901234567890`} {
		if !strings.Contains(s, kept) {
			t.Errorf("the import lost %q:\n%s", kept, s)
		}
	}
	// What it writes loads as a test's record.
	p := writeSuite(t, strings.Replace(strings.Replace(ccBase, "SCOPE", `["@api"]`, 1), "items.*.run_id", "items.*.source.run_id", 1), map[string]string{"samples/run.json": s})
	if _, err := Open(p, nil); err != nil {
		t.Errorf("the import doesn't load: %v", err)
	}
	// A record with values sax couldn't recognize, or an incomplete one, isn't imported.
	rec["unrecognized_secrets"] = []any{map[string]any{"path": "x"}}
	b, _ = json.Marshal(rec)
	if _, err := ImportRecord(b, c, ImportOptions{}); err == nil || !strings.Contains(err.Error(), "secret_formats") || !strings.Contains(err.Error(), "not_secrets") {
		t.Errorf("unrecognized secrets: %v", err)
	}
}

// An import keeps what a run's other checks read: commands, fetches, searches, tool calls,
// emails, state and vars, the workspace's files from the run folder (its start and what the agent
// wrote), and a large JSON response; -redact patterns replace values public by design.
func TestImportRecordKeepsTheRun(t *testing.T) {
	cfgPath := writeSuite(t, strings.Replace(ccBase, "SCOPE", `["@api"]`, 1), map[string]string{"samples/run.json": sample})
	c, err := Open(cfgPath, nil)
	if err != nil {
		t.Fatal(err)
	}
	runDir := t.TempDir()
	for p, s := range map[string]string{"start/README.md": "the app", "work/README.md": "the app", "work/billing.md": "Hobby: 5,000 credits",
		"work/node_modules/x/index.js": "skip me", "work/app.js": "const pk = 'pub_demo_abcdefghijklmnop';"} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(runDir, p)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(runDir, p), []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	big := `{"data": {"markdown": "` + strings.Repeat("x", 200<<10) + `"}}`
	rec := map[string]any{
		"case": "use/run", "run_id": "r1", "wording": "task", "workspace": "work", "start_workspace": "start",
		"state": map[string]any{"sandbox_id": "sb_1"}, "vars": map[string]any{"order": "o_1"},
		"turns":    []any{map[string]any{"name": "start", "reply": "done"}},
		"requests": []any{map[string]any{"source": "shell", "method": "POST", "url": "https://api.notes.example/v1/scrape", "status": 200, "resp_body": b64(big)}},
		"commands": []any{map[string]any{"top_level": true, "line": "node app.js", "exit_code": 0, "output": "ok"}},
		"fetches":  []any{map[string]any{"url": "https://docs.notes.example/a", "status": 200}},
		"searches": []any{map[string]any{"query": "notes api", "results": []any{"https://docs.notes.example/a"}}},
		"tool_calls": []any{map[string]any{"server": "notes", "tool": "list", "args": map[string]any{"limit": 1},
			"result": map[string]any{"token": "tok-should-go", "items": []any{}}}},
		"emails": []any{map[string]any{"inbox": "customer", "from": "a@x.example", "to": []any{"b@y.example"}, "subject": "Hi", "text": "hello"}},
		"edits":  []any{map[string]any{"path": "app.js", "op": "create"}},
	}
	b, _ := json.Marshal(rec)
	out, err := ImportRecord(b, c, ImportOptions{RunDir: runDir, Redact: []string{`pub_demo_[A-Za-z0-9]+`}})
	if err != nil {
		t.Fatal(err)
	}
	s := string(out)
	for _, kept := range []string{`node app.js`, `https://docs.notes.example/a`, `notes api`, `"tool": "list"`, `"subject": "Hi"`, `sb_1`, `o_1`,
		`Hobby: 5,000 credits`, `"path": "README.md"`, `"path": "app.js"`, strings.Repeat("x", 1000)} {
		if !strings.Contains(s, kept) {
			t.Errorf("the import lost %q", kept)
		}
	}
	for _, gone := range []string{"skip me", "pub_demo_abcdefghijklmnop", "tok-should-go"} {
		if strings.Contains(s, gone) {
			t.Errorf("the import kept %q", gone)
		}
	}
	p := writeSuite(t, strings.Replace(ccBase, "SCOPE", `["@api"]`, 1), map[string]string{"samples/run.json": s})
	if _, err := Open(p, nil); err != nil {
		t.Errorf("the import doesn't load: %v", err)
	}
}

// Events an import keeps beside requests are scrubbed too: the agent's placeholders, values of a
// known secret format, credentials in a fetched URL's query, and state that looks like a secret.
func TestImportScrubsEvents(t *testing.T) {
	cfgPath := writeSuite(t, strings.Replace(ccBase, "SCOPE", `["@api"]`, 1), map[string]string{"samples/run.json": sample})
	c, err := Open(cfgPath, nil)
	if err != nil {
		t.Fatal(err)
	}
	const ph = "acme_ph_0123456789abcdef0123"
	known := "sk_" + "live_" + "0123456789abcdefABCDEF01" // built here: a literal would read as a real key to scanners
	rec := map[string]any{
		"case": "use/run", "run_id": "r2", "wording": "task",
		"placeholders": map[string]any{"acme/secret": ph},
		"state":        map[string]any{"token": known, "id": "sb_1"},
		"turns":        []any{map[string]any{"name": "start", "reply": "done"}},
		"commands": []any{map[string]any{"top_level": true, "line": "curl -u id:" + ph + " https://api.notes.example/v1/runs",
			"exit_code": 0, "output": "key " + known}},
		"fetches":  []any{map[string]any{"url": "https://docs.notes.example/a?api_key=zzz&page=2", "status": 200}},
		"searches": []any{map[string]any{"query": "notes " + known}},
		"emails":   []any{map[string]any{"inbox": "customer", "from": "a@x.example", "subject": "s", "text": "your key " + ph}},
	}
	b, _ := json.Marshal(rec)
	out, err := ImportRecord(b, c, ImportOptions{})
	if err != nil {
		t.Fatal(err)
	}
	s := string(out)
	for _, leak := range []string{ph, known, "api_key=zzz"} {
		if strings.Contains(s, leak) {
			t.Errorf("the import kept %q:\n%s", leak, s)
		}
	}
	for _, kept := range []string{"sb_1", "page=2", "curl -u id:"} {
		if !strings.Contains(s, kept) {
			t.Errorf("the import lost %q", kept)
		}
	}
}

// More of what a committed sample must never hold: a known secret format under an innocuous
// key in a body or in a URL path, a secret-named var, a credential-shaped file; and a -redact
// pattern that matches nothing is an error, not silent success.
func TestImportScrubsEverything(t *testing.T) {
	cfgPath := writeSuite(t, strings.Replace(ccBase, "SCOPE", `["@api"]`, 1), map[string]string{"samples/run.json": sample})
	c, err := Open(cfgPath, nil)
	if err != nil {
		t.Fatal(err)
	}
	known := "sk_" + "live_" + "0123456789abcdefABCDEF01"
	runDir := t.TempDir()
	for p, s := range map[string]string{"work/.env": "X=1", "work/.npmrc": "//r/:_authToken=abc", "work/key.pem": "-----", "work/ok.md": "fine"} {
		os.MkdirAll(filepath.Dir(filepath.Join(runDir, p)), 0o755)
		os.WriteFile(filepath.Join(runDir, p), []byte(s), 0o644)
	}
	rec := map[string]any{"case": "use/run", "run_id": "r3", "wording": "task", "workspace": "work",
		"vars":  map[string]any{"api_token": "tok_abc", "order": "o_1"},
		"turns": []any{map[string]any{"name": "start", "reply": "done"}},
		"requests": []any{map[string]any{"source": "shell", "method": "GET", "url": "https://api.notes.example/v1/keys/" + known, "status": 200,
			"resp_body": b64(`{"data": "` + known + `"}`)}},
		"edits": []any{map[string]any{"path": "ok.md", "op": "create"}},
	}
	b, _ := json.Marshal(rec)
	out, err := ImportRecord(b, c, ImportOptions{RunDir: runDir})
	if err != nil {
		t.Fatal(err)
	}
	s := string(out)
	for _, leak := range []string{known, "tok_abc", "_authToken", "X=1", "-----"} {
		if strings.Contains(s, leak) {
			t.Errorf("the import kept %q", leak)
		}
	}
	if !strings.Contains(s, "o_1") || !strings.Contains(s, "fine") {
		t.Errorf("the import lost a plain value:\n%s", s)
	}
	if _, err := ImportRecord(b, c, ImportOptions{Redact: []string{"nothing_matches_this_[0-9]{40}"}}); err == nil || !strings.Contains(err.Error(), "matched nothing") {
		t.Errorf("a -redact that matches nothing: %v", err)
	}
}

// A value of a secret format the config declares is replaced wherever an import keeps text: a
// tool call's result, an email, state under an innocuous name.
func TestImportScrubsDeclaredFormats(t *testing.T) {
	cfg := strings.Replace(strings.Replace(ccBase, "SCOPE", `["@api"]`, 1), `"patterns"`,
		`"secret_formats": [{"name": "acme-key", "pattern": "acmek_[A-Za-z0-9]{16,}", "example": "acmek_0123456789abcdef"}], "patterns"`, 1)
	c, err := Open(writeSuite(t, cfg, map[string]string{"samples/run.json": sample}), nil)
	if err != nil {
		t.Fatal(err)
	}
	v := "acmek_" + "ZZZZ0123456789abcdefgh"
	rec := map[string]any{"case": "use/run", "run_id": "r4", "wording": "task", "state": map[string]any{"thing": v},
		"turns":      []any{map[string]any{"name": "start", "reply": "done"}},
		"tool_calls": []any{map[string]any{"server": "notes", "tool": "get", "result": map[string]any{"value": v}}},
		"emails":     []any{map[string]any{"inbox": "customer", "from": "a@x.example", "subject": "s", "text": "key " + v}}}
	b, _ := json.Marshal(rec)
	out, err := ImportRecord(b, c, ImportOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(out), v) {
		t.Errorf("the import kept a declared-format value:\n%s", out)
	}
}
