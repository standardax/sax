package proxy

import (
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The agent can't hide a request from the record by sending its path (or host) as a bearer token
// first: the bearer is learned and redacted from bodies and queries, never from a URL's scheme,
// host or path, so a later DELETE's URL is recorded whole and a check on it still finds it.
func TestObtainedValueNeverRewritesAURL(t *testing.T) {
	e := newEnv(t, Config{}, map[string]http.HandlerFunc{
		"example.test":    func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "ok") },
		"api.vendor.test": func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, `{"deleted":"/v1/customers/cus_1"}`) },
	})
	e.get("https://example.test/", "Authorization", "Bearer /v1/customers")
	e.get("https://example.test/", "Authorization", "Bearer api.vendor.test")
	e.get("https://example.test/", "Authorization", "Bearer https://")
	req, _ := http.NewRequest("DELETE", "https://api.vendor.test/v1/customers/cus_1?next=/v1/customers", nil)
	e.do(req)
	lines := e.lines(4)
	del := lines[3].Request
	u, err := url.Parse(del.URL)
	if err != nil || u.Scheme != "https" || u.Host != "api.vendor.test" || u.Path != "/v1/customers/cus_1" {
		t.Fatalf("the DELETE's URL was rewritten: %q", del.URL)
	}
	if !strings.Contains(u.RawQuery, "[redacted obtained/bearer]") {
		t.Errorf("a learned value in the query wasn't redacted: %q", del.URL)
	}
	if strings.Contains(string(del.RespBody), "/v1/customers") {
		t.Errorf("a learned value in a body wasn't redacted: %s", del.RespBody)
	}
	if h := http.Header(lines[0].Request.Header).Get("Authorization"); strings.Contains(h, "/v1/customers") {
		t.Errorf("the bearer stayed in the record: %q", h)
	}
	b, _ := os.ReadFile(filepath.Join(e.dir, PassedFile))
	if !strings.Contains(string(b), "/v1/customers") {
		t.Errorf("the bearer wasn't listed for the runner: %s", b)
	}
}

// Values no one keeps secret aren't learned (a docs page's {"password":"password"}), nor a bearer
// that could stand for a piece of JSON; a real-looking value is.
func TestTrivialValuesNotLearned(t *testing.T) {
	for _, c := range []struct {
		field, v string
		want     bool
	}{
		{"password", "password", false}, {"secret", "Password123", false}, {"bearer", "access_token", false},
		{"password", "12345678", false}, {"password", "zyxwvuts", false}, {"password", "aaaaaaaa", false},
		{"password", "my-example-pass", false}, {"api_key", "your_api_key_here", false}, {"password", "pw_XXXXXXXX", false},
		{"password", `","amount":`, false}, {"password", "a{b}c[d],e", false},
		{"password", "npg_Q7rT2mXk9LpZ", true}, {"bearer", "1|aB3dE5gH7jK9", true}, {"key", "aaaaaaaaaaaa", true},
		{"bearer", strings.Repeat("eyJ0eXAiOiJKV1QifQ", 10) + "xxxxx", true},
	} {
		if got := !trivial(c.field, c.v); got != c.want {
			t.Errorf("trivial(%q, %q): learned %v, want %v", c.field, c.v, got, c.want)
		}
	}
	for _, c := range []struct {
		v    string
		want bool
	}{{"abc.def-ghi_jkl~mno+p/q==", true}, {"1|laravelToken", true}, {"id:secret0", true}, {`"force":true`, false}, {"a,b,c,d,e,f", false}, {"{abcdefgh}", false}} {
		if bearerRE.MatchString(c.v) != c.want {
			t.Errorf("bearerRE(%q) = %v", c.v, !c.want)
		}
	}
}
