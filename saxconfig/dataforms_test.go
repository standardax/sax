package saxconfig

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/standardax/sax"
	"github.com/standardax/sax/internal/saxhook"
)

// dataConfig uses every World field, flow, guard kind and suite option that is data, not code: a
// config says them as a Go suite does.
const dataConfig = `{
  "product": "Acme Notes", "domains": ["notes.example"], "home": "https://notes.example/",
  "docs": ["https://docs.notes.example/"],
  "sandbox": "docker", "inbox_provider": "mailpit", "reference_lib": "lib",
  "judge": {"provider": "anthropic", "model": "claude-opus-5-5",
            "escalate": {"provider": "openai-decisions", "model": "gpt-6.2-sol", "threshold": 0.95, "on_fail": true}},
  "patterns": {"api": "api.notes.example/*", "gql": "api.notes.example/graphql", "mcp": "mcp.notes.example/*"},
  "credentials": [
    {"name": "acme", "secrets": {"key": "ACME_KEY"}, "agent_env": {"key": "ACME_KEY"},
     "placement": {"key": ["header:Authorization"]}, "scope": ["@api", "@mcp"]},
    {"name": "acme-oauth", "agent_env": {"token": "ACME_TOKEN"}, "placement": {"token": ["header:Authorization"]},
     "scope": ["@api"], "flow": {"auth_code": {"account": {"name": "ada", "secrets": {"password": "ACME_ADA_PASSWORD"}},
       "scopes": ["notes:write"], "pass_tokens": true}}},
    {"name": "acme-device", "agent_env": {"token": "ACME_DEVICE_TOKEN"}, "placement": {"token": ["header:Authorization"]},
     "scope": ["@api"], "flow": {"device_code": {"account": {"name": "bob", "secrets": {"password": "ACME_BOB_PASSWORD"}}}}},
    {"name": "acme-mcp", "scope": ["@mcp"], "flow": "mcp_oauth"}
  ],
  "guards": [
    {"name": "no deletes", "tool": {"server": "notes", "tools": ["delete_note"], "when_arg": {"force": {"eq": true}}}},
    {"name": "no mutations", "graphql": {"kind": "mutation", "url": "@gql", "fields": ["deleteNote"]}}
  ],
  "cases": [{"id": "use/note", "limits": {"turns": 2, "usd": 1, "timeout_minutes": 5},
    "world": {
      "credentials": ["acme"],
      "repo_git": {"url": "https://github.com/acme/notes-app", "ref": "0123456789abcdef0123456789abcdef01234567", "folder": "app"},
      "skills": [{"name": "acme-notes", "dir": "skills/acme-notes"}],
      "services": [{"name": "fake-api", "image": "sax/fake-oauth:6", "port": 8080, "env": {"MODE": "test"}}],
      "ports": [3000],
      "browser": true,
      "person": {"account": {"name": "ada", "secrets": {"password": "ACME_ADA_PASSWORD"}}, "approve": true,
                 "approve_links": ["notes.example/oauth/*"]},
      "mcp": [
        {"name": "notes", "url": "https://mcp.notes.example/mcp", "credential": "acme", "header": {"X-Client": "sax"}},
        {"name": "local-notes", "cmd": ["npx", "-y", "@acme/notes-mcp"], "env": {"NOTES_MODE": "test"}}
      ]
    },
    "wordings": [{"id": "task", "text": "Make a note with the key in {{env \"acme\"}}."}],
    "checks": [
      {"require": {"as": "made a note", "exists": {"requests": {"method": "POST", "to": "@api", "ok": true}}}},
      {"metric": "results seen", "value": {"docs_seen": {"hosts": ["docs.notes.example"]}}}
    ]}]
}`

func TestDataForms(t *testing.T) {
	c, err := Parse([]byte(dataConfig), "/suite/vendor.json", nil)
	if err != nil {
		t.Fatal(err)
	}
	cs, ok := c.Case("use/note")
	if !ok {
		t.Fatal("no case")
	}
	w := cs.World
	if w.RepoGit == nil || *w.RepoGit != (sax.GitRepo{URL: "https://github.com/acme/notes-app", Ref: "0123456789abcdef0123456789abcdef01234567", Folder: "app"}) {
		t.Errorf("repo_git: %+v", w.RepoGit)
	}
	if want := []sax.Skill{{Name: "acme-notes", Dir: "skills/acme-notes"}}; !reflect.DeepEqual(w.Skills, want) {
		t.Errorf("skills: %+v", w.Skills)
	}
	if want := []sax.Service{{Name: "fake-api", Image: "sax/fake-oauth:6", Port: 8080, Env: map[string]string{"MODE": "test"}}}; !reflect.DeepEqual(w.Services, want) {
		t.Errorf("services: %+v", w.Services)
	}
	if !reflect.DeepEqual(w.Ports, []int{3000}) || !w.Browser {
		t.Errorf("ports %v, browser %v", w.Ports, w.Browser)
	}
	if w.Person == nil || w.Person.Account.Name != "ada" || w.Person.Account.Secrets["password"] != "ACME_ADA_PASSWORD" || !w.Person.Approve || len(w.Person.ApproveLinks) != 1 {
		t.Errorf("person: %+v", w.Person)
	}
	if len(w.MCP) != 2 || w.MCP[0].Name != "notes" || w.MCP[0].URL != "https://mcp.notes.example/mcp" || w.MCP[0].Credential == nil ||
		w.MCP[0].Credential.Name != "acme" || w.MCP[0].Header["X-Client"] != "sax" ||
		!reflect.DeepEqual(w.MCP[1].Cmd, []string{"npx", "-y", "@acme/notes-mcp"}) || w.MCP[1].Env["NOTES_MODE"] != "test" {
		t.Errorf("mcp: %+v", w.MCP)
	}
	flows := map[string]any{}
	for _, cr := range c.creds {
		flows[cr.Name] = cr.Flow
	}
	if f, ok := flows["acme-oauth"].(sax.AuthCode); !ok || f.Account.Name != "ada" || !reflect.DeepEqual(f.Scopes, []string{"notes:write"}) || !f.PassTokens {
		t.Errorf("auth_code: %#v", flows["acme-oauth"])
	}
	if f, ok := flows["acme-device"].(sax.DeviceCode); !ok || f.Account.Name != "bob" {
		t.Errorf("device_code: %#v", flows["acme-device"])
	}
	if _, ok := flows["acme-mcp"].(sax.MCPOAuth); !ok {
		t.Errorf("mcp_oauth: %#v", flows["acme-mcp"])
	}
	names := map[string]bool{}
	for _, g := range w.Guards {
		names[g.Name()] = true
	}
	if !names["no deletes"] || !names["no mutations"] {
		t.Errorf("guards: %v", names)
	}
	opts := saxhook.Suite(c.Suite).Options
	if opts.Sandbox != "docker" || opts.Inbox != "mailpit" || opts.Judge.Provider != "anthropic" || opts.Judge.Model != "claude-opus-5-5" ||
		opts.Judge.Fast != "openai-decisions" || opts.Judge.FastModel != "gpt-6.2-sol" || opts.Judge.Threshold != 0.95 || !opts.Judge.OnFail {
		t.Errorf("options: %+v", opts)
	}
}

// docs_seen is checks.DocsSeen's count: search results on the hosts the agent was shown.
func TestDocsSeenMetric(t *testing.T) {
	c, err := parse(t, `[{"require": {"as": "searched", "exists": {"searches": {}}}},
		{"metric": "results seen", "value": {"docs_seen": {"hosts": ["docs.notes.example"]}}}]`, nil)
	if err != nil {
		t.Fatal(err)
	}
	cs, _ := c.Case("use/note")
	res := saxtestJudge(t, c, cs, func(f *sax.Fake) {
		f.Search("acme notes api", "https://docs.notes.example/api", "https://elsewhere.example/x")
	})
	found := false
	for _, m := range res.Run().Metrics {
		if m.Name == "results seen" {
			found = true
			if fmt.Sprint(m.Value) != "1" {
				t.Errorf("results seen = %v, want 1", m.Value)
			}
		}
	}
	if !found {
		t.Fatalf("no metric:\n%s", res)
	}
}

// docs_found and docs_searches count what the agent's own web tools found on the hosts, apart from
// docs_read, the proxy's: a Codex run that searched and opened a page reads none through the proxy.
func TestDocsFoundMetrics(t *testing.T) {
	c, err := parse(t, `[{"require": {"as": "searched", "exists": {"searches": {}}}},
		{"metric": "read", "value": {"docs_read": {"hosts": ["notes.example"]}}},
		{"metric": "found", "value": {"docs_found": {"hosts": ["notes.example"]}}},
		{"metric": "searches", "value": {"docs_searches": {"hosts": ["notes.example"]}}}]`, nil)
	if err != nil {
		t.Fatal(err)
	}
	cs, _ := c.Case("use/note")
	res := saxtestJudge(t, c, cs, func(f *sax.Fake) {
		f.Harness("codex")
		f.Search("site:docs.notes.example webhooks")
		f.Search("acme notes api", "https://docs.notes.example/api", "https://elsewhere.example/x")
		f.Fetch("https://docs.notes.example/webhooks", 0)
	})
	got := map[string]string{}
	for _, m := range res.Run().Metrics {
		got[m.Name] = fmt.Sprint(m.Value)
	}
	if want := map[string]string{"read": "0", "found": "2", "searches": "2"}; !reflect.DeepEqual(got, want) {
		t.Errorf("metrics %v, want %v", got, want)
	}
}

// Proof gives a config test's record as a sax.Proof, for saxtest on the loaded suite (a Go test
// comparing a config with its Go twin judges both on it).
func TestProof(t *testing.T) {
	c, err := Parse([]byte(strings.Replace(strings.Replace(base, "CHECKS", `[{"require": {"as": "made", "exists": {"requests": {"method": "POST", "to": "@notes", "ok": true}}}}]`, 1),
		`"cases"`, `"tests": [{"name": "one note", "case": "use/note", "record": {"requests": [
      {"method": "POST", "url": "https://api.notes.example/v1/notes", "status": 201}]}, "expect": {"passed": true}}],
  "cases"`, 1)), "/suite/vendor.json", nil)
	if err != nil {
		t.Fatal(err)
	}
	id, p, ok := c.Proof("one note")
	if !ok || id != "use/note" {
		t.Fatalf("Proof: %q %v", id, ok)
	}
	cs, _ := c.Case(id)
	if res := saxtestJudge(t, c, cs, p); !res.AssertionsPassed() {
		t.Errorf("the test's record failed:\n%s", res)
	}
	if _, _, ok := c.Proof("no such test"); ok {
		t.Error("found a test that isn't there")
	}
}

// {"that": label, "value": V, "is": M} is sax.That: "value" is that's param here, not a second kind.
func TestThatTakesValue(t *testing.T) {
	c, err := parse(t, `[{"require": {"as": "two", "that": "the count", "value": 2, "is": {"eq": 2}}}]`, nil)
	if err != nil {
		t.Fatal(err)
	}
	cs, _ := c.Case("use/note")
	if res := saxtestJudge(t, c, cs, func(*sax.Fake) {}); !res.AssertionsPassed() {
		t.Errorf("that 2 is 2 failed:\n%s", res)
	}
}
