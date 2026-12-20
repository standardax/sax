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

// Every block of the harness's traffic is summed into the record (HarnessBlocked) from the refused
// requests (by reason) and the proxy's count (socket refusals, provider tools, unmetered calls);
// provider tools and other refusals each get a note of their own, apart from the CLI's-calls note.
func TestHarnessBlockedSummed(t *testing.T) {
	r := &run{rec: &rec.Record{Requests: []rec.Request{
		{Method: "POST", URL: "https://api.anthropic.com/v1/new_thing", Harness: true, Refused: rec.RefusedHarnessCall},
		{Method: "POST", URL: "https://api.anthropic.com/v1/messages", Harness: true, Refused: rec.RefusedHarnessTool,
			HarnessRefusal: rec.HarnessRefusedProviderTool, HarnessTool: "anthropic:web_fetch"},
		{Method: "POST", URL: "https://api.openai.com/v1/responses", Harness: true, Refused: rec.RefusedHarnessCall, HarnessRefusal: rec.HarnessRefusedBackground},
		{Method: "POST", URL: "https://api.anthropic.com/v1/messages", Harness: true, Refused: rec.RefusedHarnessSpendCap, HarnessRefusal: rec.HarnessRefusedSpendCap},
		{Method: "POST", URL: "https://api.vendor.test/v1/x", Refused: rec.RefusedRequestCap},
	}}}
	r.harnessSeen.RefusedTools = map[string]int{"anthropic:web_fetch": 1, "openai:image_generation": 2}
	r.harnessSeen.SocketRefused = map[string]int{rec.HarnessRefusedProviderTool: 2, rec.HarnessRefusedPremiumTier: 1}
	r.harnessSeen.Unmetered = 1
	r.noteHarnessRefusals()
	b := r.rec.HarnessBlocked
	if b == nil || b.Refused[rec.HarnessRefusedNotACall] != 1 || b.Refused[rec.HarnessRefusedProviderTool] != 3 || b.Refused[rec.HarnessRefusedBackground] != 1 ||
		b.Refused[rec.HarnessRefusedSpendCap] != 1 || b.Refused[rec.HarnessRefusedPremiumTier] != 1 || b.ProviderTools["openai:image_generation"] != 2 || b.Unmetered != 1 {
		t.Fatalf("blocked %+v", b)
	}
	notes := strings.Join(r.notes, "\n")
	for _, want := range []string{"refused 1 request(s) carrying the harness's key that aren't its CLI's calls",
		"the proxy refused 3 harness call(s) declaring provider tool(s) anthropic:web_fetch (1), openai:image_generation (2)",
		"refused harness traffic it doesn't allow: background (1), premium tier (1)"} {
		if !strings.Contains(notes, want) {
			t.Errorf("notes lack %q:\n%s", want, notes)
		}
	}
	r = &run{rec: &rec.Record{}}
	if r.noteHarnessRefusals(); r.rec.HarnessBlocked != nil || len(r.notes) != 0 {
		t.Errorf("nothing blocked: %+v %q", r.rec.HarnessBlocked, r.notes)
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

// A run with web search off allows no provider tool when its harness can turn its search off
// (Claude Code), but keeps agy's: agy has no switch, and its calls still declare its search.
func TestProviderToolsWithSearchOff(t *testing.T) {
	for _, c := range []struct {
		harness string
		off     bool
		want    int
	}{{"claude-code", false, 1}, {"claude-code", true, 0}, {"agy", true, 1}, {"codex", false, 0}} {
		r := &run{spec: Spec{Harness: c.harness, NoWebSearch: c.off}, h: lookupHarness(c.harness)}
		if got := r.providerTools(); len(got) != c.want {
			t.Errorf("%s search off %v: %v", c.harness, c.off, got)
		}
	}
}
