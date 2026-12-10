package chat

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/llm"
)

// Only a model call the provider refused (a 4xx but a timeout) or never sent spent nothing.
func TestUnbilled(t *testing.T) {
	for _, c := range []struct {
		err  error
		want bool
	}{
		{&llm.HTTPError{Status: 400}, true},
		{fmt.Errorf("wrapped: %w", &llm.HTTPError{Status: 401}), true},
		{&llm.HTTPError{Status: 429}, true},
		{&llm.KeyNotSetError{Ref: "K"}, true},
		{&llm.HTTPError{Status: 408}, false},
		{&llm.HTTPError{Status: 500}, false},
		{&llm.HTTPError{Status: 504}, false},
		{context.DeadlineExceeded, false},
		{errors.New("unexpected EOF"), false},
	} {
		if got := unbilled(c.err); got != c.want {
			t.Errorf("%v: unbilled %v, want %v", c.err, got, c.want)
		}
	}
}

// failing is a ToolModel whose every call fails with err.
type failing struct {
	scripted
	err error
}

func (f *failing) Chat(context.Context, llm.ChatRequest) (llm.ChatResponse, error) {
	return llm.ChatResponse{}, f.err
}

// A turn is unpriced only after a model response: one whose first call failed spent nothing to
// price (and no usage), and is unreported only when the failed call may have been billed.
func TestUnpricedOnlyAfterAResponse(t *testing.T) {
	r, err := New(&fakeExec{}, &failing{err: &llm.HTTPError{Status: 400}}, nil).Turn(context.Background(), "start", "hi")
	if err == nil || r.Usage != nil || r.Unpriced != "" || r.Notes != nil {
		t.Errorf("refused: err %v, usage %v, unpriced %q, notes %q", err, r.Usage, r.Unpriced, r.Notes)
	}
	r, _ = New(&fakeExec{}, &failing{err: &llm.HTTPError{Status: 500}}, nil).Turn(context.Background(), "start", "hi")
	if r.Usage != nil || r.Unpriced != "fake-model" || !slices.Equal(r.Notes, []string{harness.UnreportedNote("chat", "start")}) {
		t.Errorf("failed: usage %v, unpriced %q, notes %q", r.Usage, r.Unpriced, r.Notes)
	}
	r, _ = New(&fakeExec{}, &scripted{}, nil).Turn(context.Background(), "start", "hi")
	if r.Usage == nil || r.Unpriced != "fake-model" || !slices.Equal(r.NoteOnce, []string{harness.PriceNote("fake-model")}) {
		t.Errorf("answered: usage %v, unpriced %q, notes %q", r.Usage, r.Unpriced, r.Notes)
	}
}
