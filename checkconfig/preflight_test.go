package checkconfig

import (
	"strings"
	"testing"
)

const preflightBase = `{"product": "Acme", "domains": ["acme.example"], "home": "https://acme.example/", "docs": ["https://docs.acme.example/"],
 "api": {"base": "https://api.acme.example/v2", "auth": ["bearer"]},
 "guards": [{"name": "account endpoints", "method": "*", "urls": ["api.acme.example/v2/account/*"]}],
 "credential": {"env": "ACME_API_KEY", "secret": "ACME_TEST_KEY", "example": "acme_sk_0123456789abcdef0123456789abcdef", "preflight": PF}}`

func preflightConfig(t *testing.T, pf string) error {
	t.Helper()
	c, err := Decode([]byte(strings.Replace(preflightBase, "PF", pf, 1)))
	if err != nil {
		return err
	}
	return c.Validate()
}

func TestPreflightValidates(t *testing.T) {
	for _, pf := range []string{
		`[]`,
		`[{"name": "credits", "url": "https://api.acme.example/v2/usage?limit=1", "expect": [200], "require": [{"path": "credits", "gt": 0}, {"path": "items.#(name==scraper)", "present": true}], "why": "needs credits"}]`,
		`[{"name": "viewer", "method": "POST", "url": "https://api.acme.example/graphql", "json": {"query": "{ viewer { id } }"}, "headers": {"Acme-Version": "2026-09-01"}, "require": [{"path": "data.viewer.id", "present": true}]}]`,
		`[{"name": "head", "method": "HEAD", "url": "https://api.acme.example/v2/me"}]`,
	} {
		if err := preflightConfig(t, pf); err != nil {
			t.Errorf("%s: %v", pf, err)
		}
	}
}

func TestPreflightRefused(t *testing.T) {
	for _, tc := range []struct{ pf, want string }{
		{`[{"name": "x", "url": "https://status.acme.example/ping"}]`, "isn't one of the key's hosts"},
		{`[{"name": "x", "url": "http://api.acme.example/v2/me"}]`, "an https URL"},
		{`[{"name": "x", "url": "https://api.acme.example:8443/v2/me"}]`, "port 443"},
		{`[{"name": "x", "url": "https://u:p@api.acme.example/v2/me"}]`, "no userinfo"},
		{`[{"name": "x", "url": "https://api.acme.example/v2/{{id}}"}]`, "template"},
		{`[{"name": "x", "url": "https://api.acme.example/v2/a%2fb"}]`, "another way"},
		{`[{"name": "x", "method": "DELETE", "url": "https://api.acme.example/v2/me"}]`, "only reads"},
		{`[{"name": "x", "url": "https://api.acme.example/v2/account/me"}]`, `guard "account endpoints" blocks it`},
		{`[{"name": "x", "url": "https://api.acme.example/v2/me", "json": {}}]`, "only a POST has a body"},
		{`[{"name": "x", "url": "https://api.acme.example/v2/me", "headers": {"Authorization": "x"}}]`, "where the key goes"},
		{`[{"name": "x", "url": "https://api.acme.example/v2/me", "headers": {"Host": "x"}}]`, "can't be set"},
		{`[{"name": "x", "url": "https://api.acme.example/v2/me", "headers": {"X-A": "{{.key}}"}}]`, "no templates"},
		{`[{"name": "x", "url": "https://api.acme.example/v2/me", "expect": [700]}]`, "isn't an HTTP status"},
		{`[{"name": "x", "url": "https://api.acme.example/v2/me", "require": [{"path": "a", "gt": 1, "lt": 2}]}]`, "exactly one of"},
		{`[{"name": "x", "url": "https://api.acme.example/v2/me", "require": [{"path": "", "present": true}]}]`, "needs a path"},
		{`[{"name": "x", "method": "HEAD", "url": "https://api.acme.example/v2/me", "require": [{"path": "a", "present": true}]}]`, "HEAD has no body"},
		{`[{"name": "Bad Name", "url": "https://api.acme.example/v2/me"}]`, "lower-case"},
		{`[{"name": "x", "url": "https://api.acme.example/v2/a"}, {"name": "x", "url": "https://api.acme.example/v2/b"}]`, "used twice"},
	} {
		err := preflightConfig(t, tc.pf)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want %q", tc.pf, err, tc.want)
		}
	}
}
