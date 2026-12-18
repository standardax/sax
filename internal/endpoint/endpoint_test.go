package endpoint

import "testing"

// TestCheckExpectedPatterns: an expected error's path is refused when a segment is one Matches
// would compare as literal text (a stray brace or *), so its declaration could never apply.
func TestCheckExpectedPatterns(t *testing.T) {
	for _, ep := range []string{
		"GET /v1/jobs/{id}", "* /v1/*", "GET /", "GET /*", "POST /v1/{_p0}/runs", "GET /v1/{id}/*",
		"GET /v1/jobs/{id}/", "DELETE /v1/notes/{note_id}",
	} {
		if err := CheckExpected(ep, []int{404}); err != nil {
			t.Errorf("%s: %v", ep, err)
		}
	}
	for _, ep := range []string{
		"GET /v1/{id", "GET /v1/id}", "GET /v1/{id}x", "GET /v1/x{id}", "GET /v1/{}", "GET /v1/{a{b}}",
		"GET /v1/{a}-{b}", "GET /v1/{a}{b}", "GET /v1/{*}", "GET /v1/*/items", "GET /v1/a*b", "GET /v1/*/*",
		"GET /v1/*/",
	} {
		if err := CheckExpected(ep, []int{404}); err == nil {
			t.Errorf("%s: accepted", ep)
		}
	}
}

// TestMatchesParams: only a whole {param} matches any one segment; a malformed one matches
// nothing but its own text.
func TestMatchesParams(t *testing.T) {
	for _, c := range []struct {
		pattern, path string
		want          bool
	}{
		{"/v1/jobs/{id}", "/v1/jobs/42", true},
		{"/v1/jobs/{id}", "/v1/jobs/", false},
		{"/v1/jobs/*", "/v1/jobs/42/runs", true},
		{"/v1/{}", "/v1/42", false},
		{"/v1/{a}{b}", "/v1/42", false},
		{"/v1/{a}-{b}", "/v1/42", false},
	} {
		if got := Matches(c.pattern, c.path); got != c.want {
			t.Errorf("Matches(%q, %q) = %v", c.pattern, c.path, got)
		}
	}
}
