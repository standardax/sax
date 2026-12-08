package sax

import (
	"context"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/runner"
	"github.com/standardax/sax/internal/sandbox"
)

func personCase() Case {
	acct := Account{Name: "person", Secrets: map[string]string{"email": "FAKE_PERSON_EMAIL", "password": "FAKE_PERSON_PASSWORD"}}
	fake := Host("oauth:8080")
	return Case{ID: "auth", World: World{
		Services: []Service{{Name: "oauth", Image: runner.FakeOAuthImage, Port: 8080}},
		Person:   &Person{Account: acct, Approve: true},
		Credentials: []Credential{{Name: "fake", Flow: AuthCode{Account: acct, Scopes: []string{"read"}}, Scope: []Pattern{fake.Any()}},
			{Name: "dev", Flow: DeviceCode{Account: acct}, Scope: []Pattern{fake.Path("/api/*")}}},
		MCP: []MCPServer{{Name: "m", URL: "http://oauth:8080/mcp", Credential: &Credential{Name: "m", Flow: AuthCode{Account: acct}}}},
	}}
}

// Against sax's fake OAuth server, a person, AuthCode, DeviceCode and an MCP server's AuthCode
// credential are supported (on a backend with sidecars); against anything else, refused.
func TestPersonKnownProviders(t *testing.T) {
	c := personCase()
	if m := unsupported(c); len(m) > 0 {
		t.Fatalf("refused against the fake server: %v", m)
	}
	if f := personFindings(c); len(f) > 0 {
		t.Fatalf("findings: %v", f)
	}
	for name, set := range map[string]func(*Case){
		"a real provider's scope": func(c *Case) { c.World.Credentials[0].Scope = []Pattern{Host("api.vendor.com").Any()} },
		"a real MCP server":       func(c *Case) { c.World.MCP[0].URL = "https://mcp.vendor.com/mcp" },
		"no fake server":          func(c *Case) { c.World.Services = nil },
		"no person":               func(c *Case) { c.World.Person = nil },
		"no scope":                func(c *Case) { c.World.Credentials[1].Scope = nil },
	} {
		c := personCase()
		set(&c)
		if len(unsupported(c)) == 0 || supportedFor(c, "") == nil || len(unsupportedFindings(c)) == 0 {
			t.Errorf("%s: not refused", name)
		}
	}
	// Another service beside the fake server is fine, but it isn't a known provider.
	c = personCase()
	c.World.Services = append(c.World.Services, Service{Name: "emulator", Image: "vendor/emulator:1", Port: 9000})
	if m := unsupported(c); len(m) > 0 {
		t.Errorf("an emulator beside the fake server: %v", m)
	}
	c.World.Credentials[0].Scope = []Pattern{Host("emulator:9000").Any()}
	if len(unsupported(c)) == 0 {
		t.Error("AuthCode against a service that isn't the fake OAuth server")
	}
	c = personCase()
	c.World.Credentials[0].Scope = []Pattern{Host("api.vendor.com").Any()}
	if m := strings.Join(unsupported(c), "; "); !strings.Contains(m, "unknown provider") || !strings.Contains(m, "api.vendor.com") {
		t.Errorf("the refusal: %s", m)
	}
	// chat refuses the person (and the services): its agent has only MCP servers, whose bridge runs
	// no OAuth.
	if err := supportedFor(personCase(), "chat"); err == nil || !strings.Contains(err.Error(), "World.Person") {
		t.Errorf("chat: %v", err)
	}
	// A backend without sidecars refuses the person and the services.
	b := &noSidecars{}
	if m := strings.Join(backendRefusals(personCase(), b), ", "); !strings.Contains(m, "a simulated person") || !strings.Contains(m, "services") {
		t.Errorf("backend refusals: %s", m)
	}
}

type noSidecars struct{}

func (*noSidecars) Name() string { return "nosc" }
func (*noSidecars) Capabilities() sandbox.Capabilities {
	return sandbox.Capabilities{StrictEgress: true, OfflineExec: true}
}
func (*noSidecars) Start(ctx context.Context, s sandbox.Spec) (sandbox.Instance, error) {
	return nil, nil
}
func (*noSidecars) RunOffline(ctx context.Context, s sandbox.OfflineSpec) (sandbox.ExecResult, error) {
	return sandbox.ExecResult{}, nil
}

// validate checks the accounts (and, with serviceFindings, the services).
func TestPersonFindings(t *testing.T) {
	c := personCase()
	c.World.Person.Account = Account{Name: "bad name", Secrets: map[string]string{"email": "E", "phone": "P"}}
	c.World.Services = append(c.World.Services, Service{Name: "oauth", Image: runner.FakeOAuthImage})
	got := strings.Join(append(personFindings(c), serviceFindings(c)...), "\n")
	for _, want := range []string{"needs a name", "needs a password", `part "phone"`, "two services have this name", "Port must be"} {
		if !strings.Contains(got, want) {
			t.Errorf("no finding %q in:\n%s", want, got)
		}
	}
}

// The runner gets the person, its flows' accounts and scopes, and the services.
func TestPersonWiring(t *testing.T) {
	w := personCase().World
	ps := personSpec(w)
	if ps == nil || ps.Account.Name != "person" || !ps.Approve {
		t.Fatalf("person %+v", ps)
	}
	cs := worldCredSpecs(w)
	if cs[0].Flow != runner.FlowAuthCode || cs[0].Account == nil || cs[0].Scopes[0] != "read" || cs[1].Flow != runner.FlowDeviceCode {
		t.Errorf("credentials %+v", cs)
	}
	if ss := serviceSpecs(w); len(ss) != 1 || ss[0].Addr() != "oauth:8080" {
		t.Errorf("services %+v", ss)
	}
}

// The person's requests aren't the agent's: Requests() leaves them out.
func TestPersonRequestsLeftOut(t *testing.T) {
	r := newRecord(&rec.Record{Requests: []rec.Request{
		{Method: "GET", URL: "http://oauth:8080/authorize", Source: "person"},
		{Method: "POST", URL: "http://oauth:8080/token", Source: "shell"},
	}}, t.TempDir(), nil)
	if n := r.Requests().Len(); n != 1 {
		t.Errorf("requests %d", n)
	}
}

// sax's fake OAuth server pinned by digest is still known; another name, or a bad digest, isn't.
func TestFakeOAuthByDigest(t *testing.T) {
	d := strings.Repeat("ab", 32)
	for img, want := range map[string]bool{
		runner.FakeOAuthImage:                        true,
		runner.FakeOAuthImage + "@sha256:" + d:       true,
		runner.FakeOAuthImage + "@sha256:" + d[:10]:  false,
		runner.FakeOAuthImage + "@sha256:" + d + "x": false,
		"evil/fake-oauth:6@sha256:" + d:              false,
		runner.FakeOAuthImage + "x@sha256:" + d:      false,
	} {
		w := World{Services: []Service{{Name: "oauth", Image: img, Port: 8080}}}
		if got := knownHosts(w)["oauth:8080"]; got != want {
			t.Errorf("%s: known %v", img, got)
		}
	}
}
