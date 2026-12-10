// Package harness is what every agent harness gives the runner: a Session that plays a run's
// turns, each giving a TurnResult. Each driver's own session (claudecode, codex, agy, opencode, pi,
// cursor, chat) is one; the runner applies a turn's notes alike for all of them.
package harness

import (
	"context"
	"errors"
	"fmt"

	"github.com/standardax/sax/internal/rec"
)

// ErrTimeLimit is what a turn's error wraps when the harness itself cut the turn at the run's
// remaining time, which sax gave it (agy's print timeout): the run stops as a timeout, not for what
// the cut left unreported.
var ErrTimeLimit = errors.New("the harness cut its turn at the run's remaining time")

// Session plays a run's turns.
type Session interface {
	// Turn sends message as the turn name and waits for the agent to finish it. It returns what
	// it parsed even with an error: the runner records the result's events and reply either way,
	// and an error makes the run incomplete.
	Turn(ctx context.Context, name, message string) (TurnResult, error)
	// Close ends the session's own processes before the sandbox goes (chat's MCP sessions); a
	// no-op for a harness that has none.
	Close()
}

// TurnResult is one turn's outcome, for the record: the agent's reply; its cost in dollars (or,
// for a harness that reports only tokens, Usage, priced by its driver), and Unpriced when that cost
// isn't all of what the turn spent (no price, or the turn ended before its spend was reported);
// the harness's version and model when it says; the turn's Events; the raw transcript
// (Raw, redacted before it's kept); the credentials it asked for; and notes for the run.
//
// Cut and NoteOnce are for the runner, which applies them to Notes and clears them: Cut says
// what of the turn's output a driver cut, and NoteOnce are the notes of Notes the run keeps only
// the first time they're given.
type TurnResult struct {
	Reply          string
	CostUSD        float64
	Version, Model string // the harness's version and the model it used, when it says
	Events         rec.Events
	Raw            []byte   // the transcript as received, kept redacted in the run folder
	AskedFor       []string // credentials the turn asked for (a reference script's sax-ref ask)
	Notes          []string // for the run's notes, in order
	// Unpriced names the model whose spend this turn didn't count, "(unknown)" when the harness
	// didn't say: the price table lacks it (NoPrice), or the turn ended before the harness
	// reported what it spent (Unreported). The run's spend is then unknown; Notes say which.
	Unpriced string
	Usage    *rec.Usage // the turn's tokens, when the harness reported them
	Cut      string     `json:",omitempty"` // what of the turn's output was cut
	NoteOnce []string   `json:",omitempty"` // notes of Notes kept once per session
}

// Once adds note to the turn's notes, to be kept only the first time the session gives it.
func (t *TurnResult) Once(note string) {
	t.Notes = append(t.Notes, note)
	t.NoteOnce = append(t.NoteOnce, note)
}

// Unpriced is the model a turn's uncounted spend is named by in the record: "(unknown)" when the
// harness didn't say.
func Unpriced(model string) string {
	if model == "" {
		return "(unknown)"
	}
	return model
}

// PriceNote is the run's note about a model with no price.
func PriceNote(model string) string {
	return fmt.Sprintf("no price for model %s: the run's cost is left at $0 (give it in -prices)", model)
}

// NoPrice marks t unpriced for model, with the note once per model.
func (t *TurnResult) NoPrice(model string) {
	t.Unpriced = Unpriced(model)
	t.Once(PriceNote(t.Unpriced))
}

// Unreported marks t's spend unknown: turn ended before harness h reported what it spent (its
// final accounting: a result line, a completed turn, a settled session), so what it cost isn't
// all counted, and a $0 or a partial sum would let a spend cap stay open.
func (t *TurnResult) Unreported(h, turn string) {
	t.Unpriced = Unpriced(t.Model)
	t.Notes = append(t.Notes, UnreportedNote(h, turn))
}

// UnreportedNote is the run's note about a turn whose spend was never reported.
func UnreportedNote(h, turn string) string {
	return fmt.Sprintf("%s: turn %s ended before its spend was reported: the run's cost is unknown", h, turn)
}

// Reported is a turn's usage, or nil when the driver reported none (all zero): a turn that never
// got a model response has no usage, not 0 tokens.
func Reported(u rec.Usage) *rec.Usage {
	if u == (rec.Usage{}) {
		return nil
	}
	return &u
}
