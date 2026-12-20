package saxcmd

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const testKeyID = "0b6a3c2e-1f4d-4a8b-9c7e-000000000001"

// A test key goes from the variable to the link as {"class":"test","value":…}, and nothing printed holds it.
func TestKeyUploadSends(t *testing.T) {
	const key = "re_test_ABCdef1234567890"
	var got map[string]string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut || r.URL.Path != "/keys/"+testKeyID+"/tok_1234567890abcdef" || r.Header.Get("Content-Type") != "application/json" {
			http.Error(w, "bad", 400)
			return
		}
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &got)
		_ = json.NewEncoder(w).Encode(map[string]any{"test_id": testKeyID, "sealed": true, "hosts": []string{"api.acme.example"}})
	}))
	defer srv.Close()
	old, oldHosts := keyUploadTransport, keyUploadHosts
	keyUploadTransport, keyUploadHosts = serverTransport(srv), []string{strings.TrimPrefix(srv.URL, "https://")}
	defer func() { keyUploadTransport, keyUploadHosts = old, oldHosts }()
	var out, errb bytes.Buffer
	getenv := func(k string) string { return map[string]string{"ACME_KEY": key}[k] }
	code := keyUpload(context.Background(), testKeyID, "ACME_KEY", srv.URL+"/keys/"+testKeyID+"/tok_1234567890abcdef", "test", false, getenv, &out, &errb)
	if code != 0 || got["class"] != "test" || got["value"] != key || !strings.Contains(out.String(), "sealed") {
		t.Fatalf("code %d, sent %v, out %q, err %q", code, got["class"], out.String(), errb.String())
	}
	if strings.Contains(out.String()+errb.String(), key) {
		t.Error("the key was printed")
	}
}

// Refused before anything is sent: a live-shaped key, a bad link, a bad variable name, an empty variable, a short key,
// a live class; and an answer that echoes the key isn't printed.
func TestKeyUploadRefusals(t *testing.T) {
	sent := 0
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sent++
		b, _ := io.ReadAll(r.Body)
		var in map[string]string
		_ = json.Unmarshal(b, &in)
		w.WriteHeader(400)
		// JSON-escaped, so the raw bytes don't hold the key and only the decoded message does.
		esc := strings.ReplaceAll(in["value"], "_", `\u005f`)
		_, _ = w.Write([]byte(`{"error":{"code":"x","message":"you sent ` + esc + `"}}`))
	}))
	defer srv.Close()
	old, oldHosts := keyUploadTransport, keyUploadHosts
	keyUploadTransport, keyUploadHosts = serverTransport(srv), []string{strings.TrimPrefix(srv.URL, "https://")}
	defer func() { keyUploadTransport, keyUploadHosts = old, oldHosts }()
	link := srv.URL + "/keys/" + testKeyID + "/tok_1234567890abcdef"
	env := map[string]string{"LIVE": "sk_live_abcdef1234567890", "PROD": "acme-prod-abcdef123456", "SHORT": "abc", "OK": "test_abcdef1234567890",
		"SPACE": " test_abcdef1234567890"}
	getenv := func(k string) string { return env[k] }
	for name, c := range map[string]struct{ test, env, url, class string }{
		"live key":     {testKeyID, "LIVE", link, "test"},
		"prod key":     {testKeyID, "PROD", link, "test"},
		"short key":    {testKeyID, "SHORT", link, "test"},
		"spaced key":   {testKeyID, "SPACE", link, "test"},
		"unset":        {testKeyID, "NOPE", link, "test"},
		"bad var":      {testKeyID, "sk_live_x=1", link, "test"},
		"http link":    {testKeyID, "OK", strings.Replace(link, "https://", "http://", 1), "test"},
		"other test":   {testKeyID, "OK", srv.URL + "/keys/11111111-1111-4111-8111-000000000002/tok_1234567890abcdef", "test"},
		"userinfo":     {testKeyID, "OK", strings.Replace(link, "https://", "https://u:p@", 1), "test"},
		"live class":   {testKeyID, "OK", link, "live"},
		"bad test id":  {"x", "OK", link, "test"},
		"query in url": {testKeyID, "OK", link + "?a=1", "test"},
		"other host":   {testKeyID, "OK", "https://evil.example/keys/" + testKeyID + "/tok_1234567890abcdef", "test"},
		"dot dot":      {testKeyID, "OK", srv.URL + "/keys/" + testKeyID + "/../../other/tok_1234567890ab", "test"},
		"escaped":      {testKeyID, "OK", srv.URL + "/keys/" + testKeyID + "/%2e%2e%2fx_1234567890ab", "test"},
	} {
		var out, errb bytes.Buffer
		if code := keyUpload(context.Background(), c.test, c.env, c.url, c.class, false, getenv, &out, &errb); code != 2 {
			t.Errorf("%s: code %d (%s)", name, code, errb.String())
		}
		for _, v := range env {
			if strings.Contains(out.String()+errb.String(), v) {
				t.Errorf("%s: a key was printed", name)
			}
		}
	}
	if sent != 0 {
		t.Fatalf("%d refused uploads were sent", sent)
	}
	var out, errb bytes.Buffer
	if code := keyUpload(context.Background(), testKeyID, "OK", link, "test", false, getenv, &out, &errb); code != 1 || strings.Contains(errb.String(), env["OK"]) ||
		!strings.Contains(errb.String(), "isn't shown") {
		t.Errorf("an echoing answer: code %d, %q", code, errb.String())
	}
}

// sax key -h and sax help key print the usage; key with no command is a usage error; the key is never an argument.
func TestKeyCommandForms(t *testing.T) {
	var out, errb bytes.Buffer
	if code := run(context.Background(), []string{"key", "upload", "-h"}, &out, &errb); code != 0 || !strings.Contains(out.String(), "sax key upload --test") {
		t.Errorf("key upload -h: %d %q %q", code, out.String(), errb.String())
	}
	out.Reset()
	if code := run(context.Background(), []string{"help", "key"}, &out, &errb); code != 0 || !strings.Contains(out.String(), "sax key upload") {
		t.Errorf("help key: %d %q", code, out.String())
	}
	errb.Reset()
	if code := run(context.Background(), []string{"key", "upload", "--test", testKeyID, "--env", "X", "--url", "https://h/keys/" + testKeyID + "/t", "sk_test_value"}, &out, &errb); code != 2 ||
		!strings.Contains(errb.String(), "never the key") {
		t.Errorf("a positional argument: %d %q", code, errb.String())
	}
}

func TestLiveShaped(t *testing.T) {
	for v, want := range map[string]bool{"sk_live_abc": true, "rk_live_x": true, "live_abc": true, "LIVE-abc": true, "acme_prod_x": true,
		"sk_test_abc": false, "re_abcDEF123": false, "deliver_x": false, "olive_oil": false, "productive": false} {
		if liveShaped(v) != want {
			t.Errorf("%q: %v", v, !want)
		}
	}
}
