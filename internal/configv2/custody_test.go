package configv2

import (
	"strings"
	"testing"
)

// TestURLValuesNeverEchoed: a URL field's error shows the URL without its user, password, query or
// fragment, whether or not it parses (a bad port beside a password doesn't).
func TestURLValuesNeverEchoed(t *testing.T) {
	for _, home := range []string{
		"http://admin:hunter2hunter2@acme-mail.example/",
		"https://admin:hunter2hunter2@acme-mail.example:bad/",
		"http://acme-mail.example/?token=hunter2hunter2",
	} {
		_, ds := load(t, base+"home: \""+home+"\"\ncases:\n"+good)
		if !hasCode(ds, "V-TYPE") {
			t.Errorf("%s: no V-TYPE: %v", home, ds)
		}
		if strings.Contains(fmtDiags(ds), "hunter2") {
			t.Errorf("%s: echoed: %s", home, fmtDiags(ds))
		}
	}
}

// TestRejectedSecretNotEchoedByKeyFlow: a value pasted where a secret's reference belongs is
// refused by V-SECRET by its length, and the client-secret check after it never quotes it.
func TestRejectedSecretNotEchoedByKeyFlow(t *testing.T) {
	pasted := "acme_CLIENT_SECRET=Zq81mWk3Tn5vRb7XcY2pLd9S"
	k := strings.Replace(oauthKey, "client_secret: ACME_TEST_CLIENT_SECRET}", "client_secret: \""+pasted+"\"}", 1)
	k = strings.Replace(k, "    flow: {client_credentials: {token_url: api.acme-mail.example/oauth/token}}\n", "", 1)
	cfgs := map[string]string{
		"keys": base + k + "cases:\n" + good,
		"api":  strings.Replace(base, "secret: ACME_MAIL_TEST_KEY", "secret: \""+pasted+"\"", 1) + "cases:\n" + good,
	}
	for name, cfg := range cfgs {
		_, ds := load(t, cfg)
		if !hasCode(ds, "V-SECRET") {
			t.Errorf("%s: no V-SECRET: %v", name, ds)
		}
		if strings.Contains(fmtDiags(ds), "Zq81mWk3") {
			t.Errorf("%s: the pasted value is echoed: %s", name, fmtDiags(ds))
		}
	}
}

// TestDefaultStepNameHasNoQuery: a step's default name (METHOD target), which logs, plans and
// errors print, leaves the target's query out.
func TestDefaultStepNameHasNoQuery(t *testing.T) {
	exp, ds := load(t, base+"cases:\n"+good+"    setup:\n      - get: /v1/emails?api_token=hunter2hunter2\n")
	if strings.Contains(fmtDiags(ds), "hunter2") {
		t.Errorf("echoed: %s", fmtDiags(ds))
	}
	if exp == nil {
		t.Fatalf("no expansion: %s", fmtDiags(ds))
	}
	if strings.Contains(string(exp.Document), "GET /v1/emails?api_token") || !strings.Contains(string(exp.Document), "GET /v1/emails?…") {
		t.Errorf("the default name holds the query: %s", exp.Document)
	}
}
