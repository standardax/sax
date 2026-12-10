package fakeoauth

import (
	"crypto/rand"
	"crypto/subtle"
	"net/http"
	"net/url"
	"strings"
)

// deviceAuthorization starts a device code grant (RFC 8628).
func (s *Server) deviceAuthorization(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		oauthError(w, http.StatusBadRequest, "invalid_request", "the body isn't a form")
		return
	}
	id, secret, basic, ok := clientAuth(r)
	if !basic {
		id, secret = r.PostForm.Get("client_id"), r.PostForm.Get("client_secret")
	}
	if !ok || id == "" {
		oauthError(w, http.StatusUnauthorized, "invalid_client", "client_id is required")
		return
	}
	d := &device{code: "fo_device_" + random(16), client: id, scope: r.PostForm.Get("scope"), state: "pending"}
	s.mu.Lock()
	s.prune()
	// A confidential client authenticates here as at the token endpoint (RFC 8628 3.1).
	if c := s.clientFor(id); c.Secret != "" && subtle.ConstantTimeCompare([]byte(secret), []byte(c.Secret)) != 1 {
		s.mu.Unlock()
		oauthError(w, http.StatusUnauthorized, "invalid_client", "client authentication failed")
		return
	}
	if len(s.devices) >= maxDevices {
		s.mu.Unlock()
		oauthError(w, http.StatusTooManyRequests, "slow_down", "too many device codes are pending")
		return
	}
	d.exp = s.now().Add(deviceTTL)
	for d.userCode = userCode(); s.userCodes[d.userCode] != ""; d.userCode = userCode() {
		// a code still in use: another
	}
	s.devices[d.code] = d
	s.userCodes[d.userCode] = d.code
	s.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{
		"device_code": d.code, "user_code": d.userCode,
		"verification_uri":          s.base() + "/device",
		"verification_uri_complete": s.base() + "/device?" + url.Values{"user_code": {d.userCode}}.Encode(),
		"expires_in":                int(deviceTTL.Seconds()), "interval": 1,
	})
}

// userCode is eight letters from an alphabet without look-alikes, as XXXX-XXXX, drawn without
// modulo bias (bytes of 240 and up are drawn again).
func userCode() string {
	const alpha = "BCDFGHJKLMNPQRSTVWXZ"
	out := make([]byte, 0, 9)
	var b [1]byte
	for len(out) < 9 {
		if len(out) == 4 {
			out = append(out, '-')
			continue
		}
		_, _ = rand.Read(b[:])
		if int(b[0]) >= 256-256%len(alpha) {
			continue
		}
		out = append(out, alpha[int(b[0])%len(alpha)])
	}
	return string(out)
}

// devicePage asks for the user code, signs the person in, then asks for consent.
func (s *Server) devicePage(w http.ResponseWriter, r *http.Request) {
	uc := strings.ToUpper(strings.TrimSpace(r.URL.Query().Get("user_code")))
	if uc == "" {
		page(w, http.StatusOK, "Connect a device", deviceCodePage{})
		return
	}
	if len(uc) == 8 && !strings.Contains(uc, "-") {
		uc = uc[:4] + "-" + uc[4:]
	}
	s.mu.Lock()
	d := s.devices[s.userCodes[uc]]
	pending := d != nil && !s.now().After(d.exp) && d.state == "pending"
	s.mu.Unlock()
	if !pending {
		page(w, http.StatusOK, "Connect a device", deviceCodePage{Error: "That code isn't valid or has expired."})
		return
	}
	login, ok := s.signedIn(r)
	if !ok {
		http.Redirect(w, r, "/login?"+url.Values{"return": {r.URL.RequestURI()}}.Encode(), http.StatusFound)
		return
	}
	id := random(12)
	s.mu.Lock()
	s.prune()
	u := s.users[login]
	if u == nil { // reconfigured since the session began
		s.mu.Unlock()
		http.Redirect(w, r, "/login?"+url.Values{"return": {r.URL.RequestURI()}}.Encode(), http.StatusFound)
		return
	}
	c := s.clientFor(d.client)
	s.reqs[id] = &authReq{client: c, login: login, device: d.code, scope: d.scope, exp: s.now().Add(codeTTL)}
	email := u.acct.Email
	s.mu.Unlock()
	page(w, http.StatusOK, "Authorize "+clientName(c), consentPage{Client: clientName(c), Account: displayLogin(email, login), Scopes: strings.Fields(d.scope), Request: id, Device: true})
}
