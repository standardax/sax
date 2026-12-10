package runner

import (
	"fmt"
	"strings"

	"github.com/standardax/sax/internal/rec"
)

// persona is Handle.Persona: the simulated user's next message, from Spec.Persona, given the
// conversation so far (each turn's message and reply), redacted of the run's real values as the
// judge's bundle is. A limit that stopped the run unwinds Drive first.
func (r *run) persona(system string, maxTokens int) (string, bool) {
	r.stopIfLimited()
	if r.spec.Persona == nil || r.sess == nil || r.rec.Incomplete != "" || len(r.rec.Turns) == 0 {
		return "", false
	}
	user := string(r.redact([]byte(personaTranscript(r.rec.Turns))))
	out, err := r.spec.Persona(r.ctx, system, user, maxTokens)
	r.stopIfLimited()
	if err != nil {
		r.notes = append(r.notes, "persona: no reply: "+string(r.redact([]byte(err.Error()))))
		return "", false
	}
	out = strings.TrimSpace(out)
	r.personaCalls++
	return out, out != ""
}

// personaTranscript is the conversation as the simulated user reads it: their messages and the
// assistant's replies, in order, then what's asked of them.
func personaTranscript(turns []rec.Turn) string {
	var b strings.Builder
	b.WriteString("The conversation so far between you (the user) and an AI coding assistant:\n")
	for _, t := range turns {
		fmt.Fprintf(&b, "\n[you]\n%s\n\n[assistant]\n%s\n", t.Message, t.Reply)
	}
	b.WriteString("\nWrite your next message to the assistant, as the user, and nothing else.")
	return b.String()
}
