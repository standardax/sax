package ready

import (
	"strings"
	"testing"
)

func TestRefusalValidate(t *testing.T) {
	ok := Refusal{Methods: []string{"GET"}, Host: "edge.api.example.com", Paths: []string{"/api/v1/flags"}, Status: 404,
		BodyEmpty: true, Placement: "header:X-Environment-Key", Why: "the docs say so"}
	scope := []string{"edge.api.example.com", "api.example.com:443"}
	if err := ok.Validate(scope); err != nil {
		t.Fatalf("valid refusal: %v", err)
	}
	wild := ok
	wild.Host = "edge.eu.example.org"
	if err := wild.Validate([]string{"*.example.org"}); err != nil {
		t.Errorf("a host under a wildcard scope: %v", err)
	}
	ported := ok
	ported.Host, ported.Port = "api.example.com", 443
	if err := ported.Validate(scope); err != nil {
		t.Errorf("the scope's own port: %v", err)
	}
	for _, c := range []struct {
		name string
		edit func(*Refusal)
		want string
	}{
		{"no methods", func(r *Refusal) { r.Methods = nil }, "methods"},
		{"bad method", func(r *Refusal) { r.Methods = []string{"TRACE"} }, "TRACE"},
		{"scheme", func(r *Refusal) { r.Scheme = "ftp" }, "scheme"},
		{"host outside scope", func(r *Refusal) { r.Host = "other.example.org" }, "isn't one of the credential's hosts"},
		{"host with port", func(r *Refusal) { r.Host = "edge.api.example.com:8443" }, "host name alone"},
		{"upper-case host", func(r *Refusal) { r.Host = "Edge.api.example.com" }, "lower-case"},
		{"no paths", func(r *Refusal) { r.Paths = nil }, "paths"},
		{"templated path", func(r *Refusal) { r.Paths = []string{"/v1/{id}"} }, "template"},
		{"path with query", func(r *Refusal) { r.Paths = []string{"/v1/flags?x=1"} }, "query"},
		{"401", func(r *Refusal) { r.Status = 401 }, "always read"},
		{"429", func(r *Refusal) { r.Status = 429 }, "rate limit"},
		{"500", func(r *Refusal) { r.Status = 500 }, "isn't a 4xx"},
		{"both bodies", func(r *Refusal) { r.BodyPattern = "x" }, "not both"},
		{"no body rule", func(r *Refusal) { r.BodyEmpty = false }, "give one"},
		{"bad pattern", func(r *Refusal) { r.BodyEmpty, r.BodyPattern = false, "(" }, "body_pattern"},
		{"long pattern", func(r *Refusal) { r.BodyEmpty, r.BodyPattern = false, strings.Repeat("a", 201) }, "200"},
		{"bad placement", func(r *Refusal) { r.Placement = "body:key" }, "placement"},
		{"no why", func(r *Refusal) { r.Why = " " }, "why"},
		{"long why", func(r *Refusal) { r.Why = strings.Repeat("a", 301) }, "300"},
		{"why with a newline", func(r *Refusal) { r.Why = "a\nb" }, "one line"},
		{"port outside the scope's", func(r *Refusal) { r.Host, r.Port = "api.example.com", 8443 }, "isn't one of the credential's hosts"},
		{"header with a space", func(r *Refusal) { r.Placement = "header:Bad Name" }, "header's name"},
		{"Host header", func(r *Refusal) { r.Placement = "header:Host" }, "never goes in"},
		{"Proxy-Authorization", func(r *Refusal) { r.Placement = "header:Proxy-Authorization" }, "never goes in"},
		{"query with =", func(r *Refusal) { r.Placement = "query:a=b" }, "query parameter"},
		{"double slash", func(r *Refusal) { r.Paths = []string{"/v1//flags"} }, "segment"},
		{"dot dot", func(r *Refusal) { r.Paths = []string{"/v1/../flags"} }, "segment"},
		{"duplicate path", func(r *Refusal) { r.Paths = []string{"/v1/flags", "/v1/flags/"} }, "twice"},
		{"duplicate root", func(r *Refusal) { r.Paths = []string{"/", "/"} }, "twice"},
		{"pattern matching empty", func(r *Refusal) { r.BodyEmpty, r.BodyPattern = false, ".*" }, "empty body"},
	} {
		r := ok
		r.Methods = append([]string(nil), ok.Methods...)
		r.Paths = append([]string(nil), ok.Paths...)
		c.edit(&r)
		err := r.Validate(scope)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: Validate = %v, want an error naming %q", c.name, err, c.want)
		}
	}
}
