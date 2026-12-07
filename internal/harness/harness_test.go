package harness

import (
	"strings"
	"testing"

	"github.com/standardax/sax/internal/rec"
)

// A turn that reported no tokens has no usage, not 0 tokens.
func TestReported(t *testing.T) {
	if Reported(rec.Usage{}) != nil || Reported(rec.Usage{Output: 1}) == nil {
		t.Error("Reported")
	}
}

// A model with no price is named "(unknown)" when the harness didn't say, with its note once.
func TestNoPrice(t *testing.T) {
	var r TurnResult
	r.NoPrice("")
	if r.Unpriced != "(unknown)" || len(r.NoteOnce) != 1 || strings.Join(r.Notes, "") != r.NoteOnce[0] ||
		r.Notes[0] != "no price for model (unknown): the run's cost is left at $0 (give it in -prices)" {
		t.Errorf("%+v", r)
	}
}
