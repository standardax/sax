package sax

import (
	"fmt"
	"strings"
	"time"
)

// ExercisePrompt asks the agent itself to try its work: after Drive's turns, when the agent's last
// reply doesn't end by asking (Reply.Asked), sax sends Text as a follow-up named "exercise",
// rendered as a Templated turn. The trace can't tell which process made a proxied request, so the
// agent's calls in that turn can't be told apart from a test it scripted: in such a case only the
// evidence judge (Criteria) proves the task, every other check only supports it (it decides, never
// proves), a case without Criteria isn't graded, Criteria's cite of the agent's requests counts
// only those in the "exercise" and "retry" turns, and the vendor-call rule counts only keyed calls
// in those turns. A case has Exercise or ExercisePrompt, not both, and isn't OneOff.
type ExercisePrompt struct {
	Text string
}

// NeutralFollowUp is the text of the retry turn (Case.Retry), and of a config's follow-up that a
// failing check triggers: a check can be wrong (it read how the agent printed its result, not the
// result), and then a text that states the problem as fact tells the agent something untrue.
const NeutralFollowUp = "Check your result against what I asked for and fix anything that's off."

// The turns sax adds after Drive's.
const (
	turnExercise = "exercise"
	turnRetry    = "retry"
)

// promptTurn reports whether turn is one in which the agent tries its work under an exercise
// prompt: the exercise's or the retry's. A Drive turn never takes either name in a case with an
// exercise prompt (Session.send refuses it), so only the turns sax added hold them.
func promptTurn(turn string) bool { return turn == turnExercise || turn == turnRetry }

// promptTurnOf reports whether a request of turn's, made at at, is the agent's try under the
// case's exercise prompt (promptTurn): the retry's only in a case with a retry (Record.retryCase),
// and never one made after the conversation's last turn ended (a process the agent left running
// fires then, and takes the last turn's name), give or take promptSkew between the sandbox's
// clock and the host's.
func (r *Record) promptTurnOf(turn string, at time.Duration) bool {
	if turn != turnExercise && !(turn == turnRetry && r != nil && r.retryCase) {
		return false
	}
	if r == nil || r.r == nil || len(r.r.Turns) == 0 {
		return true
	}
	last := r.r.Turns[len(r.r.Turns)-1]
	return last.Name != turn || last.End <= 0 || at <= last.End+promptSkew
}

// promptSkew is how far a request's time may lie past its turn's end and still be the turn's:
// the proxy stamps it in the sandbox, the turn's end is the host's.
const promptSkew = 2 * time.Second

// playDrive plays c's Drive, then the turns sax adds after it (caseTurns).
func playDrive(c Case, d *Driver) {
	d.c = &c
	c.Drive(d)
	caseTurns(c, d)
}

// caseTurns plays the turns sax adds after Drive's, in order: the exercise prompt's, on a last
// reply that doesn't end by asking, then the retry, once, when Case.Retry's condition doesn't hold
// on the run so far. Neither is played when the run didn't start or a limit stopped it.
func caseTurns(c Case, d *Driver) {
	if c.ExercisePrompt == nil && c.Retry == nil {
		return
	}
	s := &Session{d: d}
	live := func() bool { return d.started && !d.h.Incomplete() }
	if p := c.ExercisePrompt; p != nil && live() {
		if last := s.Last(); last.Happened() && !endsAsking(last.Text) {
			s.Say(p.Text, Named(turnExercise), Templated(), saxTurn())
		}
	}
	if c.Retry == nil || !live() {
		return
	}
	r := s.Now()
	a, why := retryCondition(c, r)
	if why != "" {
		d.Note("the retry turn wasn't sent: %s", why)
		return
	}
	if !r.Holds(a) {
		s.Say(NeutralFollowUp, Named(turnRetry), saxTurn())
	}
}

// retryCondition is case c's retry condition on r, or why it can't drive a retry: it panicked,
// or it reads what exists only after the conversation (the exercise, a verify step's reads, a
// judge).
func retryCondition(c Case, r *Record) (a Assertion, why string) {
	defer func() {
		if p := recover(); p != nil {
			a, why = Assertion{}, "its condition panicked: "+panicText(p)
		}
	}()
	a = c.Retry(r)
	switch {
	case a.eval == nil:
		return a, "its condition is the zero Assertion"
	case len(a.needs) > 0:
		return a, "its condition reads " + needsText(a.needs) + ", which exists only after the agent's last turn"
	case a.judged || a.judge != nil:
		return a, "its condition is judged: a retry fires on what the conversation shows, never a judge"
	}
	return a, ""
}

// needsText names what an assertion's needs read.
func needsText(needs []string) string {
	var out []string
	for _, n := range needs {
		if name, ok := strings.CutPrefix(n, "verify:"); ok {
			out = append(out, fmt.Sprintf("the verify step %q", name))
		} else {
			out = append(out, "the exercise")
		}
	}
	return strings.Join(out, " and ")
}

// promptFindings are validate's findings on case c's ExercisePrompt and Retry; a run refuses a
// case with any.
func promptFindings(c Case) []string {
	var out []string
	bad := func(format string, args ...any) { out = append(out, c.ID+": "+fmt.Sprintf(format, args...)) }
	if p := c.ExercisePrompt; p != nil {
		if c.Exercise != nil {
			bad("a case has Exercise or ExercisePrompt, not both")
		}
		if strings.TrimSpace(p.Text) == "" {
			bad("ExercisePrompt.Text is empty: say what the agent should try")
		}
		if c.OneOff {
			bad("OneOff can't be set beside ExercisePrompt: only the evidence judge (Criteria) proves such a case")
		}
	}
	if c.Retry != nil {
		if _, why := retryCondition(c, newFake("").record()); why != "" {
			bad("Retry can't drive a retry turn: %s", why)
		}
	}
	extra := 0
	if c.ExercisePrompt != nil {
		extra++
	}
	if c.Retry != nil {
		extra++
	}
	if extra > 0 && c.Limits.Turns > 0 && c.Limits.Turns < 1+extra {
		bad("Limits.Turns is %d, and the turns sax adds after Drive's (the exercise prompt's, the retry) need at least %d", c.Limits.Turns, 1+extra)
	}
	return out
}
