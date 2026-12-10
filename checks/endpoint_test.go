package checks

import (
	"encoding/base64"
	"net/url"
	"testing"

	"github.com/standardax/sax/internal/pattern"
)

func TestIDPathWith(t *testing.T) {
	for in, want := range map[string]string{
		"/v1/runs/run_7f3a9c21":                          "/v1/runs/{id}",
		"/v1/runs/123":                                   "/v1/runs/{id}",
		"/2026-09-01/oauth2_authorize":                   "/2026-09-01/oauth2_authorize",
		"/v1/utf8strings":                                "/v1/utf8strings",
		"/v1/x/0f8fad5b-d9cb-469f-a165-70867728950e":     "/v1/x/{id}",
		"/v1/files/ab12cd34ef":                           "/v1/files/{id}",
		"/v1/key/sb_secret_PlaceHolder0123456789abcdef/": "/v1/key/{id}/",
	} {
		if got := idPathWith(in, []string{"sb_secret_PlaceHolder0123456789abcdef"}); got != want {
			t.Errorf("idPathWith(%q) = %q, want %q", in, got, want)
		}
	}
}

// Carries finds a token wherever a request can send it: the path (as sent or decoded), userinfo,
// the query, a header (Basic decoded) and the body (URL-encoded too).
func TestCarriesAnywhere(t *testing.T) {
	tok := []string{"ph_0123456789abcdef"}
	for _, tc := range []struct {
		raw    string
		header map[string][]string
		body   string
		want   bool
	}{
		{"https://a.test/v1/ph_0123456789abcdef/x", nil, "", true},
		{"https://ph_0123456789abcdef@a.test/", nil, "", true},
		{"https://a.test/?k=ph_0123456789abcdef", nil, "", true},
		{"https://a.test/", map[string][]string{"Authorization": {"Basic " + base64.StdEncoding.EncodeToString([]byte("u:ph_0123456789abcdef"))}}, "", true},
		{"https://a.test/", nil, "key=ph%5F0123456789abcdef", true},
		{"https://a.test/", nil, "nothing here", false},
	} {
		u, _ := url.Parse(tc.raw)
		if got := carries(u, tc.header, []byte(tc.body), tok); got != tc.want {
			t.Errorf("%s %v %q: %v", tc.raw, tc.header, tc.body, got)
		}
	}
}

func TestHostPortAndClient(t *testing.T) {
	for raw, want := range map[string]string{"https://API.a.test:443/": "api.a.test", "https://a.test:8443/": "a.test:8443", "http://a.test:80/": "a.test"} {
		u, _ := url.Parse(raw)
		if got := hostPort(u); got != want {
			t.Errorf("hostPort(%s) = %s", raw, got)
		}
	}
	if got := clientToken("Python-urllib/3.12 extra"); got != "python-urllib" {
		t.Errorf("clientToken: %s", got)
	}
}

// An empty token holds nowhere: it would match every value.
func TestHoldsEmptyToken(t *testing.T) {
	if holdsAny("Bearer abc", []string{""}) || !holdsAny("Bearer abc", []string{"", "abc"}) {
		t.Error("empty token")
	}
}

// hostPort is pattern.CanonHost's rule, copied so checks links no internal package: the two agree.
func TestHostPortIsCanonHost(t *testing.T) {
	for _, raw := range []string{
		"https://API.a.test:443/", "https://a.test:8443/", "http://a.test:80/", "http://a.test:443/",
		"https://a.test.:443/", "https://A.Test./", "wss://a.test:443/", "ws://a.test:80/", "ftp://a.test:21/",
		"https://[::1]:443/", "https://[::1]:8443/", "http://[2001:db8::1]/", "https://127.0.0.1:443/",
		"http://127.0.0.1:8080/", "https://a.test:/", "HTTPS://a.test:443/", "//a.test:443/",
	} {
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		if got, want := hostPort(u), pattern.CanonHost(u.Scheme, u.Host); got != want {
			t.Errorf("hostPort(%s) = %q, pattern.CanonHost = %q", raw, got, want)
		}
	}
}
