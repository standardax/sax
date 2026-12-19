package sax

import (
	"strings"
	"testing"
)

// TestProxyStartFindings: what the proxy refuses as it starts that the world alone decides is a finding before the
// run: a credential with secrets and no scope, and two client_credentials credentials sharing a token URL.
func TestProxyStartFindings(t *testing.T) {
	noScope := refCase(map[string]string{"key": "ACME_KEY"})
	noScope.World.Credentials[0].Scope = nil
	if f := strings.Join(worldFindings(noScope), "\n"); !strings.Contains(f, "has no Scope") {
		t.Errorf("no scope: %q", f)
	}

	cc := func(name string) Credential {
		return Credential{Name: name, Secrets: map[string]string{"id": "ACME_ID_" + name, "secret": "ACME_SECRET_" + name},
			AgentEnv:  map[string]string{"id": "ID_" + name, "secret": "SECRET_" + name},
			Placement: map[string][]string{"id": {"basic:user"}, "secret": {"basic:password"}},
			Scope:     []Pattern{Host("api.acme.example").Any()},
			Flow:      ClientCredentials{TokenURL: Host("api.acme.example").Path("/oauth/token")}}
	}
	one := refCase(map[string]string{"key": "ACME_KEY"})
	one.World.Credentials = []Credential{cc("a")}
	if f := proxyStartFindings(one); len(f) > 0 {
		t.Errorf("one client_credentials credential: %v", f)
	}
	two := one
	two.World.Credentials = []Credential{cc("a"), cc("b")}
	if f := strings.Join(proxyStartFindings(two), "\n"); !strings.Contains(f, `"a" and "b" share a token URL`) {
		t.Errorf("shared token URL: %q", f)
	}
}
