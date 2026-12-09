package proxy

import (
	"github.com/standardax/sax/internal/detect"
	"net/http"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/pattern"
	"github.com/standardax/sax/internal/rec"
)

// keylessVendor answers as a vendor does without a valid key: 401 unless the request carries
// realKey, so a swap would show as a 200.
func keylessVendor(w http.ResponseWriter, r *http.Request) {
	if strings.Contains(r.Header.Get("Authorization"), realKey) || strings.Contains(r.URL.RawQuery, realKey) {
		echo(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusUnauthorized)
	w.Write([]byte(`{"error":"invalid api key"}`))
}

// A keyless credential's placeholder reaches the vendor as the agent sent it, so the vendor's
// own 401 comes back; past the cap the proxy refuses and records the request; other hosts and the
// harness's requests are neither counted nor refused.
func TestKeylessNeverSwappedAndCapped(t *testing.T) {
	cfg := viaJSON(t, Config{
		HarnessHosts: []string{"api.model.test"},
		Keyless: []Keyless{{Name: "vendor", Scope: []pattern.Spec{spec("api.vendor.test", "/v1/*")},
			Placeholders: []string{phKey}, Cap: 3}},
	})
	e := newEnv(t, cfg, map[string]http.HandlerFunc{
		"api.vendor.test":  keylessVendor,
		"docs.vendor.test": echo,
		"api.model.test":   echo,
	})
	var statuses []int
	for i := 0; i < 5; i++ {
		resp, body := e.get("https://api.vendor.test/v1/jobs", "Authorization", "Bearer "+phKey)
		statuses = append(statuses, resp.StatusCode)
		if i == 4 && string(body) != wantForbidden || strings.Contains(string(body), "unauthenticated") {
			t.Errorf("the cap's refusal: %s", body)
		}
		if i < 3 {
			if r, _ := e.last(); r.Header.Get("Authorization") != "Bearer "+phKey {
				t.Errorf("request %d reached the vendor with %q, want the placeholder unswapped", i, r.Header.Get("Authorization"))
			}
		}
	}
	if want := []int{401, 401, 401, 403, 403}; !equalInts(statuses, want) {
		t.Fatalf("statuses %v, want %v", statuses, want)
	}
	if n := e.upstreamCount(); n != 3 {
		t.Errorf("the vendor saw %d requests, want 3", n)
	}
	// Out of scope and the harness: never counted.
	if resp, _ := e.get("https://docs.vendor.test/v1/x"); resp.StatusCode != 200 {
		t.Errorf("docs host: %d", resp.StatusCode)
	}
	if resp, _ := e.get("https://api.model.test/v1/messages"); resp.StatusCode != 200 {
		t.Errorf("harness host: %d", resp.StatusCode)
	}
	ls := e.lines(7)
	for i, l := range ls[:5] {
		blocked := i >= 3
		if (stop(l.Request) == rec.RefusedKeylessCap) != blocked {
			t.Errorf("line %d blocked %q, want blocked %v", i, stop(l.Request), blocked)
		}
		if len(l.Request.Using) != 1 || l.Request.Using[0] != "vendor" {
			t.Errorf("line %d using %v, want [vendor]", i, l.Request.Using)
		}
	}
	for _, l := range ls[5:] {
		if stop(l.Request) != "" {
			t.Errorf("%s blocked %q", l.Request.URL, stop(l.Request))
		}
	}
	assertNoSecrets(t, e.dir, realKey)
}

// The default cap is DefaultKeylessCap, and a token URL counts as scope.
func TestKeylessDefaultCapAndTokenURL(t *testing.T) {
	tok := spec("auth.vendor.test", "/token")
	cfg := viaJSON(t, Config{Keyless: []Keyless{{Name: "vendor", Scope: []pattern.Spec{spec("api.vendor.test", "/*")}, TokenURL: &tok}}})
	e := newEnv(t, cfg, map[string]http.HandlerFunc{"api.vendor.test": keylessVendor, "auth.vendor.test": keylessVendor})
	var refused int
	for i := 0; i < DefaultKeylessCap+2; i++ {
		u := "https://api.vendor.test/x"
		if i%2 == 0 {
			u = "https://auth.vendor.test/token"
		}
		if resp, _ := e.post(u, "application/x-www-form-urlencoded", []byte("grant_type=client_credentials")); resp.StatusCode == 403 {
			refused++
		}
	}
	if refused != 2 || e.upstreamCount() != DefaultKeylessCap {
		t.Errorf("refused %d (want 2), the vendor saw %d (want %d)", refused, e.upstreamCount(), DefaultKeylessCap)
	}
}

// The same placeholder held as a credential is swapped: the keyless path is what keeps it from
// being (the keyed run, unchanged).
func TestKeyedStillSwaps(t *testing.T) {
	cfg := viaJSON(t, Config{Credentials: []Credential{staticCred()}})
	e := newEnv(t, cfg, map[string]http.HandlerFunc{"api.vendor.test": keylessVendor})
	for i := 0; i < DefaultKeylessCap+2; i++ {
		resp, _ := e.get("https://api.vendor.test/v1/jobs", "Authorization", "Bearer "+phKey)
		if resp.StatusCode != 200 {
			t.Fatalf("request %d: %d, want the swapped key's 200 (and no cap)", i, resp.StatusCode)
		}
	}
	for _, l := range e.lines(DefaultKeylessCap + 2) {
		if stop(l.Request) != "" {
			t.Errorf("blocked %q", stop(l.Request))
		}
	}
}

func TestKeylessConfigValidate(t *testing.T) {
	sc := []pattern.Spec{spec("api.vendor.test", "/*")}
	for _, c := range []struct {
		name string
		cfg  Config
		want string
	}{
		{"no name", Config{Keyless: []Keyless{{Scope: sc}}}, "has no name"},
		{"no scope", Config{Keyless: []Keyless{{Name: "v"}}}, "has no scope"},
		{"twice", Config{Keyless: []Keyless{{Name: "v", Scope: sc}, {Name: "v", Scope: sc}}}, "appears twice"},
		{"also a credential", Config{Credentials: []Credential{staticCred()}, Keyless: []Keyless{{Name: "vendor", Scope: sc}}}, "also as a credential"},
		{"negative cap", Config{Keyless: []Keyless{{Name: "v", Scope: sc, Cap: -1}}}, "negative cap"},
		{"short placeholder", Config{Keyless: []Keyless{{Name: "v", Scope: sc, Placeholders: []string{"abc"}}}}, "shorter than"},
	} {
		c.cfg.OutDir = t.TempDir()
		err := c.cfg.Validate()
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", c.name, err, c.want)
		}
	}
}

func equalInts(a, b []int) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// A keyless placeholder the suite's key patterns match is still a placeholder: the record keeps
// it, never redacting it as a secret the agent obtained.
func TestKeylessPlaceholderKeptFromKeyPatterns(t *testing.T) {
	cfg := viaJSON(t, Config{Formats: detect.Config{Formats: []detect.Format{{Name: "key-1", Pattern: `ph_key_[0-9]{10,}`}}},
		Keyless: []Keyless{{Name: "vendor", Scope: []pattern.Spec{spec("api.vendor.test", "/*")}, Placeholders: []string{phKey}}}})
	e := newEnv(t, cfg, map[string]http.HandlerFunc{"api.vendor.test": keylessVendor})
	e.get("https://api.vendor.test/v1/jobs", "Authorization", "Bearer "+phKey)
	l := e.lines(1)[0]
	if got := l.Request.Header["Authorization"]; len(got) != 1 || got[0] != "Bearer "+phKey {
		t.Fatalf("recorded Authorization %q, want the placeholder kept", got)
	}
}
