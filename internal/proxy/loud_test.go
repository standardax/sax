package proxy

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/detect"
	"github.com/standardax/sax/internal/pattern"
	"github.com/standardax/sax/internal/rec"
)

// A value that looks random in a secret slot of a response from the vendor's API (a credential's scope, a charge's
// endpoint) is redacted as unrecognized and noted on the line without a byte of it; the agent still gets it. A
// request's, another host's and a guard's are quiet.
func TestLoudBoundary(t *testing.T) {
	tok := fakeKey("", 32)
	reply := func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Session-Token", tok)
		io.WriteString(w, `{"api_key":"`+tok+`","id":"k_1"}`)
	}
	cfg := Config{Credentials: []Credential{placedCred("header:Authorization")},
		Charges:   []Charge{{To: spec("signup.vendor.test", "/*"), USD: 1}},
		VendorUSD: 10,
		Guards:    []Guard{{Name: "g", Method: "DELETE", To: []pattern.Spec{spec("guarded.vendor.test", "/*")}}}}
	e := newEnv(t, cfg, map[string]http.HandlerFunc{"api.vendor.test": reply, "other.vendor.test": reply,
		"signup.vendor.test": reply, "guarded.vendor.test": reply})
	_, body := e.post("https://api.vendor.test/v1/keys", "application/json", []byte(`{"api_key":"`+tok+`"}`), "Authorization", "Bearer "+phKey)
	if !strings.Contains(string(body), tok) {
		t.Errorf("the agent didn't get the key: %s", body)
	}
	e.get("https://other.vendor.test/v1/keys")
	e.get("https://signup.vendor.test/v1/keys")
	e.get("https://guarded.vendor.test/v1/keys")
	byHost := map[string]Line{}
	for _, l := range e.lines(4) {
		byHost[strings.Split(strings.TrimPrefix(l.Request.URL, "https://"), "/")[0]] = l
	}
	for _, host := range []string{"api.vendor.test", "signup.vendor.test"} {
		l := byHost[host]
		want := []rec.UnrecognizedSecret{
			{Where: "header", Name: "x_session_token", Host: host, Length: 32, Classes: "letters, digits"},
			{Where: "field", Name: "api_key", Host: host, Length: 32, Classes: "letters, digits"},
		}
		if len(l.Unrecognized) != 2 || l.Unrecognized[0] != want[0] || l.Unrecognized[1] != want[1] {
			t.Errorf("%s: unrecognized %+v", host, l.Unrecognized)
		}
		if got := string(l.Request.RespBody); got != `{"api_key":"[redacted unrecognized/api_key]","id":"k_1"}` {
			t.Errorf("%s: response body %s", host, got)
		}
		if h := l.Request.RespHeader["X-Session-Token"]; len(h) != 1 || h[0] != "[redacted unrecognized/x_session_token]" {
			t.Errorf("%s: response header %q", host, h)
		}
	}
	quiet := func(what string, b []byte) {
		if strings.Contains(string(b), "unrecognized") || strings.Contains(string(b), tok) {
			t.Errorf("%s: %s", what, b)
		}
	}
	quiet("request body", byHost["api.vendor.test"].Request.Body)
	for _, host := range []string{"other.vendor.test", "guarded.vendor.test"} {
		if l := byHost[host]; len(l.Unrecognized) != 0 {
			t.Errorf("%s: %+v", host, l.Unrecognized)
		} else {
			quiet(host, l.Request.RespBody)
		}
	}
	assertNoSecrets(t, e.dir, tok)
}

// A WebSocket's frames from the server are loud on the API surface; the agent's never are.
func TestLoudWebSocketFrames(t *testing.T) {
	tok := fakeKey("", 32)
	p := &Proxy{cfg: Config{MaxBody: 1 << 10}, sec: newSecrets(nil)}
	tap := &wsTap{p: p, left: p.cfg.MaxBody, e: &entry{host: "api.vendor.test"}}
	msg := []byte(`{"type":"session","client_secret":"` + tok + `"}`)
	tap.add(true, false, msg, int64(len(msg)))
	tap.add(false, false, msg, int64(len(msg)))
	var found []detect.Finding
	frames, _, _ := tap.record(&found)
	if len(found) != 1 || found[0].Name != "client_secret" {
		t.Errorf("findings %+v", found)
	}
	if string(frames[0].Data) != `{"type":"session","client_secret":"[redacted slot/client_secret]"}` ||
		string(frames[1].Data) != `{"type":"session","client_secret":"[redacted unrecognized/client_secret]"}` {
		t.Errorf("frames %s / %s", frames[0].Data, frames[1].Data)
	}
}

// The API surface: the world's patterns but the guards'; never the harness's key's.
func TestAPIHost(t *testing.T) {
	p := &Proxy{cfg: Config{Credentials: []Credential{placedCred("header:Authorization"),
		{Name: HarnessCredential, Scope: []pattern.Spec{spec("model.example.test", "/*")}}},
		MCP:    []MCPServer{{Name: "m", Endpoint: &pattern.Spec{Host: "mcp.vendor.test", Path: "/mcp"}}},
		Guards: []Guard{{Name: "g", To: []pattern.Spec{spec("docs.vendor.test", "/*")}}}}}
	for host, want := range map[string]bool{"api.vendor.test": true, "mcp.vendor.test": true, "docs.vendor.test": false, "model.example.test": false} {
		if got := p.apiHost(host); got != want {
			t.Errorf("%s: %v, want %v", host, got, want)
		}
	}
}
