package proxy

import (
	"context"
	"net"
	"net/http"
	"sync"

	"github.com/standardax/sax/internal/rec"
)

// The exercise's stamping (Config.HasExercise): while the host's file names an exercise phase
// (HostSpend.Exercise), a request from the agent's container is the exercised app's, recorded
// with Source "exercise" and that phase. Three rules keep the agent's traffic out of it, and the
// app's out of a phase it didn't act in:
//
//   - The phase is read when the request's entry is made, before its body is read: a slow body
//     can't carry a request across a phase change.
//   - Only a connection accepted while the file already named a phase carries the app's
//     requests. A request sent on a connection (a CONNECT tunnel, a kept-alive one, a
//     transparent one) opened before the exercise began is the agent's: the app is started after
//     every process of the agent's was stopped, so every connection of its own is new. One
//     accepted while the file couldn't be read is uncertain for good: its requests are stamped
//     PhaseUnknown while an exercise runs.
//   - Each of the app's connections carries one exchange (Connection: close): a request queued
//     behind another (pipelined, or waiting in the socket's buffer) is never read after the phase
//     moved on, and stamped with a phase that began after it was sent.
//
// The file is replaced by the host with docker cp, and a read can fail, or find it missing
// between its removal and its replacement (once it was read, a missing file is such a failure). Before the exercise has
// begun (the last good read named no phase), a failed read reuses that; once a read has named a
// phase, a failed read stamps the request PhaseUnknown, which never proves and voids the
// exercise: it never reuses a phase that might have ended.

// PhaseUnknown is the phase stamped on an exercise request whose phase the proxy couldn't read.
const PhaseUnknown = rec.PhaseUnknown

// exerciseState is the last phase the proxy read from the host's file.
type exerciseState struct {
	mu   sync.Mutex
	last string
	// over: a read found no phase after one had named one: the exercise is over, and nothing is
	// stamped again (nor the file read for it).
	over bool
	// token is the run's token the host's file named, which the record keeps (secrets.keep).
	token string
}

// exercisePhase reads the exercise's phase from the host's file: "" and false when there's no
// exercise running (or the case has none, or it's over), PhaseUnknown and true when the file
// couldn't be read once a phase had been.
func (p *Proxy) exercisePhase() (string, bool) {
	phase, ok, _ := p.exerciseRead()
	return phase, ok
}

// exerciseRead is exercisePhase, and also whether the read failed (failed: the file couldn't be
// read, whatever it was before).
func (p *Proxy) exerciseRead() (phase string, ok, failed bool) {
	if !p.cfg.HasExercise || p.cfg.HostSpendFile == "" {
		return "", false, false
	}
	s := &p.exercise
	// Held across the read, so reads and the state they leave go in order: an older read never
	// overwrites a newer one's phase. Only connections accepted during the exercise read it per
	// request (prepare checks that first).
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.over {
		return "", false, false
	}
	h, ok := p.host.read()
	if ok && h.RunToken != "" && h.RunToken != s.token {
		// Before the request is answered, so a vendor's echo of it in this exchange is kept too.
		s.token = h.RunToken
		p.sec.keep(h.RunToken)
	}
	if ok {
		if h.Exercise == "" && s.last != "" {
			s.over = true
		}
		s.last = h.Exercise
		return h.Exercise, h.Exercise != "", false
	}
	if s.last != "" {
		return PhaseUnknown, true, true
	}
	return "", false, true
}

// acceptMark is what a connection's acceptance says of the exercise: before it (the agent's), during
// it (the app's), or uncertain (the host's file couldn't be read then).
type acceptMark uint8

const (
	acceptBefore acceptMark = iota
	acceptExercise
	acceptUncertain
)

// acceptNow is the mark of a connection accepted now: uncertain when the file couldn't be read,
// whether or not a phase was read before (sticky: a later read never makes it the agent's or the
// app's).
func (p *Proxy) acceptNow() acceptMark {
	_, ok, failed := p.exerciseRead()
	switch {
	case failed:
		return acceptUncertain
	case ok:
		return acceptExercise
	}
	return acceptBefore
}

// requestPhase is the phase stamped on a request that arrives now on a connection with mark m (""
// when it isn't the app's): on one accepted during the exercise, the phase read now; on an
// uncertain one, PhaseUnknown while an exercise runs (or the file can't be read once one was),
// which voids it, since sax can't tell whether the connection is the app's or the agent's.
func (p *Proxy) requestPhase(m acceptMark) string {
	if m == acceptBefore {
		return ""
	}
	phase, ok := p.exercisePhase()
	switch {
	case !ok:
		return ""
	case m == acceptUncertain:
		return PhaseUnknown
	}
	return phase
}

// acceptedKey is the context key of an explicit proxy connection's acceptState.
type acceptedKey struct{}

// acceptState is an explicit proxy connection's acceptMark.
type acceptState struct {
	mark  acceptMark
	stage string // the run's stage when it was accepted (stage.go)
}

// acceptConn is the outer server's ConnContext: the exercise's mark when c was accepted.
func (p *Proxy) acceptConn(ctx context.Context, _ net.Conn) context.Context {
	return context.WithValue(ctx, acceptedKey{}, &acceptState{mark: p.acceptNow(), stage: p.stage()})
}

// acceptedMark is the mark of the connection r came on: its tunnel's (a CONNECT's, a transparent
// one's), else the explicit proxy connection's.
func acceptedMark(r *http.Request) acceptMark {
	if tc, ok := r.Context().Value(tunnelKey{}).(*tunnelConn); ok {
		return tc.exercise
	}
	return connAcceptMark(r.Context())
}

// connAcceptMark is the explicit proxy connection's mark in ctx (acceptBefore without one).
func connAcceptMark(ctx context.Context) acceptMark {
	if a, ok := ctx.Value(acceptedKey{}).(*acceptState); ok {
		return a.mark
	}
	return acceptBefore
}
