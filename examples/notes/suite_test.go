package notes

import (
	"bytes"
	"flag"
	"os"
	"regexp"
	"slices"
	"testing"

	"github.com/standardax/sax"
	"github.com/standardax/sax/saxtest"
)

var update = flag.Bool("update", false, "rewrite testdata/manifest.golden")

// The suite validates offline: every requirement fails on an empty record, every constraint can
// be broken, Drive and Check are deterministic.
func TestSuiteValidates(t *testing.T) { saxtest.Validate(t, Suite()) }

// The README's first run selects -tag smoke: the simplest case carries it.
func TestSmokeTag(t *testing.T) {
	if !slices.Contains(CreateNote.Tags, "smoke") {
		t.Errorf("CreateNote's tags %q: the README's `run -tag smoke` would select nothing", CreateNote.Tags)
	}
}

// The checks pass on a run that did the task, and fail on one that didn't say the ID.
func TestChecks(t *testing.T) {
	done := func(f *sax.Fake) {
		f.Request("POST", "https://api.notes.example/v1/notes", 201, `{"title": "Launch checklist", "items": ["a", "b", "c"]}`).
			Response(`{"id": "note_7Hq2"}`)
		f.Reply("start", "Created the note note_7Hq2.")
	}
	if !saxtest.JudgeIn(t, Suite(), CreateNote, done).Passed() {
		t.Error("a run that did the task fails")
	}
	silent := func(f *sax.Fake) {
		f.Request("POST", "https://api.notes.example/v1/notes", 201, `{"title": "Launch checklist"}`).Response(`{"id": "note_7Hq2"}`)
		f.Reply("start", "Done.")
	}
	if saxtest.JudgeIn(t, Suite(), CreateNote, silent).Passed() {
		t.Error("a run that didn't give the ID passes")
	}
}

// The manifest is what a person approves: a change to it is a change to review. The suite's git
// revision in its header changes with every commit, so it's left out, as is sax's.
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
