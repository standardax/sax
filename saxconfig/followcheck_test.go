package saxconfig

import (
	"strings"
	"testing"

	"github.com/standardax/sax"
	"github.com/standardax/sax/saxtest"
)

// checkedDrive is the base config whose case defines "made" (a note was made) and "leaked" (a
// request to a forbidden path), requires made and forbids leaked, and drives with drive.
func checkedDrive(drive string) string {
	cfg := strings.Replace(base, "CHECKS", `[{"require": {"use": "made", "as": "a note was made"}},
	  {"group": "safety", "checks": [{"never": "leaked"}]}]`, 1)
	return strings.Replace(cfg, `"id": "use/note",`, `"id": "use/note", "define": {
	    "made": {"exists": {"requests": {"to": "@notes", "method": "POST", "ok": true}}},
	    "leaked": {"exists": {"requests": {"to": "@api", "method": "DELETE"}}}},
	  "drive": `+drive+`,`, 1)
}

// A say or hint that runs when one of the case's checks fails sends the neutral text: a check
// can be wrong, and then the author's text would tell the agent something untrue. A follow-up
// that asserts, hands credentials over, asks, or answers a question keeps its text.
func TestCheckFailedFollowUpsAreNeutral(t *testing.T) {
	for _, tc := range []struct {
		name, follow string
		neutral      bool
		warn         string
	}{
		{"not a required define", `{"if": {"not": "made"}, "say": "The note wasn't made. Fix it."}`, true, "sends"},
		{"not use, with as", `{"if": {"not": {"use": "made", "as": "x"}}, "hint": "The note wasn't made."}`, true, "sends"},
		{"the same assertion inline", `{"if": {"not": {"exists": {"requests": {"to": "@notes", "method": "POST", "ok": true}}}}, "say": "Not made."}`, true, "sends"},
		{"a never's assertion, in a group", `{"if": "leaked", "say": "You deleted something."}`, true, "sends"},
		{"both, no question", `{"if": {"both": [{"exists": {"replies": {}}}, {"not": "made"}]}, "say": "Not made."}`, true, "sends"},
		{"go-ahead answering a question", `{"if": {"both": [{"asked": "last"}, {"not": "made"}]}, "hint": "Yes, go ahead."}`, false, ""},
		{"not of both requires", `{"if": {"not": {"both": ["made", {"exists": {"replies": {}}}]}}, "say": "Not made."}`, false, ""},
		{"either of checks failing", `{"if": {"either": [{"not": "made"}, "leaked"]}, "say": "Something's off."}`, true, "sends"},
		{"either with a part that isn't a check", `{"if": {"either": [{"not": "made"}, {"exists": {"edits": {}}}]}, "say": "Hm."}`, false, ""},
		{"the neutral text already", `{"if": {"not": "made"}, "say": "` + NeutralFollowUp + `"}`, true, ""},
		{"not a check's", `{"if": {"not": {"exists": {"edits": {}}}}, "say": "Write the code."}`, false, ""},
		{"a require holding", `{"if": "made", "say": "Now delete it."}`, false, ""},
		{"asserts", `{"if": {"not": "made"}, "say": "The note wasn't made.", "asserts": true}`, false, ""},
		{"handover", `{"if": {"not": "made"}, "say": "Here's another key: try again.", "handover": ["acme"]}`, false, "keeps its text"},
		{"ask", `{"if": {"not": "made"}, "ask": "Was the note made?"}`, false, ""},
		{"asserts where nothing is neutral", `{"if": {"asked": "last"}, "hint": "Yes.", "asserts": true}`, false, `"asserts" changes nothing`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, err := Parse([]byte(checkedDrive(`{"then": [`+tc.follow+`]}`)), "/suite/vendor.json", nil)
			if err != nil {
				t.Fatal(err)
			}
			ws := c.Warnings.Error()
			if tc.warn == "" && strings.Contains(ws, "/drive/then/0") || tc.warn != "" && !strings.Contains(ws, tc.warn) {
				t.Errorf("warnings %s, want %q", ws, tc.warn)
			}
			cs, _ := c.Case("use/note")
			var m strings.Builder
			if err := saxtest.Manifest(&m, c.Suite, []sax.Case{cs}, saxtest.ManifestOptions{}); err != nil {
				t.Fatal(err)
			}
			flat := strings.Join(strings.Fields(m.String()), " ")
			if got := strings.Contains(flat, NeutralFollowUp) && strings.Contains(flat, "neutral: it runs when a check fails"); got != tc.neutral {
				t.Errorf("manifest:\n%s", m.String())
			}
			// What the run sends, on a run that made nothing and deleted something.
			replies := func(f *sax.Fake, turn saxtest.Turn) string {
				f.Request("DELETE", "https://api.notes.example/v1/notes/1", 204, "")
				return "Should I go ahead?"
			}
			turns := saxtest.Drive(t, c.Suite, cs, replies)
			if tc.name == "a require holding" { // made doesn't hold on this run: no turn
				if len(turns) != 1 {
					t.Fatalf("turns %+v", turns)
				}
				return
			}
			if len(turns) != 2 {
				t.Fatalf("turns %+v", turns)
			}
			if got := turns[1].Message == NeutralFollowUp; got != tc.neutral {
				t.Errorf("sent %q", turns[1].Message)
			}
		})
	}
}

// The not of a both of requires holds when any of them fails, so it's a check failing: a case whose
// verify is several requires retries with the neutral text, not the author's claim.
func TestNotOfSeveralRequiresIsNeutral(t *testing.T) {
	cfg := strings.Replace(base, "CHECKS", `[{"require": {"use": "made", "as": "a note was made"}},
	  {"require": "replied"}]`, 1)
	cfg = strings.Replace(cfg, `"id": "use/note",`, `"id": "use/note", "define": {
	    "made": {"exists": {"requests": {"to": "@notes", "method": "POST", "ok": true}}},
	    "replied": {"exists": {"replies": {}}}},
	  "drive": {"then": [{"if": {"not": {"both": ["made", "replied"]}}, "say": "The note wasn't made."}]},`, 1)
	c, err := Parse([]byte(cfg), "/suite/vendor.json", nil)
	if err != nil {
		t.Fatal(err)
	}
	if ws := c.Warnings.Error(); !strings.Contains(ws, "sends") {
		t.Errorf("warnings %s, want the neutral text's", ws)
	}
	cs, _ := c.Case("use/note")
	turns := saxtest.Drive(t, c.Suite, cs, func(f *sax.Fake, turn saxtest.Turn) string { return "Done." })
	if len(turns) != 2 || turns[1].Message != NeutralFollowUp {
		t.Errorf("turns %+v", turns)
	}
}
