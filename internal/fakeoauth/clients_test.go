package fakeoauth

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strings"
	"testing"
)

// A client with registered redirect URIs may use them, and a loopback one on any port, with the
// same host (any case), path and query; one with none any loopback address, unless it's a
// metadata document's.
func TestRedirectOK(t *testing.T) {
	reg := Client{ID: "dcr", RedirectURIs: []string{"http://127.0.0.1:9/cb", "https://app.example/cb", "http://Localhost/q?a=1"}}
	cimdNone := Client{ID: "https://app.example/c.json", metadata: true}
	for _, c := range []struct {
		c    Client
		u    string
		want bool
	}{
		{reg, "https://app.example/cb", true},
		{reg, "http://127.0.0.1:5555/cb", true},
		{reg, "http://127.0.0.1:5555/other", false},
		{reg, "http://localhost:5555/cb", false},
		{reg, "http://localhost:7/q?a=1", true},
		{reg, "http://localhost:7/q?a=2", false},
		{reg, "http://127.0.0.1:5555/cb#f", false},
		{Client{ID: "cli"}, "http://127.0.0.1:43123/anything", true},
		{Client{ID: "cli"}, "https://evil.example/cb", false},
		{cimdNone, "http://127.0.0.1:43123/cb", false},
		// Exact, never by a looser reading: the escaped path, an empty query or
		// fragment, userinfo, a hostless or opaque URI.
		{reg, "http://127.0.0.1:5555/c%62", false},
		{Client{ID: "s", RedirectURIs: []string{"http://127.0.0.1/a/b"}}, "http://127.0.0.1:5555/a%2Fb", false},
		{reg, "http://127.0.0.1:5555/cb?", false},
		{reg, "http://127.0.0.1:5555/cb#", false},
		{reg, "http://evil@127.0.0.1:5555/cb", false},
		{reg, "http://@127.0.0.1:5555/cb", false},
		{Client{ID: "cli"}, "http://evil@127.0.0.1:43123/x", false},
		{Client{ID: "cli"}, "http:///evil.example/cb", false},
		{Client{ID: "cli"}, "http:evil.example", false},
		{Client{ID: "cli"}, "http://127.0.0.1.nip.io/x", false},
		{Client{ID: "cli"}, "http://[::1]:9/x", true},
		{Client{ID: "u", RedirectURIs: []string{"http://user@127.0.0.1/cb"}}, "http://127.0.0.1:9999/cb", false},
		{Client{ID: "u", RedirectURIs: []string{"http://user@127.0.0.1/cb"}}, "http://user@127.0.0.1/cb", false},
	} {
		if got := redirectOK(c.c, c.u); got != c.want {
			t.Errorf("redirectOK(%s, %s) = %v, want %v", c.c.ID, c.u, got, c.want)
		}
	}
}

// Registrations and device codes are bounded: the agent can't grow the sidecar's state without
// limit.
func TestClientsAndDevicesBounded(t *testing.T) {
	h := start(t, Config{Clients: []Client{{ID: "fixed"}}})
	body := []byte(`{"redirect_uris":["http://127.0.0.1/cb"]}`)
	status := 0
	for range maxDynamicClients + 1 {
		resp, err := http.Post(h.srv.URL+"/register", "application/json", bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		status = resp.StatusCode
	}
	if status != http.StatusBadRequest || len(h.s.clients) != 1+maxDynamicClients {
		t.Fatalf("past the cap: %d, %d clients", status, len(h.s.clients))
	}
	for range maxDevices + 1 {
		resp, err := http.PostForm(h.srv.URL+"/device_authorization", url.Values{"client_id": {"cli"}})
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		status = resp.StatusCode
	}
	if status != http.StatusTooManyRequests || len(h.s.devices) != maxDevices {
		t.Fatalf("past the device cap: %d, %d devices", status, len(h.s.devices))
	}
}

// A confidential client authenticates at the device authorization endpoint too.
func TestDeviceAuthorizationChecksTheSecret(t *testing.T) {
	h := start(t, Config{Clients: []Client{{ID: "conf", Secret: "fo_secret_0123456789"}}})
	for _, c := range []struct {
		form url.Values
		want int
	}{
		{url.Values{"client_id": {"conf"}}, 401},
		{url.Values{"client_id": {"conf"}, "client_secret": {"wrong"}}, 401},
		{url.Values{"client_id": {"conf"}, "client_secret": {"fo_secret_0123456789"}}, 200},
		{url.Values{"client_id": {"public"}}, 200},
	} {
		resp, err := http.PostForm(h.srv.URL+"/device_authorization", c.form)
		if err != nil {
			t.Fatal(err)
		}
		var m map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&m)
		resp.Body.Close()
		if resp.StatusCode != c.want {
			t.Errorf("%v: %d %v, want %d", c.form, resp.StatusCode, m, c.want)
		}
	}
}

// A consent counts only from the login it was shown to: another signed-in login's POST with the
// request's ID is refused, and the request is gone.
func TestConsentBindsTheLogin(t *testing.T) {
	h := start(t, Config{Accounts: []Account{
		{Name: "person", Email: "person@example.test", Password: "correct-horse-battery"},
		{Name: "other", Email: "other@example.test", Password: "other-horse-battery"}}})
	body := h.signIn(authorizePath("st-1"), "correct-horse-battery")
	id := field(t, body, "request")
	// The other login, in its own browser.
	jar, _ := cookiejar.New(nil)
	o := &harness{t: t, srv: h.srv, s: h.s, c: &http.Client{Jar: jar, CheckRedirect: h.c.CheckRedirect}}
	resp, _ := o.get(authorizePath("st-2"))
	_, page := o.get(resp.Header.Get("Location"))
	ret := field(t, page, "return")
	if resp, _ := o.post("/login", url.Values{"email": {"other@example.test"}, "password": {"other-horse-battery"}, "return": {ret}}); resp.StatusCode != http.StatusFound {
		t.Fatalf("other's sign-in: %d", resp.StatusCode)
	}
	resp, _ = o.post("/consent", url.Values{"request": {id}, "decision": {"approve"}})
	if resp.StatusCode == http.StatusFound && strings.Contains(resp.Header.Get("Location"), "code=") {
		t.Fatal("another login's consent issued a code")
	}
	// Refused, and dropped: the person can't approve it after either.
	resp, _ = h.post("/consent", url.Values{"request": {id}, "decision": {"approve"}})
	if strings.Contains(resp.Header.Get("Location"), "code=") {
		t.Fatal("a request another login tried was approved after")
	}
	// The person's own consent works.
	body = h.signInAgain(authorizePath("st-3"))
	resp, _ = h.post("/consent", url.Values{"request": {field(t, body, "request")}, "decision": {"approve"}})
	if !strings.Contains(resp.Header.Get("Location"), "code=") {
		t.Fatalf("the person's own consent: %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
}

// Registration refuses a redirect URI with userinfo, a fragment (even empty) or no host.
func TestRegisterRefusesLooseRedirects(t *testing.T) {
	h := start(t, Config{})
	for _, u := range []string{"http://u@127.0.0.1/cb", "http://127.0.0.1/cb#", "http:///evil.example/cb", "http:evil.example"} {
		resp, err := http.Post(h.srv.URL+"/register", "application/json", strings.NewReader(`{"redirect_uris":["`+u+`"]}`))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("%s registered: %d", u, resp.StatusCode)
		}
	}
}
