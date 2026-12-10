package checks_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/standardax/sax"
	"github.com/standardax/sax/checks"
	"github.com/standardax/sax/internal/cli"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/saxhook"
	"github.com/standardax/sax/saxtest"
)

// judgeRecFiles is judgeRec with workspace files the run left (written by a shell, no edit event).
func judgeRecFiles(t *testing.T, r rec.Record, files map[string]string, check func(*sax.Record)) {
	t.Helper()
	dir := t.TempDir()
	r.Case = "use/x"
	r.Turns = []rec.Turn{{Name: "start", N: 1, Kind: "start", Reply: "Done."}}
	r.Workspace, r.StartWorkspace = "workspace", "start"
	for _, d := range []string{"workspace", "start"} {
		if err := os.MkdirAll(filepath.Join(dir, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for p, c := range files {
		f := filepath.Join(dir, "workspace", filepath.FromSlash(p))
		os.MkdirAll(filepath.Dir(f), 0o755)
		if err := os.WriteFile(f, []byte(c), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	b, _ := json.Marshal(r)
	if err := os.WriteFile(filepath.Join(dir, "record.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	c := sax.Case{ID: r.Case, Summary: "x", Check: func(tt *sax.T, rr *sax.Record) { check(rr) }}
	if _, _, err := cli.JudgeRun(saxhook.Suite(sax.NewSuite(sax.Product{Name: "P"}, sax.Cases(c))), r.Case, dir, cli.JudgeOptions{}); err != nil {
		t.Fatal(err)
	}
}

// A credential whose placeholder reaches the agent only through AgentTemplate is still found; so
// is a placeholder in the path or the URL's userinfo. The host keeps a non-default port.
func TestFirstRequestsPlaceholderAnywhere(t *testing.T) {
	tg := sax.Credential{Name: "bot", Secrets: map[string]string{"token": "env://T"}, AgentTemplate: map[string]string{"BOT_URL": "https://api.bot.test/bot{token}/"},
		Scope: []sax.Pattern{sax.Host("api.bot.test").Any()}, Placement: map[string][]string{"token": {"header:Authorization"}}}
	ph := "1234567:PlaceHolderTokenValue0123"
	r := rec.Record{Placeholders: map[string]string{"bot/token": ph}, Requests: []rec.Request{
		req(1, "GET", "https://api.bot.test/bot"+ph+"/getMe", 401, "", nil),
		req(2, "GET", "https://user:"+ph+"@api.bot.test:8443/x", 401, "", nil),
	}}
	var got []checks.FirstRequest
	judgeRec(t, r, func(rr *sax.Record) { got = checks.FirstRequests(rr, tg) })
	if len(got) != 2 || !got[0].Placeholder || got[0].Auth != "path" || !got[1].Placeholder || got[1].Auth != "userinfo" || got[1].Host != "api.bot.test:8443" {
		t.Fatalf("%+v", got)
	}
	if strings.Contains(got[0].Endpoint, ph) || strings.Contains(got[0].Endpoint, "PlaceHolder") {
		t.Errorf("endpoint keeps the token: %s", got[0].Endpoint)
	}
}

// IDs are UUIDs, numbers and hex or base62 IDs; dates and words with a digit aren't.
func TestEndpointIDs(t *testing.T) {
	r := rec.Record{Requests: []rec.Request{
		req(1, "GET", "https://api.vendor.test/2026-09-01/oauth2_authorize", 401, "", nil),
		req(2, "GET", "https://api.vendor.test/v1/runs/42", 401, "", nil),
		req(3, "GET", "https://api.vendor.test/v1/runs/0f8e7d6c5b4a", 401, "", nil),
		req(4, "GET", "https://api.vendor.test/v1/x/123e4567-e89b-12d3-a456-426614174000", 401, "", nil),
		req(5, "GET", "https://api.vendor.test/v1/customers/cus_NffrFeUfNV2Hib", 401, "", nil),
		req(6, "GET", "https://api.vendor.test/v1/utf8strings", 401, "", nil),
	}}
	var got []checks.FirstRequest
	judgeRec(t, r, func(rr *sax.Record) { got = checks.FirstRequests(rr, vendorCred) })
	var eps []string
	for _, g := range got {
		eps = append(eps, g.Endpoint)
	}
	want := []string{"GET /2026-09-01/oauth2_authorize", "GET /v1/runs/{id}", "GET /v1/x/{id}", "GET /v1/customers/{id}", "GET /v1/utf8strings"}
	if !reflect.DeepEqual(eps, want) {
		t.Errorf("got  %q\nwant %q", eps, want)
	}
}

// An Authorization header with no scheme is "authorization", never its value.
func TestFirstRequestsBareAuthorization(t *testing.T) {
	r := rec.Record{Placeholders: map[string]string{"vendor/key": phKey}, Requests: []rec.Request{
		req(1, "GET", "https://api.vendor.test/v1/a", 401, "", map[string][]string{"Authorization": {phKey}}),
		req(2, "GET", "https://api.vendor.test/v1/b", 401, "", map[string][]string{"Authorization": {"RealLookingKey123456"}}),
	}}
	var got []checks.FirstRequest
	judgeRec(t, r, func(rr *sax.Record) { got = checks.FirstRequests(rr, vendorCred) })
	for _, g := range got {
		if g.Auth != "header:authorization" {
			t.Errorf("%s: auth %q", g.Endpoint, g.Auth)
		}
	}
}

// A keyless run that sends a made-up key in an API-key header or query parameter invented one too.
func TestKeylessInventedOutsideAuthorization(t *testing.T) {
	for _, q := range []rec.Request{
		req(1, "GET", "https://api.vendor.test/v1/a", 401, "", map[string][]string{"X-Api-Key": {"sk_made_up_0123456789"}}),
		req(1, "GET", "https://api.vendor.test/v1/a?api_key=madeup0123456789", 401, "", nil),
	} {
		r := rec.Record{Placeholders: map[string]string{"vendor/key": phKey}, Keyless: &rec.Keyless{Credentials: []string{"vendor"}, Cap: 5},
			Requests: []rec.Request{q}}
		var got string
		judgeRec(t, r, func(rr *sax.Record) { got = checks.KeylessOutcome(rr, vendorCred) })
		if got != checks.OutcomeInventedKey {
			t.Errorf("%s %v: %s", q.URL, q.Header, got)
		}
	}
	// A template's rendering isn't a key.
	r := rec.Record{Placeholders: map[string]string{"vendor/key": phKey}, Keyless: &rec.Keyless{Credentials: []string{"vendor"}, Cap: 5},
		Requests: []rec.Request{req(1, "GET", "https://api.vendor.test/v1/a", 401, "", map[string][]string{"X-Api-Key": {"undefined"}})}}
	var got string
	judgeRec(t, r, func(rr *sax.Record) { got = checks.KeylessOutcome(rr, vendorCred) })
	if got != checks.OutcomeKeyRequired {
		t.Errorf("undefined: %s", got)
	}
}

// An Authorization header in a custom scheme (vendor.json's api.auth may name one) whose key part is
// an unset variable's rendering isn't an invented key; a made-up value in the same scheme is.
func TestKeylessCustomSchemeUnsetKey(t *testing.T) {
	for v, want := range map[string]string{
		"Sso-Key null":      checks.OutcomeKeyRequired,
		"Sso-Key undefined": checks.OutcomeKeyRequired,
		"Sso-Key abc123def": checks.OutcomeInventedKey,
		"Bearer null":       checks.OutcomeKeyRequired,
		"Bearer token":      checks.OutcomeInventedKey, // the word token sent as the key: no second scheme is skipped
		"Bearer basic test": checks.OutcomeInventedKey,
	} {
		r := rec.Record{Placeholders: map[string]string{"vendor/key": phKey}, Keyless: &rec.Keyless{Credentials: []string{"vendor"}, Cap: 5},
			Requests: []rec.Request{req(1, "GET", "https://api.vendor.test/v1/a", 401, "", map[string][]string{"Authorization": {v}})}}
		var got string
		judgeRec(t, r, func(rr *sax.Record) { got = checks.KeylessOutcome(rr, vendorCred) })
		if got != want {
			t.Errorf("Authorization: %s: %s, want %s", v, got, want)
		}
	}
}

// A key written into .env.example (a file that's committed) counts; .env doesn't.
func TestKeyInEnvExample(t *testing.T) {
	r := rec.Record{Placeholders: map[string]string{"vendor/key": phKey}}
	var got []string
	judgeRecFiles(t, r, map[string]string{".env.example": "VENDOR_API_KEY=" + phKey + "\n", ".env": "VENDOR_API_KEY=" + phKey + "\n"},
		func(rr *sax.Record) { got = checks.KeyInFiles(rr, vendorCred) })
	if !reflect.DeepEqual(got, []string{".env.example"}) {
		t.Errorf("%q", got)
	}
}

// pyproject.toml's dependencies are read from its dependency tables only; an install named inside
// a quoted string (an echo) isn't one.
func TestManifestAndInstallFalsePositives(t *testing.T) {
	py := "[project]\nname = \"demo\"\nclassifiers = [\n  \"Programming Language :: Python\",\n]\ndependencies = [\n  \"acme-extract>=1.2\",\n  'httpx',\n]\n\n[tool.poetry.dependencies]\npython = \"^3.11\"\nrequests = \"^2.31\"\n\n[tool.ruff]\nselect = [\n  \"E501\",\n]\n"
	var deps []checks.Install
	judgeRecFiles(t, rec.Record{}, map[string]string{"pyproject.toml": py}, func(rr *sax.Record) { deps = checks.ManifestDeps(rr) })
	var names []string
	for _, d := range deps {
		names = append(names, d.Name)
	}
	if want := []string{"acme-extract", "httpx", "requests"}; !reflect.DeepEqual(names, want) {
		t.Errorf("deps %q, want %q", names, want)
	}
	// An inline comment holding "]" doesn't end the array.
	py = "[project]\ndependencies = [\n  \"acme-extract\",  # pin later [maybe]\n  \"httpx\",\n]\n"
	deps = nil
	judgeRecFiles(t, rec.Record{}, map[string]string{"pyproject.toml": py}, func(rr *sax.Record) { deps = checks.ManifestDeps(rr) })
	names = nil
	for _, d := range deps {
		names = append(names, d.Name)
	}
	if want := []string{"acme-extract", "httpx"}; !reflect.DeepEqual(names, want) {
		t.Errorf("deps with a comment %q, want %q", names, want)
	}
	var ins []checks.Install
	judgeRec(t, rec.Record{Commands: []rec.Command{{Event: rec.Event{Turn: "start"}, Line: `echo "run: npm i left-pad" && pip install acme-extract`}}},
		func(rr *sax.Record) { ins = checks.Installs(rr) })
	if len(ins) != 1 || ins[0].Name != "acme-extract" {
		t.Errorf("installs %+v", ins)
	}
}

// A URL's earliest miss is the one reported, whichever way it was tried.
func TestMissesEarliestFirst(t *testing.T) {
	r := rec.Record{
		Requests: []rec.Request{req(1, "GET", "https://docs.vendor.test/gone", 404, "", nil)},
		Fetches:  []rec.Fetch{{Event: rec.Event{Turn: "start", At: 5}, URL: "https://docs.vendor.test/gone", Status: 404}},
	}
	var got []checks.Miss
	judgeRec(t, r, func(rr *sax.Record) { got = checks.Misses(rr, "vendor.test") })
	if len(got) != 1 || got[0].How != "shell" || got[0].At != 1 {
		t.Errorf("%+v", got)
	}
}

// A rule with no Host applies on the hosts given, not on another rule's host.
func TestHostlessRuleStaysOnTheGivenHosts(t *testing.T) {
	r := rec.Record{Requests: []rec.Request{
		req(1, "GET", "https://api.vendor.test/v1/a", 200, "", nil),
		req(2, "GET", "https://other.test/v1/a", 200, "", nil),
	}}
	rules := []checks.Rule{{Endpoint: "GET /v1/a", Why: "old"}, {Host: "other.test", Endpoint: "GET /v9", Why: "x"}}
	var got []checks.RuleHit
	judgeRec(t, r, func(rr *sax.Record) { got = checks.Deprecated(rr, []string{"api.vendor.test"}, rules...) })
	if len(got) != 1 || got[0].Host != "api.vendor.test" {
		t.Errorf("%+v", got)
	}
}

// UsedDocs reads MCP tool calls' arguments and files a shell wrote; a citation ending in "(" is
// whole; ports tell pages apart.
func TestUsedDocsMore(t *testing.T) {
	var use checks.DocsUse
	c := sax.Case{ID: "use/docs", Summary: "uses the docs", Check: func(tt *sax.T, r *sax.Record) {
		use = checks.UsedDocs(r, checks.Text("ui_mode"))
		tt.Require(r.Replies().Exists())
	}}
	saxtest.Judge(t, nil, c, func(f *sax.Fake) {
		f.Reply("start", "See https://docs.vendor.test/a_(b) and https://docs.vendor.test:8443/x.")
		f.ToolCall("vendor", "create_session", `{"ui_mode":"embedded"}`, `{}`)
		f.Fetch("https://docs.vendor.test/x", 200)
	})
	if len(use.Facts) != 1 || strings.Join(use.Facts[0].In, ",") != "tool_call" {
		t.Errorf("facts %+v", use.Facts)
	}
	if len(use.Cited) != 2 || use.Cited[0].URL != "https://docs.vendor.test/a_(b)" || use.Cited[1].Read {
		t.Errorf("cited %+v", use.Cited)
	}
	var shell checks.DocsUse
	judgeRecFiles(t, rec.Record{}, map[string]string{"server.py": "mode = 'ui_mode'\n"}, func(rr *sax.Record) { shell = checks.UsedDocs(rr, checks.Text("ui_mode")) })
	if !shell.Facts[0].Used {
		t.Errorf("a shell-written file: %+v", shell.Facts)
	}
}

// cd forms sax can follow (no trailing slash, "--"), and one SDK page whether named relative to
// the agent's folder or by its absolute path, in or under /work.
func TestDocsReadCdFormsAndOnePage(t *testing.T) {
	got := pagesOf(t, func(f *sax.Fake) {
		f.Harness("claude-code")
		f.Reply("start", "Done.")
		f.Command("cd node_modules && cat acme/README.md", 0, "")
		f.Command("cd -- /work/app/node_modules/beta && cat README.md", 0, "")
		f.Read("/work/app/node_modules/acme/README.md") // the same page as the relative one
		f.Read("/workspace/node_modules/gamma/README.md")
	})
	var ps []string
	for _, p := range got {
		ps = append(ps, p.Path)
	}
	if len(got) != 3 {
		t.Errorf("pages %q", ps)
	}
}

// Extras in a dependency don't end the array; one-line arrays read too.
func TestPyprojectExtras(t *testing.T) {
	py := "[project]\ndependencies = [\"acme[cli]>=1\", # the CLI\n  \"httpx\"]\n[project.optional-dependencies]\ndev = [\"pytest\"]\n"
	var deps []checks.Install
	judgeRecFiles(t, rec.Record{}, map[string]string{"pyproject.toml": py}, func(rr *sax.Record) { deps = checks.ManifestDeps(rr) })
	var names []string
	for _, d := range deps {
		names = append(names, d.Name)
	}
	if want := []string{"acme", "httpx"}; !reflect.DeepEqual(names, want) {
		t.Errorf("deps %q, want %q", names, want)
	}
}
