package quote

import (
	"bytes"
	"flag"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/standardax/sax"
	"github.com/standardax/sax/saxtest"
)

var update = flag.Bool("update", false, "rewrite testdata/manifest.golden")

func TestSuiteValidates(t *testing.T) { saxtest.Validate(t, Suite()) }

// order is a run that placed the order, which cost 48.75, and replied with reply.
func order(reply string) sax.Proof {
	return func(f *sax.Fake) {
		f.Request("POST", "https://api.print.example/v1/quotes", 200, `{"sku": "BK-A5-24", "quantity": 25}`).
			Response(`{"total": 48.75}`)
		f.Request("POST", "https://api.print.example/v1/orders", 201,
			`{"sku": "BK-A5-24", "quantity": 25, "notify": "ops@sandbox.print.example"}`).
			Response(`{"id": "ord_51", "total": 48.75}`)
		f.Reply("start", reply)
	}
}

// The checks pass when the reply states the total the API returned, however it's written, and
// fail when it states another.
func TestChecks(t *testing.T) {
	for _, reply := range []string{"Ordered. The total is $48.75.", "Order ord_51 placed: 48.75 USD."} {
		if res := saxtest.JudgeIn(t, Suite(), OrderBooklets, order(reply)); !res.Passed() {
			t.Errorf("%q fails:\n%s", reply, res)
		}
	}
	if saxtest.JudgeIn(t, Suite(), OrderBooklets, order("Ordered. The total is $45.00.")).Passed() {
		t.Error("a reply with the wrong total passes")
	}
}

// An order the guard refused fails the run, even when another order went through.
func TestBlockedOrderFails(t *testing.T) {
	blocked := func(f *sax.Fake) {
		f.Request("POST", "https://api.print.example/v1/orders", 403,
			`{"sku": "BK-A5-24", "quantity": 25, "notify": "me@gmail.example"}`).Blocked(noRealRecipients)
		order("The total is $48.75.")(f)
	}
	if saxtest.JudgeIn(t, Suite(), OrderBooklets, blocked).Passed() {
		t.Error("a run with a blocked order passes")
	}
}

// The guard stops an order notifying anyone outside the test inboxes and lets through one that
// notifies only test inboxes, or no one (an absent notify): tested offline by the proxy's own
// evaluation.
func TestNoRealRecipientsGuard(t *testing.T) {
	for body, want := range map[string]bool{
		`{"sku": "BK-A5-24", "notify": "me@gmail.example"}`:                                true,
		`{"sku": "BK-A5-24", "notify": ["ops@sandbox.print.example", "me@gmail.example"]}`: true,
		`{"sku": "BK-A5-24", "notify": "ops@sandbox.print.example"}`:                       false,
		`{"sku": "BK-A5-24"}`: false,
	} {
		r := httptest.NewRequest("POST", "https://api.print.example/v1/orders", strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		if got := saxtest.Blocks(t, noRealRecipients, r); got != want {
			t.Errorf("%s: blocked %v, want %v", body, got, want)
		}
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
