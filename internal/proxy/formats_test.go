package proxy

import (
	"bytes"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/detect"
)

// fakeKey builds a made-up key-shaped value at run time.
func fakeKey(prefix string, n int) string {
	return prefix + strings.Repeat("Ab3Cd5Ef7G", n/10+1)[:n]
}

// The built-in formats redact the record, never what the agent gets, and a registered format keeps
// the command after a key: a bounded pattern can't take shell metacharacters.
func TestFormatsRedactTheRecordOnly(t *testing.T) {
	builtin := fakeKey("sk-A", 30)
	e := newEnv(t, Config{Formats: detect.Config{Formats: []detect.Format{{Name: "vendor-key", Pattern: `vk_[A-Za-z0-9]{20,}`}}}},
		map[string]http.HandlerFunc{"api.vendor.test": func(w http.ResponseWriter, r *http.Request) { io.Copy(w, r.Body) }})
	reg := fakeKey("vk_", 24)
	_, body := e.post("https://api.vendor.test/x", "text/plain", []byte("a "+builtin+" b "+reg+";rm${IFS}-rf${IFS}/data"))
	if !bytes.Contains(body, []byte(builtin)) || !bytes.Contains(body, []byte(reg)) {
		t.Errorf("the agent didn't get the values back: %q", body)
	}
	l := e.lines(1)[0]
	got := string(l.Request.Body)
	if got != "a [redacted format/dash-sk-key] b [redacted format/vendor-key];rm${IFS}-rf${IFS}/data" {
		t.Errorf("record body %q", got)
	}
	assertNoSecrets(t, e.dir, builtin, reg)
}

// A body cut at max_body inside a JWT or a PEM private key keeps nothing of either.
func TestCutInsideAFormatKeepsNothing(t *testing.T) {
	jwt := "eyJ" + fakeKey("", 20) + ".eyJ" + fakeKey("", 40) + "." + fakeKey("", 40)
	line := fakeKey("", 64)
	pem := "-----BEGIN " + "PRIVATE KEY-----\n" + line + "\n" + line + "\n" + line + "\n-----END " + "PRIVATE KEY-----"
	for name, secret := range map[string]string{"jwt": jwt, "pem": pem} {
		prefix := strings.Repeat("a ", 40)
		e := newEnv(t, Config{MaxBody: int64(len(prefix) + len(secret)/2)}, map[string]http.HandlerFunc{"api.vendor.test": echo})
		e.post("https://api.vendor.test/x", "text/plain", []byte(prefix+secret+" end"))
		got := string(e.lines(1)[0].Request.Body)
		if strings.Contains(got, "eyJ") || strings.Contains(got, line[:12]) || strings.Contains(got, "BEGIN") {
			t.Errorf("%s: the cut body keeps part of it: %q", name, got)
		}
	}
}

// A sax fix cassette is served to the agent again: a docs page's example token stays as the page
// has it there, while the record redacts it.
func TestCassetteKeepsFormats(t *testing.T) {
	example := fakeKey("sk-A", 30)
	page := "use " + example + " in requests"
	cas := t.TempDir()
	e := newEnv(t, replayCfg(cas, false), map[string]http.HandlerFunc{"docs.vendor.test": func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		w.Write([]byte(page))
	}})
	if _, body := e.get("https://docs.vendor.test/guide"); string(body) != page {
		t.Fatalf("miss served %q", body)
	}
	if _, body := e.get("https://docs.vendor.test/guide"); string(body) != page {
		t.Errorf("hit served %q", body)
	}
	if got := string(e.lines(2)[1].Request.RespBody); strings.Contains(got, example) {
		t.Errorf("record keeps the example: %q", got)
	}
}

// A database's connection info (made-up values): the password member is a slot, the connection strings' passwords
// a URI's, and a psql command's PGPASSWORD= value its own format. The record keeps none of them; the agent gets all.
func TestConnectionInfoKeepsNoPassword(t *testing.T) {
	pw := fakeKey("", 32)
	info := `{"password":"` + pw + `","externalConnectionString":"postgresql://app_user:` + pw + `@db-1.example.test:5432/app",` +
		`"internalConnectionString":"postgresql://app_user:` + pw + `@db-1/app","psqlCommand":"PGPASSWORD=` + pw +
		` psql -h db-1.example.test -U app_user app"}`
	e := newEnv(t, Config{}, map[string]http.HandlerFunc{"api.vendor.test": func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(info))
	}})
	if _, body := e.get("https://api.vendor.test/v1/databases/db-1/connection-info"); string(body) != info {
		t.Fatalf("the agent got %q", body)
	}
	got := string(e.lines(1)[0].Request.RespBody)
	if strings.Contains(got, pw) || !strings.Contains(got, "PGPASSWORD=[redacted format/env-password] psql -h db-1.example.test") ||
		!strings.Contains(got, "app_user:[redacted format/uri-password]@db-1.example.test:5432/app") {
		t.Errorf("record body %q", got)
	}
	assertNoSecrets(t, e.dir, pw)
}
