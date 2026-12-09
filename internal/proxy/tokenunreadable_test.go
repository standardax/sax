package proxy

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/rec"
)

// A token response sax can't read whole (over the limit, an encoding it can't decode or that
// decodes cut short, or text that isn't exactly one JSON document after one byte order mark but
// starts as one) is refused on every careful path: a token URL's responses, and a likely grant's,
// a secret-bearing request's or an unread POST's success. Readable bodies keep their answers.
func TestUnreadableTokenBodiesFailClosed(t *testing.T) {
	const js, text = "application/json", "text/plain"
	tok := `{"access_token":"` + mxAT + `","token_type":"Bearer"}`
	bom := "\xEF\xBB\xBF"
	refused := []mxFixture{
		// An encoding sax can't decode, or that decodes cut short.
		{"br", js, "br", tok},
		{"br oauth error", js, "br", `{"error":"invalid_client"}`},
		{"gzip cut short", js, "gzip-cut", tok},
		// Over what sax reads.
		{"over the limit", js, "", `{"access_token":"` + mxAT + `","pad":"` + strings.Repeat("x", tokenLimit) + `"}`},
		// A second byte order mark, or more.
		{"two BOMs", js, "", bom + bom + tok},
		{"three BOMs", js, "", bom + bom + bom + tok},
		{"a BOM, a space, a BOM", js, "", bom + " " + bom + tok},
		// JSON lines that start with a scalar.
		{"a scalar, then a held token", text, "", "123\n" + `{"refresh_token":{"value":"` + mxRT + `"}}`},
		{"a scalar, then a parent given twice", text, "", "123\n" + `{"a":{"refresh_token":{"value":"` + mxRT + `"}},"a":{}}`},
		{"a string, then a token", js, "", `"ok"` + "\n" + tok},
		{"a scalar, then one cut short", js, "", "123\n" + `{"access_token":"` + mxAT + `"`},
		{"a scalar, then a trailing comma", js, "", "123\n" + `{"access_token":"` + mxAT + `",}`},
		{"a scalar, then a BOM", js, "", "123\n" + bom + tok},
		{"a scalar, then too deep", js, "", "123\n" + `{"access_token":"` + mxAT + `","d":` + strings.Repeat("[", 10001) + strings.Repeat("]", 10001) + `}`},
	}
	// Readable bodies, or text that doesn't start as JSON: as today.
	passed := []mxFixture{
		{"oauth error", js, "", `{"error":"invalid_grant","error_description":"bad token"}`},
		{"oauth error, gzip", js, "gzip", `{"error":"invalid_grant"}`},
		{"two BOMs, no token named", js, "", bom + bom + `{"error":"invalid_grant"}`},
		{"a number, then words", text, "", "401 Unauthorized: invalid token"},
		{"a date, then words", text, "", "2026-04-15: invalid token"},
		{"a code, then words", text, "", "01: invalid token"},
		{"two numbers, then words", text, "", "401 403 invalid token"},
	}
	careful := map[string]bool{"url-error": true, "url-error-pass": true, "sniff-unread": true, "sniff-secret": true, "sniff-unread-secret": true}
	for _, pol := range mxPolicies() {
		if !careful[pol.name] {
			continue
		}
		for _, fx := range refused {
			cts := []string{fx.ct}
			if got := mxRun(t, fx, cts, pol); !strings.HasPrefix(got, "err=token response not substituted") {
				t.Errorf("%s | %s: %s", fx.name, pol.name, got)
			}
		}
		for _, fx := range passed {
			if got := mxRun(t, fx, []string{fx.ct}, pol); !strings.HasPrefix(got, "ok ") {
				t.Errorf("%s | %s: %s", fx.name, pol.name, got)
			}
		}
	}

	// Through the proxy, at the token URL: a brotli error and a cut-short gzip one never reach
	// the agent, and are recorded as refused token responses.
	var cut bytes.Buffer
	w := gzip.NewWriter(&cut)
	io.WriteString(w, tok)
	w.Close()
	for name, c := range map[string]struct {
		enc  string
		body []byte
	}{"br": {"br", []byte(tok)}, "gzip cut short": {"gzip", cut.Bytes()[:cut.Len()/2]}} {
		e := newEnv(t, Config{Credentials: []Credential{ccCred(false)}}, map[string]http.HandlerFunc{"auth.acmeprint.test": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", js)
			w.Header().Set("Content-Encoding", c.enc)
			w.WriteHeader(http.StatusBadRequest)
			w.Write(c.body)
		}})
		resp, got := e.post("https://auth.acmeprint.test/realms/x/token", "application/x-www-form-urlencoded", []byte("grant_type=client_credentials"))
		if resp.StatusCode != http.StatusBadGateway || bytes.Contains(got, []byte(mxAT)) {
			t.Errorf("%s: %d %q", name, resp.StatusCode, got)
		}
		if l := e.lines(1)[0].Request; stop(l) != rec.RefusedTokenResponse {
			t.Errorf("%s: recorded as %q", name, stop(l))
		}
	}
}
