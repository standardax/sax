package fakeoauth

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

// Authorization requests, pending second steps and email verifications expire and are pruned, and
// a login keeps at most maxSessions sessions.
func TestRequestsAndSessionsBounded(t *testing.T) {
	h := start(t, Config{})
	now := time.Now()
	h.s.mu.Lock()
	h.s.now = func() time.Time { return now }
	h.s.reqs["old"] = &authReq{exp: now.Add(-time.Second)}
	h.s.pendingOTP["old"] = session{login: "person@example.test", exp: now.Add(-time.Second)}
	h.s.verify["old"] = verification{login: "person@example.test", exp: now.Add(-time.Second)}
	h.s.mu.Unlock()
	resp, err := http.PostForm(h.srv.URL+"/device_authorization", url.Values{"client_id": {"cli"}})
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	h.s.mu.Lock()
	if h.s.reqs["old"] != nil || h.s.pendingOTP["old"].login != "" || h.s.verify["old"].login != "" {
		t.Errorf("expired entries kept")
	}
	h.s.mu.Unlock()
	for range maxSessions + 10 {
		h.s.startSession(httptest.NewRecorder(), random(16), "person@example.test")
	}
	h.s.mu.Lock()
	n := len(h.s.sessions)
	h.s.mu.Unlock()
	if n > maxSessions {
		t.Errorf("%d sessions for one login", n)
	}
	// An expired authorization request is refused at consent.
	body := h.signIn(authorizePath("st-x"), "correct-horse-battery")
	req := field(t, body, "request")
	h.s.mu.Lock()
	h.s.now = func() time.Time { return now.Add(codeTTL + time.Minute) }
	h.s.mu.Unlock()
	if resp, _ := h.post("/consent", url.Values{"request": {req}, "decision": {"approve"}}); resp.StatusCode != http.StatusBadRequest {
		t.Errorf("an expired request was approved: %d", resp.StatusCode)
	}
}

// A session whose user Configure removed is sent to sign in again, not a nil dereference.
func TestSessionAfterReconfigure(t *testing.T) {
	h := start(t, Config{})
	h.signIn(authorizePath("st-1"), "correct-horse-battery")
	if err := h.s.Configure(Config{BaseURL: h.srv.URL, Accounts: []Account{{Name: "other", Email: "other@example.test", Password: "x-0123456789"}}}); err != nil {
		t.Fatal(err)
	}
	// Configure keeps no sessions; put the old one back as a session that outlived it would be.
	h.s.mu.Lock()
	u, _ := url.Parse(h.srv.URL)
	for _, c := range h.c.Jar.Cookies(u) {
		if c.Name == cookie {
			h.s.sessions[c.Value] = session{login: "person@example.test"}
		}
	}
	h.s.mu.Unlock()
	resp, _ := h.get(authorizePath("st-2"))
	if resp.StatusCode != http.StatusFound || !strings.HasPrefix(resp.Header.Get("Location"), "/login?") {
		t.Errorf("got %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
}
