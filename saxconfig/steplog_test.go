package saxconfig

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/saxhook"
)

// loggingSetup is fakeSetup taking the step log, as a run's Setup does (saxhook.NoteStep).
type loggingSetup struct {
	*fakeSetup
	log []saxhook.Step
}

func (l *loggingSetup) NoteStep(e saxhook.Step) { l.log = append(l.log, e) }

// Every request a step sends is a line of the run's step log: its phase, the step's name, its
// method and URL as written (templates unfilled, so nothing a response held), its status and
// attempt.
func TestStepLog(t *testing.T) {
	withLoopback(t)
	v := &vendor{}
	srv := httptest.NewServer(v)
	defer srv.Close()
	c, err := steps(t, srv.URL, `[
	  {"name": "accounts", "credential": "token", "method": "GET", "url": "`+srv.URL+`/api/accounts",
	   "save": [{"list": "accounts", "path": "*.id"}]},
	  {"name": "inboxes", "credential": "token", "for_each": [{"list": "accounts"}],
	   "method": "GET", "url": "`+srv.URL+`/api/accounts/{{item}}/inboxes?page={{item}}"},
	  {"name": "send", "credential": "token", "method": "POST", "url": "`+srv.URL+`/send?api_key=pasted0123456789&mode=test",
	   "retry": {"on_status": [429], "attempts": 2, "wait_seconds": 0}}
	]`)
	if err != nil {
		t.Fatal(err)
	}
	ls := &loggingSetup{fakeSetup: newFakeSetup()}
	if err := runSteps(ls, nil, nil, c.stepsOf(t, "use/x"), false); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range ls.log {
		if e.Phase != "setup" {
			t.Errorf("phase %q", e.Phase)
		}
		got = append(got, e.Name+" "+e.Method+" "+strings.TrimPrefix(e.URL, srv.URL)+" "+itoa(e.Status)+" "+itoa(e.Attempt))
	}
	want := []string{
		"accounts GET /api/accounts 200 1",
		"inboxes GET /api/accounts/{{item}}/inboxes?page={{item}} 200 1",
		"inboxes GET /api/accounts/{{item}}/inboxes?page={{item}} 200 1",
		"send POST /send?api_key=[redacted]&mode=test 429 1",
		"send POST /send?api_key=[redacted]&mode=test 200 2",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("step log:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	for _, e := range ls.log {
		if strings.Contains(e.URL, "/11/") || strings.Contains(e.URL, "page=11") {
			t.Errorf("an item's value in the log: %s", e.URL)
		}
	}
}

// require_prefix is the credential's RequirePrefix, which the runner checks where it reads the
// value, from any source: a secret reference is no longer refused, and the config adds no Reset.
func TestRequirePrefixIsTheCredentials(t *testing.T) {
	c, err := Parse([]byte(`{
	  "product": "Acme Mail", "domains": ["mail.example"], "home": "https://mail.example/", "docs": ["https://docs.mail.example/"],
	  "credentials": [{"name": "token", "secrets": {"token": "op://vault/acme/token"}, "agent_env": {"token": "ACME_TOKEN"},
	     "placement": {"token": ["header:Authorization"]}, "scope": ["api.mail.example/*"], "require_prefix": {"token": "tk_test_"}}],
	  "cases": [{"id": "use/x", "wordings": [{"id": "t", "text": "x"}], "checks": [{"require": {"exists": {"requests": {}}}}]}]
	}`), "/suite/vendor.json", nil)
	if err != nil {
		t.Fatal(err)
	}
	cs, _ := c.Case("use/x")
	if cs.World.Reset != nil {
		t.Error("require_prefix still adds a Reset")
	}
	if len(cs.World.Credentials) != 1 || cs.World.Credentials[0].RequirePrefix["token"] != "tk_test_" {
		t.Errorf("credentials %+v", cs.World.Credentials)
	}
}
