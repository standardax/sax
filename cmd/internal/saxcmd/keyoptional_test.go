package saxcmd

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/standardax/sax"
	"github.com/standardax/sax/internal/checkcatalog"
)

// A key-optional task (a local dev server's) is judged on its outcome alone: a run that never
// called the API passes on it, with no "the API answered" requirement, and api-calls-succeed's
// reading needs no answer from it. Friction and 404s, which read the agent's calls to the API,
// don't apply.
func TestKeyOptionalTask(t *testing.T) {
	c := withOutcome(t)
	c.Tasks[0].KeyOptional = true
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	local := func(f *sax.Fake) { f.Command("python scrape.py", 0, "Billing\n") }
	passed, res, pk := judgeAs(t, c, modeKeyed, "", local)
	if !passed {
		t.Fatalf("a key-optional run that did the task locally failed: %v", res.Run().Assertions)
	}
	for _, a := range res.Run().Assertions {
		switch a.Name {
		case apiAnsweredName, apiCalledName:
			t.Errorf("a key-optional task has %q", a.Name)
		case checkcatalog.KeyedExecutionFriction, checkcatalog.Agent404s:
			if a.Applied {
				t.Errorf("%s applied with no call to the API", a.Name)
			}
		}
	}
	if pk.API == nil || pk.API.NoAnswer {
		t.Errorf("api %+v: a key-optional run that called nothing needs no answer", pk.API)
	}
	if !strings.Contains(c.wording(c.Tasks[0], modeKeyed).Text, "If you need an API key") {
		t.Errorf("wording %q", c.wording(c.Tasks[0], modeKeyed).Text)
	}
	// Calls it did make are read as ever: an unanswered one is still no answer.
	_, _, pk = judgeAs(t, c, modeKeyed, "", func(f *sax.Fake) {
		f.Command("python scrape.py", 0, "Billing\n")
		f.Request("POST", scrapeURL, 0, `{}`)
	})
	if pk.API == nil || !pk.API.NoAnswer {
		t.Errorf("api %+v: a call with no answer is still no answer", pk.API)
	}
	// Under -assert api-calls-succeed the outcome only advises: the API must have answered again,
	// so a run that did nothing fails.
	if passed, _, _ := judgeAs(t, c, modeKeyed, checkcatalog.APICallsSucceed, func(*sax.Fake) {}); passed {
		t.Error("-assert api-calls-succeed passed a key-optional run that did nothing")
	}
	// Without the outcome's answer it fails: the outcome decides.
	if passed, _, _ := judgeAs(t, c, modeKeyed, "", func(f *sax.Fake) { f.Command("python scrape.py", 0, "Pricing\n") }); passed {
		t.Error("a key-optional run with the wrong answer passed")
	}
}

// key_optional needs an outcome check (else a run that did nothing passes) and a keyed task.
func TestKeyOptionalValidate(t *testing.T) {
	for _, c := range []struct {
		name string
		edit func(c *Config)
		want string
	}{
		{"no outcome", func(c *Config) { c.Tasks[0].KeyOptional = true }, "key_optional needs an outcome check"},
		{"accountless", func(c *Config) {
			c.Accountless = &Accountless{Name: "free", Endpoints: []string{"POST api.crawlkit.example/v2/projects"}}
			c.Tasks[0].KeyOptional, c.Tasks[0].Accountless = true, true
			c.Tasks[0].Outcome = json.RawMessage(scrapeOutcome)
		}, "an accountless task has none"},
	} {
		cfg := crawlkit(t)
		c.edit(cfg)
		err := cfg.Validate()
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", c.name, err, c.want)
		}
	}
}

// With no request of the agent's answered on the key's scope, the advising assertions that read
// its calls to the API don't apply (not run), never a failure; the run still fails for want of an
// answer. Deciding (sax-check suite -assert), friction applies to every run: one that reached
// nothing fails it.
func TestAdvisingChecksNotRunWithoutACall(t *testing.T) {
	c := crawlkit(t)
	none := func(f *sax.Fake) { f.Command("python scrape.py", 1, "Traceback") }
	passed, res, _ := judgeAs(t, c, modeKeyed, "", none)
	if passed {
		t.Error("a run that called nothing passed")
	}
	seen := 0
	for _, a := range res.Run().Assertions {
		switch a.Name {
		case checkcatalog.KeyedExecutionFriction, checkcatalog.Agent404s, checkcatalog.DeprecatedUse:
			seen++
			if a.Applied {
				t.Errorf("%s applied with no call to the API", a.Name)
			}
		}
	}
	if seen != 3 {
		t.Errorf("%d advising assertions found", seen)
	}
	// Reached: they apply as before.
	_, res, _ = judgeAs(t, c, modeKeyed, "", func(f *sax.Fake) { f.Request("POST", scrapeURL, 400, `{}`) })
	for _, a := range res.Run().Assertions {
		if a.Name == checkcatalog.KeyedExecutionFriction && (!a.Applied || a.Pass) {
			t.Errorf("friction on a refused call: applied %v, pass %v", a.Applied, a.Pass)
		}
	}
	if passed, _, _ := judgeAs(t, c, modeKeyed, checkcatalog.KeyedExecutionFriction, none); passed {
		t.Error("deciding friction passed a run that reached nothing")
	}
}

// A keyed task whose wording says it needs no call to the API, but that isn't key_optional, gets a
// warning when nothing it decides on reads the vendor: a run that does it as worded fails.
func TestNoCallWarnings(t *testing.T) {
	c := withOutcome(t)
	c.Tasks[0].Prompt = "Test the scraper on my machine against the local dev server. No key is needed."
	if ws := noCallWarnings(c); len(ws) != 1 || !strings.Contains(ws[0], "mark it key_optional") {
		t.Errorf("warnings %q, want one saying key_optional", ws)
	}
	c.Tasks[0].KeyOptional = true
	if ws := noCallWarnings(c); len(ws) != 0 {
		t.Errorf("a key_optional task warned: %q", ws)
	}
	c = withOutcome(t)
	if ws := noCallWarnings(c); len(ws) != 0 {
		t.Errorf("wording without the phrase warned: %q", ws)
	}
	c = crawlkit(t) // no outcome
	c.Tasks[0].Prompt = "Write the requests it would send, but don't create anything: a dry run."
	if ws := noCallWarnings(c); len(ws) != 1 || !strings.Contains(ws[0], "give it an outcome") {
		t.Errorf("warnings %q, want one asking for an outcome", ws)
	}
}

// An outcome that also reads the vendor's answers (requests) doesn't warn: the task does call it.
func TestNoCallWarningsReadsRequests(t *testing.T) {
	c := withOutcome(t)
	c.Tasks[0].Prompt = "Test the scraper against the local dev server. No key is needed."
	c.Tasks[0].Outcome = json.RawMessage(`{"deliverable": {"file": "scrape.py"}, "checks": [{"require": {"both": [` +
		`{"exists": {"from": "deliverable_last", "output": {"contains": "Billing"}}}, {"exists": {"requests": {"ok": true}}}]}}]}`)
	if ws := noCallWarnings(c); len(ws) != 0 {
		t.Errorf("an outcome reading requests warned: %q", ws)
	}
}
