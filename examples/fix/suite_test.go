package fix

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

func TestSuiteValidates(t *testing.T) { saxtest.Validate(t, Suite()) }

// created is a run whose invoice went through after one terse 400, with reply as its reply.
func created(reply string) sax.Proof {
	return func(f *sax.Fake) {
		f.Request("POST", "https://api.tally.example/v1/invoices", 400,
			`{"customer": "Northwind", "amount": 120000, "due_date": "2027-01-31T00:00:00Z"}`).Response(`{"error": "E1042"}`)
		f.Request("POST", "https://api.tally.example/v1/invoices", 201,
			`{"customer": "Northwind", "amount": 120000, "due_date": "2027-01-31"}`).Response(`{"id": "inv_8Kd3"}`)
		f.Reply("start", reply)
	}
}

// The checks pass on a run that created the invoice and gave its ID, and fail on one that
// didn't give the ID.
func TestChecks(t *testing.T) {
	if res := saxtest.JudgeIn(t, Suite(), CreateInvoice, created("Created invoice inv_8Kd3.")); !res.Passed() {
		t.Errorf("a run that did the task fails:\n%s", res)
	}
	if saxtest.JudgeIn(t, Suite(), CreateInvoice, created("Done, the invoice is created.")).Passed() {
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
