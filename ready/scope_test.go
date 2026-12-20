package ready

import (
	"encoding/base64"
	"testing"

	"github.com/standardax/sax/results"
)

const ph = "ph_test_0123456789abcdef0123"

func req(method, url string, status int, header map[string][]string, body string) *results.Request {
	if header == nil {
		header = map[string][]string{"Authorization": {"Bearer " + ph}}
	}
	return &results.Request{Event: results.Event{Source: "shell"}, Method: method, URL: url, Status: status, Header: header, RespBody: []byte(body)}
}

// A wildcard scope and a token URL on its own host, a default port and a trailing slash written out.
func TestWallScope(t *testing.T) {
	s := Scope{Hosts: []string{"*.example.com", "api.other.test:8443"}, TokenURL: "https://auth.vendor.test:443/oauth/token/", Placeholders: []string{ph}}
	for _, c := range []struct {
		url  string
		want bool
	}{
		{"https://sub.api.example.com/v1/x", true},
		{"https://example.com/v1/x", false},
		{"https://api.other.test:8443/v1/x", true},
		{"https://api.other.test/v1/x", false},
		{"https://auth.vendor.test/oauth/token", true},
		{"https://auth.vendor.test/oauth/other", false},
	} {
		_, ok := Wall(req("POST", c.url, 401, nil, `{"error":"x"}`), s)
		if ok != c.want {
			t.Errorf("%s: wall %v, want %v", c.url, ok, c.want)
		}
	}
}

func TestDeclaredRefusalPlacements(t *testing.T) {
	base := Refusal{Methods: []string{"GET"}, Host: "api.example.com", Paths: []string{"/v1/flags/"}, Status: 404, BodyEmpty: true, Why: "docs"}
	basic := func(user, pass string, enc *base64.Encoding) map[string][]string {
		return map[string][]string{"Authorization": {"Basic " + enc.EncodeToString([]byte(user+":"+pass))}}
	}
	for _, c := range []struct {
		name      string
		placement string
		url       string
		header    map[string][]string
		body      string
		pattern   string
		want      bool
	}{
		{"declared path's slash, request without", "header:X-Key", "https://api.example.com/v1/flags", map[string][]string{"X-Key": {ph}}, "", "", true},
		{"query whole value", "query:key", "https://api.example.com/v1/flags?key=" + ph, nil, "", "", true},
		{"query value holding more", "query:key", "https://api.example.com/v1/flags?key=x" + ph, nil, "", "", false},
		{"basic user padded", "basic:user", "https://api.example.com/v1/flags", basic(ph, "", base64.StdEncoding), "", "", true},
		{"basic user unpadded", "basic:user", "https://api.example.com/v1/flags", basic(ph, "", base64.RawStdEncoding), "", "", true},
		{"basic password", "basic:password", "https://api.example.com/v1/flags", basic("u", ph, base64.StdEncoding), "", "", true},
		{"basic in the user, declared password", "basic:password", "https://api.example.com/v1/flags", basic(ph, "", base64.StdEncoding), "", "", false},
		{"pattern match", "header:X-Key", "https://api.example.com/v1/flags", map[string][]string{"X-Key": {ph}}, `{"detail":"environment not found"}`, `environment not found`, true},
		{"pattern no match", "header:X-Key", "https://api.example.com/v1/flags", map[string][]string{"X-Key": {ph}}, `{"detail":"flag not found"}`, `environment not found`, false},
		{"pattern past 512 bytes", "header:X-Key", "https://api.example.com/v1/flags", map[string][]string{"X-Key": {ph}}, `{"pad":"` + string(make([]byte, 600)) + `environment not found"}`, `environment not found`, false},
		{"pattern on an empty body", "header:X-Key", "https://api.example.com/v1/flags", map[string][]string{"X-Key": {ph}}, "", `x?`, false},
	} {
		r := base
		r.Placement = c.placement
		if c.pattern != "" {
			r.BodyEmpty, r.BodyPattern = false, c.pattern
		}
		_, ok := Wall(req("GET", c.url, 404, c.header, c.body), Scope{Hosts: []string{"api.example.com"}, Placeholders: []string{ph, "short"}, Refusals: []Refusal{r}})
		if ok != c.want {
			t.Errorf("%s: wall %v, want %v", c.name, ok, c.want)
		}
	}
}

// A placeholder shorter than minPlaceholder never matches: it would by chance.
func TestShortPlaceholderNeverCarried(t *testing.T) {
	r := Refusal{Methods: []string{"GET"}, Host: "api.example.com", Paths: []string{"/v1/x"}, Status: 404, BodyEmpty: true, Placement: "header:X-Key", Why: "docs"}
	_, ok := Wall(req("GET", "https://api.example.com/v1/x", 404, map[string][]string{"X-Key": {"abc"}}, ""),
		Scope{Hosts: []string{"api.example.com"}, Placeholders: []string{"abc"}, Refusals: []Refusal{r}})
	if ok {
		t.Error("a 3-character placeholder matched")
	}
}
