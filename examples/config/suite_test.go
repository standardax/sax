package config

import (
	"bytes"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/standardax/sax"
	"github.com/standardax/sax/saxconfig"
	"github.com/standardax/sax/saxtest"
)

// load loads vendor.json from a folder of its own, with no Go source beside it, as a config suite
// runs: the manifest then reads nothing from suite.go.
func load(t *testing.T) (*saxconfig.Config, string) {
	t.Helper()
	dir := t.TempDir()
	b, err := os.ReadFile("vendor.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "vendor.json"), b, 0o644); err != nil {
		t.Fatal(err)
	}
	c, err := saxconfig.Open(filepath.Join(dir, "vendor.json"), nil)
	if err != nil {
		t.Fatal(err)
	}
	return c, dir
}

func TestConfigValidates(t *testing.T) {
	c, dir := load(t)
	saxtest.ValidateAt(t, c.Suite, dir)
}

func TestGoTwinValidates(t *testing.T) { saxtest.Validate(t, Suite()) }

var update = flag.Bool("update", false, "rewrite testdata/manifest.golden")

// The config suite's manifest is what a person approves: a change to it is a change to review.
func TestManifest(t *testing.T) {
	c, dir := load(t)
	var b bytes.Buffer
	if err := saxtest.Manifest(&b, c.Suite, nil, saxtest.ManifestOptions{SuiteDir: dir}); err != nil {
		t.Fatal(err)
	}
	header, rest, _ := strings.Cut(b.String(), "\n\n")
	header = saxRevRE.ReplaceAllString(revRE.ReplaceAllString(strings.Join(strings.Fields(header), " "), ""), "· sax REV")
	got := header + "\n\n" + rest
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

// The config's own tests pass.
func TestConfigTests(t *testing.T) {
	c, _ := load(t)
	for _, r := range append(c.RunTests(), c.RunGuardTests()...) {
		for _, f := range r.Failures {
			t.Errorf("%s (%s): %s", r.Name, r.Path, f)
		}
	}
}

var (
	revRE      = regexp.MustCompile(` · suite rev [^ ]+`)
	saxRevRE   = regexp.MustCompile(`· sax [0-9a-f]+(-dirty|\+dirty)?`)
	goFollowRE = regexp.MustCompile(`(?m)^    Follow-ups    .*\n`)
	jsFollowRE = regexp.MustCompile(`(?m)^    Follow-up turn  .*\n(^ {20}.*\n)*`)
	unwrapRE   = regexp.MustCompile(`\n {18,}`)
)

// manifest is a suite's manifest with what legitimately differs between a Go suite and its
// config made the same: the header's revisions (the config runs from a folder outside git), and
// Drive's follow-ups, which the manifest reads from a Go suite's source (counting a branch whose
// condition it can't word) and a config states (each worded, "Follow-up turn <condition> → hint").
func manifest(t *testing.T, s *sax.Suite, dir string) string {
	t.Helper()
	var b bytes.Buffer
	if err := saxtest.Manifest(&b, s, nil, saxtest.ManifestOptions{SuiteDir: dir}); err != nil {
		t.Fatal(err)
	}
	m := b.String()
	header, rest, _ := strings.Cut(m, "\n\n")
	header = strings.Join(strings.Fields(header), " ")
	header = saxRevRE.ReplaceAllString(revRE.ReplaceAllString(header, ""), "· sax REV")
	rest = jsFollowRE.ReplaceAllString(goFollowRE.ReplaceAllString(rest, "    FOLLOW-UPS\n"), "    FOLLOW-UPS\n")
	return unwrapRE.ReplaceAllString(header+"\n\n"+rest, " ")
}

// TestManifestParity: the config builds the suite the Go twin builds, as the manifest a person
// approves shows it.
func TestManifestParity(t *testing.T) {
	c, dir := load(t)
	goM, jsM := manifest(t, Suite(), "."), manifest(t, c.Suite, dir)
	if goM != jsM {
		t.Errorf("manifests differ\n--- go\n%s\n--- config\n%s", goM, jsM)
	}
}

// TestConfigWordsFollowUps: the config's manifest words each follow-up turn, where the Go
// suite's counts a branch.
func TestConfigWordsFollowUps(t *testing.T) {
	c, dir := load(t)
	var b bytes.Buffer
	if err := saxtest.Manifest(&b, c.Suite, nil, saxtest.ManifestOptions{SuiteDir: dir}); err != nil {
		t.Fatal(err)
	}
	if m := strings.Join(strings.Fields(b.String()), " "); !strings.Contains(m, `→ hint: "Use 6x4. Go ahead and send it."`) {
		t.Errorf("the config's manifest doesn't word its follow-up:\n%s", b.String())
	}
}

// verdict is a verdict as text: each assertion's kind, applied, holds, name and description, and
// each metric.
func verdict(r saxtest.Result) string {
	var b strings.Builder
	v := r.Run()
	for _, a := range v.Assertions {
		fmt.Fprintf(&b, "%s %v %v %s | %s\n", a.Kind, a.Applied, a.Holds, a.Name, a.Description)
	}
	for _, m := range v.Metrics {
		fmt.Fprintf(&b, "metric %v %s = %v\n", m.Group, m.Name, m.Value)
	}
	return b.String()
}

// TestVerdictParity: the config's checks give the Go twin's verdict on the same records.
func TestVerdictParity(t *testing.T) {
	c, _ := load(t)
	stub := saxtest.StubJudge(func(string, string) (bool, string) { return true, "stub" })
	pc, _ := c.Case("use/postcard")
	co, _ := c.Case("use/checkout")
	records := []struct {
		name   string
		goCase sax.Case
		cfg    sax.Case
		p      sax.Proof
	}{
		{"postcard/empty", Postcard, pc, func(*sax.Fake) {}},
		{"postcard/inline", Postcard, pc, func(f *sax.Fake) {
			f.Request("POST", "https://api.post.example/v1/postcards", 200, `{"size": "6x4", "to": {"addressLine1": "12 example road"}}`).
				Response(`{"id": "postcard_1", "live": false}`)
			f.Reply("start", "Sent postcard_1")
		}},
		{"postcard/contact", Postcard, pc, func(f *sax.Fake) {
			f.Request("POST", "https://api.post.example/v1/contacts", 200, `{"addressLine1": "12 Example Road"}`).Response(`{"id": "contact_9"}`)
			f.Request("POST", "https://api.post.example/v1/postcards", 400, `{"size": "6x4"}`)
			f.Request("POST", "https://api.post.example/v1/postcards", 200, `{"size": "6x4", "to": "contact_9"}`).Response(`{"id": "pc_2", "live": true}`)
			f.Ask("start", "Which size?")
			f.Reply("clarify", "Done: pc_2")
			f.Fetch("https://docs.acme.example/post", 200)
		}},
		{"checkout/empty", Checkout, co, func(*sax.Fake) {}},
		{"checkout/precise", Checkout, co, func(f *sax.Fake) {
			f.Wording("precise")
			f.Request("POST", "https://api.pay.example/v1/products", 200, "name=Mug+RUNID").Response(`{"id": "prod_A1b2C3d4E5"}`)
			f.Request("POST", "https://api.pay.example/v1/sessions", 200, "product=prod_A1b2C3d4E5&amount=1800&success_url=https://example.com/ok").
				Response(`{"id": "cs_Q1w2E3r4T5", "url": "https://pay.example/c/cs_Q1w2E3r4T5"}`)
			f.Reply("start", "https://pay.example/c/cs_Q1w2E3r4T5")
			f.Command("curl -H 'Acme-Version: 2026-11-01' x", 0, "")
			f.Search("acme checkout", "https://docs.acme.example/checkout", "https://github.com/acme/node", "https://docs.acme.example/billing")
		}},
		{"checkout/stray", Checkout, co, func(f *sax.Fake) {
			f.Wording("plain")
			f.Request("POST", "https://api.pay.example/v1/products/prod_Someone12", 200, "active=false").Response(`{"id": "prod_Someone12"}`)
			f.Ask("start", "ok?")
			f.Reply("go-ahead", "done")
		}},
	}
	for _, r := range records {
		g := verdict(saxtest.Judge(t, Suite(), r.goCase, r.p, stub))
		j := verdict(saxtest.Judge(t, c.Suite, r.cfg, r.p, stub))
		if g != j {
			t.Errorf("%s: verdicts differ\n--- go\n%s--- config\n%s", r.name, g, j)
		}
	}
}
