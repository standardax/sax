package proxy

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/pattern"
)

// registryDoc is a made-up package document of n bytes whose README shows an example connection
// URI with password pw, as a registry serves one.
func registryDoc(n int, pw string) []byte {
	b := []byte(`{"name":"made-up-pkg","readme":"new Client('db://app:` + pw + `@db.example/x') `)
	for len(b) < n-2 {
		b = append(b, 'x')
	}
	return append(b[:n-2], '"', '}')
}

// registryEnv is a proxy whose registries are the first default one and a fix run's own
// (*.made-up.test): one a credential is scoped to (on another path), one a keyless credential is,
// and one a guard names; every registry answers with the size, type and example password its
// query asks for, gzipped when asked.
func registryEnv(t *testing.T) *testEnv {
	cfg := viaJSON(t, Config{
		Credentials: []Credential{{Name: "pkg", Flow: FlowStatic, Parts: map[string]Part{"token": {Placeholder: "ph_pkg_token_00000000000", Real: "madeUpRealPkgToken000000", Placement: testPlaces}},
			Scope: []pattern.Spec{spec("keyed.made-up.test", "/private/*")}}},
		Keyless: []Keyless{{Name: "reg", Scope: []pattern.Spec{spec("keyless.made-up.test", "/api/*")}, Placeholders: []string{phKey}}},
		Guards:  []Guard{{Name: "no-publish", Method: "PUT", To: []pattern.Spec{spec("guarded.made-up.test", "/*")}}},
		Replay:  &Replay{Registries: []string{"*.made-up.test"}},
	})
	serve := func(w http.ResponseWriter, r *http.Request) {
		var n int
		fmt.Sscan(r.URL.Query().Get("n"), &n)
		if ct := r.URL.Query().Get("ct"); ct != "" {
			w.Header().Set("Content-Type", ct)
		} else {
			w.Header().Set("Content-Type", "application/json")
		}
		body := registryDoc(n, r.URL.Query().Get("pw"))
		if r.URL.Query().Get("gzip") != "" {
			var b bytes.Buffer
			zw := gzip.NewWriter(&b)
			zw.Write(body)
			zw.Close()
			body = b.Bytes()
			w.Header().Set("Content-Encoding", "gzip")
		}
		w.Write(body)
	}
	hosts := map[string]http.HandlerFunc{DefaultRegistries[0]: serve, "docs.vendor.test": serve}
	for _, h := range []string{"pkgs", "keyed", "keyless", "guarded"} {
		hosts[h+".made-up.test"] = serve
	}
	return newEnv(t, cfg, hosts)
}

// A package registry's answer over RegistryBodyMax, as sent or decoded, is left out of the record,
// a note and its size (truncated.resp_body, as sent) in its place, though the agent gets it whole
// and the secrets in it are still learned; a smaller one, a page (HTML, Markdown), one on a host
// the world names (a credential's scope or token URL, keyed or keyless, a guard), and any other
// host's are recorded as before.
func TestRegistryBodiesLeftOut(t *testing.T) {
	e := registryEnv(t)
	def := "https://" + DefaultRegistries[0]
	cases := []struct {
		url, hdr string
		n        int
		out      bool
	}{
		{def + "/made-up-pkg?n=40000", "", 40000, true},
		{"https://pkgs.made-up.test/made-up-pkg?n=40000", "", 40000, true},
		{def + "/made-up-pkg?n=" + fmt.Sprint(RegistryBodyMax+1), "", RegistryBodyMax + 1, true},
		{def + "/made-up-pkg?n=" + fmt.Sprint(RegistryBodyMax), "", RegistryBodyMax, false},
		{def + "/made-up-pkg?n=8000", "", 8000, false},
		{def + "/made-up-pkg?gzip=1&n=200000", "", 200000, true}, // a few KiB as sent
		{def + "/made-up-pkg?n=40000&ct=text/html%3B%20charset%3Dutf-8", "", 40000, false},
		{def + "/made-up-pkg?n=40000&ct=text/markdown", "", 40000, false},
		{"https://keyed.made-up.test/private/pkg?n=40000", "Bearer ph_pkg_token_00000000000", 40000, false},
		{"https://keyed.made-up.test/public/pkg?n=40000", "", 40000, false},
		{"https://keyless.made-up.test/api/pkg?n=40000", "Bearer " + phKey, 40000, false},
		{"https://keyless.made-up.test/simple/pkg?n=40000", "", 40000, false},
		{"https://guarded.made-up.test/made-up-pkg?n=40000", "", 40000, false},
		{"https://docs.vendor.test/guide?n=40000", "", 40000, false},
	}
	for i, c := range cases {
		pw := fmt.Sprintf("examplepass%04d", i)
		u := c.url + "&pw=" + pw
		var hdr []string
		if c.hdr != "" {
			hdr = []string{"Authorization", c.hdr}
		}
		if strings.Contains(c.url, "gzip=1") {
			hdr = append(hdr, "Accept-Encoding", "gzip")
		}
		resp, body := e.get(u, hdr...)
		if resp.StatusCode != 200 {
			t.Fatalf("%s: %d", c.url, resp.StatusCode)
		}
		if !strings.Contains(c.url, "gzip=1") && len(body) != c.n {
			t.Errorf("%s: the agent got %d bytes", c.url, len(body))
		}
		l := e.lines(i + 1)[i]
		got := string(l.Request.RespBody)
		note := strings.HasPrefix(got, "[sax: a package registry's response body, ") && strings.HasSuffix(got, " bytes as sent, not recorded]")
		switch {
		case c.out && (!note || l.Truncated["resp_body"] == 0 || !strings.Contains(got, fmt.Sprintf(" %d bytes", l.Truncated["resp_body"]))):
			t.Errorf("%s: recorded %.80q, truncated %v", c.url, got, l.Truncated)
		case c.out && !strings.Contains(c.url, "gzip=1") && l.Truncated["resp_body"] != int64(c.n):
			t.Errorf("%s: truncated %v, want %d", c.url, l.Truncated, c.n)
		case c.out && strings.Contains(c.url, "gzip=1") && l.Truncated["resp_body"] > RegistryBodyMax:
			t.Errorf("%s: the gzip test's body is %d bytes as sent: not a test of the decoded size", c.url, l.Truncated["resp_body"])
		case !c.out && (note || len(got) < c.n || len(got) > c.n+40 || l.Truncated != nil): // the password redacted
			t.Errorf("%s: recorded %d bytes (note %v), truncated %v", c.url, len(got), note, l.Truncated)
		}
		if !passedReals(t, e.dir)[pw] {
			t.Errorf("%s: the body's URI password wasn't learned", c.url)
		}
		if strings.Contains(got, pw) {
			t.Errorf("%s: the record holds the body's URI password", c.url)
		}
	}
}
