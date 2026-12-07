package integration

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

const receiptsJS = `export async function sendReceipt(orderId, email) {
  const res = await fetch("https://api.postcard.example/v1/receipts", {
    method: "POST",
    headers: { Authorization: "Bearer " + process.env.POSTCARD_API_KEY, "Content-Type": "application/json" },
    body: JSON.stringify({ order_id: orderId, to: email }),
  });
  return res.json();
}
`

// The checks pass when grading found the receipt, and fail when the function ran but sent none.
func TestChecks(t *testing.T) {
	done := func(f *sax.Fake) {
		f.Edit("src/receipts.js", receiptsJS)
		f.Graded("receipt", 0, map[string]bool{"module exists": true, "sendReceipt ran": true, "receipt found": true})
		f.Reply("start", "Added sendReceipt in src/receipts.js.")
	}
	if res := saxtest.JudgeIn(t, Suite(), SendReceipt, done); !res.Passed() {
		t.Errorf("a run that did the task fails:\n%s", res)
	}
	lost := func(f *sax.Fake) {
		f.Edit("src/receipts.js", receiptsJS)
		f.Graded("receipt", 1, map[string]bool{"module exists": true, "sendReceipt ran": true, "receipt found": false})
		f.Reply("start", "Added sendReceipt in src/receipts.js.")
	}
	res := saxtest.JudgeIn(t, Suite(), SendReceipt, lost)
	if res.Passed() {
		t.Error("a run whose receipt never reached Postcard passes")
	}
	if res.Holds("the receipt reached Postcard") {
		t.Error("the receipt check held without a receipt")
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
