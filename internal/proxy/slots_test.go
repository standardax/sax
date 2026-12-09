package proxy

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/detect"
)

// A secret slot's value is redacted from the record where it stands (a header, a query parameter, a JSON or form
// field in a body, an SSE data line), quietly, never from what the agent or the vendor gets, and placeholders stay.
// The host is in no credential's scope, so learning (until it goes) doesn't take these values first.
func TestSlotsRedactTheRecordOnly(t *testing.T) {
	tok := fakeKey("", 24)
	other := fakeKey("Zz", 22)
	sse := "event: x\ndata: {\"access_token\":\"" + tok + "\"}\n\n"
	e := newEnv(t, Config{Credentials: []Credential{placedCred("query:key")}}, map[string]http.HandlerFunc{
		"other.vendor.test": func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/v1/events" {
				w.Header().Set("Content-Type", "text/event-stream")
				io.WriteString(w, sse)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("X-Session-Token", tok)
			io.WriteString(w, `{"access_token":"`+tok+`","token_type":"bearer","expires_in":3600}`)
		},
		"api.vendor.test": echo})
	_, body := e.post("https://other.vendor.test/v1/x?api_key="+tok+"&key="+tok+"&page=2", "application/json",
		[]byte(`{"client_secret":"`+tok+`","name":"`+other+`"}`), "X-Api-Key", tok, "Authorization", "Bearer "+phKey)
	if !strings.Contains(string(body), tok) {
		t.Errorf("the agent didn't get the response's token: %s", body)
	}
	if r, b := e.last(); !strings.Contains(string(b), tok) || r.Header.Get("X-Api-Key") != tok {
		t.Errorf("the vendor didn't get the request's values")
	}
	e.post("https://other.vendor.test/v1/f", "application/x-www-form-urlencoded", []byte("grant_type=client_credentials&client_secret="+tok))
	_, got := e.get("https://other.vendor.test/v1/events")
	e.get("https://api.vendor.test/v1/y?key=" + other + "&api=" + other)
	if string(got) != sse {
		t.Errorf("the agent's SSE stream changed: %q", got)
	}
	ls := e.lines(4)
	l := ls[0].Request
	// key is a slot only where a credential is placed in it; the placement makes it one on every host.
	if l.URL != "https://other.vendor.test/v1/x?api_key=[redacted slot/api_key]&key=[redacted slot/key]&page=2" {
		t.Errorf("URL %q", l.URL)
	}
	if h := l.Header["X-Api-Key"]; len(h) != 1 || h[0] != "[redacted slot/x_api_key]" {
		t.Errorf("X-Api-Key %q", h)
	}
	if h := l.Header["Authorization"]; len(h) != 1 || h[0] != "Bearer "+phKey {
		t.Errorf("the placeholder's header changed: %q", h)
	}
	if string(l.Body) != `{"client_secret":"[redacted slot/client_secret]","name":"`+other+`"}` {
		t.Errorf("body %s", l.Body)
	}
	if string(l.RespBody) != `{"access_token":"[redacted slot/access_token]","token_type":"bearer","expires_in":3600}` {
		t.Errorf("response body %s", l.RespBody)
	}
	if h := l.RespHeader["X-Session-Token"]; len(h) != 1 || h[0] != "[redacted slot/x_session_token]" {
		t.Errorf("response header %q", h)
	}
	if b := string(ls[1].Request.Body); b != "grant_type=client_credentials&client_secret=[redacted slot/client_secret]" {
		t.Errorf("form body %q", b)
	}
	if b := string(ls[2].Request.RespBody); b != "event: x\ndata: {\"access_token\":\"[redacted slot/access_token]\"}\n\n" {
		t.Errorf("SSE body %q", b)
	}
	if u := ls[3].Request.URL; u != "https://api.vendor.test/v1/y?key=[redacted slot/key]&api="+other {
		t.Errorf("placement URL %q", u)
	}
	assertNoSecrets(t, e.dir, tok)
}

// Scopes: a not_secrets slot entry spares a field on its host only; a host-scoped format redacts on its host only.
func TestSlotScopesInTheRecord(t *testing.T) {
	tok := fakeKey("", 24)
	hk := "hk_" + fakeKey("", 24)
	cfg := Config{Formats: detect.Config{
		Formats: []detect.Format{{Name: "hook-secret", Pattern: `hk_[A-Za-z0-9]{24}`, Host: "hooks.vendor.test"},
			{Name: "hook-path", Pattern: `[A-Za-z0-9]{24}`, In: []string{"path"}, Host: "hooks.vendor.test"}},
		NotSecrets: []detect.NotSecret{{In: []string{"field:upload_token"}, Host: "uploads.vendor.test"}}}}
	reply := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"upload_token":"`+tok+`","note":"`+hk+`"}`)
	}
	e := newEnv(t, cfg, map[string]http.HandlerFunc{"uploads.vendor.test": reply, "hooks.vendor.test": reply})
	e.get("https://uploads.vendor.test/u")
	e.get("https://hooks.vendor.test/in/" + tok + "/events?api_key=" + tok)
	ls := e.lines(2)
	// The recorded URL: a path-scoped format takes its segment only, the host and the rest of the path kept, and a
	// query slot its value.
	if u := ls[1].Request.URL; u != "https://hooks.vendor.test/in/[redacted format/hook-path]/events?api_key=[redacted slot/api_key]" {
		t.Errorf("URL %q", u)
	}
	if got := string(ls[0].Request.RespBody); got != `{"upload_token":"`+tok+`","note":"`+hk+`"}` {
		t.Errorf("uploads: %s", got)
	}
	if got := string(ls[1].Request.RespBody); got != `{"upload_token":"[redacted slot/upload_token]","note":"[redacted format/hook-secret]"}` {
		t.Errorf("hooks: %s", got)
	}
}

// A not_secrets slot entry naming a credential's placement is refused.
func TestNotSecretsNamingAPlacementRefused(t *testing.T) {
	cfg := Config{Credentials: []Credential{placedCred("query:key")}, Formats: detect.Config{NotSecrets: []detect.NotSecret{{In: []string{"query:key"}}}}}
	cfg.OutDir, cfg.Listen = t.TempDir(), "127.0.0.1:0"
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "where a credential goes") {
		t.Errorf("Validate = %v", err)
	}
}
