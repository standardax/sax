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
// URI, as a registry serves one.
func registryDoc(n int) []byte {
	b := []byte(`{"name":"made-up-pkg","readme":"new Client('db://app:` + docPassword + `@db.example/x') `)
	for len(b) < n-2 {
		b = append(b, 'x')
	}
	return append(b[:n-2], '"', '}')
}

// registryEnv is a proxy whose registries are the first default one and a fix run's own
// (registry.made-up.test), with a credential scoped to one registry path and a keyless scope on
// another; every registry answers with the size and type its query asks for, gzipped when asked.
func registryEnv(t *testing.T) *testEnv {
	cfg := viaJSON(t, Config{
		Credentials: []Credential{{Name: "pkg", Flow: FlowStatic, Parts: map[string]Part{"token": {Placeholder: "ph_pkg_token_00000000000", Real: "madeUpRealPkgToken000000", Placement: testPlaces}},
			Scope: []pattern.Spec{spec("registry.made-up.test", "/private/*")}}},
		Keyless: []Keyless{{Name: "reg", Scope: []pattern.Spec{spec("registry.made-up.test", "/keyless/*")}, Placeholders: []string{phKey}}},
		Replay:  &Replay{Registries: []string{"registry.made-up.test"}},
	})
	serve := func(w http.ResponseWriter, r *http.Request) {
		var n int
		fmt.Sscan(r.URL.Query().Get("n"), &n)
		if ct := r.URL.Query().Get("ct"); ct != "" {
			w.Header().Set("Content-Type", ct)
		} else {
			w.Header().Set("Content-Type", "application/json")
		}
		body := registryDoc(n)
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
	return newEnv(t, cfg, map[string]http.HandlerFunc{
		DefaultRegistries[0]:    serve,
		"registry.made-up.test": serve,
		"docs.vendor.test":      serve,
	})
}

// A package registry's answer over RegistryBodyMax, as sent or decoded, is left out of the record,
// a note and its size (truncated.resp_body, as sent) in its place, though the agent gets it whole
// and its secrets are still learned; a smaller one, a page (HTML, Markdown), one in a credential's
// or keyless scope, and any other host's are recorded as before.
func TestRegistryBodiesLeftOut(t *testing.T) {
	e := registryEnv(t)
	def := "https://" + DefaultRegistries[0]
	cases := []struct {
		url, hdr string
		n        int
		out      bool
	}{
		{def + "/made-up-pkg?n=40000", "", 40000, true},
		{"https://registry.made-up.test/made-up-pkg?n=40000", "", 40000, true},
		{def + "/made-up-pkg?n=" + fmt.Sprint(RegistryBodyMax+1), "", RegistryBodyMax + 1, true},
		{def + "/made-up-pkg?n=" + fmt.Sprint(RegistryBodyMax), "", RegistryBodyMax, false},
		{def + "/made-up-pkg?n=8000", "", 8000, false},
		{def + "/made-up-pkg?gzip=1&n=200000", "", 200000, true}, // a few KiB as sent
		{def + "/made-up-pkg?n=40000&ct=text/html%3B%20charset%3Dutf-8", "", 40000, false},
		{def + "/made-up-pkg?n=40000&ct=text/markdown", "", 40000, false},
		{"https://registry.made-up.test/private/pkg?n=40000", "Bearer ph_pkg_token_00000000000", 40000, false},
		{"https://registry.made-up.test/keyless/pkg?n=40000", "Bearer " + phKey, 40000, false},
		{"https://docs.vendor.test/guide?n=40000", "", 40000, false},
	}
	for i, c := range cases {
		var hdr []string
		if c.hdr != "" {
			hdr = []string{"Authorization", c.hdr}
		}
		if strings.Contains(c.url, "gzip=1") {
			hdr = append(hdr, "Accept-Encoding", "gzip")
		}
		resp, body := e.get(c.url, hdr...)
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
	}
	if !passedReals(t, e.dir)[docPassword] {
		t.Error("a left-out body's URI password wasn't learned")
	}
}
