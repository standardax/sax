package proxy

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"strings"
	"testing"
)

// Probes of canonical token responses from a security review, kept as tests.

const tokenProbeReal = "REALOPAQUE99887766554433221100"

func tokenProbePairs() [][2]string {
	return [][2]string{{tokenProbeReal, "SUBSTITUTE0000000000000000001"}}
}

func tokenProbeLeaks(s string) bool {
	return strings.Contains(s, tokenProbeReal) || strings.Contains(s, "EALOPAQUE9988")
}

// Every rewritten JSON token response either fails closed or holds no real token, however the
// token is spelled or hidden.
func TestTokenRewriteProbes(t *testing.T) {
	cases := map[string]string{
		"escaped key dup":    `{"access_token":"` + tokenProbeReal + `","acc\u0065ss_token":"x"}`,
		"lone surrogate":     `{"access_token":"` + tokenProbeReal + `","e":"\ud800` + tokenProbeReal + `"}`,
		"invalid utf8":       "{\"access_token\":\"" + tokenProbeReal + "\",\"e\":\"\xff" + tokenProbeReal + "\"}",
		"token in key esc":   `{"access_token":"` + tokenProbeReal + `","\u0052EALOPAQUE99887766554433221100":1}`,
		"token split esc":    `{"access_token":"` + tokenProbeReal + `","e":"REAL\u004fPAQUE99887766554433221100"}`,
		"numeric echo":       `{"access_token":"` + tokenProbeReal + `","e":99887766554433221100}`,
		"deep token":         `{"access_token":"` + tokenProbeReal + `","d":` + strings.Repeat("[", 999) + `"` + tokenProbeReal + `"` + strings.Repeat("]", 999) + `}`,
		"too deep":           `{"access_token":"` + tokenProbeReal + `","d":` + strings.Repeat("[", 1001) + strings.Repeat("]", 1001) + `}`,
		"u2028":              `{"access_token":"` + tokenProbeReal + "\",\"e\":\"\u2028" + tokenProbeReal + `"}`,
		"array root":         `[{"access_token":"` + tokenProbeReal + `"},"` + tokenProbeReal + `"]`,
		"key collides w sub": `{"access_token":"` + tokenProbeReal + `","` + tokenProbeReal + `":1,"SUBSTITUTE0000000000000000001":2}`,
		"ws/nul":             "{\"access_token\":\"" + tokenProbeReal + "\",\"e\":\"\\u0000" + tokenProbeReal + "\"}",
	}
	for name, body := range cases {
		if out, ok := rewriteTokens([]byte(body), false, tokenProbePairs()); ok && tokenProbeLeaks(out) {
			t.Errorf("%s: a real token in the rewritten response", name)
		}
	}
}

// Through the proxy, at a token URL: no variant of type, encoding, shape or status gives the agent
// a real token; a token field holding an array or an object fails closed (it was passed through);
// an error naming a token is substituted (it passed as it came); an OAuth error passes byte for
// byte; a rewritten body's charset says utf-8.
func TestTokenResponseProbesThroughTheProxy(t *testing.T) {
	gz := func(s string) []byte {
		var b bytes.Buffer
		w := gzip.NewWriter(&b)
		io.WriteString(w, s)
		w.Close()
		return b.Bytes()
	}
	oauthErr := `{"error":"invalid_client","error_description":"Client authentication failed"}`
	type c struct {
		ct, enc string
		body    []byte
		status  int
		want    int    // the status the agent gets
		wantCT  string // its Content-Type, when set
		same    bool   // the body exactly as the server sent it
		sub     bool   // the body holds the substitute
	}
	cases := map[string]c{
		"gzip escaped echo":   {"application/json", "gzip", gz(`{"access_token":"` + tokenProbeReal + `","e":"\u0052EALOPAQUE99887766554433221100"}`), 200, 200, "", false, true},
		"text/plain json":     {"text/plain", "", []byte(`{"access_token":"` + tokenProbeReal + `","e":"\/` + tokenProbeReal + `"}`), 200, 200, "", false, true},
		"untyped json":        {"", "", []byte(`{"access_token":"` + tokenProbeReal + `","e":"\u0052EALOPAQUE99887766554433221100"}`), 200, 200, "", false, true},
		"array-valued token":  {"application/json", "", []byte(`{"access_token":["` + tokenProbeReal + `"],"refresh_token":"REFRESHOPAQUE1122334455667788"}`), 200, 502, "", false, false},
		"object-valued token": {"application/json", "", []byte(`{"access_token":{"v":"` + tokenProbeReal + `"},"refresh_token":"REFRESHOPAQUE1122334455667788"}`), 200, 502, "", false, false},
		"number-valued token": {"application/json", "", []byte(`{"access_token":"` + tokenProbeReal + `","id_token":99887766554433221100}`), 200, 502, "", false, false},
		"null token":          {"application/json", "", []byte(`{"access_token":"` + tokenProbeReal + `","id_token":null}`), 200, 200, "", false, true},
		"error 400 echo":      {"application/json", "", []byte(`{"error":"x","access_token":"` + tokenProbeReal + `"}`), 400, 400, "", false, true},
		"error 401 array":     {"application/json", "", []byte(`{"error":"x","access_token":["` + tokenProbeReal + `"]}`), 401, 502, "", false, false},
		"error 400 form":      {"application/x-www-form-urlencoded", "", []byte(`error=x&access_token=` + tokenProbeReal), 400, 400, "", false, true},
		"oauth error":         {"application/json", "", []byte(oauthErr), 400, 400, "application/json", true, false},
		"oauth error gzip":    {"application/json", "gzip", gz(oauthErr), 401, 401, "", true, false},
		"error html":          {"text/html", "", []byte("<html><body>upstream down</body></html>"), 503, 503, "text/html", true, false},
		"charset utf16 hdr":   {"application/json; charset=utf-16", "", []byte(`{"access_token":"` + tokenProbeReal + `"}`), 200, 200, "application/json; charset=utf-8", false, true},
		"charset kept utf8":   {"application/json; charset=UTF-8", "", []byte(`{"access_token":"` + tokenProbeReal + `"}`), 200, 200, "application/json; charset=UTF-8", false, true},
		"bom":                 {"application/json", "", []byte("\xEF\xBB\xBF{\"access_token\":\"" + tokenProbeReal + "\",\"e\":\"\\u0052EALOPAQUE99887766554433221100\"}"), 200, 200, "", false, true},
		"lone surrogate tok":  {"application/json", "", []byte(`{"access_token":"` + tokenProbeReal + `\ud800"}`), 200, 200, "", false, true},
	}
	for name, cc := range cases {
		cc := cc
		e := newEnv(t, Config{Credentials: []Credential{ccCred(false)}}, map[string]http.HandlerFunc{"auth.acmeprint.test": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", cc.ct)
			if cc.enc != "" {
				w.Header().Set("Content-Encoding", cc.enc)
			}
			w.WriteHeader(cc.status)
			w.Write(cc.body)
		}})
		resp, got := e.post("https://auth.acmeprint.test/realms/x/token", "application/x-www-form-urlencoded", []byte("grant_type=client_credentials"))
		if tokenProbeLeaks(string(got)) {
			t.Errorf("%s: a real token reached the agent (status %d)", name, resp.StatusCode)
		}
		if resp.StatusCode != cc.want {
			t.Errorf("%s: status %d, want %d", name, resp.StatusCode, cc.want)
		}
		if cc.wantCT != "" && resp.Header.Get("Content-Type") != cc.wantCT {
			t.Errorf("%s: Content-Type %q, want %q", name, resp.Header.Get("Content-Type"), cc.wantCT)
		}
		if cc.same && !bytes.Equal(got, cc.body) && !(cc.enc == "gzip" && string(got) == oauthErr) {
			t.Errorf("%s: body changed: %q", name, got)
		}
		if cc.sub && !strings.Contains(string(got), "SUBTOK") {
			t.Errorf("%s: no substitute in %q", name, got)
		}
	}
}
