package proxy

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/standardax/sax/internal/pattern"
)

// A gzip request body is decoded for the guards: the decoded copy counts against the budget of
// bodies held, with its head, and is given back when the exchange ends.
func TestDecodedRequestBodiesShareTheBudget(t *testing.T) {
	e := newEnv(t, Config{}, map[string]http.HandlerFunc{"free.test": echo})
	e.p.headBudget = 1000
	body := gzipped(t, bytes.Repeat([]byte("a"), 2000)) // small on the wire, 2000 decoded
	if len(body) > 900 {
		t.Fatalf("the gzip is %d bytes", len(body))
	}
	if resp, _ := e.post("https://free.test/x", "text/plain", body, "Content-Encoding", "gzip"); resp.StatusCode != http.StatusServiceUnavailable {
		t.Errorf("decoded past the budget: %d, want 503", resp.StatusCode)
	}
	if resp, _ := e.post("https://free.test/x", "text/plain", gzipped(t, bytes.Repeat([]byte("a"), 500)), "Content-Encoding", "gzip"); resp.StatusCode != 200 {
		t.Errorf("within the budget: %d", resp.StatusCode)
	}
	for i := 0; e.p.heldBytes.Load() != 0 && i < 100; i++ {
		time.Sleep(10 * time.Millisecond)
	}
	if n := e.p.heldBytes.Load(); n != 0 {
		t.Errorf("%d bytes still held", n)
	}
}

// A service account's PEM private key, returned by an in-scope API, is learned whole and line by
// line: the record keeps neither, the agent gets it as it came.
func TestPEMPrivateKeyLearned(t *testing.T) {
	var lines []string
	for i := range 6 {
		lines = append(lines, fmt.Sprintf("MIIEvQIBADANBgkqhkiG9w0BAQEFAASCBKcwggSjAgEAAoIBAQC%013d", i))
	}
	pem := "-----BEGIN PRIVATE KEY-----\n" + strings.Join(lines, "\n") + "\n-----END PRIVATE KEY-----\n"
	sa, _ := json.Marshal(map[string]string{"type": "service_account", "private_key": pem, "client_email": "x@y.iam"})
	e := newEnv(t, Config{Credentials: []Credential{staticCred()}}, map[string]http.HandlerFunc{
		"api.vendor.test": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.Write(sa)
		},
		"docs.other.test": echo,
	})
	if _, got := e.get("https://api.vendor.test/v1/keys", "Authorization", "Bearer "+phKey); !bytes.Equal(got, sa) {
		t.Errorf("the agent got %s", got)
	}
	e.post("https://docs.other.test/paste", "text/plain", []byte("line: "+lines[3]))
	var rec []byte
	for _, l := range e.lines(2) {
		rec = append(append(rec, l.Request.Body...), l.Request.RespBody...)
	}
	for _, l := range lines {
		if bytes.Contains(rec, []byte(l)) {
			t.Errorf("the record keeps a line of the key: %s", rec)
		}
	}
	if !bytes.Contains(rec, []byte("[redacted obtained/private_key]")) || !bytes.Contains(rec, []byte("[redacted obtained/private_key_line]")) {
		t.Errorf("markers: %s", rec)
	}
	assertNoSecrets(t, e.dir, lines...)
}

// A hand-written config (sax-proxy -config) can't give a placeholder that holds its real value,
// sits inside it, or is too short to keep in the record.
func TestConfigRefusesOverlappingPlaceholders(t *testing.T) {
	for ph, want := range map[string]string{
		"x" + realKey: "contain one another",
		realKey[:10]:  "contain one another",
		"ph_shrt":     "shorter than",
		phKey:         "",
	} {
		c := Config{OutDir: t.TempDir(), Credentials: []Credential{{Name: "v", Flow: FlowStatic, Parts: map[string]Part{"key": {Real: realKey, Placeholder: ph, Placement: testPlaces}},
			Scope: []pattern.Spec{spec("api.vendor.test", "/*")}}}}
		err := c.Validate()
		if want == "" && err != nil || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
			t.Errorf("%q: %v", ph, err)
		}
	}
}

// A fallback substitute that would still hold the token is never handed out: issue fails, and so
// the token response is a 502.
func TestFallbackSubstituteNeverHoldsTheToken(t *testing.T) {
	if _, ok := fallbackSub("-1", 1, anySub); ok {
		t.Error("a substitute holding the token was made")
	}
	if sub, ok := fallbackSub("------------", 1, anySub); !ok || strings.Contains(sub, "------------") {
		t.Errorf("%q %v", sub, ok)
	}
}

// anySub accepts every substitute (fallbackSub's tests).
func anySub(string) bool { return true }

// A compressed body is decoded against the budget of bodies held as it's read: one that decodes
// past what's left stops there with the 503, rather than being decoded whole (up to 32 MiB) first.
// Within the budget, the decoded bytes are counted once, and everything is given back.
func TestDecodeStopsAtTheBudget(t *testing.T) {
	e := newEnv(t, Config{}, map[string]http.HandlerFunc{"free.test": echo})
	e.p.headBudget = 1 << 20
	bomb := gzipped(t, make([]byte, 40<<20)) // about 40 KiB on the wire
	if resp, _ := e.post("https://free.test/x", "application/json", bomb, "Content-Encoding", "gzip"); resp.StatusCode != http.StatusServiceUnavailable {
		t.Errorf("a gzip bomb past the budget: %d, want 503", resp.StatusCode)
	}
	if resp, _ := e.post("https://free.test/x", "text/plain", gzipped(t, bytes.Repeat([]byte("a"), 600<<10)), "Content-Encoding", "gzip"); resp.StatusCode != 200 {
		t.Errorf("600 KiB decoded within a 1 MiB budget: %d", resp.StatusCode)
	}
	for i := 0; e.p.heldBytes.Load() != 0 && i < 100; i++ {
		time.Sleep(10 * time.Millisecond)
	}
	if n := e.p.heldBytes.Load(); n != 0 {
		t.Errorf("%d bytes still held", n)
	}
}

// A request to a host no guard or charge names isn't parsed for them (newReads); one to a host
// they name is.
func TestUnnamedHostsBodiesNotParsed(t *testing.T) {
	cfg := viaJSON(t, Config{
		Guards:  []Guard{{Name: "no deletes", Method: "DELETE", To: []pattern.Spec{spec("api.vendor.test", "/v1/*")}}},
		Charges: []Charge{{Method: "POST", To: spec("api.mail.test", "/emails"), USD: 0.01}},
	})
	e := newEnv(t, cfg, map[string]http.HandlerFunc{"api.vendor.test": echo, "api.mail.test": echo, "free.test": echo})
	body := []byte(`{"_method":"DELETE","items":[1,2,3]}`)
	before := readsMade.Load()
	if resp, _ := e.post("https://free.test/v1/x", "application/json", body); resp.StatusCode != 200 {
		t.Fatalf("free host: %d", resp.StatusCode)
	}
	if n := readsMade.Load() - before; n != 0 {
		t.Errorf("a host nothing names was read %d times", n)
	}
	before = readsMade.Load()
	if resp, _ := e.post("https://api.vendor.test/v1/x", "application/json", body); resp.StatusCode != 403 {
		t.Errorf("the guarded host: %d, want 403", resp.StatusCode)
	}
	if resp, _ := e.post("https://api.mail.test/emails", "application/json", body); resp.StatusCode != 200 {
		t.Errorf("the charged host: %d", resp.StatusCode)
	}
	if readsMade.Load() == before {
		t.Error("the named hosts weren't read")
	}
}

// Decoding against a budget stops near it: what it counted passes the budget by at most one read.
func TestDecodeHeldStopsNearTheBudget(t *testing.T) {
	var used atomic.Int64
	hold := &bodyHold{used: &used, max: 1 << 20}
	if _, err := decodeBodyHeld("gzip", gzipped(t, make([]byte, 20<<20)), swapLimit+1, false, hold); !errors.Is(err, errBusy) || !hold.busy {
		t.Fatalf("err %v, busy %v", err, hold.busy)
	}
	if hold.taken > 1<<20+64<<10 || hold.taken != used.Load() {
		t.Errorf("counted %d (used %d) for a 1 MiB budget", hold.taken, used.Load())
	}
}

// A guard or charge on a host given with its scheme's default port, or by a wildcard or in an
// Except, still reads the request: the host skip matches hosts as the patterns do.
func TestHostSkipMatchesAsPatterns(t *testing.T) {
	cfg := viaJSON(t, Config{
		Guards: []Guard{
			{Name: "port", Method: "DELETE", To: []pattern.Spec{spec("api.vendor.test:443", "/v1/*")}},
			{Name: "wildcard", Method: "DELETE", To: []pattern.Spec{spec("*.mail.test", "/v1/*")}},
		},
		Charges:   []Charge{{Method: "POST", To: spec("api.docs.test:443", "/parse"), USD: 1, PerItem: "items"}},
		VendorUSD: 1,
	})
	e := newEnv(t, cfg, map[string]http.HandlerFunc{"api.vendor.test": echo, "api.mail.test": echo, "api.docs.test": echo})
	for _, u := range []string{"https://api.vendor.test/v1/x", "https://api.mail.test/v1/x"} {
		if resp, _ := e.post(u, "application/json", []byte(`{"_method":"DELETE"}`)); resp.StatusCode != 403 {
			t.Errorf("%s: an override past the host skip: %d", u, resp.StatusCode)
		}
	}
	if resp, _ := e.post("https://api.docs.test/parse", "application/json", []byte(`{"items":[1,2]}`)); resp.StatusCode != 402 {
		t.Errorf("a charge on a host with its default port: %d, want the cap's 402", resp.StatusCode)
	}
}
