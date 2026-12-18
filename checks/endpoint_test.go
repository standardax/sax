package checks

import (
	"testing"

	"github.com/standardax/sax/internal/endpoint"
)

// EndpointMatches and the engine's endpoint matcher (expected errors) agree: a public package keeps
// its own copy, as it imports nothing internal.
func TestEndpointMatchersAgree(t *testing.T) {
	for _, p := range []string{"/v1/jobs/{id}", "/v1/jobs/*", "/v1/jobs", "/v1/jobs/", "/", "/v1/{a}/{b}"} {
		for _, path := range []string{"/v1/jobs/j_1", "/v1/jobs", "/v1/jobs/", "/v1/jobs/a%2Fb", "/v1/jobs/j_1/logs", "/", "/v1//x", "/v1/x/y"} {
			if a, b := EndpointMatches(p, path), endpoint.Matches(p, path); a != b {
				t.Errorf("%s against %s: checks %v, engine %v", p, path, a, b)
			}
		}
	}
}
