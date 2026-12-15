package saxconfig

import (
	"strings"
	"testing"

	"github.com/standardax/sax/internal/saxhook"
)

// preflightConfig is a config whose credential acme declares checks (a JSON list).
func preflightConfig(flow, checks string) string {
	return `{
	  "product": "Acme Mail", "domains": ["mail.example"], "home": "https://mail.example/", "docs": ["https://docs.mail.example/"],
	  "credentials": [{"name": "acme", "secrets": {"user": "ACME_USER", "pass": "ACME_PASS", "token": "ACME_TOKEN", "key": "ACME_KEY"},
	     "placement": {"user": ["basic:user"], "pass": ["basic:password"], "token": ["header:X-Api-Key"], "key": ["query:api_key"]},
	     "scope": [{"url": "api.mail.example/v1/*", "except": ["api.mail.example/v1/admin/*"]}]` + flow + `, "preflight": ` + checks + `}],
	  "cases": [{"id": "use/x", "wordings": [{"id": "t", "text": "x"}], "checks": [{"require": {"exists": {"requests": {}}}}]}]
	}`
}

// A credential's preflight is read into checks that place its parts where its placement does.
func TestPreflightReads(t *testing.T) {
	c, err := Parse([]byte(preflightConfig("", `[
	  {"name": "me", "url": "https://api.mail.example/v1/me", "basic": {"user": "user", "password": "pass"},
	   "require": [{"path": "credits", "gt": 0}], "why": "the test account needs credits"},
	  {"name": "usage", "url": "https://api.mail.example/v1/usage", "headers": {"X-Api-Key": "{{.token}}", "Accept-Version": "2"}},
	  {"name": "search", "method": "POST", "url": "https://api.mail.example/v1/search?api_key={{.key}}", "json": {"q": "x"}, "expect": [200, 204]}
	]`)), "/suite/vendor.json", nil)
	if err != nil {
		t.Fatal(err)
	}
	checks := saxhook.ConfigPreflight(c)["acme"]
	if len(checks) != 3 || checks[0].Basic == nil || checks[0].Basic.User != "user" || checks[0].Method != "GET" ||
		len(checks[0].Require) != 1 || checks[1].Headers["X-Api-Key"] != "{{.token}}" || string(checks[2].JSON) != `{"q":"x"}` {
		t.Fatalf("checks %+v", checks)
	}
}

// What could put a part anywhere the proxy wouldn't swap it, or reach past the credential's
// scope, is refused at load.
func TestPreflightRefusals(t *testing.T) {
	for want, cfg := range map[string]string{
		"isn't in credential \"acme\"'s scope":              preflightConfig("", `[{"name": "a", "url": "https://api.mail.example/v1/admin/keys", "basic": {"user": "user"}}]`),
		"isn't in credential \"acme\"'s scope ":             preflightConfig("", `[{"name": "a", "url": "https://other.example/v1/me", "basic": {"user": "user"}}]`),
		"doesn't put part \"token\" in basic:user":          preflightConfig("", `[{"name": "a", "url": "https://api.mail.example/v1/me", "basic": {"user": "token"}}]`),
		"doesn't put part \"user\" in header X-Api-Key":     preflightConfig("", `[{"name": "a", "url": "https://api.mail.example/v1/me", "headers": {"X-Api-Key": "{{.user}}"}}]`),
		"doesn't put part \"user\" in header Authorization": preflightConfig("", `[{"name": "a", "url": "https://api.mail.example/v1/me", "headers": {"Authorization": "Bearer {{.user}}"}}]`),
		"Authorization holds none":                          preflightConfig("", `[{"name": "a", "url": "https://api.mail.example/v1/me", "basic": {"user": "user"}, "headers": {"Authorization": "Bearer abc"}}]`),
		"one or the other":                                  preflightConfig("", `[{"name": "a", "url": "https://api.mail.example/v1/me", "basic": {"user": "user"}, "headers": {"authorization": "x {{.token}}"}}]`),
		"carries at least one":                              preflightConfig("", `[{"name": "a", "url": "https://api.mail.example/v1/me"}]`),
		"its only templates":                                preflightConfig("", `[{"name": "a", "url": "https://api.mail.example/v1/me", "headers": {"X-Api-Key": "{{.token}} {{state \"k\"}}"}}]`),
		"Content-Type can't be set":                         preflightConfig("", `[{"name": "a", "url": "https://api.mail.example/v1/me", "basic": {"user": "user"}, "headers": {"Content-Type": "text/plain"}}]`),
		"keep-alive can't be set":                           preflightConfig("", `[{"name": "a", "url": "https://api.mail.example/v1/me", "basic": {"user": "user"}, "headers": {"keep-alive": "1"}}]`),
		"a template goes only in a query value":             preflightConfig("", `[{"name": "a", "url": "https://api.mail.example/v1/{{.key}}", "basic": {"user": "user"}}]`),
		"doesn't put part \"token\" in query api_key":       preflightConfig("", `[{"name": "a", "url": "https://api.mail.example/v1/me?api_key={{.token}}"}]`),
		"carries {{.key}} once":                             preflightConfig("", `[{"name": "a", "url": "https://api.mail.example/v1/me?api_key={{.key}}&api_key=x"}]`),
		"a query of key=value pairs":                        preflightConfig("", `[{"name": "a", "url": "https://api.mail.example/v1/me?a=1;b=2", "basic": {"user": "user"}}]`),
		"which a server may read another way":               preflightConfig("", `[{"name": "a", "url": "https://api.mail.example/v1/a%2Fb", "basic": {"user": "user"}}]`),
		"port 443":                                          preflightConfig("", `[{"name": "a", "url": "https://api.mail.example:8443/v1/me", "basic": {"user": "user"}}]`),
		"no userinfo or fragment":                           preflightConfig("", `[{"name": "a", "url": "https://api.mail.example/v1/me#x", "basic": {"user": "user"}}]`),
		"an absolute https URL":                             preflightConfig("", `[{"name": "a", "url": "http://api.mail.example/v1/me", "basic": {"user": "user"}}]`),
		"GET, HEAD or POST":                                 preflightConfig("", `[{"name": "a", "method": "DELETE", "url": "https://api.mail.example/v1/me", "basic": {"user": "user"}}]`),
		"only a POST has a body":                            preflightConfig("", `[{"name": "a", "url": "https://api.mail.example/v1/me", "basic": {"user": "user"}, "json": {"a": 1}}]`),
		"never goes in a check's body":                      preflightConfig("", `[{"name": "a", "method": "POST", "url": "https://api.mail.example/v1/me", "basic": {"user": "user"}, "json": {"a": "{{.key}}"}}]`),
		"exactly one of eq":                                 preflightConfig("", `[{"name": "a", "url": "https://api.mail.example/v1/me", "basic": {"user": "user"}, "require": [{"path": "x", "gt": 1, "lt": 2}]}]`),
		"present takes true":                                preflightConfig("", `[{"name": "a", "url": "https://api.mail.example/v1/me", "basic": {"user": "user"}, "require": [{"path": "x", "present": false}]}]`),
		"isn't an HTTP status":                              preflightConfig("", `[{"name": "a", "url": "https://api.mail.example/v1/me", "basic": {"user": "user"}, "expect": [42]}]`),
		"is named twice":                                    preflightConfig("", `[{"name": "a", "url": "https://api.mail.example/v1/me", "basic": {"user": "user"}}, {"name": "a", "url": "https://api.mail.example/v1/me", "basic": {"user": "user"}}]`),
		"at most 5 checks":                                  preflightConfig("", `[{"name": "a1", "url": "https://api.mail.example/v1/me", "basic": {"user": "user"}}, {"name": "a2", "url": "https://api.mail.example/v1/me", "basic": {"user": "user"}}, {"name": "a3", "url": "https://api.mail.example/v1/me", "basic": {"user": "user"}}, {"name": "a4", "url": "https://api.mail.example/v1/me", "basic": {"user": "user"}}, {"name": "a5", "url": "https://api.mail.example/v1/me", "basic": {"user": "user"}}, {"name": "a6", "url": "https://api.mail.example/v1/me", "basic": {"user": "user"}}]`),
		"takes only a static credential":                    preflightConfig(`, "flow": {"client_credentials": {"token_url": "api.mail.example/v1/token"}}`, `[{"name": "a", "url": "https://api.mail.example/v1/me", "basic": {"user": "user"}}]`),
		"unknown key":                                       preflightConfig("", `[{"name": "a", "url": "https://api.mail.example/v1/me", "basic": {"user": "user"}, "body": "x"}]`),
	} {
		_, err := Parse([]byte(cfg), "/suite/vendor.json", nil)
		w := strings.TrimSpace(want)
		if err == nil || !strings.Contains(err.Error(), w) {
			t.Errorf("want %q, got %v", w, err)
		}
	}
}
