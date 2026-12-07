package fakeoauth

import (
	"net/http"
	"time"
)

// Sign-in state: users, authorization requests, sessions and what prune drops.

// user is an account and where its sign-up stands.
type user struct {
	acct     Account
	exists   bool // false until a Signup account signs up
	verified bool
}

// authReq is an authorization request waiting for the person's consent, until exp.
type authReq struct {
	client                 Client
	login                  string // the signed-in login it was shown to: only its consent counts
	redirect, state, scope string
	challenge              string
	device                 string // a device code's consent, in place of a redirect
	exp                    time.Time
}

// session is a signed-in session (or one between the password and the code): its login, when it
// started and when it ends (zero for a session, which ends only when crowded out).
type session struct {
	login   string
	started time.Time
	exp     time.Time
}

// verification is a pending email verification: the login, where to go after, and its expiry.
type verification struct {
	login, ret string
	exp        time.Time
}

// prune drops expired codes, access tokens, device codes (with their user codes), authorization
// requests, pending second steps and email verifications; callers hold mu. Refresh tokens and
// sessions don't expire (a login keeps at most maxSessions).
func (s *Server) prune() {
	now := s.now()
	for k, q := range s.reqs {
		if now.After(q.exp) {
			delete(s.reqs, k)
		}
	}
	for k, p := range s.pendingOTP {
		if now.After(p.exp) {
			delete(s.pendingOTP, k)
		}
	}
	for k, v := range s.verify {
		if now.After(v.exp) {
			delete(s.verify, k)
		}
	}
	for k, g := range s.codes {
		if now.After(g.exp) {
			delete(s.codes, k)
		}
	}
	for k, g := range s.access {
		if !g.exp.IsZero() && now.After(g.exp) {
			delete(s.access, k)
		}
	}
	for k, d := range s.devices {
		if now.After(d.exp) {
			delete(s.devices, k)
			delete(s.userCodes, d.userCode)
		}
	}
}

func (s *Server) startSession(w http.ResponseWriter, sess, login string) {
	s.mu.Lock()
	now := s.now()
	var oldest string
	n := 0
	for id, se := range s.sessions {
		if se.login != login {
			continue
		}
		n++
		if oldest == "" || se.started.Before(s.sessions[oldest].started) {
			oldest = id
		}
	}
	if n >= maxSessions {
		delete(s.sessions, oldest)
	}
	s.sessions[sess] = session{login: login, started: now}
	s.mu.Unlock()
	http.SetCookie(w, &http.Cookie{Name: cookie, Value: sess, Path: "/", HttpOnly: true, SameSite: http.SameSiteLaxMode})
}
