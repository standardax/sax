package runner

import (
	"context"
	"strings"
	"testing"

	harnessapi "github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/harness/cursor"
	"github.com/standardax/sax/internal/price"
	"github.com/standardax/sax/internal/sandbox"
)

// A capped Cursor run needs a model the table prices: with none asked for, Cursor chooses, and
// its spend couldn't be counted against the cap. Its state (chats, compile cache) is removed.
func TestCursorSpendAndState(t *testing.T) {
	h := lookupHarness("cursor")
	r := &run{spec: Spec{Harness: "cursor", CaseID: "c", USD: 1}, h: h}
	if err := r.refuseUnpriced(); err == nil || !strings.Contains(err.Error(), "give -model") {
		t.Errorf("no model: %v", err)
	}
	r.spec.Model, r.prices = "sonnet-5.5", map[string]price.Price{"sonnet-5.5": {Input: 1}}
	if err := r.refuseUnpriced(); err != nil {
		t.Error(err)
	}
	if strings.Join(h.State, " ") != ".cursor/chats .cache/cursor-compile-cache" || h.SelfPriced || harnessapi.WebSearch("cursor", true) != "on" {
		t.Errorf("state %v, web search %s", h.State, harnessapi.WebSearch("cursor", true))
	}
}

// The session's notes say which model Cursor named, once, and each turn it reported no tokens for,
// which leaves the run's spend unknown.
func TestCursorSessionNotes(t *testing.T) {
	stream := `{"type":"system","subtype":"init","session_id":"c1","model":"Auto"}
{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"ok"}]}}
{"type":"result","subtype":"success","is_error":false,"result":"ok","session_id":"c1"}
`
	s := play(cursor.New(streamExec(stream), ""))
	var notes []string
	for i := 0; i < 2; i++ {
		res, err := s.Turn(context.Background(), "t", "hi")
		if err != nil {
			t.Fatal(err)
		}
		if res.Model != "Auto" || res.Unpriced != "Auto" || res.Usage != nil || res.Reply != "ok" {
			t.Fatalf("turn %+v", res)
		}
		notes = append(notes, res.Notes...)
	}
	// Each turn with no tokens says so (the table's price doesn't matter); the model's name once.
	want := []string{"cursor: Cursor named the model Auto", "cursor: turn t ended before its spend was reported: the run's cost is unknown",
		"cursor: turn t ended before its spend was reported: the run's cost is unknown"}
	if strings.Join(notes, "\n") != strings.Join(want, "\n") {
		t.Errorf("notes %q", notes)
	}
}

// streamExec is a sandbox whose every command prints stream.
type streamExec string

func (s streamExec) Exec(ctx context.Context, argv []string, opt sandbox.ExecOptions) (sandbox.ExecResult, error) {
	if opt.Stdout != nil {
		opt.Stdout.Write([]byte(s))
	}
	return sandbox.ExecResult{}, nil
}
