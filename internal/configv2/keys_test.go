package configv2

import (
	"encoding/json"
	"strings"
	"testing"
)

// oauthKey is a client-credentials key written right; the cases below break one thing each.
const oauthKey = `keys:
  - name: acme
    role: agent
    class: test
    secrets: {client_id: ACME_TEST_CLIENT_ID, client_secret: ACME_TEST_CLIENT_SECRET}
    agent_env: {client_id: ACME_CLIENT_ID, client_secret: ACME_CLIENT_SECRET}
    placement: {client_id: [basic:user], client_secret: [basic:password]}
    scope: [api.acme-mail.example/*]
    flow: {client_credentials: {token_url: api.acme-mail.example/oauth/token}}
`

// TestKeyChecks: a keys: entry a run refuses, or that can't work, is refused at its own line by a code naming the fix.
func TestKeyChecks(t *testing.T) {
	for _, c := range []struct{ name, from, to, code, says string }{
		{"part with no placement", "    placement: {client_id: [basic:user], client_secret: [basic:password]}\n", "    placement: {client_id: [basic:user]}\n", "V-PLACEMENT", "client_secret: [basic:password"},
		{"no placement at all", "    placement: {client_id: [basic:user], client_secret: [basic:password]}\n", "", "V-PLACEMENT", "basic:user"},
		{"empty placement", "client_secret: [basic:password]}", "client_secret: []}", "V-PLACEMENT", "client_secret"},
		{"placement for no part", "client_secret: [basic:password]}", "client_secret: [basic:password], other: ['header:X']}", "V-PLACEMENT", "other"},
		{"agent_env reversed", "agent_env: {client_id: ACME_CLIENT_ID, client_secret: ACME_CLIENT_SECRET}", "agent_env: {ACME_CLIENT_ID: client_id, ACME_CLIENT_SECRET: client_secret}", "V-KEY", "write client_id: ACME_CLIENT_ID"},
		{"agent_env names no part", "agent_env: {client_id: ACME_CLIENT_ID,", "agent_env: {id: ACME_CLIENT_ID,", "V-KEY", "isn't one of its secrets"},
		{"agent gets nothing", "    agent_env: {client_id: ACME_CLIENT_ID, client_secret: ACME_CLIENT_SECRET}\n", "", "V-KEY", "gives the agent nothing"},
		{"client secret with no flow", "    flow: {client_credentials: {token_url: api.acme-mail.example/oauth/token}}\n", "", "V-KEY-FLOW", "flow: {client_credentials"},
	} {
		t.Run(c.name, func(t *testing.T) {
			k := strings.Replace(oauthKey, c.from, c.to, 1)
			if k == oauthKey {
				t.Fatal("the replacement changed nothing")
			}
			_, ds := load(t, base+k+"cases:\n"+good)
			found := false
			for _, d := range ds {
				if d.Code == c.code && strings.Contains(d.Message+" "+d.Fix, c.says) && d.Line > 0 {
					found = true
				}
			}
			if !found {
				t.Errorf("want %s saying %q, got:\n%v", c.code, c.says, ds)
			}
		})
	}
}

// TestKeyChecksPass: the right form, a static key with an explicit flow: static, a signing key and an issued key load
// with no key finding.
func TestKeyChecksPass(t *testing.T) {
	for name, k := range map[string]string{
		"client credentials": oauthKey,
		"explicit static":    strings.Replace(oauthKey, "    flow: {client_credentials: {token_url: api.acme-mail.example/oauth/token}}\n", "    flow: static\n", 1),
		"plain static":       "keys:\n  - {name: hooks, role: agent, class: test, secrets: {key: HOOKS_TEST_KEY}, agent_env: {key: HOOKS_KEY}, placement: {key: ['header:X-Hook-Key']}, scope: ['api.acme-mail.example/*']}\n",
		"empty secrets":      "keys:\n  - {name: issued, role: agent, class: test, secrets: {}, scope: ['api.acme-mail.example/*']}\n",
		"host client secret": "keys:\n  - {name: admin, role: host, class: test, secrets: {client_secret: ADMIN_CLIENT_SECRET}, placement: {client_secret: ['header:X-Client-Secret']}, scope: ['api.acme-mail.example/*']}\n",
		"host key":           "keys:\n  - {name: admin, role: host, class: test, secrets: {key: ADMIN}, placement: {key: ['header:X-Admin']}, scope: ['api.acme-mail.example/*']}\n",
	} {
		t.Run(name, func(t *testing.T) {
			_, ds := load(t, base+k+"cases:\n"+good)
			for _, d := range ds {
				if strings.HasPrefix(d.Code, "V-KEY") || d.Code == "V-PLACEMENT" {
					t.Errorf("%v", d)
				}
			}
		})
	}
}

// TestAPIClientSecret: api's key can't declare a flow, so one that reads as a client secret is sent to keys:.
func TestAPIClientSecret(t *testing.T) {
	cfg := strings.Replace(base, "secret: ACME_MAIL_TEST_KEY", "secret: ACME_MAIL_TEST_CLIENT_SECRET", 1) + "cases:\n" + good
	_, ds := load(t, cfg)
	if !hasCode(ds, "V-KEY-FLOW") || !strings.Contains(fmtDiags(ds), "move it to keys:") {
		t.Errorf("%v", ds)
	}
}

// TestAPIClientSecretHeader: an api key sent in a header named for a client secret is static by the vendor's design.
func TestAPIClientSecretHeader(t *testing.T) {
	cfg := strings.Replace(base, "secret: ACME_MAIL_TEST_KEY", "secret: ACME_MAIL_TEST_CLIENT_SECRET\n  auth: header:X-Client-Secret", 1) + "cases:\n" + good
	if _, ds := load(t, cfg); hasCode(ds, "V-KEY-FLOW") {
		t.Errorf("%v", ds)
	}
}

// TestTokenURLWithScheme: a token_url written as an https:// URL (alone or a list of one) expands as host/path; any
// other form is left as written, for the loader to refuse.
func TestTokenURLWithScheme(t *testing.T) {
	for in, want := range map[string]string{
		"https://API.acme-mail.example/oauth/token":       "api.acme-mail.example/oauth/token",
		"[https://api.acme-mail.example/oauth/token]":     "api.acme-mail.example/oauth/token",
		"http://api.acme-mail.example/oauth/token":        "http://api.acme-mail.example/oauth/token",
		"https://api.acme-mail.example:8443/oauth/token":  "https://api.acme-mail.example:8443/oauth/token",
		"'https://api.acme-mail.example/oauth/token?x=1'": "https://api.acme-mail.example/oauth/token?x=1",
	} {
		k := strings.Replace(oauthKey, "token_url: api.acme-mail.example/oauth/token", "token_url: "+in, 1)
		exp, ds := load(t, base+k+"cases:\n"+good)
		if exp == nil {
			t.Fatalf("%s: %v", in, ds)
		}
		var doc struct {
			Credentials []struct {
				Flow struct {
					CC struct {
						TokenURL any `json:"token_url"`
					} `json:"client_credentials"`
				} `json:"flow"`
			} `json:"credentials"`
		}
		if err := json.Unmarshal(exp.Document, &doc); err != nil {
			t.Fatal(err)
		}
		got := doc.Credentials[len(doc.Credentials)-1].Flow.CC.TokenURL
		if l, ok := got.([]any); ok && len(l) == 1 {
			got = l[0]
		}
		if got != want {
			t.Errorf("%s: token_url %v, want %s", in, got, want)
		}
	}
}

// fmtDiags is every finding's message and fix.
func fmtDiags(ds Diagnostics) string {
	var b strings.Builder
	for _, d := range ds {
		b.WriteString(d.Code + " " + d.Message + " " + d.Fix + "\n")
	}
	return b.String()
}

// credentialsOf is the expanded document's credentials, by name.
func credentialsOf(t *testing.T, doc []byte) map[string]map[string]any {
	t.Helper()
	var d struct {
		Credentials []map[string]any `json:"credentials"`
	}
	if err := json.Unmarshal(doc, &d); err != nil {
		t.Fatal(err)
	}
	out := map[string]map[string]any{}
	for _, c := range d.Credentials {
		name, _ := c["name"].(string)
		out[name] = c
	}
	return out
}

// TestKeyClassLive class: live reaches the expanded credential whether or not the key
// names secrets (a key setup steps issue names none), so -allow-live sees it; every key has a class.
func TestKeyClassLive(t *testing.T) {
	for _, c := range []struct {
		name, key string
		live      bool
		code      string
	}{
		{"issued live", "{name: issued, role: agent, class: live, scope: ['api.acme-mail.example/*']}", true, ""},
		{"issued live, empty secrets", "{name: issued, role: agent, class: live, secrets: {}, scope: ['api.acme-mail.example/*']}", true, ""},
		{"issued test", "{name: issued, role: agent, class: test, scope: ['api.acme-mail.example/*']}", false, ""},
		{"issued host key live", "{name: issued, role: host, class: live, scope: ['api.acme-mail.example/*']}", true, ""},
		{"no class, no secrets", "{name: issued, role: agent, scope: ['api.acme-mail.example/*']}", false, "V-CLASS"},
		{"no class, with secrets", "{name: issued, role: agent, secrets: {k: ISSUED_KEY}, placement: {k: ['header:X-Key']}, agent_env: {k: ISSUED}, scope: ['api.acme-mail.example/*']}", false, "V-CLASS"},
		{"bad class", "{name: issued, role: agent, class: prod, scope: ['api.acme-mail.example/*']}", false, "V-CLASS"},
	} {
		t.Run(c.name, func(t *testing.T) {
			exp, ds := load(t, base+"keys:\n  - "+c.key+"\ncases:\n"+good)
			if c.code != "" {
				if !hasCode(ds, c.code) {
					t.Fatalf("want %s, got %v", c.code, ds)
				}
				return
			}
			if ds.HasErrors() || exp == nil {
				t.Fatalf("diagnostics: %v", ds)
			}
			got, _ := credentialsOf(t, exp.Document)["issued"]["live"].(bool)
			if got != c.live {
				t.Fatalf("live = %v, want %v", got, c.live)
			}
		})
	}
}
