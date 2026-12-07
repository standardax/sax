package pick

import (
	"bytes"
	"flag"
	"os"
	"regexp"
	"testing"

	"github.com/standardax/sax/saxtest"
)

var update = flag.Bool("update", false, "rewrite testdata/manifest.golden")

// The suite validates offline, its pick study included: unique prompts, peers that aren't the
// product or a sibling, runs and spend in range.
func TestSuiteValidates(t *testing.T) { saxtest.Validate(t, Suite()) }

// The manifest is what a person approves, the pick study included: a change to it is a change to
// review. The suite's git revision and sax's, in its header, change with every commit, so they're
// left out.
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
