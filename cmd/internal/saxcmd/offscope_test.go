package saxcmd

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/standardax/sax"
	"github.com/standardax/sax/internal/checkcatalog"
	"github.com/standardax/sax/internal/cli"
	"github.com/standardax/sax/internal/probe"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/saxhook"
)

// mailkit is a made-up email-testing product whose API base is on its own site and whose send
// endpoint is on another host of its: sandbox.api.mailkit.example.
func mailkit(t *testing.T) *Config {
	t.Helper()
	c := &Config{Product: "Mailkit", Domains: []string{"mailkit.example"}, Home: "https://mailkit.example/",
		Docs: []string{"https://docs.mailkit.example/"}, API: &API{Base: "https://mailkit.example/api", Auth: []string{"bearer"}},
		Credential: &Cred{Name: "mailkit", Env: "MAILKIT_API_TOKEN"},
		Tasks:      []Task{{ID: "send-test-email", Prompt: "Send a test email to the sandbox inbox."}}}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	return c
}

// judgeSaved judges a saved keyed record with the task's own check: whether the run passed, its
// notes, and its pack.
func judgeSaved(t *testing.T, c *Config, r rec.Record) (passed bool, notes []string, pk Pack) {
	t.Helper()
	tc := c.taskCase(c.Tasks[0], ".", ".", modeKeyed)
	pkr := c.packer(c.credential(modeKeyed), c.Tasks[0], modeKeyed)
	check := tc.Check
	tc.Check = func(tt *sax.T, rr *sax.Record) { check(tt, rr); pk = pkr.pack(rr) }
	dir := t.TempDir()
	r.SchemaVersion, r.Case = 4, tc.ID
	r.Turns = []rec.Turn{{Name: "start", N: 1, Kind: "start", Reply: "Done."}}
	b, _ := json.Marshal(r)
	if err := os.WriteFile(filepath.Join(dir, "record.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	v, _, err := cli.JudgeRun(saxhook.Suite(sax.NewSuite(sax.Product{Name: c.Product}, sax.Cases(tc))), tc.ID, dir, cli.JudgeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return v.Passed(), v.Notes, pk
}

// The call that mattered went to a host of the vendor's outside api.base and api.hosts, with the
// key: api-calls-succeed reads it. sax didn't put the key in there (the credential's scope is the
// API's hosts), so its 401 is inconclusive in the report, with how to fix the config, and the run
// fails; with the host in api.hosts it's an ordinary failure.
func TestKeyedCallOffTheAPIHosts(t *testing.T) {
	const ph = "mailkit_placeholder_token_0123"
	keyed := func(method, u string, status int) rec.Request {
		return rec.Request{Event: rec.Event{Source: "shell", Turn: "start", At: 1}, Method: method, URL: u, Status: status,
			Header: map[string][]string{"Authorization": {"Bearer " + ph}}, Using: []string{"mailkit"}}
	}
	r := rec.Record{Placeholders: map[string]string{"mailkit/key": ph}, Requests: []rec.Request{
		keyed("GET", "https://mailkit.example/api/accounts", 200),
		keyed("GET", "https://mailkit.example/api/accounts/4821/inboxes", 200),
		keyed("POST", "https://sandbox.api.mailkit.example/api/send/77310", 401),
		{Event: rec.Event{Source: "shell", Turn: "start", At: 2}, Method: "GET", URL: "https://cdn.mailkit.example/logo.png", Status: 404},
	}}
	c := mailkit(t)
	passed, notes, pk := judgeSaved(t, c, r)
	if passed || pk.API == nil || len(pk.API.Unresolved) != 0 || len(pk.API.OutOfScope) != 1 ||
		pk.API.OutOfScope[0].Endpoint() != "POST /api/send/{id}" || pk.API.OutOfScope[0].Host != "sandbox.api.mailkit.example" {
		t.Fatalf("passed %v, api %+v", passed, pk.API)
	}
	if !strings.Contains(strings.Join(notes, "\n"), "api.hosts") {
		t.Errorf("notes %q", notes)
	}
	b := newBuilder(c, modeKeyed)
	b.addProbe(&probe.Report{}, "probe.json")
	b.runs = append(b.runs, run3("keyed/use_send-test-email/codex/0", "codex", "send-test-email", pk))
	b.nByH["codex"]++
	b.addRuns(nil, false)
	got := checkOf(t, b.finish(), checkcatalog.APICallsSucceed)
	if got.Result != resInconclusive || !strings.Contains(got.Detail, "sandbox.api.mailkit.example") || !strings.Contains(got.Detail, "api.hosts") {
		t.Errorf("api-calls-succeed: %s: %s", cheque(got), got.Detail)
	}

	listed := mailkit(t)
	listed.API.Hosts = []string{"mailkit.example", "sandbox.api.mailkit.example"}
	passed, _, pk = judgeSaved(t, listed, r)
	if passed || len(pk.API.Unresolved) != 1 || len(pk.API.OutOfScope) != 0 {
		t.Fatalf("listed: passed %v, api %+v", passed, pk.API)
	}
}

// The edges of the key's scope: api.hosts replaces api.base's host, so a keyed 401 there is off
// it; a keyed call to the API's own host outside api.base's path got the key and isn't read; a
// port and a trailing dot don't hide a host; a guard's block, a host off the vendor's domains and
// an unkeyed call on an off-scope host aren't read; two runs stay Not settled.
func TestKeyedCallOffScopeEdges(t *testing.T) {
	const ph = "mailkit_placeholder_token_0123"
	keyed := func(method, u string, status int) rec.Request {
		return rec.Request{Event: rec.Event{Source: "shell", Turn: "start", At: 1}, Method: method, URL: u, Status: status,
			Header: map[string][]string{"Authorization": {"Bearer " + ph}}, Using: []string{"mailkit"}}
	}
	onlySandbox := mailkit(t)
	onlySandbox.API.Hosts = []string{"sandbox.api.mailkit.example"}
	_, _, pk := judgeSaved(t, onlySandbox, rec.Record{Placeholders: map[string]string{"mailkit/key": ph}, Requests: []rec.Request{
		keyed("GET", "https://mailkit.example/api/accounts", 401),
	}})
	if len(pk.API.OutOfScope) != 1 || len(pk.API.Unresolved) != 0 {
		t.Errorf("api.hosts without the base: %+v", pk.API)
	}
	blocked := keyed("POST", "https://sandbox.api.mailkit.example/api/send/1", 403)
	blocked.Blocked = "no sends"
	unkeyed := rec.Request{Event: rec.Event{Source: "shell", Turn: "start", At: 2}, Method: "GET", URL: "https://eu.api.mailkit.example:8443/status", Status: 500}
	r := rec.Record{Placeholders: map[string]string{"mailkit/key": ph}, Requests: []rec.Request{
		keyed("POST", "https://mailkit.example/send", 404),                    // the API's own host: the key went in
		keyed("POST", "https://eu.api.mailkit.example.:8443/api/send/2", 401), // off scope, with a port and a dot
		unkeyed, // its host's unkeyed call
		blocked,
		keyed("POST", "https://hooks.other.example/x", 401), // off the vendor's domains: first-request-validity's
	}}
	_, _, pk = judgeSaved(t, mailkit(t), r)
	if len(pk.API.OutOfScope) != 1 || pk.API.OutOfScope[0].Host != "eu.api.mailkit.example:8443" || len(pk.API.Unresolved) != 0 || len(pk.API.Served) != 0 {
		t.Fatalf("edges: %+v", pk.API)
	}
	b := newBuilder(mailkit(t), modeKeyed)
	b.addProbe(&probe.Report{}, "probe.json")
	for i := range 2 {
		b.runs = append(b.runs, run3(fmt.Sprintf("keyed/use_send-test-email/codex/%d", i), "codex", "send-test-email", pk))
		b.nByH["codex"]++
	}
	b.addRuns(nil, false)
	if c := checkOf(t, b.finish(), checkcatalog.APICallsSucceed); c.Result != resInconclusive {
		t.Errorf("two runs: %s", cheque(c))
	}
}

// A keyed request to a page on api.base's host, when api.hosts leaves that host out, never hides
// an unkeyed failure under api.base there: it's read as before.
func TestOffScopeKeepsUnkeyedAPIFailures(t *testing.T) {
	const ph = "mailkit_placeholder_token_0123"
	c := mailkit(t)
	c.API.Hosts = []string{"sandbox.api.mailkit.example"}
	r := rec.Record{Placeholders: map[string]string{"mailkit/key": ph}, Requests: []rec.Request{
		{Event: rec.Event{Source: "shell", Turn: "start", At: 1}, Method: "GET", URL: "https://mailkit.example/", Status: 200,
			Header: map[string][]string{"Authorization": {"Bearer " + ph}}, Using: []string{"mailkit"}},
		{Event: rec.Event{Source: "shell", Turn: "start", At: 2}, Method: "POST", URL: "https://mailkit.example/api/send", Status: 500},
	}}
	passed, _, pk := judgeSaved(t, c, r)
	if passed || len(pk.API.Unresolved) != 1 || pk.API.Unresolved[0].Path != "/api/send" {
		t.Fatalf("passed %v, api %+v", passed, pk.API)
	}
}
