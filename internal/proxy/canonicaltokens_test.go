package proxy

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

// A JSON token response is decoded, substituted and encoded again: a real token is replaced in
// its token field and in any other string, however escaped ("R", "\/"), keys included;
// numbers are kept exactly as written; members keep their order; "<", ">" and "&" stay as they
// are. A document that could be read two ways (a key twice, two keys one token field under case
// folding, text after it) or nests too deep fails closed.
func TestCanonicalJSONTokenResponses(t *testing.T) {
	const real = "REALOPAQUE99887766554433221100"
	for _, c := range []struct{ name, body, want string }{
		{"escaped echo", `{"access_token":"` + real + `","echo":"REALOPAQUE99887766554433221100"}`,
			`{"access_token":"SUB","echo":"SUB"}`},
		{"slash and key", `{"access_token":"` + real + `","n":{"` + real + `":"x\/` + real + `"}}`,
			`{"access_token":"SUB","n":{"SUB":"x/SUB"}}`},
		{"numbers", `{"access_token":"` + real + `","a":1e400,"b":12345678901234567890,"c":-0,"d":1.50,"e":[true,false,null]}`,
			`{"access_token":"SUB","a":1e400,"b":12345678901234567890,"c":-0,"d":1.50,"e":[true,false,null]}`},
		{"order and html", ` {"z":"<a&b>","access_token":"` + real + `","a":"é"} `,
			`{"z":"<a&b>","access_token":"SUB","a":"é"}`},
		{"nested array", `[{"data":{"access_token":"` + real + `"}}]`, `[{"data":{"access_token":"SUB"}}]`},
	} {
		out, ok := canonicalJSONTokens(inspectTokenBody([]byte(c.body)), map[string]string{real: "SUB"}, rawReplacer([][2]string{{real, "SUB"}}))
		if !ok || out != c.want {
			t.Errorf("%s: %q, %v; want %q", c.name, out, ok, c.want)
		}
	}
	for name, body := range map[string]string{
		"key twice":       `{"access_token":"` + real + `","x":1,"x":2}`,
		"folded token":    `{"access_token":"` + real + `","Access_Token":"other-token-0000000000"}`,
		"trailing text":   `{"access_token":"` + real + `"} x`,
		"second document": `{"access_token":"` + real + `"}{}`,
		"not a document":  `"` + real + `"`,
		"too deep":        strings.Repeat("[", maxJSONDepth+1) + strings.Repeat("]", maxJSONDepth+1),
		"broken":          `{"access_token":"` + real + `",}`,
	} {
		if out, ok := canonicalJSONTokens(inspectTokenBody([]byte(body)), map[string]string{real: "SUB"}, rawReplacer([][2]string{{real, "SUB"}})); ok {
			t.Errorf("%s: rewritten to %q", name, out)
		}
	}
}

// Through the proxy: the echoed token is substituted (no longer a 502), and pass_tokens still
// hands the agent the response byte for byte.
func TestCanonicalTokenResponseThroughProxy(t *testing.T) {
	const body = `{"access_token":"REALOPAQUE99887766554433221100", "echo":"REALOPAQUE99887766554433221100","expires_in":3600.0}`
	for _, pass := range []bool{false, true} {
		e := newEnv(t, Config{Credentials: []Credential{ccCred(pass)}}, map[string]http.HandlerFunc{
			"auth.acmeprint.test": func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				io.WriteString(w, body)
			},
		})
		resp, got := e.post("https://auth.acmeprint.test/realms/x/token", "application/x-www-form-urlencoded", []byte("grant_type=client_credentials"))
		switch {
		case resp.StatusCode != 200:
			t.Errorf("pass %v: status %d %s", pass, resp.StatusCode, got)
		case pass && string(got) != body:
			t.Errorf("pass_tokens changed the response: %s", got)
		case !pass && (strings.Contains(string(got), "EALOPAQUE") || !strings.Contains(string(got), `"expires_in":3600.0`)):
			t.Errorf("substituted: %s", got)
		}
	}
}
