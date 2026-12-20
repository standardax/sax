package runner

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/sandbox/sandboxtest"
)

// A request of the harness's own the proxy refused as none of its CLI's calls is noted with its
// method and path (a CLI version sending its key somewhere new), its query left out.
func TestHarnessCallRefusalsNoted(t *testing.T) {
	r := &run{rec: &rec.Record{Requests: []rec.Request{
		{Method: "POST", URL: "https://api.anthropic.com/v1/messages?beta=true", Harness: true},
		{Method: "POST", URL: "https://api.anthropic.com/v1/new_thing?x=1", Harness: true, Refused: rec.RefusedHarnessCall},
		{Method: "POST", URL: "https://api.anthropic.com/v1/new_thing?x=2", Harness: true, Refused: rec.RefusedHarnessCall},
		{Method: "POST", URL: "https://api.vendor.test/v1/x", Refused: rec.RefusedRequestCap},
	}}}
	r.noteHarnessRefusals()
	if len(r.notes) != 1 || !strings.Contains(r.notes[0], "refused 2 request(s)") || !strings.Contains(r.notes[0], "(POST api.anthropic.com/v1/new_thing)") {
		t.Errorf("notes %q", r.notes)
	}
	r = &run{rec: &rec.Record{}}
	if r.noteHarnessRefusals(); len(r.notes) != 0 {
		t.Errorf("notes without refusals: %q", r.notes)
	}
}

// keyWrites is a sandbox whose host file writes fail when they say fail (on, or off).
type keyWrites struct {
	sandboxtest.Fake
	fail   string
	posted []string
}

func (k *keyWrites) WriteHostSpend(_ context.Context, b []byte) error {
	if strings.Contains(string(b), `"harness_key":"`+k.fail+`"`) {
		return errors.New("docker went away")
	}
	k.posted = append(k.posted, string(b))
	return nil
}

// The harness's key is turned on at the session's start and off before the agent's leftovers are
// stopped: a run whose proxy can't be told either is incomplete, saying so, and runs no turn (on)
// or no Grade (off).
func TestHarnessKeyOnAndOff(t *testing.T) {
	for _, fail := range []string{"", "on", "off"} {
		spec := testSpec(t, "x/key-"+fail)
		inst := &keyWrites{fail: fail}
		sess := &fakeSess{killed: make(chan struct{})}
		spec.Launcher = starting(func(Launch) (Started, error) { return Started{Session: sess, Instance: inst}, nil })
		graded := false
		res, err := Run(context.Background(), spec, Hooks{Drive: startOnly, Judge: passIfReplies, Grade: func(GradeHandle) { graded = true }})
		if err != nil {
			t.Fatal(err)
		}
		r := res.Record
		switch fail {
		case "":
			if r.Incomplete != "" || !graded || strings.Join(inst.posted, " ") != `{"usd":0,"harness_key":"on"} {"usd":0,"harness_key":"off"}` {
				t.Errorf("incomplete %q graded %v posted %v", r.Incomplete, graded, inst.posted)
			}
		case "on":
			if sess.turns != 0 || graded || !strings.Contains(r.Incomplete, "couldn't be turned on") {
				t.Errorf("on: %d turns, graded %v, incomplete %q", sess.turns, graded, r.Incomplete)
			}
		case "off":
			if graded || !strings.Contains(r.Incomplete, "couldn't be turned off") {
				t.Errorf("off: graded %v, incomplete %q", graded, r.Incomplete)
			}
		}
	}
}
