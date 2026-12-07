package proxy

import (
	"crypto/tls"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/pattern"
)

// The browser's requests carry its proxy user, as a local MCP server's do: the proxy strips it,
// stamps the source "browser", keeps its cookies out of the record, and still swaps and forwards
// them like the agent's. A wrong password is the agent's traffic.
func TestBrowserSource(t *testing.T) {
	cfg := Config{
		Browser: &BrowserProxy{ProxyUser: "browser", ProxyPassword: "pw-0123456789"},
		Credentials: []Credential{{Name: "vendor", Flow: FlowStatic, Scope: []pattern.Spec{{Host: "api.vendor.test"}},
			Parts: map[string]Part{"key": {Real: realKey, Placeholder: phKey, Placement: testPlaces}}}},
	}
	e := newEnv(t, cfg, map[string]http.HandlerFunc{
		"api.vendor.test": func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Proxy-Authorization") != "" {
				t.Error("Proxy-Authorization reached the server")
			}
			http.SetCookie(w, &http.Cookie{Name: "sid", Value: "session-abc"})
			w.Write([]byte("ok"))
		},
		"plain.test:80": func(w http.ResponseWriter, r *http.Request) {
			http.SetCookie(w, &http.Cookie{Name: "sid", Value: "session-abc"})
			w.Write([]byte("plain"))
		},
	})
	as := func(user, pass string) *http.Client {
		pu := *e.proxy
		pu.User = url.UserPassword(user, pass)
		return &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(&pu), TLSClientConfig: &tls.Config{RootCAs: e.pool}}}
	}
	send := func(c *http.Client, u string) {
		req, _ := http.NewRequest("GET", u, nil)
		req.Header.Set("Cookie", "sid=session-abc")
		req.Header.Set("X-Key", phKey)
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if len(resp.Cookies()) != 1 {
			t.Errorf("%s: the client didn't get its cookie", u)
		}
	}
	send(as("browser", "pw-0123456789"), "https://api.vendor.test/a")
	send(as("browser", "pw-0123456789"), "http://plain.test/b")
	send(as("browser", "wrong-password"), "https://api.vendor.test/c")
	send(e.client, "https://api.vendor.test/d")
	if r, _ := e.last(); r.Header.Get("X-Key") != realKey {
		t.Errorf("not swapped: %q", r.Header.Get("X-Key"))
	}
	lines := e.lines(4)
	want := map[string]string{"/a": "browser", "/b": "browser", "/c": "", "/d": ""}
	for _, l := range lines {
		u, _ := url.Parse(l.Request.URL)
		src, ok := want[u.Path]
		if !ok {
			t.Fatalf("unexpected line %s", l.Request.URL)
		}
		if l.Request.Source != src {
			t.Errorf("%s: source %q, want %q", u.Path, l.Request.Source, src)
		}
		if _, ok := l.Request.Header["Proxy-Authorization"]; ok {
			t.Errorf("%s: the record keeps Proxy-Authorization", u.Path)
		}
		_, cookie := l.Request.Header["Cookie"]
		_, set := l.Request.RespHeader["Set-Cookie"]
		if src == "browser" && (cookie || set) {
			t.Errorf("%s: the browser's cookies are in the record", u.Path)
		}
		if src == "" && (!cookie || !set) {
			t.Errorf("%s: the agent's cookies should stay recorded as before", u.Path)
		}
		if strings.Contains(l.Request.URL, realKey) {
			t.Error("real key in the record")
		}
	}
}

func TestBrowserProxyValidate(t *testing.T) {
	for _, b := range []*BrowserProxy{{ProxyUser: "b"}, {ProxyPassword: "p"}} {
		c := Config{OutDir: "/out", Browser: b}
		if err := c.Validate(); err == nil {
			t.Errorf("%+v: no error", b)
		}
	}
}
