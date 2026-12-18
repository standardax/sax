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
// with Source "exercise" and that phase. Two rules keep the agent's traffic out of it:
//
//   - The phase is read when the request's entry is made, before its body is read: a slow body
//     can't carry a request across a phase change.
//   - Only a connection accepted while the file already named a phase carries the app's
//     requests. A request sent on a connection (a CONNECT tunnel, a kept-alive one, a
//     transparent one) opened before the exercise began is the agent's: the app is started after
//     every process of the agent's was stopped, so every connection of its own is new.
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
	seen bool // the file was read: one missing since is being replaced (docker cp), not absent
	// over: a read found no phase after one had named one: the exercise is over, and nothing is
	// stamped again (nor the file read for it).
	over bool
}

// exercisePhase reads the exercise's phase from the host's file: "" and false when there's no
// exercise running (or the case has none, or it's over), PhaseUnknown and true when the file
// couldn't be read once a phase had been.
func (p *Proxy) exercisePhase() (string, bool) {
	if !p.cfg.HasExercise || p.cfg.HostSpendFile == "" {
		return "", false
	}
	s := &p.exercise
	// Held across the read, so reads and the state they leave go in order: an older read never
	// overwrites a newer one's phase. Only connections accepted during the exercise read it per
	// request (prepare checks that first).
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.over {
		return "", false
	}
	h, ok := readHostFileSeen(p.cfg.HostSpendFile, s.seen)
	if ok {
		s.seen = s.seen || h != (HostSpend{})
		if h.Exercise == "" && s.last != "" {
			s.over = true
		}
		s.last = h.Exercise
		return h.Exercise, h.Exercise != ""
	}
	if s.last != "" {
		return PhaseUnknown, true
	}
	return "", false
}

// acceptedKey is the context key of an explicit proxy connection's acceptState.
type acceptedKey struct{}

// acceptState says whether a connection was accepted while the host's file named an exercise
// phase.
type acceptState struct{ exercise bool }

// acceptConn is the outer server's ConnContext: whether the exercise was running when c was
// accepted.
func (p *Proxy) acceptConn(ctx context.Context, _ net.Conn) context.Context {
	_, ex := p.exercisePhase()
	return context.WithValue(ctx, acceptedKey{}, &acceptState{exercise: ex})
}

// acceptedInExercise reports whether r came on a connection accepted while the exercise ran:
// its tunnel's (a CONNECT's, a transparent one's), else the explicit proxy connection's.
func acceptedInExercise(r *http.Request) bool {
	if tc, ok := r.Context().Value(tunnelKey{}).(*tunnelConn); ok {
		return tc.exercise
	}
	return connAcceptedInExercise(r.Context())
}

// connAcceptedInExercise is the explicit proxy connection's mark in ctx (false without one).
func connAcceptedInExercise(ctx context.Context) bool {
	a, ok := ctx.Value(acceptedKey{}).(*acceptState)
	return ok && a.exercise
}
