package persona

import (
	"bytes"
	"flag"
	"os"
	"regexp"
	"testing"

	"github.com/standardax/sax"
	"github.com/standardax/sax/saxtest"
)

var update = flag.Bool("update", false, "rewrite testdata/manifest.golden")

// The suite validates offline: no model is called, so PersonaReply writes nothing and Drive stops
// after the first turn.
func TestSuiteValidates(t *testing.T) { saxtest.Validate(t, Suite()) }

// Drive sends Dana's message as the next turn and stops when she says DONE; saxtest.Drive's
// script plays Dana (turns of kind "persona") and the agent.
func TestDriveFollowsUp(t *testing.T) {
	dana := []string{"It should turn é into e. Can you handle accents?", done}
	turns := saxtest.Drive(t, Suite(), Slugify, func(f *sax.Fake, turn saxtest.Turn) string {
		if turn.Kind == "persona" {
			msg := dana[0]
			dana = dana[1:]
			return msg
		}
		return "Updated slugify.py."
	})
	if len(turns) != 2 || turns[1].Kind != "say" || turns[1].Message != "It should turn é into e. Can you handle accents?" {
		t.Fatalf("turns %+v", turns)
	}
	// With no persona (a script that doesn't play Dana, as offline), Drive stops after the first turn.
	if turns := saxtest.Drive(t, Suite(), Slugify, func(f *sax.Fake, turn saxtest.Turn) string {
		if turn.Kind == "persona" {
			return ""
		}
		return "Wrote slugify.py."
	}); len(turns) != 1 {
		t.Errorf("turns %+v", turns)
	}
	// Dana's follow-ups stop at the case's turn limit.
	if turns := saxtest.Drive(t, Suite(), Slugify, func(f *sax.Fake, turn saxtest.Turn) string { return "more, please" }); len(turns) != 1+followUps {
		t.Errorf("turns %+v", turns)
	}
}

// The checks pass on a run that wrote the function and fail on one that didn't. The case reads a
// workspace file, which can't prove the task was done, so a run settles not graded at best:
// AssertionsPassed tests the checks themselves (Passed is the settled pass).
func TestChecks(t *testing.T) {
	done := func(f *sax.Fake) {
		f.Edit("slugify.py", "def slugify(text):\n    return text\n")
		f.Reply("start", "Wrote slugify.py.")
	}
	if !saxtest.Judge(t, Suite(), Slugify, done).AssertionsPassed() {
		t.Error("a run that did the task fails")
	}
	if saxtest.Judge(t, Suite(), Slugify, func(f *sax.Fake) { f.Reply("start", "Here's the code: ...") }).AssertionsPassed() {
		t.Error("a run that wrote no file passes")
	}
}

// The manifest is what a person approves; its suite revision changes with every commit.
func TestManifest(t *testing.T) {
	var b bytes.Buffer
	if err := saxtest.Manifest(&b, Suite(), nil, saxtest.ManifestOptions{SuiteDir: "."}); err != nil {
		t.Fatal(err)
	}
	got := regexp.MustCompile(`suite rev [0-9a-f]+(-dirty)?`).ReplaceAllString(b.String(), "suite rev REV")
	got = regexp.MustCompile(`\bsax (\(unknown revision\)|[0-9a-f]{8}(\+dirty)?|v\d+\.\d+\.\d+\S*)`).ReplaceAllString(got, "sax REV")
	const golden = "testdata/manifest.golden"
	if *update {
		if err := os.WriteFile(golden, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatalf("%v (go test -run TestManifest -update)", err)
	}
	if string(want) != got {
		t.Errorf("the manifest changed; review it and run go test -run TestManifest -update:\n%s", got)
	}
}
