package saxconfig

import (
	"os"
	"path/filepath"
	"testing"
)

// A v2 key setup steps issue (no secrets) and that its config calls live reaches the case's world
// live, as -allow-live reads it.
func TestV2IssuedKeyLive(t *testing.T) {
	dir := t.TempDir()
	cfg := `version: 2
product: Acme Mail
domains: [acme-mail.example]
docs: [https://acme-mail.example/docs]
api: {base: 'https://api.acme-mail.example', key: K, secret: S, class: test}
keys:
  - {name: issued, role: agent, class: live, agent_env: {key: ISSUED_KEY}, placement: {key: ['header:X-Issued-Key']}, scope: ['api.acme-mail.example/*']}
guards: [read-only]
allow: [{method: POST, endpoint: /emails}]
cases:
  - id: a
    docs: [https://acme-mail.example/d]
    keys: [issued]
    task: Send the welcome email.
    setup:
      - {post: /keys, issue: {credential: issued, parts: {key: '{{resp.key}}'}}}
    verify:
      - calls: POST /emails
        body: {id: {regex: '^e'}}
      - reply_mentions: [sent]
`
	if err := os.WriteFile(filepath.Join(dir, "sax.yaml"), []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	c, err := Open(filepath.Join(dir, "sax.yaml"), nil)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, cr := range c.cases["a"].World.Credentials {
		if cr.Name == "issued" {
			found = true
			if !cr.Live {
				t.Fatal("the issued key, class: live, isn't live")
			}
		}
	}
	if !found {
		t.Fatal("the case's world has no issued key")
	}
}
