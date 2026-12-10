package proxy

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/detect"
	"github.com/standardax/sax/internal/pattern"
)

// passedReals is what PassedFile lists.
func passedReals(t *testing.T, dir string) map[string]bool {
	t.Helper()
	b, _ := os.ReadFile(filepath.Join(dir, PassedFile))
	var passed []Passed
	json.Unmarshal(b, &passed)
	got := map[string]bool{}
	for _, p := range passed {
		got[p.Real] = true
	}
	return got
}

// Nothing the agent sends is learned: a bearer token it chose is redacted in its Authorization header (a secret
// slot) and nowhere else, so a later request naming the same text keeps it for a check to read, and nothing is
// listed for the runner.
func TestNothingLearnedFromABearer(t *testing.T) {
	const bearer = "terraform-prod-01"
	e := newEnv(t, Config{}, map[string]http.HandlerFunc{"api.vendor.test": func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		io.WriteString(w, `{}`)
	}})
	e.get("https://api.vendor.test/me", "Authorization", "Bearer "+bearer)
	e.post("https://api.vendor.test/run", "application/json", []byte(`{"cmd":"`+bearer+` destroy"}`))
	ls := e.lines(2)
	if got := ls[0].Request.Header["Authorization"]; len(got) != 1 || got[0] != "Bearer [redacted slot/authorization]" {
		t.Errorf("the bearer's header: %v", got)
	}
	if got := string(ls[1].Request.Body); !strings.Contains(got, bearer+" destroy") {
		t.Errorf("a later body lost the text the agent sent as a bearer: %s", got)
	}
	if got := passedReals(t, e.dir); len(got) != 0 {
		t.Errorf("listed for the runner: %v", got)
	}
}

// Secrets a vendor hands the agent reach it as they are (it needs them), and the record keeps none where a slot or a
// format covers them: a connection URI's password (built-in), a password and an access token in JSON fields (slots),
// the token sent back as a bearer (a slot), and a registered format's match everywhere, a later query included.
func TestSlotsAndFormatsRedactWhatTheAgentObtained(t *testing.T) {
	const (
		dbPassword = "dbpw_Q7rT2mXk9LpZ"
		dbURI      = "postgresql://db_owner:" + dbPassword + "@db-1.vendor.test/app?sslmode=require"
		token      = "at_madeUpAccessToken0123456789"
	)
	cfg := Config{Formats: detect.Config{Formats: []detect.Format{{Name: "db-password", Pattern: `dbpw_[A-Za-z0-9]{12,}`}}},
		Credentials: []Credential{{Name: "vendor", Flow: FlowStatic,
			Parts: map[string]Part{"key": {Placeholder: "vk_placeholder000000000", Real: "vk_madeUpRealVendorKey00", Placement: testPlaces}},
			Scope: []pattern.Spec{spec("console.vendor.test", "/api/v2/*")}}}}
	e := newEnv(t, viaJSON(t, cfg), map[string]http.HandlerFunc{
		"console.vendor.test": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"project":{"id":"p1"},"connection_uri":%q,"roles":[{"name":"db_owner","password":%q}],"identity":{"access_token":%q}}`,
				dbURI, dbPassword, token)
		},
		"docs.vendor.test": echo,
	})
	_, got := e.post("https://console.vendor.test/api/v2/projects", "application/json", []byte(`{}`), "Authorization", "Bearer vk_placeholder000000000")
	for _, v := range []string{dbPassword, token} {
		if !strings.Contains(string(got), v) {
			t.Errorf("the agent didn't get %.8s… as the vendor sent it: %s", v, got)
		}
	}
	e.get("https://console.vendor.test/api/v2/projects/p1", "Authorization", "Bearer "+token)
	e.get("https://docs.vendor.test/search?q=" + dbPassword)
	ls := e.lines(3)
	assertNoSecrets(t, e.dir, dbPassword, token)
	if body := string(ls[0].Request.RespBody); !strings.Contains(body, "db_owner:[redacted format/") || !strings.Contains(body, `"access_token":"[redacted unrecognized/access_token]"`) {
		t.Errorf("markers: %s", body)
	}
	if got := ls[0].Request.Header["Authorization"]; len(got) != 1 || got[0] != "Bearer vk_placeholder000000000" {
		t.Errorf("a placeholder bearer was redacted: %v", got)
	}
	if got := passedReals(t, e.dir); len(got) != 0 {
		t.Errorf("listed for the runner: %v", got)
	}
}

// A URI's password is redacted from a URL's query and a response header (a built-in format), and a shimmed live
// response's password field (a slot) from its recorded body.
func TestSlotsAndFormatsInURLHeadersAndShimmedBodies(t *testing.T) {
	const queryPw, locationPw, shimmedPw = "madeUpQueryPw0123", "madeUpLocationPw0123", "madeUpShimmedPw0123"
	tmpl := `{"error":"replaced"}`
	cfg := Config{Credentials: []Credential{staticCred()}, Replay: &Replay{Shims: []Shim{
		{Name: "replace", Match: ShimMatch{Method: "POST", Pattern: spec("api.vendor.test", "/v1/create"), Status: 400}, Respond: ShimResponse{BodyTemplate: &tmpl}},
	}}}
	e := newEnv(t, cfg, map[string]http.HandlerFunc{
		"docs.vendor.test": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Location", "https://admin:"+locationPw+"@db.vendor.test/")
			io.WriteString(w, "ok")
		},
		"api.vendor.test": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(400)
			fmt.Fprintf(w, `{"password":%q}`, shimmedPw)
		},
	})
	e.get("https://docs.vendor.test/connect?db=postgresql://u:" + queryPw + "@db.vendor.test/x")
	if _, got := e.post("https://api.vendor.test/v1/create", "application/json", []byte(`{}`)); string(got) != tmpl {
		t.Fatalf("not shimmed: %q", got)
	}
	e.lines(2)
	assertNoSecrets(t, e.dir, queryPw, locationPw, shimmedPw)
}

// Opaque substitutes are unique across credentials.
func TestIssueFallbackUniqueAcrossCredentials(t *testing.T) {
	s := &secrets{}
	a := &cred{real2sub: map[string]string{}, sub2real: map[string]string{}}
	b := &cred{real2sub: map[string]string{}, sub2real: map[string]string{}}
	s.creds = []*cred{a, b}
	sa, _, _ := s.issue(a, "------------", issuance{})
	sb, _, _ := s.issue(b, "------------", issuance{})
	if sa == sb {
		t.Errorf("both credentials got %q", sa)
	}
}
