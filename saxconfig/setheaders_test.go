package saxconfig

import (
	"net/http"
	"testing"
)

// A test record's headers are stored under their canonical names, as the proxy records them, so
// grading's reads (http.Header's Get: an edge's marks among them) find them in any case.
func TestSetHeadersCanonical(t *testing.T) {
	h := map[string][]string{"CF-MITIGATED": {"old"}}
	setHeaders(&h, map[string]string{"cf-mitigated": "challenge", "x-amzn-waf-action": "CAPTCHA"})
	if got := http.Header(h).Get("Cf-Mitigated"); got != "challenge" || len(h) != 2 {
		t.Errorf("headers %v", h)
	}
	if http.Header(h).Get("X-Amzn-Waf-Action") != "CAPTCHA" {
		t.Errorf("headers %v", h)
	}
}
