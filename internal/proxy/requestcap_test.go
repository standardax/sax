package proxy

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/standardax/sax/internal/pattern"
	"github.com/standardax/sax/internal/proxyenv"
	"github.com/standardax/sax/internal/rec"
)

// noTarpit drops the pause before a refusal at the request cap, for the test.
func noTarpit(t *testing.T) {
	old := requestCapTarpit
	requestCapTarpit = time.Millisecond
	t.Cleanup(func() { requestCapTarpit = old })
}

// The attempt's request cap counts the agent's requests that carry a run credential: past it,
// each gets the neutral refusal, recorded as "request cap", and never reaches the vendor. The
// harness's own traffic, requests without a credential, a keyless credential's (under its own
// cap) and requests a guard refused don't count.
func TestRequestCapRefusesPastIt(t *testing.T) {
	noTarpit(t)
	cfg := viaJSON(t, Config{
		Credentials:  []Credential{placedCred("header:Authorization")},
		HarnessHosts: []string{"api.model.test"},
		Guards:       []Guard{{Name: "no deletes", Method: "DELETE", To: []pattern.Spec{spec("api.vendor.test", "/v1/*")}}},
		Keyless:      []Keyless{{Name: "other", Scope: []pattern.Spec{spec("api.other.test", "/*")}, Placeholders: []string{"kl_qqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqq"}, Cap: 50}},
		MaxRequests:  3,
	})
	e := newEnv(t, cfg, map[string]http.HandlerFunc{"api.vendor.test": echo, "api.model.test": echo, "api.other.test": echo, "docs.vendor.test": echo})
	auth := []string{"Authorization", "Bearer " + phKey}
	// Not counted: the harness's, unkeyed, keyless, guard-refused.
	e.get("https://api.model.test/v1/messages", auth...)
	e.get("https://docs.vendor.test/v1/x")
	e.get("https://api.vendor.test/v1/x")
	e.get("https://api.other.test/v1/x", "Authorization", "Bearer kl_qqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqq")
	del, _ := http.NewRequest("DELETE", "https://api.vendor.test/v1/x", nil)
	del.Header.Set(auth[0], auth[1])
	if resp, _ := e.do(del); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("the guard: %d", resp.StatusCode)
	}
	before := e.upstreamCount()
	var statuses []int
	for i := 0; i < 5; i++ {
		resp, body := e.get("https://api.vendor.test/v1/items?page="+string(rune('1'+i)), auth...)
		statuses = append(statuses, resp.StatusCode)
		if resp.StatusCode == http.StatusForbidden && string(body) != wantForbidden {
			t.Errorf("the cap's refusal isn't the neutral one: %s", body)
		}
	}
	if want := []int{200, 200, 200, 403, 403}; !equalInts(statuses, want) {
		t.Fatalf("statuses %v, want %v", statuses, want)
	}
	if n := e.upstreamCount() - before; n != 3 {
		t.Errorf("the vendor saw %d of the capped requests, want 3", n)
	}
	ls := e.lines(10)
	for i, l := range ls {
		capped := i >= 8
		if (l.Request.Refused == rec.RefusedRequestCap) != capped {
			t.Errorf("line %d (%s) refused %q, want capped %v", i, l.Request.URL, l.Request.Refused, capped)
		}
	}
	if ls[4].Request.Blocked != "no deletes" {
		t.Errorf("the guard's refusal became %q/%q", ls[4].Request.Blocked, ls[4].Request.Refused)
	}
	assertNoSecrets(t, e.dir, realKey)
}

// With a host file, the agent's container's requests count only from the session's start
// (HostSpend.Session) until grading's (HostSpend.Grading, latched): Prepare's before it and Grade's
// commands after it don't.
func TestRequestCapCountsTheSessionOnly(t *testing.T) {
	noTarpit(t)
	host := filepath.Join(t.TempDir(), "host-spend.json")
	write := func(h HostSpend) {
		b, _ := json.Marshal(h)
		if err := os.WriteFile(host, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cfg := viaJSON(t, Config{Credentials: []Credential{placedCred("header:Authorization")}, MaxRequests: 2, HostSpendFile: host})
	e := newEnv(t, cfg, map[string]http.HandlerFunc{"api.vendor.test": echo})
	get := func() int {
		resp, _ := e.get("https://api.vendor.test/v1/items", "Authorization", "Bearer "+phKey)
		return resp.StatusCode
	}
	var got []int
	for i := 0; i < 3; i++ { // no file yet: Prepare's
		got = append(got, get())
	}
	write(HostSpend{Session: true})
	got = append(got, get())
	if err := os.Remove(host); err != nil { // caught missing mid-session: the session's start is latched
		t.Fatal(err)
	}
	got = append(got, get(), get())
	write(HostSpend{Grading: true})
	got = append(got, get())
	write(HostSpend{Session: true}) // grading's start is latched
	got = append(got, get())
	if want := []int{200, 200, 200, 200, 200, 403, 200, 200}; !equalInts(got, want) {
		t.Fatalf("statuses %v, want %v", got, want)
	}
}

func TestRequestCapConfigValidate(t *testing.T) {
	if err := validateCharges(&Config{MaxRequests: -1}); err == nil {
		t.Fatal("a negative max_requests was accepted")
	}
}

// The egress-policy header only tightens: a request carrying it counts against the request cap
// like any other, so a credential whose real value the agent holds (Signing) can't be used past
// the cap by adding the header.
func TestRequestCapCountsEgressPolicyRequests(t *testing.T) {
	noTarpit(t)
	cfg := viaJSON(t, Config{Credentials: []Credential{{
		Name: "webhook", Flow: FlowSigning,
		Parts: map[string]Part{"secret": {Real: realSign}},
		Scope: []pattern.Spec{spec("api.vendor.test", "/*")},
	}}, MaxRequests: 2})
	e := newEnv(t, cfg, map[string]http.HandlerFunc{"api.vendor.test": echo})
	var got []int
	for i := 0; i < 4; i++ {
		resp, _ := e.get("https://api.vendor.test/v1/x", "X-Secret", realSign, proxyenv.EgressHeader, proxyenv.EgressPublicOnly)
		got = append(got, resp.StatusCode)
	}
	if want := []int{200, 200, 403, 403}; !equalInts(got, want) {
		t.Fatalf("statuses with the egress-policy header %v, want %v", got, want)
	}
	if n := e.upstreamCount(); n != 2 {
		t.Errorf("the vendor saw %d requests, want 2", n)
	}
	// The count the header's requests made holds for a plain request after them.
	resp, _ := e.get("https://api.vendor.test/v1/x", "X-Secret", realSign)
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("a plain request after the cap: %d, want 403", resp.StatusCode)
	}
	for _, l := range e.lines(5)[2:] {
		if l.Request.Refused != rec.RefusedRequestCap {
			t.Errorf("%s refused %q, want %q", l.Request.URL, l.Request.Refused, rec.RefusedRequestCap)
		}
	}
}
