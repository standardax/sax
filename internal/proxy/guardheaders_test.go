package proxy

import (
	"net/http"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/pattern"
	"github.com/standardax/sax/internal/query"
)

// A guard can't read a header sax or Go sets after the guards read the request: Host (Go keeps it
// out of the header; the guard's patterns name hosts), Content-Length and Transfer-Encoding (the
// body's framing), under any case or reading, are refused by Validate and by Blocks; another
// header is fine.
func TestGuardHeadersSetAfterAdmissionRefused(t *testing.T) {
	guard := func(name string) Guard {
		return Guard{Name: "g", Method: "POST", To: []pattern.Spec{spec("api.vendor.test", "/*")},
			Headers: []Cond{{Path: name, Match: query.Matcher{Op: "eq", Value: "x"}}}}
	}
	for _, name := range []string{"Host", "host", "HOST.scheme", "Content-Length", "content-length", "Transfer-Encoding", "transfer-encoding.token"} {
		c := Config{OutDir: t.TempDir(), Guards: []Guard{guard(name)}}
		if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "after the guards read the request") {
			t.Errorf("%s: Validate: %v", name, err)
		}
		r, _ := http.NewRequest("POST", "https://api.vendor.test/x", nil)
		if _, err := Blocks(guard(name), r); err == nil {
			t.Errorf("%s: Blocks took it", name)
		}
	}
	for _, name := range []string{"X-Host", "Content-Type", "Content-Encoding", "Authorization.user", "Hosts"} {
		c := Config{OutDir: t.TempDir(), Guards: []Guard{guard(name)}}
		if err := c.Validate(); err != nil {
			t.Errorf("%s refused: %v", name, err)
		}
	}
}

// A guard reading Content-Type on a host where a credential swaps a value into the body is
// refused: a swapped multipart body goes with a new boundary, set after the guards read the
// request. A credential that swaps in the body declares a body placement, or obtains tokens (a
// refresh token's substitute goes back in a body field). Elsewhere, or beside a credential that
// swaps only in headers, a Content-Type guard is fine.
func TestGuardContentTypeWhereBodySwapsRefused(t *testing.T) {
	guard := func(host, name string) Guard {
		return Guard{Name: "g", Method: "POST", To: []pattern.Spec{spec(host, "/*")},
			Headers: []Cond{{Path: name, Match: query.Matcher{Op: "contains", Value: "multipart"}}}}
	}
	headerOnly := staticCred()
	headerOnly.Parts = map[string]Part{"key": {Placeholder: phKey, Real: realKey, Placement: []string{"header:Authorization"}}}
	for _, c := range []struct {
		name  string
		cred  Credential
		guard Guard
		want  string // the credential named in the refusal; "" for none
	}{
		{"a body placement, the same host", staticCred(), guard("api.vendor.test", "Content-Type"), "vendor"},
		{"any case and a port", staticCred(), guard("API.vendor.test:8443", "content-type"), "vendor"},
		{"a wildcard", staticCred(), guard("*.vendor.test", "Content-Type"), "vendor"},
		{"a token URL", ccCred(false), guard("auth.acmeprint.test", "Content-Type"), "acme-sandbox"},
		{"another host", staticCred(), guard("docs.vendor.test", "Content-Type"), ""},
		{"header placements only", headerOnly, guard("api.vendor.test", "Content-Type"), ""},
		{"another header", staticCred(), guard("api.vendor.test", "X-Mode"), ""},
		{"Content-Encoding: a swapped compressed body goes decoded", staticCred(), guard("api.vendor.test", "Content-Encoding"), "vendor"},
		{"a trailing dot", staticCred(), guard("api.vendor.test.", "Content-Type"), "vendor"},
		{"the second of two patterns", staticCred(), Guard{Name: "g", Method: "POST", To: []pattern.Spec{spec("docs.vendor.test", "/*"), spec("api.vendor.test", "/v1/*")},
			Headers: []Cond{{Path: "Content-Type", Match: query.Matcher{Op: "contains", Value: "multipart"}}}}, "vendor"},
	} {
		cfg := Config{OutDir: t.TempDir(), Credentials: []Credential{c.cred}, Guards: []Guard{c.guard}}
		err := cfg.Validate()
		switch {
		case c.want == "" && err != nil:
			t.Errorf("%s: refused: %v", c.name, err)
		case c.want != "" && (err == nil || !strings.Contains(err.Error(), `"`+c.want+`"`) || !strings.Contains(err.Error(), "boundary")):
			t.Errorf("%s: %v", c.name, err)
		}
	}
	// Blocks knows no credentials: a Content-Type guard there is fine.
	r, _ := http.NewRequest("POST", "https://api.vendor.test/x", nil)
	if _, err := Blocks(guard("api.vendor.test", "Content-Type"), r); err != nil {
		t.Errorf("Blocks: %v", err)
	}
}

// A credential swaps into the body by a body placement, or by a flow that obtains tokens (a refresh
// token's substitute goes back in a body field); a signing, MCP OAuth or shield-only one never does.
func TestBodySwapOf(t *testing.T) {
	scope := []pattern.Spec{spec("api.vendor.test", "/*")}
	tokenURL := spec("auth.vendor.test", "/token")
	for _, c := range []struct {
		flow   string
		shield bool
		places []string
		want   bool
	}{
		{FlowStatic, false, []string{"header:Authorization", "body:key"}, true},
		{FlowStatic, false, []string{"header:Authorization", "query:key"}, false},
		{"", false, []string{"body:key"}, true},
		{FlowClientCredentials, false, []string{"basic:user"}, true},
		{FlowAuthCode, false, nil, true},
		{FlowDeviceCode, false, nil, true},
		{FlowSigning, false, []string{"body:key"}, false},
		{FlowMCPOAuth, false, nil, false},
		{FlowStatic, true, []string{"body:key"}, false},
	} {
		sw, ok := BodySwapOf("v", c.flow, c.shield, c.places, scope, &tokenURL)
		if ok != c.want || ok && (sw.Credential != "v" || len(sw.Where) != 2 || sw.Where[1].Host != tokenURL.Host) {
			t.Errorf("%q shield %v %v: %+v %v", c.flow, c.shield, c.places, sw, ok)
		}
	}
}
