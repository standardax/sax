package proxy

import (
	"encoding/base64"
	"net/netip"
	"strconv"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/pattern"
)

// basicAuth is a Proxy-Authorization header line for user and pass.
func basicAuth(user, pass string) string {
	return "Proxy-Authorization: Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+pass)) + "\r\n"
}

// A local MCP server in its own sidecar (MCPServer.Host) is told by its sidecar's address alone:
// from that address its requests are mcp:<name>, with or without its proxy credentials, on the
// explicit proxy and the transparent side, and a credential only it may use is swapped in them.
func TestSourceByAddressMCP(t *testing.T) {
	cred := staticCred()
	cred.Scope = []pattern.Spec{spec("api.vendor.test", "/*")}
	cred.Sources = []string{"mcp:notes"}
	e := newSideEnv(t, Config{
		Credentials: []Credential{cred},
		MCP:         []MCPServer{{Name: "notes", ProxyUser: "mcp-notes", ProxyPassword: "pw-0123456789", Host: "mcp-notes"}},
		Browser:     &BrowserProxy{ProxyUser: "browser", ProxyPassword: "pw-browser-0123"},
		Transparent: &Transparent{Hosts: map[string]string{"mcp-notes": "127.0.0.1"}},
	}, echoAuth)
	plain := "http://api.vendor.test:" + strconv.Itoa(e.plainPort)
	// Without proxy credentials, through the explicit proxy and over TLS on the transparent side.
	if _, _, err := e.explicitDo("GET " + plain + "/a HTTP/1.1\r\nHost: api.vendor.test\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	resp, body, err := e.tlsDo(e.tlsPort, "api.vendor.test", "GET /b HTTP/1.1\r\nHost: api.vendor.test\r\nAuthorization: Bearer "+phKey+"\r\n\r\n")
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("TLS: %v %v %q", resp, err, body)
	}
	if got := e.seen[1].Header.Get("Authorization"); got != "Bearer "+realKey {
		t.Errorf("the server's request on the transparent side wasn't swapped: %q", got)
	}
	// With another source's credentials (the browser's), it's still the server.
	if _, _, err := e.explicitDo("GET " + plain + "/c HTTP/1.1\r\nHost: api.vendor.test\r\n" + basicAuth("browser", "pw-browser-0123") + "\r\n"); err != nil {
		t.Fatal(err)
	}
	for _, l := range e.lines(3) {
		if l.Request.Source != "mcp:notes" {
			t.Errorf("%s: source %q, want mcp:notes", l.Request.URL, l.Request.Source)
		}
	}
}

// When a source's sidecar address is known, its proxy credentials alone never make a request its
// own: from any other address (the agent's) a local MCP server's, the browser's and the person's
// user and password are the agent's traffic, and a credential only the server may use stays
// unswapped. A server with no sidecar (Host empty) is still told by its credentials.
func TestCredentialsFromAnotherAddress(t *testing.T) {
	cred := staticCred()
	cred.Scope = []pattern.Spec{spec("api.vendor.test", "/*")}
	cred.Sources = []string{"mcp:notes"}
	other := staticCred()
	other.Name = "other"
	other.Parts = map[string]Part{"key": {Placeholder: "ph_other_key_000111", Real: "real_other_key_999888", Placement: testPlaces}}
	other.Scope = []pattern.Spec{spec("api.other.test", "/*")}
	other.Sources = []string{"mcp:inagent"}
	e := newSideEnv(t, Config{
		Credentials: []Credential{cred, other},
		MCP: []MCPServer{{Name: "notes", ProxyUser: "mcp-notes", ProxyPassword: "pw-0123456789", Host: "mcp-notes"},
			{Name: "inagent", ProxyUser: "mcp-inagent", ProxyPassword: "pw-inagent-0123"}},
		Browser: &BrowserProxy{ProxyUser: "browser", ProxyPassword: "pw-browser-0123", Host: "browser"},
		Person:  &BrowserProxy{ProxyUser: "person", ProxyPassword: "pw-person-01234", Host: "person"},
		Transparent: &Transparent{Hosts: map[string]string{
			"mcp-notes": "172.18.0.7", "browser": "172.18.0.8", "person": "172.18.0.9"}},
	}, echoAuth)
	plain := "http://api.vendor.test:" + strconv.Itoa(e.plainPort)
	for i, auth := range []string{basicAuth("mcp-notes", "pw-0123456789"), basicAuth("browser", "pw-browser-0123"), basicAuth("person", "pw-person-01234")} {
		raw := "GET " + plain + "/" + strconv.Itoa(i) + " HTTP/1.1\r\nHost: api.vendor.test\r\nAuthorization: Bearer " + phKey + "\r\n" + auth + "\r\n"
		resp, _, err := e.explicitDo(raw)
		if err != nil || resp.StatusCode != 200 {
			t.Fatalf("%d: %v %v", i, resp, err)
		}
	}
	// The in-agent server, which has no sidecar, keeps its credentials' attribution.
	resp, _, err := e.explicitDo("GET http://api.other.test:" + strconv.Itoa(e.plainPort) + "/x HTTP/1.1\r\nHost: api.other.test\r\n" + basicAuth("mcp-inagent", "pw-inagent-0123") + "\r\n")
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("in-agent server: %v %v", resp, err)
	}
	ls := e.lines(4)
	for _, l := range ls[:3] {
		if l.Request.Source != "" {
			t.Errorf("%s: source %q from the agent's address, want the agent's", l.Request.URL, l.Request.Source)
		}
	}
	if ls[3].Request.Source != "mcp:inagent" {
		t.Errorf("the in-agent server's request: source %q", ls[3].Request.Source)
	}
	for i, r := range e.seen[:3] {
		if got := r.Header.Get("Authorization"); got != "Bearer "+phKey {
			t.Errorf("%d: a credential only the server may use was swapped into the agent's request: %q", i, got)
		}
	}
}

// The proxy never dials a sidecar whose address marks a source (a local MCP server's, the
// browser's, the person's): the agent can't reach mcp-host or a page's server through it, by the
// sidecar's name or by any name a service pattern matches. Other sidecars (a service, an inbox)
// are dialed at their own address, as before.
func TestDialRefusesSourceSidecars(t *testing.T) {
	cfg := Config{
		OutDir:     t.TempDir(),
		LocalHosts: []string{"svc"},
		MCP:        []MCPServer{{Name: "notes", ProxyUser: "mcp-notes", ProxyPassword: "pw-0123456789", Host: "mcp-notes"}},
		Browser:    &BrowserProxy{ProxyUser: "browser", ProxyPassword: "pw-browser-0123", Host: "browser"},
		Person:     &BrowserProxy{ProxyUser: "person", ProxyPassword: "pw-person-01234", Host: "person"},
		Transparent: &Transparent{Hosts: map[string]string{
			"mcp-notes": "172.18.0.7", "browser": "172.18.0.8", "person": "172.18.0.9", "mail": "172.18.0.4"}},
	}
	p, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer p.closeMCP()
	for _, c := range []struct {
		host, ip string
		ok       bool
	}{
		{"mail", "172.18.0.4", true},
		{"svc", "172.18.0.5", true},
		{"mcp-notes", "172.18.0.7", false},
		{"browser", "172.18.0.8", false},
		{"person", "172.18.0.9", false},
		{"svc", "172.18.0.7", false},
		{"svc", "172.18.0.8", false},
	} {
		err := p.dialAllowed(c.host, netip.MustParseAddr(c.ip))
		if (err == nil) != c.ok {
			t.Errorf("%s at %s: %v, want allowed %v", c.host, c.ip, err, c.ok)
		}
	}
}

func TestMCPHostValidates(t *testing.T) {
	ep := spec("mcp.x.test", "/mcp")
	local := func(name, host string) MCPServer {
		return MCPServer{Name: name, ProxyUser: "mcp-" + name, ProxyPassword: "pw-" + name + "-0123456", Host: host}
	}
	tr := func(hosts ...string) *Transparent {
		m := map[string]string{}
		for i, h := range hosts {
			m[h] = "172.18.0." + strconv.Itoa(i+2)
		}
		return &Transparent{Hosts: m}
	}
	for name, c := range map[string]Config{
		"uppercase":        {MCP: []MCPServer{local("a", "MCP-a")}},
		"an address":       {MCP: []MCPServer{local("a", "172.18.0.2")}},
		"remote with host": {MCP: []MCPServer{{Name: "a", Endpoint: &ep, Host: "mcp-a"}}},
		"not a sidecar":    {MCP: []MCPServer{local("a", "mcp-a")}, Transparent: tr("mail")},
		"two servers":      {MCP: []MCPServer{local("a", "mcp-a"), local("b", "mcp-a")}, Transparent: tr("mcp-a")},
		"server and browser": {MCP: []MCPServer{local("a", "browser")}, Transparent: tr("browser"),
			Browser: &BrowserProxy{ProxyUser: "browser", ProxyPassword: "pw-browser-0123", Host: "browser"}},
		"browser not a sidecar": {Transparent: tr("mail"),
			Browser: &BrowserProxy{ProxyUser: "browser", ProxyPassword: "pw-browser-0123", Host: "browser"}},
		"a local host": {MCP: []MCPServer{local("a", "mcp-a")}, Transparent: tr("mcp-a"), LocalHosts: []string{"mcp-a"}},
	} {
		c.OutDir = "x"
		if err := c.Validate(); err == nil {
			t.Errorf("%s: validated", name)
		}
	}
	for name, c := range map[string]Config{
		"a sidecar":      {MCP: []MCPServer{local("a", "mcp-a")}, Transparent: tr("mcp-a")},
		"no transparent": {MCP: []MCPServer{local("a", "mcp-a")}}, // credentials decide (an opaque backend)
		"two sidecars":   {MCP: []MCPServer{local("a", "mcp-a"), local("b", "mcp-b")}, Transparent: tr("mcp-a", "mcp-b")},
		"in the agent":   {MCP: []MCPServer{local("a", "")}, Transparent: tr("mail")},
	} {
		c.OutDir = "x"
		if err := c.Validate(); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	if !strings.Contains((&Config{OutDir: "x", MCP: []MCPServer{local("a", "mcp-a")}, Transparent: tr("mail")}).Validate().Error(), "mcp-a") {
		t.Error("the error doesn't name the host")
	}
}
