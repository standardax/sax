package saxconfig

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// v1Ready is a config suite with a credential's refusals and a case's ready, as fragments.
func v1Ready(refusals, ready string) []byte {
	cred := `{"name": "token", "secrets": {"token": "ACME_TEST_TOKEN"}, "agent_env": {"token": "ACME_TOKEN"},
	     "placement": {"token": ["header:X-Env-Key"]}, "scope": ["edge.mail.example/*"]` + refusals + `}`
	return []byte(`{
	  "product": "Acme Mail", "domains": ["mail.example"], "home": "https://mail.example/", "docs": ["https://docs.mail.example/"],
	  "credentials": [` + cred + `],
	  "cases": [{"id": "use/x", "wordings": [{"id": "t", "text": "x"}], "checks": [{"require": {"exists": {"requests": {}}}}]` + ready + `}]
	}`)
}

const v1Refusal = `, "refusals": [{"methods": ["GET", "POST"], "host": "edge.mail.example", "paths": ["/api/v1/flags"], "status": 404,
	"body_empty": true, "placement": "header:X-Env-Key", "why": "the docs: an unknown environment key is a 404"}]`

func TestV1ReadyAndRefusals(t *testing.T) {
	c, err := Parse(v1Ready(v1Refusal, `, "ready": {"docs": ["https://docs.mail.example/flags"], "request": {"endpoint": "GET /api/v1/flags", "auth": "header:x-env-key"}}`),
		"/suite/vendor.json", nil)
	if err != nil {
		t.Fatal(err)
	}
	cs := c.cases["use/x"]
	if cs.Ready == nil || cs.Ready.Request.Endpoints[0] != "GET /api/v1/flags" || cs.ReadyOff {
		t.Errorf("ready %+v", cs.Ready)
	}
	if len(cs.World.Credentials) != 1 || len(cs.World.Credentials[0].Refusals) != 1 || cs.World.Credentials[0].Refusals[0].Methods[1] != "POST" {
		t.Errorf("credentials %+v", cs.World.Credentials)
	}
	off, err := Parse(v1Ready("", `, "ready": false`), "/suite/vendor.json", nil)
	if err != nil || !off.cases["use/x"].ReadyOff || off.cases["use/x"].Ready != nil {
		t.Errorf("ready false: %v", err)
	}
	plain, err := Parse(v1Ready("", ""), "/suite/vendor.json", nil)
	if err != nil || plain.cases["use/x"].Ready != nil || plain.cases["use/x"].ReadyOff || plain.cases["use/x"].World.Credentials[0].Refusals != nil {
		t.Errorf("neither: %v", err)
	}
}

func TestV1ReadyAndRefusalsRefused(t *testing.T) {
	for _, c := range []struct {
		name, refusals, ready, want string
	}{
		{"refusal off the scope", strings.Replace(v1Refusal, `"host": "edge.mail.example"`, `"host": "api.other.example"`, 1), "", "/credentials/0/refusals/0"},
		{"refusal placement", strings.Replace(v1Refusal, `"placement": "header:X-Env-Key"`, `"placement": "query:key"`, 1), "", "never takes its key in"},
		{"refusal status", strings.Replace(v1Refusal, `404`, `500`, 1), "", "isn't a 4xx"},
		{"refusal unknown key", strings.Replace(v1Refusal, `"why"`, `"reason"`, 1), "", `unknown key "reason" in refusal`},
		{"refusal methods as a string", strings.Replace(v1Refusal, `["GET", "POST"]`, `"GET"`, 1), "", "methods"},
		{"refusals not a list", `, "refusals": {}`, "", "want a list of refusals"},
		{"ready true", "", `, "ready": true`, "want false"},
		{"ready {}", "", `, "ready": {}`, "declare docs"},
		{"ready unknown key", "", `, "ready": {"doc": []}`, `unknown key "doc" in case ready`},
		{"ready request unknown key", "", `, "ready": {"request": {"method": "GET"}}`, `unknown key "method" in ready request`},
		{"ready bad endpoint", "", `, "ready": {"request": {"endpoint": "flags"}}`, "METHOD /path"},
		{"ready giving no key", "", `, "ready": false, "drive": {"start": {"give": []}}`, "gives it none"},
	} {
		_, err := Parse(v1Ready(c.refusals, c.ready), "/suite/vendor.json", nil)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want an error naming %q", c.name, err, c.want)
		}
	}
}

const v2ReadyBase = `version: 2
product: Acme Mail
domains: [acme-mail.example]
docs: [https://acme-mail.example/docs]
`

func openV2(t *testing.T, cfg string) (*Config, error) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "sax.yaml"), []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	return Open(filepath.Join(dir, "sax.yaml"), nil)
}

func TestV2ReadyAndRefusals(t *testing.T) {
	c, err := openV2(t, v2ReadyBase+`api:
  base: https://api.acme-mail.example
  auth: header:X-Api-Key
  key: K
  secret: S
  class: test
  refusals:
    - {methods: [GET], host: api.acme-mail.example, paths: [/v1/flags], status: 404, body_empty: true, placement: header:X-Api-Key, why: the docs say so}
keys:
  - {name: hooks, role: agent, class: test, secrets: {key: HOOKS}, agent_env: {key: HOOKS_KEY}, placement: {key: ['header:X-Hook-Key']}, scope: ['hooks.acme-mail.example/*'],
     refusals: [{methods: [POST], host: hooks.acme-mail.example, paths: [/v1/hooks], status: 422, body_pattern: 'unknown hook key', placement: header:X-Hook-Key, why: the docs}]}
cases:
  - id: a
    docs: [https://acme-mail.example/d]
    keys: [hooks, key]
    task: Register a hook.
    ready:
      docs: [https://acme-mail.example/docs/hooks]
      request: {endpoint: POST /v1/hooks, fields: [url, 2048]}
      sdk: [acme-mail]
    verify:
      - calls: POST /v1/hooks
        body: {id: {regex: '^h'}}
  - id: b
    docs: [https://acme-mail.example/d]
    task: Send one.
    ready: false
    verify:
      - calls: POST /emails
        body: {id: {regex: '^e'}}
`)
	if err != nil {
		t.Fatal(err)
	}
	a := c.cases["a"]
	if a.Ready == nil || a.Ready.Request.Endpoints[0] != "POST /v1/hooks" || a.Ready.Request.Fields[1] != "2048" || a.Ready.SDK[0] != "acme-mail" {
		t.Errorf("case a's ready: %+v", a.Ready)
	}
	got := map[string]int{}
	for _, cr := range a.World.Credentials {
		got[cr.Name] = len(cr.Refusals)
	}
	if got["key"] != 1 || got["hooks"] != 1 {
		t.Errorf("refusals by credential: %v", got)
	}
	if b := c.cases["b"]; !b.ReadyOff || b.Ready != nil {
		t.Errorf("case b: ready off %v", b.ReadyOff)
	}
}

func TestV2ReadyRefused(t *testing.T) {
	api := "api: {base: 'https://api.acme-mail.example', key: K, secret: S, class: test}\n"
	kase := func(ready string) string {
		return "cases:\n  - id: a\n    docs: [https://acme-mail.example/d]\n    task: x\n    ready: " + ready + "\n    verify:\n      - calls: POST /emails\n        body: {id: {regex: '^e'}}\n"
	}
	for _, c := range []struct{ name, cfg, want string }{
		{"ready true", api + kase("true"), "V-TYPE"},
		{"ready {}", api + kase("{}"), "declares nothing"},
		{"ready unknown key", api + kase("{doc: [x]}"), "isn't a key of"},
		{"ready request unknown key", api + kase("{request: {method: GET}}"), "isn't a key of"},
		{"ready bad endpoint", api + kase("{request: {endpoint: emails}}"), "METHOD /path"},
		{"api refusals without a key", "api:\n  base: https://api.acme-mail.example\n  refusals: [{methods: [GET], host: api.acme-mail.example, paths: [/x], status: 404, body_empty: true, placement: header:Authorization, why: w}]\n" +
			"keys:\n  - {name: k2, role: agent, class: test, secrets: {key: K2}, agent_env: {key: K2}, placement: {key: ['header:Authorization']}, scope: ['api.acme-mail.example/*']}\n" +
			"cases:\n  - id: a\n    docs: [https://acme-mail.example/d]\n    keys: [k2]\n    task: x\n    verify:\n      - calls: POST /emails\n        body: {id: {regex: '^e'}}\n", "api.refusals"},
		{"a refusal off the key's hosts", "api:\n  base: https://api.acme-mail.example\n  key: K\n  secret: S\n  class: test\n  refusals: [{methods: [GET], host: edge.other.example, paths: [/x], status: 404, body_empty: true, placement: header:Authorization, why: w}]\n" + kase("false"),
			"isn't one of the credential's hosts"},
	} {
		_, err := openV2(t, v2ReadyBase+c.cfg)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want an error naming %q", c.name, err, c.want)
		}
	}
}
