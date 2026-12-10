package proxy

import (
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/rec"
)

// A credential template's value holds the placeholder inside real text (a DATABASE_URL). The
// proxy swaps it where the part is placed: inside a declared header's value, and a declared Basic
// password (userinfo sent as Basic auth). A declared query key or body field swaps only a value
// that is exactly the placeholder, so a whole DSN there goes unswapped, recorded as partial.
func TestTemplateValuesSwapped(t *testing.T) {
	cred := staticCred()
	key := cred.Parts["key"]
	key.Placement = []string{"header:X-Dsn", "basic:password", "query:dsn", "body:dsn"}
	cred.Parts["key"] = key
	e := newEnv(t, Config{Credentials: []Credential{cred}}, map[string]http.HandlerFunc{"api.vendor.test": echo})
	url := "postgresql://app:" + phKey + "@db.vendor.test:5432/app?sslmode=require"
	req, _ := http.NewRequest("POST", "https://app:"+phKey+"@api.vendor.test/v1/connect?dsn="+strings.ReplaceAll(url, "?", "%3F"), strings.NewReader(`{"dsn":"`+url+`"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Dsn", url)
	e.do(req)
	got, body := e.last()
	want := strings.ReplaceAll(url, phKey, realKey)
	if user, pw, _ := got.BasicAuth(); user != "app" || pw != realKey {
		t.Errorf("basic auth %q %q", user, pw)
	}
	if got.Header.Get("X-Dsn") != want {
		t.Errorf("header %q", got.Header.Get("X-Dsn"))
	}
	if got.URL.Query().Get("dsn") != url || string(body) != `{"dsn":"`+url+`"}` {
		t.Errorf("query %q body %s", got.URL.Query().Get("dsn"), body)
	}
	line := e.lines(1)[0]
	wantLeft := []rec.Unswapped{{Credential: "vendor", Part: "key", Where: "body:dsn", Why: rec.UnswappedPartial},
		{Credential: "vendor", Part: "key", Where: "query:dsn", Why: rec.UnswappedPartial}}
	if !reflect.DeepEqual(line.Request.Unswapped, wantLeft) {
		t.Errorf("unswapped %+v", line.Request.Unswapped)
	}
	assertNoSecrets(t, e.dir, realKey)
}
