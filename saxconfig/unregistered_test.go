package saxconfig

import (
	"strings"
	"testing"
)

// A recorded sample whose response from the API holds an unregistered secret-looking value in a secret slot warns, as a
// run would, before any run: once registered in secret_formats or marked in not_secrets, it doesn't. A response from a
// host outside the API is never read.
func TestUnregisteredSecretInSamplesWarns(t *testing.T) {
	tok := "zq" + strings.Repeat("Ab3Cd5Ef7Gh9Jk2Lm4Np6Qr8", 2)
	withTok := `{"$comment": "recorded", "run_id": "r0", "requests": [
  {"method": "POST", "url": "https://api.notes.example/v1/runs", "using": ["acme"], "response": "{\"run_id\": \"run_1\", \"session_token\": \"` + tok + `\"}"},
  {"method": "GET", "url": "https://api.notes.example/v1/messages", "using": ["acme"], "resp_headers": {"X-Api-Key": "` + tok + `"}, "response": "{\"items\": [{\"id\": \"m1\", \"run_id\": \"run_1\"}]}"},
  {"method": "GET", "url": "https://elsewhere.example/x", "response": "{\"api_key\": \"` + tok + `\"}"},
  {"method": "GET", "using": ["acme"], "response": "{\"client_secret\": \"` + tok + `\"}"},
  {"method": "POST", "url": "https://api.notes.example/v1/form", "using": ["acme"], "resp_headers": {"Content-Type": "application/x-www-form-urlencoded"}, "response": "refresh_token=` + tok + `&n=1"}],
  "replies": [{"text": "Run run_1 confirmed."}]}`
	cfg := strings.Replace(ccBase, "SCOPE", `["@api"]`, 1)
	warnings := func(cfg string) []string {
		t.Helper()
		c, err := Open(writeSuite(t, cfg, map[string]string{"samples/run.json": withTok}), nil)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, w := range c.Warnings {
			if strings.Contains(w.Message, "unregistered") {
				out = append(out, w.Path+": "+w.Message)
			}
		}
		return out
	}
	got := warnings(cfg)
	want := []string{
		"samples/run.json: field `session_token` on api.notes.example held an unregistered secret-looking value (50 characters: letters, digits): register it in `secret_formats` to have it redacted, or mark it in `not_secrets` if it isn't a secret",
		"samples/run.json: header `x_api_key` on api.notes.example held an unregistered secret-looking value (50 characters: letters, digits): register it in `secret_formats` to have it redacted, or mark it in `not_secrets` if it isn't a secret",
		"samples/run.json: field `client_secret` held an unregistered secret-looking value (50 characters: letters, digits): register it in `secret_formats` to have it redacted, or mark it in `not_secrets` if it isn't a secret",
		"samples/run.json: field `refresh_token` on api.notes.example held an unregistered secret-looking value (50 characters: letters, digits): register it in `secret_formats` to have it redacted, or mark it in `not_secrets` if it isn't a secret",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("got\n%s", strings.Join(got, "\n"))
	}
	for _, line := range got {
		if strings.Contains(line, tok) {
			t.Errorf("a warning holds the value: %s", line)
		}
	}
	registered := strings.Replace(cfg, `"product": "Acme Notes",`, `"product": "Acme Notes", "secret_formats": [{"name": "session", "pattern": "zqAb3[A-Za-z0-9]{45}"}],`, 1)
	if got := warnings(registered); len(got) != 0 {
		t.Errorf("registered: %q", got)
	}
	spared := strings.Replace(cfg, `"product": "Acme Notes",`, `"product": "Acme Notes", "not_secrets": [{"pattern": "zqAb3[A-Za-z0-9]{45}"}],`, 1)
	if got := warnings(spared); len(got) != 0 {
		t.Errorf("not_secrets: %q", got)
	}
}
