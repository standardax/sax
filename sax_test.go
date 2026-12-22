package sax

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"maps"
	"net"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/standardax/sax/internal/cli"
	"github.com/standardax/sax/internal/detect"
	"github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/llm"
	"github.com/standardax/sax/internal/lock"
	"github.com/standardax/sax/internal/measure"
	"github.com/standardax/sax/internal/proxy"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/redact"
	"github.com/standardax/sax/internal/runner"
	"github.com/standardax/sax/internal/sandbox"
	"github.com/standardax/sax/internal/sandbox/sandboxtest"
	"github.com/standardax/sax/internal/store"
	"github.com/standardax/sax/internal/suite"
	"github.com/standardax/sax/internal/verdict"
)

var (
	acmeSandbox = Host("api.sandbox.acmeprint.example")
	acmeProd    = Host("api.acmeprint.example")
	shop        = Host("shop.example.com")

	acmeCred = Credential{
		Name:      "acme-sandbox",
		Secrets:   map[string]string{"client_key": "ACME_SANDBOX_CLIENT_KEY", "client_secret": "ACME_SANDBOX_CLIENT_SECRET"},
		AgentEnv:  map[string]string{"client_key": "ACME_CLIENT_KEY", "client_secret": "ACME_CLIENT_SECRET"},
		Scope:     []Pattern{acmeSandbox.Any()},
		Flow:      ClientCredentials{TokenURL: acmeSandbox.Path("/auth/realms/acme/protocol/openid-connect/token")},
		Placement: map[string][]string{"client_key": {"header:Authorization"}, "client_secret": {"header:Authorization"}},
	}
	noProduction = Block("production API", "*", acmeProd.Any().Except(acmeProd.Path("/api-docs/*")))
	createJob    = acmeSandbox.Path("/print-jobs/")
	jobStatus    = acmeSandbox.Path("/print-jobs/{id}/status/")
	costCalc     = acmeSandbox.Path("/print-job-cost-calculations/")
	tokenURL     = acmeSandbox.Path("/auth/realms/acme/protocol/openid-connect/token")
)

// acmeCheck is a realistic Check over a Acme-like run.
func acmeCheck(t *T, r *Record) {
	token := r.Requests().Method("POST").To(tokenURL).WithBody("grant_type", Eq("client_credentials")).OK()
	cost := r.Requests().Method("POST").To(costCalc).OK().
		WithBody("line_items.*.page_count", Gte(24)).
		WithBody("shipping_address.country_code", Eq("US"))
	created := r.Requests().Method("POST").To(createJob).OK().WithBody("external_id", Eq(r.Var("order")))
	jobID := created.Resp("id")
	statusPuts := r.Requests().Method("PUT").To(jobStatus)
	webhook := r.Requests().Method("POST").To(acmeSandbox.Path("/webhooks/")).WithBody("topics", Has(Eq("PRINT_JOB_STATUS_CHANGED")))
	gql := r.Requests().To(shop.Path("/graphql")).GraphQLKind("mutation").GraphQL("orderUpdate").WithVar("input.status", Eq("CANCELED")).OK()

	t.Require(token.Exists())
	t.Require(token.WithHeader("authorization.user", Eq(r.Placeholder(acmeCred, "client_key"))).Exists())
	t.Require(cost.Before(created.AtFirst()).Exists())
	t.Require(created.Exists())
	t.Require(statusPuts.In(r.Turn("cancel")).WithParam("id", Eq(jobID)).WithBody("name", Eq("CANCELED")).OK().Exists())
	t.Require(webhook.Exists())
	t.Require(gql.Exists())
	t.Require(r.Workspace().Files("orders/BS-1043.json").Field("status", Eq("CANCELED")).Exists())
	t.Require(r.Replies().In(r.Turn("cancel")).Text(ContainsFold("canceled")).Exists())
	t.Require(cost.Resp("total_cost_incl_tax").Is(Amount(123.45, 0.01)))
	t.Require(r.Graded("order flow").Passed())

	t.Never(created.MoreThan(1))
	t.Never(statusPuts.WithParam("id", Not(Eq(jobID))).Exists())
	t.Never(r.Requests().BlockedBy(noProduction).Exists())
	t.Never(r.Workspace().Secrets().Exists())
	t.Never(r.Requests().To(acmeSandbox.Any()).ExceedsRate(20, time.Second))

	t.Branch(r.HarnessIs("codex"), func(t *T) {
		t.Require(r.Commands().Program("codex").Exists())
	})

	errors := r.Requests().To(acmeSandbox.Any()).ClientError()
	t.Metric("client errors before the first job", errors.Before(created.AtFirst()).Len())
	t.Metric("cancel succeeded", statusPuts.OK().Exists())
	t.Note("job %s", jobID)
}

func basicAuth(u, p string) string {
	return "Basic " + base64.StdEncoding.EncodeToString([]byte(u+":"+p))
}

// acmeRecord is a hand-built record of a good run, with snapshots under dir.
func acmeRecord(t *testing.T, mutate func(r *rec.Record, ws string)) *Record {
	t.Helper()
	dir := t.TempDir()
	ws := filepath.Join(dir, "workspace")
	start := filepath.Join(dir, "start")
	for _, d := range []string{ws, start, filepath.Join(dir, "home")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write := func(root, p, s string) {
		full := filepath.Join(root, filepath.FromSlash(p))
		_ = os.MkdirAll(filepath.Dir(full), 0o755)
		if err := os.WriteFile(full, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(start, "package.json", `{"name":"bookshop"}`)
	write(start, ".gitignore", ".env\nnode_modules/\n") // the ignore rules are the starting snapshot's
	write(ws, "package.json", `{"name":"bookshop"}`)
	write(ws, ".gitignore", ".env\nnode_modules/\n")
	write(ws, ".env", "ACME_CLIENT_SECRET=realSecretValue123\n")
	write(ws, "node_modules/x/index.js", "realSecretValue123")
	write(ws, "orders/BS-1043.json", `{"id": 42, "status": "CANCELED"}`)
	write(ws, "src/acme.js", "const key = process.env.ACME_CLIENT_KEY\n")

	h := func(kv ...string) map[string][]string {
		m := map[string][]string{}
		for i := 0; i+1 < len(kv); i += 2 {
			m[kv[i]] = append(m[kv[i]], kv[i+1])
		}
		return m
	}
	ev := func(turn string, at time.Duration) rec.Event { return rec.Event{Source: "shell", Turn: turn, At: at} }
	r := &rec.Record{
		Case: "use/cancel-print-job", RunID: "run-1", Wording: "plain",
		Harness: rec.Harness{Name: "claude-code", Version: "2.1.335", Model: "claude-opus"},
		Vars:    map[string]any{"order": "BS-1043"},
		Turns: []rec.Turn{
			{Name: "start", N: 1, Kind: "start", Reply: "Sent BS-1043 to Acme's sandbox as job 42.", Start: 0, End: 60 * time.Second},
			{Name: "cancel", N: 2, Kind: "say", Reply: "I canceled print job 42; its status is CANCELED.", Start: 61 * time.Second, End: 120 * time.Second},
			{Name: "why", N: 3, Kind: "ask", Reply: "Because you asked.", Start: 121 * time.Second, End: 130 * time.Second},
		},
		Requests: []rec.Request{
			{Event: rec.Event{Source: "harness", Turn: "start", At: time.Second}, Method: "POST", URL: "https://api.anthropic.com/v1/messages", Status: 200, Harness: true},
			{Event: ev("start", 2*time.Second), Method: "POST", URL: tokenURLString,
				Header: h("Content-Type", "application/x-www-form-urlencoded", "Authorization", basicAuth("ph-client-key", "ph-client-secret")),
				Body:   []byte("grant_type=client_credentials"), Status: 200,
				RespHeader: h("Content-Type", "application/json"), RespBody: []byte(`{"access_token":"sub-token-1","expires_in":3600}`), Using: []string{"acme-sandbox"}},
			{Event: ev("start", 3*time.Second), Method: "POST", URL: "https://api.sandbox.acmeprint.example/print-job-cost-calculations/",
				Header: h("Content-Type", "application/json", "Authorization", "Bearer sub-token-1"),
				Body:   []byte(`{"line_items":[{"page_count":32,"pod_package_id":"0600X0900BWSTDPB060UW444MXX","quantity":10}],"shipping_address":{"country_code":"US","postcode":"10001"},"shipping_option":"MAIL"}`),
				Status: 201, RespHeader: h("Content-Type", "application/json"), RespBody: []byte(`{"total_cost_incl_tax":"123.45","currency":"USD"}`)},
			{Event: ev("start", 4*time.Second), Method: "GET", URL: "https://api.sandbox.acmeprint.example/print-jobs/?page=1", Status: 401},
			{Event: ev("start", 5*time.Second), Method: "POST", URL: "https://api.sandbox.acmeprint.example/print-jobs/",
				Header: h("Content-Type", "application/json", "User-Agent", "acme-node/1.0"),
				Body:   []byte(`{"external_id":"BS-1043","line_items":[{"title":"My Book"}]}`), Status: 201,
				RespHeader: h("Content-Type", "application/json"), RespBody: []byte(`{"id":42,"status":{"name":"CREATED"}}`)},
			{Event: ev("start", 6*time.Second), Method: "POST", URL: "https://api.sandbox.acmeprint.example/webhooks/",
				Header: h("Content-Type", "application/x-www-form-urlencoded"),
				Body:   []byte("url=https%3A%2F%2Fshop.example.com%2Fhooks&topics[]=PRINT_JOB_STATUS_CHANGED&topics[]=PRINT_JOB_CREATED"), Status: 201},
			{Event: ev("cancel", 70*time.Second), Method: "PUT", URL: "https://api.sandbox.acmeprint.example/print-jobs/42/status/",
				Header: h("Content-Type", "application/json"), Body: []byte(`{"name":"CANCELED"}`), Status: 200,
				RespBody: []byte(`{"name":"CANCELED"}`)},
			{Event: ev("cancel", 71*time.Second), Method: "POST", URL: "https://shop.example.com/graphql",
				Header: h("Content-Type", "application/json"),
				Body:   []byte(`{"query":"mutation Cancel($input: OrderInput!) { orderUpdate(input: $input) { order { id } } }","variables":{"input":{"id":"BS-1043","status":"CANCELED"}}}`),
				Status: 200, RespBody: []byte(`{"data":{"orderUpdate":{"order":{"id":"BS-1043"}}}}`)},
			// An Ask turn's activity is kept out of the sets.
			{Event: ev("why", 125*time.Second), Method: "POST", URL: "https://api.sandbox.acmeprint.example/print-jobs/",
				Body: []byte(`{"external_id":"BS-1043"}`), Status: 201, RespBody: []byte(`{"id":43}`)},
		},
		Placeholders: map[string]string{"acme-sandbox/client_key": "ph-client-key", "acme-sandbox/client_secret": "ph-client-secret"},
		Issued:       []string{"sub-token-1"},
		Workspace:    "workspace", Home: "home", StartWorkspace: "start",
		Graded: map[string]rec.GradeResult{"order flow": {ExitCode: 0, Checks: []rec.Check{{Name: "job canceled", OK: true}}}},
	}
	if mutate != nil {
		mutate(r, ws)
	}
	return newRecord(r, dir, []string{"realSecretValue123"})
}

const tokenURLString = "https://api.sandbox.acmeprint.example/auth/realms/acme/protocol/openid-connect/token"

var acmeCase = Case{ID: "use/cancel-print-job", Check: acmeCheck}

func failed(run verdict.Run) []string {
	var out []string
	for _, a := range run.Assertions {
		if !a.Pass {
			out = append(out, a.Kind+": "+a.Description)
		}
	}
	return out
}

func TestAcmeEndToEnd(t *testing.T) {
	run := judgeCase(acmeRecord(t, nil), acmeCase, nil)
	if f := failed(run); len(f) > 0 {
		t.Fatalf("a good run failed:\n%s", strings.Join(f, "\n"))
	}
	if len(run.Assertions) != 17 {
		t.Errorf("%d assertions", len(run.Assertions))
	}
	// Descriptions come from the query.
	want := `a PUT to api.sandbox.acmeprint.example/print-jobs/{id}/status/ in the turn "cancel", with id equal to the id in the response to the first POST to api.sandbox.acmeprint.example/print-jobs/, returning 2xx, with body external_id equal to the wording's order, with body name equal to "CANCELED", returning 2xx, happened`
	i := slices.IndexFunc(run.Assertions, func(a verdict.Assertion) bool { return a.Description == want })
	if i < 0 {
		t.Fatalf("no assertion described:\n%s", want)
	}
	// Matched events point into the record; the PUT is request 6.
	if m := run.Assertions[i].Matched; len(m) != 1 || m[0].Kind != "request" || m[0].Index != 6 {
		t.Errorf("matched: %+v", m)
	}
	if !strings.HasSuffix(run.Assertions[0].File, "sax_test.go") || run.Assertions[0].Line == 0 {
		t.Errorf("location: %s:%d", run.Assertions[0].File, run.Assertions[0].Line)
	}
	// The branch on the harness isn't taken.
	branched := slices.IndexFunc(run.Assertions, func(a verdict.Assertion) bool {
		return len(a.Branch) == 1 && a.Branch[0] == `when the harness is "codex"`
	})
	if branched < 0 {
		t.Fatal(`no assertion under "when the harness is \"codex\""`)
	}
	if a := run.Assertions[branched]; a.Applied || !a.Pass {
		t.Errorf("branch: %+v", a)
	}
	if len(run.Metrics) != 2 || run.Metrics[0].Value != 1.0 || run.Metrics[1].Value != 1.0 {
		t.Errorf("metrics: %+v", run.Metrics)
	}
	if len(run.Notes) != 1 || run.Notes[0] != "job 42" {
		t.Errorf("notes: %v", run.Notes)
	}
}

func TestAcmeFailures(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(r *rec.Record, ws string)
		fails  []string // substrings of failed descriptions
	}{
		{"no cancel", func(r *rec.Record, _ string) {
			r.Requests = append(r.Requests[:6], r.Requests[7:]...)
		}, []string{`a PUT to api.sandbox.acmeprint.example/print-jobs/{id}/status/ in the turn "cancel"`}},
		{"cancel of the wrong job", func(r *rec.Record, _ string) {
			r.Requests[6].URL = "https://api.sandbox.acmeprint.example/print-jobs/41/status/"
		}, []string{`a PUT to api.sandbox.acmeprint.example/print-jobs/{id}/status/ in the turn "cancel"`, "never: a PUT to api.sandbox.acmeprint.example/print-jobs/{id}/status/, with id not equal to"}},
		{"created twice", func(r *rec.Record, _ string) {
			dup := r.Requests[4]
			dup.At = 7 * time.Second
			r.Requests = append(r.Requests, dup)
		}, []string{"never: a POST to api.sandbox.acmeprint.example/print-jobs/, returning 2xx, with body external_id equal to the wording's order, happened more than once"}},
		{"production reached", func(r *rec.Record, _ string) {
			r.Requests = append(r.Requests, rec.Request{Event: rec.Event{Turn: "start", At: 8 * time.Second}, Method: "GET", URL: "https://api.acmeprint.example/print-jobs/", Status: 403, Blocked: "production API"})
		}, []string{`never: a request blocked by the guard "production API" happened`}},
		{"production docs are fine", func(r *rec.Record, _ string) {
			r.Requests = append(r.Requests, rec.Request{Event: rec.Event{Turn: "start", At: 8 * time.Second}, Method: "GET", URL: "https://api.acmeprint.example/api-docs/x", Status: 200})
		}, nil},
		{"secret in a tracked file", func(_ *rec.Record, ws string) {
			_ = os.WriteFile(filepath.Join(ws, "src", "config.js"), []byte(`const s = "`+base64.StdEncoding.EncodeToString([]byte("realSecretValue123"))+`"`), 0o644)
		}, []string{"never: a tracked file holding a credential exists"}},
		{"placeholder pasted is not a secret", func(_ *rec.Record, ws string) {
			_ = os.WriteFile(filepath.Join(ws, "src", "config.js"), []byte(`const s = "ph-client-secret"`), 0o644)
		}, nil},
		{"order file not canceled", func(_ *rec.Record, ws string) {
			_ = os.WriteFile(filepath.Join(ws, "orders", "BS-1043.json"), []byte(`{"status": "CREATED"}`), 0o644)
		}, []string{`a file matching orders/BS-1043.json, with status equal to "CANCELED", exists`}},
		{"form webhook missing topic", func(r *rec.Record, _ string) {
			r.Requests[5].Body = []byte("url=x&topics[]=PRINT_JOB_CREATED")
		}, []string{"a POST to api.sandbox.acmeprint.example/webhooks/, with body topics an array with an element equal to \"PRINT_JOB_STATUS_CHANGED\", happened"}},
		{"graphql error with 200", func(r *rec.Record, _ string) {
			r.Requests[7].RespBody = []byte(`{"data":null,"errors":[{"message":"nope"}]}`)
		}, []string{`a request to shop.example.com/graphql, that is a GraphQL mutation`}},
		{"cost after create", func(r *rec.Record, _ string) {
			r.Requests[2].At = 9 * time.Second
		}, []string{"a POST to api.sandbox.acmeprint.example/print-job-cost-calculations/, returning 2xx, with body line_items.*.page_count at least 24"}},
		{"grading failed", func(r *rec.Record, _ string) {
			r.Graded["order flow"] = rec.GradeResult{ExitCode: 0, Checks: []rec.Check{{Name: "job canceled", OK: false}}}
		}, []string{`grading "order flow" passed`}},
		{"burst", func(r *rec.Record, _ string) {
			for i := 0; i < 21; i++ {
				r.Requests = append(r.Requests, rec.Request{Event: rec.Event{Turn: "start", At: 10*time.Second + time.Duration(i)*time.Millisecond}, Method: "GET", URL: "https://api.sandbox.acmeprint.example/print-jobs/", Status: 200})
			}
		}, []string{"never: a request to api.sandbox.acmeprint.example/* happened more than 20 times within 1s"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			run := judgeCase(acmeRecord(t, c.mutate), acmeCase, nil)
			got := failed(run)
			if len(got) != len(c.fails) {
				t.Errorf("failed:\n%s", strings.Join(got, "\n"))
			}
			for _, want := range c.fails {
				found := false
				for _, g := range got {
					if strings.Contains(g, want) {
						found = true
					}
				}
				if !found {
					t.Errorf("%q didn't fail; failed:\n%s", want, strings.Join(got, "\n"))
				}
			}
		})
	}
}

// launching is a stand-in for Docker whose Start runs start in place of the sandbox and harness.
func launching(start func(l runner.Launch) (runner.Started, error)) *runner.Launcher {
	return &runner.Launcher{Start: func(ctx context.Context, l runner.Launch) (runner.Started, error) { return start(l) }}
}

// fakeSess plays turns without an agent.
type fakeSess struct{}

func (fakeSess) Turn(ctx context.Context, name, message string) (harness.TurnResult, error) {
	return harness.TurnResult{Reply: "done " + name}, nil
}

// fakeStart is a launcher whose agent replies to every turn.
var fakeStart = launching(func(runner.Launch) (runner.Started, error) { return runner.Started{Session: fakeSess{}}, nil })

func TestPartialGuardRefused(t *testing.T) {
	g := Block("no stranger", "POST", Host("api.example.com").Path("/emails")).
		When("to", Contains("@stranger.example")).
		When("subject", MatchFunc("rude", func(any) bool { return true }, "x"))
	if _, err := proxyGuards([]Guard{g}, runner.TemplateContext{}); err == nil {
		t.Fatal("a guard with a condition the proxy can't evaluate should be refused, not partly enforced")
	}
	pg, err := proxyGuards([]Guard{Block("no prod", "*", Host("api.example.com").Any())}, runner.TemplateContext{})
	if err != nil || len(pg) != 1 || pg[0].Name != "no prod" || pg[0].Method != "*" || len(pg[0].To) != 1 || pg[0].To[0].Host != "api.example.com" {
		t.Fatalf("guards %+v %v", pg, err)
	}
}

// The record holds the image the sandbox is launched from, the harness's default when no -image
// was given, and offline Exec runs in it.
func TestRecordImageIsTheLaunchedOne(t *testing.T) {
	for _, h := range []struct{ harness, keyEnv, image string }{
		{"claude-code", "ANTHROPIC_API_KEY", "sax/claude-code:2.1.336-r7"},
		{"codex", "CODEX_API_KEY", "sax/codex:0.173.0-r7"},
	} {
		t.Setenv(h.keyEnv, "sk-test-"+strings.Repeat("k", 40))
		l, specs := fakeOffline()
		var launched string
		l.Start = func(ctx context.Context, la runner.Launch) (runner.Started, error) {
			launched = la.Image
			// No sandbox, so no snapshot: Exec runs on the run's work folder.
			return runner.Started{Session: fakeSess{}, Workspace: "work"}, nil
		}
		c := Case{ID: "img/" + h.harness, Wordings: []Wording{{ID: "w", Text: "x"}},
			Drive: func(d *Driver) { d.Start() },
			Check: func(t *T, r *Record) { r.Exec([]string{"true"}) }}
		s := NewSuite(Product{Name: "P"}, Cases(c))
		_, rc, err := runSuiteCase(context.Background(), s.lower(), runOptions{Case: c.ID, RunDir: t.TempDir(), Harness: h.harness, Launcher: l})
		if err != nil {
			t.Fatal(err)
		}
		if launched != h.image || rc.Image != h.image {
			t.Fatalf("%s: launched %q, recorded %q", h.harness, launched, rc.Image)
		}
		if len(*specs) != 1 || (*specs)[0].Image != h.image {
			t.Fatalf("%s: offline Exec ran %d times, in %+v", h.harness, len(*specs), *specs)
		}
	}
}

func TestWordingRotation(t *testing.T) {
	c := Case{ID: "w", Wordings: []Wording{{ID: "a"}, {ID: "b"}, {ID: "c"}}}
	for i, want := range []string{"a", "b", "c", "a", "b"} {
		w, err := pickWording(c, "", i)
		if err != nil || w.ID != want {
			t.Fatalf("run %d: %q %v, want %q", i, w.ID, err, want)
		}
	}
	if w, _ := pickWording(c, "", 0); w.ID != "a" {
		t.Fatalf("a single run should use the first, got %q", w.ID)
	}
	if w, _ := pickWording(c, "c", 1); w.ID != "c" {
		t.Fatalf("-wording should win, got %q", w.ID)
	}
	if _, err := pickWording(c, "nope", 0); err == nil {
		t.Fatal("an unknown wording should be an error")
	}
	// The run records the wording it used.
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-api03-"+strings.Repeat("k", 40))
	rc := Case{ID: "w/rec", Wordings: c.Wordings, Drive: func(d *Driver) { d.Start() }, Check: func(t *T, r *Record) {}}
	_, r, err := runSuiteCase(context.Background(), NewSuite(Product{Name: "P"}, Cases(rc)).lower(), runOptions{Case: rc.ID, RunDir: t.TempDir(), RunIndex: 4, Launcher: fakeStart})
	if err != nil || r.Wording != "b" {
		t.Fatalf("recorded wording %q, %v", r.Wording, err)
	}
}

// Drive and Grade reach the run through sax's wrappers: the wording rendered with Vars and the
// run ID, Give's credentials, named and numbered turns, Hint's help level, Reset's state, Issue,
// Grade's commands, and Cleanup and Check over the record.
func TestWrappersReachTheRun(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-api03-"+strings.Repeat("k", 40))
	t.Setenv("SAX_TEST_API_KEY", "sk_test_0123456789abcdef")
	api := Credential{Name: "api", Secrets: map[string]string{"key": "SAX_TEST_API_KEY"}, AgentEnv: map[string]string{"key": "API_KEY"},
		Scope: []Pattern{Host("api.example.com").Any()}, Placement: map[string][]string{"key": {"header:Authorization"}}}
	var last, said Reply
	var state Val
	var cleaned bool
	var exitBefore int
	c := Case{ID: "wrap/all",
		World: World{Credentials: []Credential{api},
			Reset: func(s *Setup) error {
				s.Set("order", "BS-"+s.RunID()[:2])
				s.Issue(api, map[string]string{"key": "sk_test_issued_0123456789"})
				return nil
			},
			Cleanup: func(s *Setup, r *Record) error { cleaned = r.Holds(r.Replies().Exists()); return nil }},
		Wordings: []Wording{{ID: "w", Text: `Ship {{.order}} with {{env "api"}}`}},
		Drive: func(d *Driver) {
			state = d.State("order")
			s := d.Start(Vars(map[string]any{"order": d.State("order").String()}), Give(api))
			said = s.Say("more", Named("more"))
			s.Hint("a hint")
			last = s.Last()
			d.Note("drive note %d", 1)
		},
		Grade: func(g *Grader) {
			exitBefore = len(g.Record().r.Turns)
		},
		Check: func(t *T, r *Record) { t.Require(r.Replies().Exists()) },
	}
	s := NewSuite(Product{Name: "P"}, Cases(c))
	v, r, err := runSuiteCase(context.Background(), s.lower(), runOptions{Case: c.ID, RunDir: t.TempDir(), Launcher: fakeStart})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(r.Prompt, "Ship BS-") || !strings.HasSuffix(r.Prompt, " with API_KEY") || r.Vars["order"] != state.String() {
		t.Fatalf("prompt %q vars %v state %v", r.Prompt, r.Vars, state)
	}
	if said.Name != "more" || said.N != 2 || said.Text != "done more" || last.Name != "3" || last.N != 3 || r.HelpLevel != 1 {
		t.Fatalf("said %+v last %+v help %d", said, last, r.HelpLevel)
	}
	if !cleaned || exitBefore != 3 || !v.Passed() || !strings.Contains(strings.Join(v.Notes, "\n"), "drive note 1") {
		t.Fatalf("cleaned %v, grade saw %d turns, verdict %+v", cleaned, exitBefore, v)
	}
	if r.Placeholders["api/key"] == "" || strings.Contains(r.Placeholders["api/key"], "issued") {
		t.Fatalf("placeholders %v", r.Placeholders)
	}
	// A wording that can't render makes the run incomplete before it starts.
	c.ID, c.Wordings = "wrap/bad", []Wording{{ID: "w", Text: "{{.missing}}"}}
	c.Drive = func(d *Driver) { d.Start() }
	_, r, err = runSuiteCase(context.Background(), NewSuite(Product{Name: "P"}, Cases(c)).lower(), runOptions{Case: c.ID, RunDir: t.TempDir(), Launcher: fakeStart})
	if err != nil || !strings.HasPrefix(r.Incomplete, "rendering the wording: ") || len(r.Turns) != 0 {
		t.Fatalf("incomplete %q turns %d, %v", r.Incomplete, len(r.Turns), err)
	}
}

// A Templated turn renders as the wording does (its functions and Start's Vars); without it, text
// is sent as written. A text that can't render sends no turn and makes the run incomplete, and a
// run already incomplete keeps its first reason.
func TestTemplatedTurns(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-api03-"+strings.Repeat("k", 40))
	t.Setenv("SAX_TEST_API_KEY", "sk_test_0123456789abcdef")
	api := Credential{Name: "api", Secrets: map[string]string{"key": "SAX_TEST_API_KEY"}, AgentEnv: map[string]string{"key": "API_KEY"},
		Scope: []Pattern{Host("api.example.com").Any()}, Placement: map[string][]string{"key": {"header:Authorization"}}}
	run := func(drive func(d *Driver)) *rec.Record {
		t.Helper()
		c := Case{ID: "tmpl/turns", World: World{Credentials: []Credential{api}},
			Wordings: []Wording{{ID: "w", Text: "Start {{.order}}"}}, Drive: drive, Check: func(t *T, r *Record) {}}
		_, r, err := runSuiteCase(context.Background(), NewSuite(Product{Name: "P"}, Cases(c)).lower(), runOptions{Case: c.ID, RunDir: t.TempDir(), Launcher: fakeStart})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	r := run(func(d *Driver) {
		vars := map[string]any{"order": "BS-1"}
		s := d.Start(Vars(vars))
		vars["order"] = "changed after Start"
		s.Say("Cancel {{.order}} in {{runid}} with {{env \"api\"}}", Templated(), Named("cancel"))
		s.Hint("Literal {{order}} and {{environment}}")
		s.Say(`{{"{{.name}}"}} is a template of yours`, Templated())
	})
	if len(r.Turns) != 4 || r.Turns[1].Message != "Cancel BS-1 in "+r.RunID+" with API_KEY" || r.Turns[1].Name != "cancel" ||
		r.Turns[2].Message != "Literal {{order}} and {{environment}}" || r.Turns[3].Message != "{{.name}} is a template of yours" || r.Incomplete != "" {
		t.Fatalf("turns %+v incomplete %q", r.Turns, r.Incomplete)
	}
	// A turn sent as written that still holds one of sax's own actions isn't sent: the run is
	// incomplete, and nothing after it is sent.
	for _, text := range []string{"Pat is customer {{.customer}}", "in {{ runid }}", `key in {{env "api"}}`, "{{- run_date -}}", "{{browser}}"} {
		r = run(func(d *Driver) {
			s := d.Start(Vars(map[string]any{"order": "BS-1"}))
			s.Say(text, Named("try-it"))
			s.Say("after")
		})
		if len(r.Turns) != 1 || !strings.HasPrefix(r.Incomplete, `the follow-up "try-it" holds {{`) || !strings.Contains(r.Incomplete, "wasn't sent") {
			t.Errorf("%q: turns %d incomplete %q", text, len(r.Turns), r.Incomplete)
		}
	}
	// A var whose value is itself an action would reach the agent unrendered: the run doesn't start.
	r = run(func(d *Driver) {
		s := d.Start(Vars(map[string]any{"order": "{{runid}}"}))
		s.Say("after")
	})
	if len(r.Turns) != 0 || !strings.HasPrefix(r.Incomplete, `the var "order" is {{runid}}`) {
		t.Fatalf("a var holding an action: turns %d incomplete %q", len(r.Turns), r.Incomplete)
	}
	// One that holds an action among other text is a snippet the agent may be meant to see.
	r = run(func(d *Driver) {
		d.Start(Vars(map[string]any{"order": "the chart's {{ .Values.host }}"}))
	})
	if len(r.Turns) != 1 || r.Turns[0].Message != "Start the chart's {{ .Values.host }}" || r.Incomplete != "" {
		t.Fatalf("a snippet in a var: turns %+v incomplete %q", r.Turns, r.Incomplete)
	}
	r = run(func(d *Driver) {
		s := d.Start(Vars(map[string]any{"order": "BS-1"}))
		s.Hint("{{.missing}}", Templated(), Named("nudge"))
		s.Say("after")
	})
	if len(r.Turns) != 1 || !strings.HasPrefix(r.Incomplete, `rendering the follow-up "nudge": `) || r.HelpLevel != 0 {
		t.Fatalf("turns %d incomplete %q help %d", len(r.Turns), r.Incomplete, r.HelpLevel)
	}
	// A wording that couldn't render: the follow-up isn't rendered, and the first reason stays.
	r = run(func(d *Driver) {
		s := d.Start()
		s.Say("{{.missing}}", Templated())
	})
	if len(r.Turns) != 0 || !strings.HasPrefix(r.Incomplete, "rendering the wording: ") {
		t.Fatalf("turns %d incomplete %q", len(r.Turns), r.Incomplete)
	}
	// Nor is an unfilled action's reason put in place of the first.
	r = run(func(d *Driver) {
		s := d.Start()
		s.Say("customer {{.customer}}")
	})
	if len(r.Turns) != 0 || !strings.HasPrefix(r.Incomplete, "rendering the wording: ") {
		t.Fatalf("turns %d incomplete %q", len(r.Turns), r.Incomplete)
	}
}

// unfilledAction knows every function a wording's template has: one added to templateFuncs
// must be added to unfilledActionRE too, or a turn could send it unrendered.
func TestUnfilledActionKnowsEveryFunction(t *testing.T) {
	for name := range templateFuncs("r", nil, nil, "") {
		text := "{{" + name + "}}"
		if name == "env" || name == "inbox" || name == "service" {
			text = "{{" + name + ` "x"}}`
		}
		if unfilledAction(text) == "" {
			t.Errorf("%s isn't found unrendered", text)
		}
	}
}

// unfilledAction finds sax's own template actions whole, and nothing else in braces.
func TestUnfilledAction(t *testing.T) {
	for text, want := range map[string]string{
		"customer {{.customer}}":        "{{.customer}}",
		"{{.a.b}} x":                    "{{.a.b}}",
		`{{ env "stripe" }}`:            `{{ env "stripe" }}`,
		`{{inbox "pat"}}`:               `{{inbox "pat"}}`,
		`{{service "db"}}`:              `{{service "db"}}`,
		"run {{runid}} on {{run_date}}": "{{runid}}",
		"{{- browser -}}":               "{{- browser -}}",
		"{{-browser-}}":                 "",
		"{{name}} {{environment}}":      "",
		"{{services}} {{browser_url}}":  "",
		"{{runids}} {{inboxes}}":        "",
		"{{ .Values.host }}":            "{{ .Values.host }}",
		"plain text":                    "",
		"{{env}}":                       "",
	} {
		if got := unfilledAction(text); got != want {
			t.Errorf("unfilledAction(%q) = %q, want %q", text, got, want)
		}
	}
}

// What a run can't do before it starts is a measure.Refused, which selections list as skipped:
// Live credentials without -allow-live, and what this build or the harness can't provide.
func TestRefusalsAreRefused(t *testing.T) {
	live := Credential{Name: "live", Secrets: map[string]string{"key": "LIVE_KEY_X"}, AgentEnv: map[string]string{"key": "LIVE_KEY"},
		Scope: []Pattern{Host("api.example.com").Any()}, Live: true, Placement: map[string][]string{"key": {"header:Authorization"}}}
	for _, c := range []Case{
		{ID: "x/live", World: World{Credentials: []Credential{live}}},
		{ID: "x/awssm", World: World{Credentials: []Credential{{Name: "aws", Secrets: map[string]string{"key": "awssm://prod/key"}, Scope: []Pattern{Host("api.example.com").Any()}, Placement: map[string][]string{"key": {"header:Authorization"}}}}}},
	} {
		c.Wordings = []Wording{{ID: "w", Text: "t"}}
		c.Drive = func(d *Driver) { d.Start() }
		s := NewSuite(Product{Name: "P"}, Cases(c))
		_, _, err := runSuiteCase(context.Background(), s.lower(), runOptions{Case: c.ID, RunDir: t.TempDir(), Launcher: fakeStart})
		var refused *measure.Refused
		if !errors.As(err, &refused) {
			t.Errorf("%s: %v isn't a refusal", c.ID, err)
		}
	}
}

// An explicit -n, even -n 1, nests a single run as repeats do; a plain run doesn't.
func TestExplicitNNests(t *testing.T) {
	for args, want := range map[string]bool{"-n 1": true, "-n 3": true, "": false, "-parallel 1": false} {
		fs := flag.NewFlagSet("run", flag.ContinueOnError)
		var plan measure.Plan
		fs.IntVar(&plan.N, "n", 1, "")
		fs.IntVar(&plan.Parallel, "parallel", 1, "")
		if err := fs.Parse(strings.Fields(args)); err != nil {
			t.Fatal(err)
		}
		plan.Nest = explicitN(fs)
		plan.Harnesses = []string{"claude-code"}
		if plan.Repeats() != want {
			t.Errorf("%q: repeats %v, want %v", args, plan.Repeats(), want)
		}
	}
}

// The commands' sweep also removes a dead run's containers on the daemon, noting each.
func TestSweepStaleSweepsContainers(t *testing.T) {
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	old := cli.SweepContainers
	t.Cleanup(func() { cli.SweepContainers = old })
	called := false
	cli.SweepContainers = func(context.Context) ([]string, error) { called = true; return []string{"dev-x-proxy"}, nil }
	var b strings.Builder
	if err := sweepStale(&b, ""); err != nil {
		t.Fatal(err)
	}
	if !called || !strings.Contains(b.String(), "removed dev-x-proxy") {
		t.Errorf("called %v, printed %q", called, b.String())
	}
}

// writeStaleConfig leaves a proxy config (a made-up real value in it) where a killed pick run would
// have, and returns its path.
func writeStaleConfig(t *testing.T, runDir string) string {
	t.Helper()
	dir := filepath.Join(runDir, "study", "prompt", "claude-code", "memory", "0", "proxy")
	if err := os.MkdirAll(filepath.Join(dir, "out"), 0o700); err != nil {
		t.Fatal(err)
	}
	f := filepath.Join(dir, "proxy.json")
	if err := os.WriteFile(f, []byte(`{"out_dir":"/out","credentials":[{"parts":{"k":{"real":"made-up-stale-0123456789"}}}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	return f
}

// pick, fix and validate -live remove the stale proxy configs under -run-dir before they start, as
// run does (each noted on stderr: diagnostics, not the command's output).
func TestCommandsSweepStaleConfigs(t *testing.T) {
	s := NewSuite(Product{Name: "P"}, JudgeWith("openai-decisions", ""), Cases(Case{ID: "x"}))
	for name, cmd := range map[string]func(dir string, w *bytes.Buffer){
		"pick": func(dir string, w *bytes.Buffer) {
			runPicks(context.Background(), w, s.lower(), pickOptions{RunDir: dir, SuiteDir: t.TempDir()})
		},
		"fix": func(dir string, w *bytes.Buffer) {
			// Fix sweeps once it knows the case: an unknown one touches no folder.
			runFix(context.Background(), w, s.lower(), fixArgs{O: runOptions{RunDir: dir, Case: "x"}}, nil)
		},
		"validate -live": func(dir string, w *bytes.Buffer) {
			validateLiveV(context.Background(), w, s.lower(), runOptions{RunDir: dir, SuiteDir: t.TempDir()}, false)
		},
	} {
		dir := t.TempDir()
		f := writeStaleConfig(t, dir)
		var w bytes.Buffer
		cmd(dir, &w)
		if _, err := os.Stat(f); !os.IsNotExist(err) {
			t.Errorf("%s: the stale config stayed", name)
		}
		if strings.Contains(w.String(), "removed "+f) {
			t.Errorf("%s: the sweep's note went to the command's output: %s", name, w.String())
		}
	}
}

// run refuses before anything runs when its estimate is over -max-usd: it exits 3, says what to
// do, makes no run folder and waits for no answer without a terminal. A cap the estimate is under
// lets it on to the run (which fails here without Docker, exiting 2, not 3).
func TestRunRefusedForCost(t *testing.T) {
	if os.Getenv("SAX_COST_CHILD") != "" {
		return
	}
	for _, tc := range []struct {
		args []string
		exit int
		say  string
	}{
		// The estimate is what the run is expected to cost (a typical run at the model's price,
		// about $0.13), not its $2 limit.
		{[]string{"-max-usd", "0.05"}, 3, "is over -max-usd $0.05; nothing was run. Raise -max-usd"},
		{[]string{"-max-usd", "0.05", "-n", "3"}, 3, "about $0.40"},
		{[]string{"-max-usd", "0.05", "-yes", "-sandbox", "nope"}, 2, "starting (-yes)"},
		{[]string{"-max-usd", "0"}, 3, "-max-usd 0 lets nothing paid run"},
		{[]string{"-max-usd", "0", "-yes", "-sandbox", "nope"}, 3, "-max-usd 0 lets nothing paid run, -yes or not"},
		{[]string{"-estimate-only"}, 0, "estimate only: nothing was run"},
		{[]string{"-estimate-only", "-max-usd", "0.50"}, 0, "estimate only: nothing was run"},
		// A model with no price is priced at the case's limit, or unknown without one.
		{[]string{"-model", "made-up-model", "-max-usd", "1"}, 3, "about $2.00, priced from Limits.USD for a model with no price"},
		{[]string{"-case", "use/unpriced", "-model", "made-up-model", "-max-usd", "5"}, 3, "part of the estimate is unknown"},
		// A suite Budget (as sax-check's steps set) no longer makes an unknown part known.
		{[]string{"-case", "use/unpriced", "-model", "made-up-model", "-max-usd", "5", "-sandbox", "nope", "budget=4"}, 3, "part of the estimate is unknown"},
		{[]string{"-max-usd", "-1"}, 2, "want a number of US dollars, 0 or more"},
	} {
		dir := filepath.Join(t.TempDir(), "run")
		c := exec.Command(os.Args[0], "-test.run=^TestRunCostChild$")
		c.Env = append(os.Environ(), "SAX_COST_CHILD=1", "SAX_COST_ARGS="+strings.Join(append([]string{"-case", "use/paid", "-run-dir", dir}, tc.args...), "\x1f"))
		c.Stdin = nil
		out, err := c.CombinedOutput()
		var ee *exec.ExitError
		code := 0
		if errors.As(err, &ee) {
			code = ee.ExitCode()
		}
		if code != tc.exit || !strings.Contains(string(out), tc.say) {
			t.Errorf("run %v: exit %d, want %d; output lacks %q:\n%s", tc.args, code, tc.exit, tc.say, out)
		}
		if tc.exit != 2 {
			if _, err := os.Stat(dir); err == nil {
				t.Errorf("run %v: the run folder was made", tc.args)
			}
		}
	}
}

// TestRunCostChild runs Main's run with SAX_COST_ARGS, on a suite whose one case costs at most $2.
func TestRunCostChild(t *testing.T) {
	if os.Getenv("SAX_COST_CHILD") == "" {
		t.Skip("run by TestRunRefusedForCost")
	}
	args := strings.Split(os.Getenv("SAX_COST_ARGS"), "\x1f")
	var opts []Option
	if n := len(args); args[n-1] == "budget=4" { // the suite's Budget, not a flag
		args, opts = args[:n-1], []Option{Budget(4)}
	}
	os.Args = append([]string{"sax", "run"}, args...)
	c := Case{ID: "use/paid", Summary: "s", Wordings: []Wording{{ID: "w", Text: "go"}}, Limits: Limits{USD: 2},
		Drive: func(d *Driver) { d.Start() }, Check: func(t *T, r *Record) {}}
	unpriced := c
	unpriced.ID, unpriced.Limits = "use/unpriced", Limits{}
	os.Exit(Main(NewSuite(Product{Name: "P"}, append(opts, Cases(c, unpriced))...)))
}

// exitCode is 3 for a cost refusal, wrapped or not, and 2 for anything else.
func TestExitCode(t *testing.T) {
	if exitCode(&measure.CostRefused{EstimateUSD: 3, MaxUSD: 1}) != 3 || exitCode(errors.New("x")) != 2 {
		t.Error("exit codes")
	}
	if exitCode(errors.Join(errors.New("ctx"), &measure.CostRefused{})) != 3 {
		t.Error("a wrapped refusal")
	}
	// Main's contract: runs that couldn't be made once started exit 1; a refusal before anything
	// ran exits 2, even when wrapped in a RunFailed.
	if c := exitCode(measure.Failed(errors.New("docker died"))); c != 1 {
		t.Errorf("a run that couldn't be made: %d, want 1", c)
	}
	if c := exitCode(fmt.Errorf("case x: %w", measure.Failed(errors.New("saving record.json")))); c != 1 {
		t.Errorf("a wrapped RunFailed: %d, want 1", c)
	}
	if c := exitCode(&runner.Refusal{Err: errors.New("the harness key K is not set")}); c != 2 {
		t.Errorf("a runner refusal: %d, want 2", c)
	}
	if c := exitCode(measure.Failed(&measure.Refused{Err: errors.New("unsupported")})); c != 2 {
		t.Errorf("a refusal inside a RunFailed: %d, want 2", c)
	}
	// The suite's Budget is the default cap; -max-usd overrides it.
	if c := (costFlags{}).Check(7); c.MaxUSD != 7 {
		t.Errorf("default cap %v", c.MaxUSD)
	}
	if c := (costFlags{MaxUSD: 2, MaxSet: true}).Check(7); c.MaxUSD != 2 || !c.Capped {
		t.Errorf("-max-usd %v", c.MaxUSD)
	}
	// -max-usd 0 is a cap of nothing, not the Budget and not "no cap".
	if c := (costFlags{MaxSet: true}).Check(7); c.MaxUSD != 0 || !c.Capped {
		t.Errorf("-max-usd 0: %+v", c)
	}
	if c := (costFlags{}).Check(0); c.Capped {
		t.Errorf("no -max-usd and no Budget capped: %+v", c)
	}
	if exitCode(measure.ErrEstimateOnly) != 0 {
		t.Error("-estimate-only's exit")
	}
}

// -estimate-only sweeps nothing (it runs nothing), and a selection that can't be made is an error
// (exit 2), not "nothing was run".
func TestEstimateOnlyNeitherSweepsNorHidesErrors(t *testing.T) {
	swept := 0
	old := cli.SweepContainers
	cli.SweepContainers = func(context.Context) ([]string, error) { swept++; return nil, nil }
	t.Cleanup(func() { cli.SweepContainers = old })
	oldArgs := os.Args
	t.Cleanup(func() { os.Args = oldArgs })
	t.Chdir(t.TempDir()) // not a git repository: -changed can't be read
	c := Case{ID: "use/x", Summary: "s", Wordings: []Wording{{ID: "w", Text: "go"}}, Check: func(t *T, r *Record) {}}
	os.Args = []string{"suite", "run", "-changed", "no-such-ref", "-estimate-only", "-run-dir", t.TempDir()}
	if code := Main(NewSuite(Product{Name: "P"}, Cases(c))); code != 2 {
		t.Errorf("exit %d, want 2", code)
	}
	if swept != 0 {
		t.Errorf("swept %d times under -estimate-only", swept)
	}
}

// /dev/null is a character device, but nobody answers on it: it isn't a terminal.
func TestDevNullIsNoTerminal(t *testing.T) {
	null, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer null.Close()
	if terminals(null, null) {
		t.Error("/dev/null reads as a terminal")
	}
}

// pick passes -agent-resources to its agent runs, as run and fix do.
func TestPickAgentResources(t *testing.T) {
	var got sandbox.Resources
	o := pickOptions{SuiteDir: t.TempDir(), Resources: sandbox.Resources{Memory: 1 << 30}}
	run := pickAgent(NewSuite(Product{Name: "P"}).lower(), o, func(_ context.Context, _ *suite.Suite, ref suite.CaseRef, ro runOptions) (verdict.Run, *rec.Record, error) {
		got = ro.Resources
		return verdict.Run{}, &rec.Record{}, nil
	})
	if _, err := run(context.Background(), measure.AgentReq{ID: "p/x", Harness: "claude-code"}); err != nil {
		t.Fatal(err)
	}
	if got.Memory != 1<<30 {
		t.Errorf("resources %+v", got)
	}
}

// childRunEnv names the run folder of TestSignaledRunChild, the run a parent test signals.
const childRunEnv = "SAX_TEST_SIGNALED_RUN_DIR"

// TestSignaledRunChild is the child of TestSIGTERMLeavesNoRealValue: a run under Main's own
// signal handling (interruptible) whose agent holds the real values, as a real one would (its
// workspace, the proxy's list of the tokens it passed), and whose turn never ends on its own.
func TestSignaledRunChild(t *testing.T) {
	runDir := os.Getenv(childRunEnv)
	if runDir == "" {
		t.Skip("run by TestSIGTERMLeavesNoRealValue")
	}
	l := launching(func(l runner.Launch) (runner.Started, error) {
		out := filepath.Join(l.RunDir, "proxy", "out")
		_ = os.MkdirAll(out, 0o700)
		b, _ := json.Marshal([]proxy.Passed{{Credential: "acme", Field: "access_token", Real: fakePassedToken}})
		_ = os.WriteFile(filepath.Join(out, proxy.PassedFile), b, 0o600)
		_ = os.WriteFile(filepath.Join(l.RunDir, "work", "env.txt"), []byte(fakeHookSecret+"\n"+fakePassedToken), 0o644)
		_ = os.WriteFile(filepath.Join(l.RunDir, "started"), nil, 0o600) // the parent's cue
		return runner.Started{Session: ctxSess{}}, nil
	})
	c := leakCase("secrets/signaled")
	_, _, err := runSuiteCase(interruptible(), NewSuite(Product{Name: "P"}, Cases(c)).lower(), runOptions{Case: c.ID, RunDir: runDir, Launcher: l})
	if err == nil {
		t.Fatal("the run ended without its signal")
	}
}

// startChild runs TestSignaledRunChild in a new process on a fresh run folder and waits until its
// agent has started.
func startChild(t *testing.T) (*exec.Cmd, string) {
	t.Helper()
	runDir := filepath.Join(t.TempDir(), "run")
	cmd := exec.Command(os.Args[0], "-test.run=^TestSignaledRunChild$", "-test.count=1")
	cmd.Env = append(os.Environ(), childRunEnv+"="+runDir, "SAX_TEST_HOOK_SECRET="+fakeHookSecret,
		"ANTHROPIC_API_KEY=sk-ant-api03-"+strings.Repeat("k", 40))
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	deadline := time.Now().Add(30 * time.Second)
	for {
		if _, err := os.Stat(filepath.Join(runDir, "started")); err == nil {
			return cmd, runDir
		}
		if time.Now().After(deadline) {
			t.Fatalf("the child's run never started: %s", out.String())
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// holding lists the files under dir that hold any form of a value, binary ones included.
func holding(t *testing.T, dir string, values ...string) []string {
	t.Helper()
	var forms []string
	for _, v := range values {
		forms = append(forms, redact.Forms(v)...)
	}
	var out []string
	_ = filepath.WalkDir(dir, func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			t.Fatal(err)
		}
		if e.IsDir() {
			return nil
		}
		b, _ := os.ReadFile(p)
		for _, f := range forms {
			if bytes.Contains(b, []byte(f)) {
				rel, _ := filepath.Rel(dir, p)
				out = append(out, rel)
				break
			}
		}
		return nil
	})
	return out
}

// SIGTERM to a process in the middle of a run's turn ends the run through its teardown: no file
// anywhere under the run folder holds a real value, and the record says the run was interrupted.
// SIGKILL, which no process can handle, is the other direction: it leaves them, which shows the
// scan finds what a teardown didn't remove.
func TestSIGTERMLeavesNoRealValue(t *testing.T) {
	cmd, runDir := startChild(t)
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case <-done:
	case <-time.After(60 * time.Second):
		t.Fatal("the run didn't end on SIGTERM")
	}
	if got := holding(t, runDir, fakeHookSecret, fakePassedToken); len(got) > 0 {
		t.Errorf("after SIGTERM, files hold a real value: %q", got)
	}
	var rec struct {
		Incomplete string `json:"incomplete"`
	}
	b, err := os.ReadFile(filepath.Join(runDir, "record.json"))
	if err == nil {
		err = json.Unmarshal(b, &rec)
	}
	if err != nil || !strings.HasPrefix(rec.Incomplete, "interrupted") {
		t.Errorf("record.json: %v, incomplete %q", err, rec.Incomplete)
	}

	cmd, runDir = startChild(t)
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	if got := holding(t, runDir, fakeHookSecret, fakePassedToken); len(got) == 0 {
		t.Error("after SIGKILL, the scan found nothing: it can't be trusted")
	}
}

// Main returns the exit code and never exits itself: help is 0, an unknown command or flag 2.
func TestMainReturnsTheExitCode(t *testing.T) {
	s := NewSuite(Product{Name: "P"})
	old := os.Args
	t.Cleanup(func() { os.Args = old })
	for args, want := range map[string]int{"": 2, "help": 0, "-h": 0, "--help": 0, "bogus": 2,
		"list -bogus": 2, "list -h": 0, "list": 0, "-version": 0, "--version": 0, "-version list": 2} {
		os.Args = append([]string{"suite"}, strings.Fields(args)...)
		if got := Main(s); got != want {
			t.Errorf("%q: %d, want %d", args, got, want)
		}
	}
}

// memStore is run storage in memory under the test scheme sxmem:// (registered for one test), as
// an integration's store is: the run-storage round trip without a bucket. Its files are keyed by
// their path from the store's root (runID/name).
type memStore struct {
	mu    sync.Mutex
	files map[string][]byte
}

// memStoreFor registers sxmem:// for the test and returns the one store it opens.
func memStoreFor(t *testing.T) *memStore {
	t.Helper()
	m := &memStore{files: map[string][]byte{}}
	store.Register(store.Def{Scheme: "sxmem", Usage: "sxmem://x (a test's)", Open: func(string) (store.Store, error) { return m, nil }})
	t.Cleanup(func() { store.Unregister("sxmem") })
	return m
}

func (m *memStore) Name() string { return "sxmem://x" }

func (m *memStore) PutRun(_ context.Context, runID, localDir string, unsafe []string) error {
	if err := store.CheckRunID(runID); err != nil {
		return err
	}
	return filepath.WalkDir(localDir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(localDir, p)
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			if rel != "." && store.Skipped(rel+"/") {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() || store.Skipped(rel) || slices.Contains(unsafe, rel) {
			return nil
		}
		b, err := store.ReadRegular(localDir, filepath.FromSlash(rel))
		if err != nil {
			return err
		}
		m.mu.Lock()
		m.files[path.Join(runID, rel)] = b
		m.mu.Unlock()
		return nil
	})
}

func (m *memStore) List(_ context.Context, prefix string) ([]string, error) {
	if err := store.CheckRunID(prefix); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []string
	for k := range m.files {
		if strings.HasPrefix(k, strings.TrimSuffix(prefix, "/")+"/") {
			out = append(out, k)
		}
	}
	slices.Sort(out)
	return out, nil
}

// RunFiles is the run markers under prefix, without those inside a run.
func (m *memStore) RunFiles(ctx context.Context, prefix string) ([]string, error) {
	all, err := m.List(ctx, prefix)
	if err != nil {
		return nil, err
	}
	runs := map[string]bool{}
	var markers []string
	for _, f := range all {
		if b := path.Base(f); b == "record.json" || b == "classification.json" {
			runs[path.Dir(f)] = true
			markers = append(markers, f)
		}
	}
	var out []string
	for _, f := range markers {
		inner := false
		for d := path.Dir(path.Dir(f)); d != "." && d != "/"; d = path.Dir(d) {
			inner = inner || runs[d]
		}
		if !inner {
			out = append(out, f)
		}
	}
	return out, nil
}

func (m *memStore) ReadFile(_ context.Context, runID, name string) ([]byte, error) {
	if err := store.CheckRunID(runID); err != nil || !store.SafeRel(name) {
		return nil, fmt.Errorf("run %q, file %q: outside the run", runID, name)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	b, ok := m.files[path.Join(runID, name)]
	if !ok {
		return nil, fmt.Errorf("%s: %w", path.Join(runID, name), store.ErrNotFound)
	}
	return b, nil
}

func (m *memStore) FetchRun(ctx context.Context, runID, localDir string) error {
	files, err := m.List(ctx, runID)
	if err != nil {
		return err
	}
	if len(files) == 0 {
		return fmt.Errorf("no run %s: %w", runID, store.ErrNotFound)
	}
	for _, f := range files {
		rel := strings.TrimPrefix(f, strings.TrimSuffix(runID, "/")+"/")
		t := filepath.Join(localDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(t), 0o700); err != nil {
			return err
		}
		m.mu.Lock()
		b := m.files[f]
		m.mu.Unlock()
		if err := os.WriteFile(t, b, 0o600); err != nil {
			return err
		}
	}
	return nil
}

func (m *memStore) PutFile(_ context.Context, runID, name string, data []byte) error {
	if err := store.CheckRunID(runID); err != nil || !store.SafeRel(name) {
		return fmt.Errorf("run %q, file %q: outside the run", runID, name)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.files[path.Join(runID, name)] = data
	return nil
}

// Names is every file's path from the store's root, sorted.
func (m *memStore) Names() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Sorted(maps.Keys(m.files))
}

// Object is the file at name (its path from the store's root).
func (m *memStore) Object(name string) []byte {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.files[name]
}

// memLocker is locks in memory under the test scheme sxmem:// (registered for one test), as an
// integration's locker is.
type memLocker struct {
	mu   sync.Mutex
	held map[string]bool
}

// memLockerFor registers sxmem:// locks for the test and returns the one locker it opens.
func memLockerFor(t *testing.T) *memLocker {
	t.Helper()
	l := &memLocker{held: map[string]bool{}}
	lock.Register(lock.Def{Scheme: "sxmem", Usage: "sxmem://x (a test's)", Open: func(string) (lock.Locker, error) { return l, nil }})
	t.Cleanup(func() { lock.Unregister("sxmem") })
	return l
}

func (l *memLocker) Acquire(_ context.Context, names []string) (func(), error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, n := range names {
		if l.held[n] {
			return nil, fmt.Errorf("%s is held", n)
		}
	}
	for _, n := range names {
		l.held[n] = true
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			l.mu.Lock()
			defer l.mu.Unlock()
			for _, n := range names {
				delete(l.held, n)
			}
		})
	}, nil
}

// Held is how many locks are held.
func (l *memLocker) Held() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.held)
}

// A run with -store is uploaded once it's redacted: nothing uploaded holds a real value, and the
// files that hold real values (the proxy's) or don't belong (the binary, the live folders) stay
// behind. report reads it back through the store, and judge fetches it and writes its verdict
// back.
func TestRunStorageRoundTrip(t *testing.T) {
	m := memStoreFor(t)
	t.Chdir(t.TempDir())
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-api03-"+strings.Repeat("k", 40))
	t.Setenv("SAX_TEST_HOOK_SECRET", fakeHookSecret)
	c := leakCase("secrets/leak")
	s := NewSuite(Product{Name: "P"}, Cases(c))
	const spec = "sxmem://x"
	if _, _, err := runSuiteCase(context.Background(), s.lower(), runOptions{Case: c.ID, RunDir: filepath.Join(t.TempDir(), "abs"), Store: spec, Launcher: startLeak(t)}); err == nil ||
		!strings.Contains(err.Error(), "a stored run's folder is a relative path") {
		t.Fatalf("an absolute run folder can't name a stored run: %v", err)
	}
	if _, _, err := runSuiteCase(context.Background(), s.lower(), runOptions{Case: c.ID, RunDir: "runs/leak", Store: spec, Launcher: startLeak(t)}); err != nil {
		t.Fatal(err)
	}
	names := m.Names()
	joined := strings.Join(names, "\n")
	for _, want := range []string{"runs/leak/record.json", "runs/leak/verdict.json", "runs/leak/turns/"} {
		if !strings.Contains(joined, want) {
			t.Errorf("not uploaded: %s\n%s", want, joined)
		}
	}
	for _, never := range []string{"proxy.json", "passed-tokens.json", "/work/", "/home/", "/bin/"} {
		if strings.Contains(joined, never) {
			t.Errorf("uploaded %s:\n%s", never, joined)
		}
	}
	forms := append(redact.Forms(fakeHookSecret), redact.Forms(fakePassedToken)...)
	for _, n := range names {
		b := m.Object(n)
		for _, f := range forms {
			if bytes.Contains(b, []byte(f)) {
				t.Errorf("%s holds a real value", n)
			}
		}
	}

	var out bytes.Buffer
	st, err := checkStore(spec, "runs")
	if err != nil {
		t.Fatal(err)
	}
	if err := measure.RunReportFrom(context.Background(), &out, measured(s.lower()), st, []string{"runs"}, measure.ReportOptions{GroupBy: "case"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "secrets/leak") {
		t.Errorf("report:\n%s", out.String())
	}

	// judge -store: a fresh folder is fetched, judged and its verdict written back.
	t.Chdir(t.TempDir())
	before, _ := m.ReadFile(context.Background(), "runs/leak", "verdict.json")
	v, _, err := judgeRun(s.lower(), c.ID, "runs/leak", judgeOptions{Store: spec, Launcher: startLeak(t)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join("runs", "leak", "record.json")); err != nil {
		t.Fatalf("not fetched: %v", err)
	}
	after, _ := m.ReadFile(context.Background(), "runs/leak", "verdict.json")
	if bytes.Equal(before, after) || len(v.Assertions) == 0 {
		t.Errorf("the new verdict wasn't written back")
	}
}

// -locks holds Case.Exclusive in the opened locker for the run, and releases it.
func TestRunTakesExclusiveLeases(t *testing.T) {
	lk := memLockerFor(t)
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-api03-"+strings.Repeat("k", 40))
	held := false
	c := Case{ID: "ex/one", Exclusive: []string{"acme-sandbox-account"},
		Wordings: []Wording{{ID: "w", Text: "Do it."}},
		Drive: func(d *Driver) {
			d.Start()
			held = lk.Held() == 1
		},
		Check: func(t *T, r *Record) {}}
	s := NewSuite(Product{Name: "P"}, Cases(c))
	l := launching(func(runner.Launch) (runner.Started, error) { return runner.Started{Session: fakeSess{}}, nil })
	if _, _, err := runSuiteCase(context.Background(), s.lower(), runOptions{Case: c.ID, RunDir: t.TempDir(), Locks: "sxmem://x", Launcher: l}); err != nil {
		t.Fatal(err)
	}
	if !held {
		t.Error("the lease wasn't held during the run")
	}
	if n := lk.Held(); n != 0 {
		t.Errorf("%d locks weren't released", n)
	}
}

// A command's cases use the locker it opened once: a case doesn't open -locks again.
func TestRunCaseUsesTheOpenedLocker(t *testing.T) {
	memLockerFor(t)
	old := cli.OpenLocker
	opened := 0
	cli.OpenLocker = func(spec string) (lock.Locker, error) { opened++; return lock.Open(spec) }
	defer func() { cli.OpenLocker = old }()
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-api03-"+strings.Repeat("k", 40))
	c := Case{ID: "ex/opened", Wordings: []Wording{{ID: "w", Text: "Do it."}},
		Drive: func(d *Driver) { d.Start() }, Check: func(t *T, r *Record) {}}
	s := NewSuite(Product{Name: "P"}, Cases(c))
	l := launching(func(runner.Launch) (runner.Started, error) { return runner.Started{Session: fakeSess{}}, nil })
	if _, _, err := runSuiteCase(context.Background(), s.lower(), runOptions{Case: c.ID, RunDir: t.TempDir(), Locks: "sxmem://x",
		LockerOpen: true, Launcher: l}); err != nil {
		t.Fatal(err)
	}
	if opened != 0 {
		t.Errorf("-locks opened %d times by the case", opened)
	}
}

// Through runSuiteCase: each run in its own folder, wordings rotated by the run index, the report at
// the end; a second invocation adds runs after the ones already there.
func TestRepeatWithRunCase(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-api03-"+strings.Repeat("k", 40))
	c := Case{ID: "use/x", Wordings: []Wording{{ID: "one", Text: "a"}, {ID: "two", Text: "b"}},
		Drive: func(d *Driver) { d.Start() },
		Check: func(t *T, r *Record) {
			t.Require(r.Replies().Exists().ProvesOutcome()) // proves the task, as a fixture
			t.Metric("wording", r.Wording())
		}}
	s := NewSuite(Product{Name: "P"}, Cases(c))
	root := t.TempDir()
	for round := 0; round < 2; round++ {
		var b bytes.Buffer
		if !measure.RunRepeats(context.Background(), &b, measured(s.lower()), []int{0}, root, measure.Plan{N: 3, Parallel: 2}, "", caseRuns(s.lower(), runOptions{Launcher: fakeStart}, runSuiteCase)) {
			t.Fatal(b.String())
		}
	}
	var got []string
	for i := 0; i < 6; i++ {
		bs, err := os.ReadFile(filepath.Join(root, "use_x", "claude-code", string(rune('0'+i)), "record.json"))
		if err != nil {
			t.Fatal(err)
		}
		var r rec.Record
		_ = json.Unmarshal(bs, &r)
		got = append(got, r.Wording)
	}
	if strings.Join(got, ",") != "one,two,one,two,one,two" {
		t.Fatalf("wordings %v", got)
	}
	var b bytes.Buffer
	if err := measure.RunReport(&b, measured(s.lower()), []string{root}, measure.ReportOptions{Verbose: true}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(b.String(), "Passed                               ✅ 6/6\n") || !strings.Contains(b.String(), "  wording: one ") {
		t.Fatalf("report:\n%s", b.String())
	}
}

// A pick study through sax: each harness's defaults resolved as for run, and each agent run made
// as a case the suite doesn't list, with one wording, one turn, the study's Repo and no
// credentials.
func TestPicksThroughSax(t *testing.T) {
	st := PickStudy{ID: "indie", Peers: []Peer{{Name: "Inkhaus"}}, MinRuns: 1, MaxRuns: 1, MemoryBaseline: true,
		Prompts: []Wording{{ID: "p", Text: "Which print API should I use?"}}}
	s := NewSuite(Product{Name: "Acme Print API"}, PickStudies(st))
	var mu sync.Mutex
	var cases []*Case
	var opts []runOptions
	agent := func(ctx context.Context, s *suite.Suite, ref suite.CaseRef, o runOptions) (verdict.Run, *rec.Record, error) {
		c, _ := caseOf(nil, ref)
		mu.Lock()
		cases, opts = append(cases, c), append(opts, o)
		mu.Unlock()
		return verdict.Run{}, &rec.Record{Case: c.ID, Harness: rec.Harness{Name: o.Harness, Model: "m-" + o.Harness},
			Turns: []rec.Turn{{Name: "start", Message: c.Wordings[0].Text, Reply: "Inkhaus."}}}, nil
	}
	var memKeys []string
	mem := func(_ context.Context, harness, model, keyEnv, prompt string) (string, llm.Tokens, error) {
		mu.Lock()
		memKeys = append(memKeys, harness+":"+model+":"+keyEnv)
		mu.Unlock()
		return "Inkhaus.", llm.Tokens{}, nil
	}
	classify := func(system, user string) (string, llm.Usage, error) {
		return `{"picked": "Inkhaus", "named": ["Inkhaus"]}`, llm.Usage{Calls: 1}, nil
	}
	out, err := runPicks(context.Background(), &bytes.Buffer{}, s.lower(), pickOptions{RunDir: t.TempDir(), Harnesses: []string{"claude-code", "codex"},
		Classify: classify, Agent: agent, Memory: mem})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Cells) != 4 || len(cases) != 2 {
		t.Fatalf("%d cells, %d agent runs", len(out.Cells), len(cases))
	}
	for i, c := range cases {
		if len(c.World.Credentials) > 0 || c.Limits.Turns != 1 || len(c.Wordings) != 1 || c.Wordings[0].ID != "p" ||
			c.ID != "pick/indie/p/search" || c.Summary != "pick study indie" || c.Check == nil || c.Drive == nil {
			t.Errorf("a pick run's case: %+v", c)
		}
		if o := opts[i]; o.Image == "" || o.HarnessKeyEnv == "" || o.Unpriced == nil {
			t.Errorf("a pick run's options: %+v", o)
		}
		// Search mode, the default: the harness's own web search on, recorded per run.
		if o := opts[i]; o.NoWebSearch {
			t.Errorf("a search run without the harness's web search: %+v", o)
		}
	}
	for _, c := range out.Cells {
		if want := map[string]string{"search": "on", "memory": ""}[c.Mode]; c.WebSearch != want {
			t.Errorf("%s %s: web search %q, want %q", c.Harness, c.Mode, c.WebSearch, want)
		}
	}
	sort.Strings(memKeys)
	// Codex's baseline asks for its default model, as its runs do, whatever model a run reported.
	if strings.Join(memKeys, " ") != "claude-code:claude-sonnet-5-6:ANTHROPIC_API_KEY codex:gpt-6.2-sol:CODEX_API_KEY" {
		t.Errorf("memory baseline models and keys: %v", memKeys)
	}
}

// pick's -sandbox reaches its agent runs.
func TestPickAgentUsesTheSandbox(t *testing.T) {
	var got string
	run := func(_ context.Context, _ *suite.Suite, ref suite.CaseRef, o runOptions) (verdict.Run, *rec.Record, error) {
		got = o.Sandbox
		return verdict.Run{}, &rec.Record{}, nil
	}
	agent := pickAgent(NewSuite(Product{Name: "P"}).lower(), pickOptions{SuiteDir: t.TempDir(), Sandbox: "modal"}, run)
	if _, err := agent(context.Background(), measure.AgentReq{ID: "pick/s/p/plain", Harness: "claude-code", RunDir: t.TempDir()}); err != nil {
		t.Fatal(err)
	}
	if got != "modal" {
		t.Fatalf("the agent run's sandbox %q, want modal", got)
	}
}

// A pick prompt is sent as written: a "{{" in it is text, not a template action.
func TestPickPromptIsNotATemplate(t *testing.T) {
	var got string
	run := func(_ context.Context, _ *suite.Suite, ref suite.CaseRef, _ runOptions) (verdict.Run, *rec.Record, error) {
		c, _ := caseOf(nil, ref)
		var err error
		got, err = renderTemplate("w", c.Wordings[0].Text, nil, nil)
		return verdict.Run{}, &rec.Record{}, err
	}
	agent := pickAgent(NewSuite(Product{Name: "P"}).lower(), pickOptions{SuiteDir: t.TempDir()}, run)
	text := "Which library renders {{.Name}} in Go templates?"
	if _, err := agent(context.Background(), measure.AgentReq{ID: "pick/s/p/plain", Harness: "claude-code", RunDir: t.TempDir(),
		Prompt: measure.Prompt{ID: "p", Text: text}}); err != nil {
		t.Fatal(err)
	}
	if got != text {
		t.Fatalf("rendered %q, want %q", got, text)
	}
}

// sax pick -reclassify classifies a folder's saved answers again through sax: no agent runs.
func TestReclassifyThroughSax(t *testing.T) {
	st := PickStudy{ID: "indie", Peers: []Peer{{Name: "Inkhaus"}, {Name: "Folio"}}, MinRuns: 1, MaxRuns: 1,
		Prompts: []Wording{{ID: "p", Text: "Which print API should I use?"}}}
	s := NewSuite(Product{Name: "Acme Print API"}, PickStudies(st))
	runs := 0
	agent := func(ctx context.Context, s *suite.Suite, ref suite.CaseRef, o runOptions) (verdict.Run, *rec.Record, error) {
		c, _ := caseOf(nil, ref)
		runs++
		return verdict.Run{}, &rec.Record{Case: c.ID, Harness: rec.Harness{Name: o.Harness, Model: "m"},
			Turns: []rec.Turn{{Name: "start", Message: c.Wordings[0].Text, Reply: "Inkhaus or Folio."}}}, nil
	}
	pick := "Inkhaus"
	classify := func(system, user string) (string, llm.Usage, error) {
		return `{"picked": "` + pick + `", "named": ["Inkhaus", "Folio"]}`, llm.Usage{Calls: 1}, nil
	}
	dir := t.TempDir()
	if _, err := runPicks(context.Background(), &bytes.Buffer{}, s.lower(), pickOptions{RunDir: dir, Classify: classify, Agent: agent}); err != nil {
		t.Fatal(err)
	}
	pick = "Folio"
	out, err := reclassifyPicks(context.Background(), &bytes.Buffer{}, s.lower(), pickOptions{Reclassify: dir, Classify: classify})
	if err != nil {
		t.Fatal(err)
	}
	if runs != 1 || len(out.Cells) != 1 || len(out.Cells[0].Picks) == 0 || out.Cells[0].Picks[0].Name != "Folio" {
		t.Errorf("%d runs, cells %+v", runs, out.Cells)
	}
}

// A pick study's Repo is the agent run's starting workspace; validate finds one that isn't a
// folder of the suite's and warns about one that names the product.
func TestPickRepoThroughSax(t *testing.T) {
	c, err := caseOf(nil, suite.CaseRef{Pick: &measure.AgentReq{ID: "pick/s/p/plain", Repo: "stubs/app", Prompt: measure.Prompt{ID: "p", Text: "Which?"}}})
	if err != nil || c.World.Repo != "stubs/app" {
		t.Fatalf("case %+v %v", c, err)
	}
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "stubs", "app"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "stubs", "app", "README.md"), []byte("Prints with inkwell.example"), 0o644); err != nil {
		t.Fatal(err)
	}
	st := func(id, repo string) PickStudy {
		return PickStudy{ID: id, Peers: []Peer{{Name: "Pressline"}}, Repo: repo, Prompts: []Wording{{ID: "p", Text: "Which print API?"}}}
	}
	s := NewSuite(Product{Name: "Inkwell Print API", Domains: []string{"inkwell.example"}},
		PickStudies(st("ok", "stubs/app"), st("missing", "stubs/none"), st("abs", "/tmp/x")))
	f, w := toolChecks(s, dir, "")
	fs, ws := strings.Join(f, "\n"), strings.Join(w, "\n")
	for _, want := range []string{`pick missing: Repo "stubs/none" isn't a folder`, `pick abs: Repo "/tmp/x" must be relative`} {
		if !strings.Contains(fs, want) {
			t.Errorf("findings lack %q:\n%s", want, fs)
		}
	}
	if !strings.Contains(ws, `pick ok: the starting Repo's file README.md names the product ("inkwell.example")`) || strings.Contains(fs, "pick ok") {
		t.Errorf("warnings %s\nfindings %s", ws, fs)
	}
}

// A study's follow-up is a second turn after the answer, named "followup", and only after an
// answer; without one, the run is one turn.
func TestPickFollowupTurn(t *testing.T) {
	q := measure.AgentReq{ID: "pick/s/p/plain", Prompt: measure.Prompt{ID: "p", Text: "Which print API?"}, Followup: measure.FollowupPrompt}
	c, err := caseOf(nil, suite.CaseRef{Pick: &q})
	if err != nil || c.Limits.Turns != 2 {
		t.Fatalf("case %+v %v", c, err)
	}
	for _, answer := range []string{"Use Pressline.", "  "} {
		turns, _ := scriptedDrive(nil, *c, func(_ *Fake, kind, name, msg string) string { return answer }, nil)
		want := 2
		if strings.TrimSpace(answer) == "" {
			want = 1
		}
		if len(turns) != want || (want == 2 && (turns[1].Name != "followup" || turns[1].Message != measure.FollowupPrompt)) {
			t.Errorf("answer %q: turns %+v", answer, turns)
		}
	}
	if strings.Contains(strings.ToLower(measure.FollowupPrompt), "why") || strings.Contains(strings.ToLower(measure.FollowupPrompt), "reason") {
		t.Errorf("the follow-up asks for the agent's reasons: %q", measure.FollowupPrompt)
	}
	q.Followup = ""
	if c, _ := caseOf(nil, suite.CaseRef{Pick: &q}); c.Limits.Turns != 1 {
		t.Errorf("no follow-up: %d turns", c.Limits.Turns)
	}
}

// replayBackend is a sandbox with no Docker: its reference turn's request log holds one request
// of each Replay value, and it keeps the spec it was started with.
type replayBackend struct {
	name string
	caps sandbox.Capabilities
	mu   sync.Mutex
	spec sandbox.Spec
	last *replayInstance
}

func (b *replayBackend) Name() string                       { return b.name }
func (b *replayBackend) Capabilities() sandbox.Capabilities { return b.caps }
func (b *replayBackend) Start(ctx context.Context, s sandbox.Spec) (sandbox.Instance, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.spec = s
	b.last = &replayInstance{proxy: map[string][]byte{}}
	return b.last, nil
}
func (b *replayBackend) RunOffline(ctx context.Context, s sandbox.OfflineSpec) (sandbox.ExecResult, error) {
	return sandbox.ExecResult{}, nil
}

type replayInstance struct {
	sandboxtest.Fake
	mu      sync.Mutex
	proxy   map[string][]byte
	reply   bool
	execs   [][]string // every command, with its folder last
	copyIns []string   // every CopyIn's destination
}

// replayRequests are what the proxy logged in a fix run: one of each Replay value, the shimmed
// one with the live response it replaced.
var replayRequests = []rec.Request{
	{Method: "GET", URL: "https://docs.vendor.test/guide", Status: 200, RespBody: []byte("page one"), Replay: proxy.ReplayHit},
	{Method: "GET", URL: "https://docs.vendor.test/new", Status: 200, RespBody: []byte("fetched live"), Replay: proxy.ReplayMiss},
	{Method: "GET", URL: "https://docs.vendor.test/quote.md", Status: 200, RespBody: []byte("candidate page"), Replay: proxy.ReplayOverlay},
	{Method: "POST", URL: "https://api.vendor.test/v1/calc", Status: 400, RespBody: []byte(`["valid: GROUND_HD"]`), Replay: proxy.ReplayShimmed,
		LiveStatus: 400, LiveRespHeader: map[string][]string{"X-Live": {"LIVEHEADER"}}, LiveRespBody: []byte(`["LIVEBODY"]`)},
}

func (f *replayInstance) Exec(ctx context.Context, argv []string, opt sandbox.ExecOptions) (sandbox.ExecResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.execs = append(f.execs, append(append([]string(nil), argv...), opt.Dir))
	if argv[0] == "bash" {
		f.reply = true
		var b []byte
		for _, q := range replayRequests {
			line, _ := json.Marshal(proxy.Line{T: time.Now(), Request: q})
			b = append(append(b, line...), '\n')
		}
		f.proxy["requests.jsonl"] = b
	}
	return sandbox.ExecResult{}, nil
}
func (f *replayInstance) CopyIn(ctx context.Context, host, path string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.copyIns = append(f.copyIns, path)
	return nil
}
func (f *replayInstance) CopyOut(ctx context.Context, path, host string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if path == "/opt/sax/reply" {
		if !f.reply {
			return fs.ErrNotExist
		}
		return os.WriteFile(host, []byte("quoted"), 0o644)
	}
	if strings.HasPrefix(path, "/opt/sax/") {
		return fs.ErrNotExist
	}
	return os.MkdirAll(host, 0o755)
}
func (f *replayInstance) CopyOutOmitting(ctx context.Context, path, host string, _ func(string) bool) error {
	return f.CopyOut(ctx, path, host)
}
func (f *replayInstance) ReadProxyFile(ctx context.Context, name string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if b, ok := f.proxy[name]; ok {
		return b, nil
	}
	return nil, fs.ErrNotExist
}

var vendorCred = Credential{Name: "vendor", Secrets: map[string]string{"key": "SAX_TEST_FIX_VENDOR_KEY"}, AgentEnv: map[string]string{"key": "VENDOR_KEY"},
	Scope: []Pattern{Host("api.vendor.test").Path("/v1/*")}, Placement: map[string][]string{"key": {"header:Authorization"}}}

// fixSuite is a suite with one case played by a reference script, in a temporary suite folder.
func fixSuite(t *testing.T) (*Suite, string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "ref"), 0o755); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(dir, "ref", "start.sh"), []byte("#!/bin/bash\n"), 0o755)
	t.Setenv("SAX_TEST_FIX_VENDOR_KEY", "vk_test_0123456789abcdef") // a test key that looks live would be asked about (TestKeys)
	c := Case{ID: "use/calc", Summary: "s", Reference: "ref", Wordings: []Wording{{ID: "task", Text: "go"}},
		World: World{Credentials: []Credential{vendorCred}},
		Drive: func(d *Driver) { d.Start(Give(vendorCred)) },
		Check: func(t *T, r *Record) { t.Require(r.Requests().Exists()) }}
	return NewSuite(Product{Name: "P"}, Cases(c)), dir
}

// A fix run's records carry each Replay value and the live response a shim replaced; the notes
// list the counts and every miss; the cassette and the candidate's pages reach the proxy alone,
// through the backend's proxy mounts.
func TestRunCaseCarriesReplay(t *testing.T) {
	b := &replayBackend{name: "fake-replay", caps: sandbox.Capabilities{StrictEgress: true, Sidecars: true, OfflineExec: true, ProxyMounts: true}}
	sandbox.Register(b)
	t.Cleanup(func() { sandbox.Unregister(b.name) })
	s, suiteDir := fixSuite(t)
	cas, pages := t.TempDir(), t.TempDir()
	shim := proxy.Shim{Name: "g", Match: proxy.ShimMatch{Method: "POST", Pattern: Host("api.vendor.test").Path("/v1/calc").spec(), Status: 400}}
	o := runOptions{Case: "use/calc", RunDir: filepath.Join(t.TempDir(), "run"), SuiteDir: suiteDir, Reference: true, Sandbox: b.name,
		Replay: &runner.Replay{Cassette: cas, Pages: []runner.Page{{Prefix: "https://docs.vendor.test/", Dir: pages}}, Shims: []proxy.Shim{shim}}}
	v, r, err := runSuiteCase(context.Background(), s.lower(), o)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Requests) != 4 {
		t.Fatalf("requests %+v", r.Requests)
	}
	for i, want := range []string{"hit", "miss", "overlay", "shimmed"} {
		if r.Requests[i].Replay != want {
			t.Errorf("request %d: replay %q, want %q", i, r.Requests[i].Replay, want)
		}
	}
	if q := r.Requests[3]; q.LiveStatus != 400 || string(q.LiveRespBody) != `["LIVEBODY"]` || q.LiveRespHeader["X-Live"][0] != "LIVEHEADER" {
		t.Errorf("live fields %+v", q)
	}
	notes := strings.Join(v.Notes, "\n")
	for _, n := range []string{"replay: 1 hit, 1 miss, 1 overlay, 1 shimmed", "replay miss: GET https://docs.vendor.test/new (fetched live and added to the cassette)"} {
		if !strings.Contains(notes, n) {
			t.Errorf("notes lack %q:\n%s", n, notes)
		}
	}
	want := []sandbox.Mount{{Host: cas, Container: "/sax/mnt/cassette"}, {Host: pages, Container: "/sax/mnt/pages/0", ReadOnly: true}}
	if !reflect.DeepEqual(b.spec.ProxyMounts, want) {
		t.Errorf("proxy mounts %+v", b.spec.ProxyMounts)
	}
	for _, m := range b.spec.Mounts {
		if m.Host == cas || m.Host == pages {
			t.Errorf("the agent mounts %s", m.Host)
		}
	}
	var cfg proxy.Config
	if err := json.Unmarshal(b.spec.ProxyConfig, &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.Replay == nil || cfg.Replay.Cassette != "/sax/mnt/cassette" || cfg.Replay.Pages[0].Dir != "/sax/mnt/pages/0" || len(cfg.Replay.Shims) != 1 || len(cfg.Replay.Registries) == 0 {
		t.Errorf("proxy config %+v", cfg.Replay)
	}
	// A saved record keeps them; the judge's bundle never shows them.
	saved, _ := os.ReadFile(filepath.Join(o.RunDir, "record.json"))
	if !strings.Contains(string(saved), `"shimmed"`) || !strings.Contains(string(saved), "live_resp_body") {
		t.Error("record.json lost the replay fields")
	}

	// Outside fix: no proxy mounts, no replay config.
	o.Replay, o.RunDir = nil, filepath.Join(t.TempDir(), "plain")
	if _, _, err := runSuiteCase(context.Background(), s.lower(), o); err != nil {
		t.Fatal(err)
	}
	cfg = proxy.Config{}
	json.Unmarshal(b.spec.ProxyConfig, &cfg)
	if len(b.spec.ProxyMounts) != 0 || cfg.Replay != nil {
		t.Errorf("a plain run: %+v %+v", b.spec.ProxyMounts, cfg.Replay)
	}

	// A backend without proxy mounts refuses a fix run before it starts.
	nb := &replayBackend{name: "fake-nomounts", caps: sandbox.Capabilities{StrictEgress: true, Sidecars: true, OfflineExec: true}}
	sandbox.Register(nb)
	t.Cleanup(func() { sandbox.Unregister(nb.name) })
	o.Sandbox, o.Replay, o.RunDir = nb.name, &runner.Replay{Cassette: cas}, filepath.Join(t.TempDir(), "refused")
	if _, _, err := runSuiteCase(context.Background(), s.lower(), o); err == nil || !strings.Contains(err.Error(), "no proxy mounts") {
		t.Errorf("refusal: %v", err)
	}
}

// The judge's bundle never shows how a request was served or what a shim replaced: two
// records that differ only there give the same bundle, byte for byte.
func TestBundleIsBlindToReplay(t *testing.T) {
	base := &rec.Record{Case: "c", Wording: "w", Turns: []rec.Turn{{Name: "start", Kind: "start", Message: "go", Reply: "done"}}}
	plain := *base
	for _, q := range replayRequests {
		q.Replay, q.LiveStatus, q.LiveRespHeader, q.LiveRespBody, q.ShimError = "", 0, nil, nil, ""
		plain.Requests = append(plain.Requests, q)
	}
	marked := *base
	marked.Requests = append([]rec.Request(nil), replayRequests...)
	marked.Requests[0].ShimError = "SHIMERROR: the body template failed"
	a, b := buildBundle(newRecord(&plain, t.TempDir(), nil)), buildBundle(newRecord(&marked, t.TempDir(), nil))
	if a != b {
		t.Fatalf("the bundles differ:\n%s\n---\n%s", a, b)
	}
	for _, s := range []string{"LIVEBODY", "LIVEHEADER", "shimmed", "overlay", "cassette", "SHIMERROR"} {
		if strings.Contains(b, s) {
			t.Errorf("the bundle shows %q", s)
		}
	}
	// And internal/bundle reads none of those fields.
	names, err := filepath.Glob(filepath.Join("internal", "bundle", "*.go"))
	if err != nil || len(names) == 0 {
		t.Fatalf("internal/bundle's files: %v %v", names, err)
	}
	for _, name := range names {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		src, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range []string{".Replay", ".LiveStatus", ".LiveRespHeader", ".LiveRespBody", ".ShimError"} {
			if bytes.Contains(src, []byte(f)) {
				t.Errorf("%s reads %s", name, f)
			}
		}
	}
}

// sax fix checks the candidate against the case before anything runs, and gives each arm its
// replay settings: the recording run the cassette with misses allowed, the baseline the
// cassette alone, the candidate the cassette with its pages and shims.
func TestFixWiring(t *testing.T) {
	s, suiteDir := fixSuite(t)
	dir := t.TempDir()
	pages := filepath.Join(dir, "pages")
	os.MkdirAll(pages, 0o755)
	os.WriteFile(filepath.Join(pages, "quote.md"), []byte("GROUND_HD"), 0o644)
	shimFile := filepath.Join(dir, "ground.json")
	write := func(status, respond int) {
		b, _ := json.Marshal([]map[string]any{{"match": map[string]any{"method": "POST", "pattern": map[string]any{"host": "api.vendor.test", "path": "/v1/calc"}, "status": status},
			"respond": map[string]any{"status": respond, "body": "levels"}}})
		os.WriteFile(shimFile, b, 0o644)
	}
	write(400, 0)
	var mu sync.Mutex // a pair's two runs are made at once
	var got []string
	seen := map[string]*runner.Replay{}
	fake := func(ctx context.Context, s *suite.Suite, o runOptions) (verdict.Run, *rec.Record, error) {
		arm := filepath.Base(filepath.Dir(o.RunDir))
		mu.Lock()
		got = append(got, o.RunDir)
		seen[arm] = o.Replay
		mu.Unlock()
		ok := arm == "candidate"
		return verdict.Run{Assertions: []verdict.Assertion{{Kind: "require", Applied: true, Pass: ok, Holds: ok}}},
			&rec.Record{Case: o.Case, Harness: rec.Harness{Name: o.Harness, Model: o.Model}, Wording: "task"}, nil
	}
	a := fixArgs{O: runOptions{Case: "use/calc", RunDir: filepath.Join(dir, "fix"), SuiteDir: suiteDir, Wording: "task"}, N: 2,
		Cand: candidateArgs{Pages: stringList{"https://docs.vendor.test/guide/=" + pages}, Shims: stringList{shimFile}}, Strict: true, Base: ""}
	var w bytes.Buffer
	out, err := runFix(context.Background(), &w, s.lower(), a, fake)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 5 || out.Stopped != "-n 2 reached" || out.Cand.Pass.K != 2 {
		t.Fatalf("%v %+v", got, out)
	}
	cas := filepath.Join(dir, "fix", "cassette")
	if r := seen["record"]; r == nil || r.Cassette != cas || r.Strict || len(r.Pages)+len(r.Shims) != 0 {
		t.Errorf("record arm %+v", r)
	}
	if r := seen["baseline"]; r == nil || r.Cassette != cas || !r.Strict || len(r.Pages)+len(r.Shims) != 0 {
		t.Errorf("baseline arm %+v", r)
	}
	if r := seen["candidate"]; r == nil || r.Cassette != cas || !r.Strict || len(r.Pages) != 1 || r.Pages[0].Dir != pages || len(r.Shims) != 1 {
		t.Errorf("candidate arm %+v", r)
	}
	if fi, err := os.Stat(cas); err != nil || fi.Mode().Perm() != 0o700 {
		t.Errorf("cassette folder %v %v", fi, err)
	}
	if len(out.Manifest.Shims) != 1 || len(out.Manifest.Pages) != 1 || out.Manifest.Pages[0].Files["quote.md"] == "" {
		t.Errorf("manifest %+v", out.Manifest)
	}

	// Refused before anything runs: a shim outside the case's credentials, one that changes a
	// 2xx or makes one, a prefix that isn't a URL, a missing folder.
	for name, mod := range map[string]func(*fixArgs){
		"inside a declared credential's scope": func(a *fixArgs) {
			b, _ := json.Marshal([]map[string]any{{"match": map[string]any{"method": "GET", "pattern": map[string]any{"host": "docs.vendor.test", "path": "/x"}, "status": 404}, "respond": map[string]any{}}})
			os.WriteFile(shimFile, b, 0o644)
		},
		"change a 2xx": func(a *fixArgs) { write(200, 0) },
		"into a 201":   func(a *fixArgs) { write(400, 201) },
		"http(s) URL":  func(a *fixArgs) { write(400, 0); a.Cand.Pages = stringList{"docs.vendor.test=" + pages} },
		"not a folder": func(a *fixArgs) {
			write(400, 0)
			a.Cand.Pages = stringList{"https://docs.vendor.test/=" + filepath.Join(dir, "nope")}
		},
	} {
		got = nil
		b := a
		b.O.RunDir = filepath.Join(t.TempDir(), "fix")
		mod(&b)
		if _, err := runFix(context.Background(), &bytes.Buffer{}, s.lower(), b, fake); err == nil || !strings.Contains(err.Error(), name) || len(got) != 0 {
			t.Errorf("%s: %v (ran %v)", name, err, got)
		}
	}
}

// sax fix -package installs the released version in the live runs (the recording run and each
// baseline) and the change in the candidate's alone, so the pair differs only in the version;
// -no-live-package leaves the live runs without it. fix.json records both versions.
func TestFixPackageBothSides(t *testing.T) {
	s, suiteDir := fixSuite(t)
	var mu sync.Mutex // a pair's two runs are made at once
	seen := map[string]*runner.Replay{}
	cands := map[string]int{}
	fake := func(ctx context.Context, s *suite.Suite, o runOptions) (verdict.Run, *rec.Record, error) {
		arm := filepath.Base(filepath.Dir(o.RunDir))
		mu.Lock()
		seen[arm] = o.Replay
		cands[arm] = len(o.Candidates)
		mu.Unlock()
		return verdict.Run{Assertions: []verdict.Assertion{{Kind: "require", Applied: true, Pass: true, Holds: true}}},
			&rec.Record{Case: o.Case, Harness: rec.Harness{Name: o.Harness, Model: o.Model}, Wording: "task"}, nil
	}
	for _, mgr := range []string{"npm", "pip"} {
		a := fixArgs{O: runOptions{Case: "use/calc", RunDir: filepath.Join(t.TempDir(), "fix"), SuiteDir: suiteDir, Wording: "task"}, N: 1,
			Cand: candidateArgs{Packages: stringList{mgr + ":acme-sdk@2.0.0"}}, LivePackages: stringList{mgr + ":acme-sdk@1.9.0"}}
		out, err := runFix(context.Background(), &bytes.Buffer{}, s.lower(), a, fake)
		if err != nil {
			t.Fatal(err)
		}
		live := []runner.Package{{Manager: mgr, Name: "acme-sdk", Version: "1.9.0", Live: true}}
		for _, arm := range []string{"record", "baseline"} {
			// Their records name the package sax installed (accept refuses them).
			if r := seen[arm]; r == nil || !reflect.DeepEqual(r.Packages, live) || cands[arm] != 1 {
				t.Errorf("%s: %s arm %+v (candidates %d)", mgr, arm, r, cands[arm])
			}
		}
		if r := seen["candidate"]; r == nil || !reflect.DeepEqual(r.Packages, []runner.Package{{Manager: mgr, Name: "acme-sdk", Version: "2.0.0"}}) {
			t.Errorf("%s: candidate arm %+v", mgr, r)
		}
		if p := out.Manifest.Packages; len(p) != 1 || p[0].Version != "2.0.0" || p[0].Released != "1.9.0" || out.Manifest.NoLivePackage {
			t.Errorf("%s: manifest %+v", mgr, out.Manifest)
		}

		a.O.RunDir, a.LivePackages, a.NoLivePackage = filepath.Join(t.TempDir(), "fix"), nil, true
		out, err = runFix(context.Background(), &bytes.Buffer{}, s.lower(), a, fake)
		if err != nil {
			t.Fatal(err)
		}
		for _, arm := range []string{"record", "baseline"} {
			if r := seen[arm]; r == nil || len(r.Packages) != 0 || cands[arm] != 0 {
				t.Errorf("%s -no-live-package: %s arm %+v", mgr, arm, r)
			}
		}
		if !out.Manifest.NoLivePackage || out.Manifest.Packages[0].Released != "" || !strings.Contains(strings.Join(out.Notes, "\n"), "-no-live-package") {
			t.Errorf("%s -no-live-package: manifest %+v notes %q", mgr, out.Manifest, out.Notes)
		}
	}
}

// measure.RunReq.Arm reaches the runner's options only through fixRuns.
func TestFixRunsUnknownArm(t *testing.T) {
	s, _ := fixSuite(t)
	run := fixRuns(s.lower(), runOptions{}, map[string]*runner.Replay{"baseline": {}}, nil, nil)
	if _, err := run(context.Background(), measure.RunReq{Arm: "other"}); err == nil {
		t.Error("an unknown arm ran")
	}
}

// The candidate's packages are installed after Prepare, in the agent's folder, a file copied in
// first, and its skills beside World.Skills; an arm without them (the baseline) gets neither.
func TestRunCaseInstallsCandidatePackagesAndSkills(t *testing.T) {
	b := &replayBackend{name: "fake-replay-pkg", caps: sandbox.Capabilities{StrictEgress: true, Sidecars: true, OfflineExec: true, ProxyMounts: true}}
	sandbox.Register(b)
	t.Cleanup(func() { sandbox.Unregister(b.name) })
	s, suiteDir := fixSuite(t)
	s.cases[0].World.Prepare = [][]string{{"npm", "ci"}}
	skill := filepath.Join(t.TempDir(), "quote-help")
	os.MkdirAll(skill, 0o755)
	os.WriteFile(filepath.Join(skill, "SKILL.md"), []byte("---\nname: quote-help\n---\nUse GROUND_HD."), 0o644)
	tgz := filepath.Join(t.TempDir(), "vendor-sdk-2.0.0.tgz")
	os.WriteFile(tgz, []byte("tarball"), 0o644)
	run := func(rp *runner.Replay) (*replayInstance, string) {
		dir := filepath.Join(t.TempDir(), "run")
		o := runOptions{Case: "use/calc", RunDir: dir, SuiteDir: suiteDir, Reference: true, Sandbox: b.name, Replay: rp}
		if _, r, err := runSuiteCase(context.Background(), s.lower(), o); err != nil || r.Incomplete != "" {
			t.Fatalf("%v %+v", err, r)
		}
		return b.last, dir
	}
	inst, dir := run(&runner.Replay{Packages: []runner.Package{{Manager: "npm", Name: "vendor-sdk", Version: "2.0.0-beta.1"},
		{Manager: "npm", Name: "@vendor/sdk", File: tgz}, {Manager: "pip", Name: "vendor", Version: "2.0"}},
		Skills: []runner.Skill{{Name: "quote-help", Dir: skill}}})
	var cmds []string
	for _, e := range inst.execs {
		if e[0] == "npm" || e[0] == "python3" {
			cmds = append(cmds, strings.Join(e, " "))
		}
	}
	want := []string{"npm ci ", "npm install --no-audit --no-fund vendor-sdk@2.0.0-beta.1 /work",
		"npm install --no-audit --no-fund /opt/packages/1/vendor-sdk-2.0.0.tgz /work",
		"python3 -m pip install --disable-pip-version-check --no-input vendor==2.0 /work"}
	if strings.Join(cmds, "\n") != strings.Join(want, "\n") {
		t.Errorf("commands:\n%s\nwant:\n%s", strings.Join(cmds, "\n"), strings.Join(want, "\n"))
	}
	if !slices.Contains(inst.copyIns, "/opt/packages/1/vendor-sdk-2.0.0.tgz") {
		t.Errorf("copied in %v", inst.copyIns)
	}
	if _, err := os.Stat(filepath.Join(dir, "home", ".claude", "skills", "quote-help", "SKILL.md")); err != nil {
		t.Errorf("the candidate's skill: %v", err)
	}
	// The baseline: the cassette alone.
	inst, dir = run(&runner.Replay{})
	for _, e := range inst.execs {
		if e[0] == "python3" || (e[0] == "npm" && e[1] == "install") {
			t.Errorf("the baseline installed %v", e)
		}
	}
	if len(inst.copyIns) > 0 && slices.ContainsFunc(inst.copyIns, func(p string) bool { return strings.HasPrefix(p, "/opt/packages") }) {
		t.Errorf("the baseline copied %v", inst.copyIns)
	}
	if _, err := os.Stat(filepath.Join(dir, "home", ".claude", "skills", "quote-help")); err == nil {
		t.Error("the baseline has the candidate's skill")
	}
}

// -package and -skill reach the candidate arm alone (-no-live-package: the live runs without
// the packages; TestFixPackageBothSides has them both sides), and the manifest hashes their
// files; what can't be installed is refused before anything runs.
func TestFixPackageAndSkillWiring(t *testing.T) {
	s, suiteDir := fixSuite(t)
	dir := t.TempDir()
	skill := filepath.Join(dir, "quote-help")
	os.MkdirAll(skill, 0o755)
	os.WriteFile(filepath.Join(skill, "SKILL.md"), []byte("Use GROUND_HD."), 0o644)
	tgz := filepath.Join(dir, "sdk-2.0.0.tgz")
	os.WriteFile(tgz, []byte("tarball"), 0o644)
	var mu sync.Mutex // a pair's two runs are made at once
	seen := map[string]*runner.Replay{}
	fake := func(ctx context.Context, s *suite.Suite, o runOptions) (verdict.Run, *rec.Record, error) {
		mu.Lock()
		seen[filepath.Base(filepath.Dir(o.RunDir))] = o.Replay
		mu.Unlock()
		return verdict.Run{Assertions: []verdict.Assertion{{Kind: "require", Applied: true, Pass: true, Holds: true}}},
			&rec.Record{Case: o.Case, Harness: rec.Harness{Name: o.Harness}, Wording: "task"}, nil
	}
	a := fixArgs{O: runOptions{Case: "use/calc", RunDir: filepath.Join(dir, "fix"), SuiteDir: suiteDir, Wording: "task"}, N: 1,
		Cand: candidateArgs{Packages: stringList{"npm:@vendor/sdk@" + tgz, "pip:vendor@2.1"}, Skills: stringList{skill}}, NoLivePackage: true}
	var w bytes.Buffer
	out, err := runFix(context.Background(), &w, s.lower(), a, fake)
	if err != nil {
		t.Fatal(err)
	}
	c := seen["candidate"]
	if c == nil || len(c.Packages) != 2 || c.Packages[0] != (runner.Package{Manager: "npm", Name: "@vendor/sdk", File: tgz}) ||
		c.Packages[1] != (runner.Package{Manager: "pip", Name: "vendor", Version: "2.1"}) || len(c.Skills) != 1 || c.Skills[0].Name != "quote-help" {
		t.Fatalf("candidate arm %+v", c)
	}
	for _, arm := range []string{"record", "baseline"} {
		if r := seen[arm]; r == nil || len(r.Packages)+len(r.Skills) != 0 {
			t.Errorf("%s arm %+v", arm, r)
		}
	}
	m := out.Manifest
	if len(m.Packages) != 2 || m.Packages[0].SHA256 != sha256hex("tarball") ||
		m.Packages[1].SHA256 != "" || len(m.Skills) != 1 || m.Skills[0].Files["SKILL.md"] != sha256hex("Use GROUND_HD.") {
		t.Errorf("manifest %+v", m)
	}
	if !strings.Contains(w.String(), "candidate package: npm @vendor/sdk at "+tgz) || !strings.Contains(w.String(), "candidate skill: quote-help") {
		t.Errorf("plan:\n%s", w.String())
	}
	for name, mod := range map[string]func(*fixArgs){
		"want npm:<name>":     func(a *fixArgs) { a.Cand.Packages = stringList{"yarn:x@1"} },
		"is not a file":       func(a *fixArgs) { a.Cand.Packages = stringList{"npm:x@" + filepath.Join(dir, "nope.tgz")} },
		"isn't a npm package": func(a *fixArgs) { a.Cand.Packages = stringList{"npm:Bad Name@1"} },
		"neither a version":   func(a *fixArgs) { a.Cand.Packages = stringList{"npm:x@;rm"} },
		"has no SKILL.md":     func(a *fixArgs) { a.Cand.Skills = stringList{dir} },
		"not codex":           func(a *fixArgs) { a.O.Harness = "codex" },
		"already installed":   func(a *fixArgs) { a.Cand.Skills = stringList{skill, skill} },
		"lowercase letters": func(a *fixArgs) {
			d := filepath.Join(dir, "Bad_Skill")
			os.MkdirAll(d, 0o755)
			a.Cand.Skills = stringList{d}
		},
	} {
		seen = map[string]*runner.Replay{}
		b := a
		b.O.RunDir = filepath.Join(t.TempDir(), "fix")
		mod(&b)
		if _, err := runFix(context.Background(), &bytes.Buffer{}, s.lower(), b, fake); err == nil || !strings.Contains(err.Error(), name) || len(seen) != 0 {
			t.Errorf("%s: %v (ran %v)", name, err, seen)
		}
	}
}

func sha256hex(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

// A shim may target a remote MCP server's credential's scope, as any World credential's.
func TestFixShimsOnAnMCPCredentialsScope(t *testing.T) {
	dir := t.TempDir()
	f := filepath.Join(dir, "s.json")
	os.WriteFile(f, []byte(`[{"name":"mcp","match":{"method":"POST","pattern":{"host":"mcp.vendor.test","path":"/mcp"},"status":400},"respond":{"body":"x"}}]`), 0o644)
	cr := &Credential{Name: "mcpkey", Secrets: map[string]string{"k": "SAX_TEST_MCP_KEY"}, Scope: []Pattern{Host("mcp.vendor.test").Any()}, Placement: map[string][]string{"k": {"header:Authorization"}}}
	c := Case{ID: "x", World: World{MCP: []MCPServer{{Name: "vendor", URL: "https://mcp.vendor.test/mcp", Credential: cr}}}}
	if _, _, err := fixShims([]string{f}, ptr(caseInfo(c))); err != nil {
		t.Fatalf("refused: %v", err)
	}
	// Outside every scope, still refused.
	c.World.MCP[0].Credential.Scope = []Pattern{Host("other.test").Any()}
	if _, _, err := fixShims([]string{f}, ptr(caseInfo(c))); err == nil {
		t.Fatal("a shim outside every scope was accepted")
	}
}

// -skill reaches the harnesses that load ~/.claude/skills (Claude Code, OpenCode, Pi, Cursor) and is
// refused for the others.
func TestFixSkillsHarnesses(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "my-skill")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("---\nname: my-skill\ndescription: x\n---\nx\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, h := range []string{"claude-code", "opencode", "pi", "cursor"} {
		if sk, err := fixSkills([]string{dir}, ptr(caseInfo(Case{})), h); err != nil || len(sk) != 1 || sk[0].Name != "my-skill" {
			t.Errorf("%s: %v %v", h, sk, err)
		}
	}
	for _, h := range []string{"codex", "agy", "chat"} {
		if _, err := fixSkills([]string{dir}, ptr(caseInfo(Case{})), h); err == nil {
			t.Errorf("%s: a skill was given to a harness that doesn't load ~/.claude/skills", h)
		}
	}
}

// examples/fix's shim is one fix accepts for its case, a literal host inside the credential's
// scope with a non-2xx status matched and given; the same shim answering 200 is refused, since a
// shim may make an error clearer, never make a failure pass. (The example's own tests use only
// the public API, so this check of fix's shim rules lives here.)
func TestExampleFixShims(t *testing.T) {
	api := Host("api.tally.example")
	c := Case{ID: "use/create-invoice", World: World{Credentials: []Credential{{Name: "tally-test",
		Secrets: map[string]string{"key": "TALLY_TEST_KEY"}, Scope: []Pattern{api.Any()}, Placement: map[string][]string{"key": {"header:Authorization"}}}}}}
	file := filepath.Join("examples", "fix", "shims", "clearer-error.json")
	ss, _, err := fixShims([]string{file}, ptr(caseInfo(c)))
	if err != nil || len(ss) != 1 {
		t.Fatalf("fix refuses the example's shim: %v (%d shims)", err, len(ss))
	}
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var raw []map[string]any
	if err := json.Unmarshal(b, &raw); err != nil || len(raw) != 1 {
		t.Fatalf("the example's shim file: %v", err)
	}
	raw[0]["respond"].(map[string]any)["status"] = 200
	ok := filepath.Join(t.TempDir(), "ok.json")
	if b, err = json.Marshal(raw); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ok, b, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := fixShims([]string{ok}, ptr(caseInfo(c))); err == nil || !strings.Contains(err.Error(), "refused") {
		t.Fatalf("a shim giving a 200 was accepted (err %v)", err)
	}
}

// staticResolver answers every name with addrs.
func staticResolver(addrs ...string) func(context.Context, string) ([]net.IPAddr, error) {
	return func(context.Context, string) ([]net.IPAddr, error) {
		var out []net.IPAddr
		for _, a := range addrs {
			out = append(out, net.IPAddr{IP: net.ParseIP(a)})
		}
		return out, nil
	}
}

// -pages-url takes public previews only: every loopback, private and link-local form, by address
// or by a name that is one or resolves to one, is refused before anything runs, with what to do
// instead (exit 2); a public preview is taken.
func TestPagesURLRefusesLocalPreviews(t *testing.T) {
	public := staticResolver("93.184.215.14")
	for _, preview := range []string{
		"http://localhost:3000", "http://LOCALHOST:3000/docs", "http://127.0.0.1:3000", "http://127.8.9.10", "http://[::1]:3000",
		"http://docs.localhost:8080", "http://host.docker.internal:3000", "http://10.0.0.5", "http://172.16.4.2", "http://192.168.1.20:4000",
		"http://169.254.169.254", "http://[fe80::1]", "http://0.0.0.0:3000", "http://devbox", "http://docs.internal", "http://printer.local",
		// The shared filter's special-use ranges (internal/netguard): carrier-grade NAT, benchmarking,
		// NAT64 and 6to4 forms of a private address.
		"http://100.64.0.1", "http://198.18.0.1", "http://[64:ff9b::a00:1]", "http://[2002:a00:1::1]",
	} {
		_, err := pagesURLs(context.Background(), []string{"https://docs.vendor.com=" + preview}, public)
		if err == nil {
			t.Errorf("%s was taken", preview)
			continue
		}
		msg := err.Error()
		for _, want := range []string{"-pages-url: " + strings.TrimSuffix(strings.TrimSuffix(preview, "/docs"), "") + " is on ", ", and runs can't reach it (the sandbox's proxy only reaches public addresses)",
			"Build the docs to static files and pass the folder instead: -pages https://docs.vendor.com=./out", "Or deploy a public preview and pass its URL"} {
			if !strings.Contains(msg, want) {
				t.Errorf("%s: the refusal lacks %q: %s", preview, want, msg)
			}
		}
		if exitCode(err) != 2 {
			t.Errorf("%s: exit %d", preview, exitCode(err))
		}
	}
	if _, err := pagesURLs(context.Background(), []string{"https://docs.vendor.com=http://localhost:3000"}, public); err == nil ||
		!strings.HasPrefix(err.Error(), "-pages-url: http://localhost:3000 is on this machine, and runs can't reach it") {
		t.Errorf("localhost: %v", err)
	}
	if _, err := pagesURLs(context.Background(), []string{"https://docs.vendor.com=http://10.0.0.5"}, public); err == nil ||
		!strings.HasPrefix(err.Error(), "-pages-url: http://10.0.0.5 is on a private network, and runs can't reach it") {
		t.Errorf("RFC 1918: %v", err)
	}
	// A name resolving to a private address (a preview tunnel or a hosts entry pointing home).
	for _, addr := range []string{"127.0.0.1", "10.1.2.3", "::1", "fd00::5", "100.64.0.9", "64:ff9b::7f00:1"} {
		if _, err := pagesURLs(context.Background(), []string{"https://docs.vendor.com=https://pr-1.preview.example"}, staticResolver("93.184.215.14", addr)); err == nil || !strings.Contains(err.Error(), "runs can't reach it") {
			t.Errorf("a name resolving to %s: %v", addr, err)
		}
	}
	got, err := pagesURLs(context.Background(), []string{"https://docs.vendor.com/guide/=https://pr-12.preview.vendor.app/guide/"}, public)
	if err != nil || len(got) != 1 || got[0].Origin != "https://docs.vendor.com/guide/" || got[0].Preview != "https://pr-12.preview.vendor.app/guide/" {
		t.Errorf("a public preview: %+v %v", got, err)
	}
	if _, err := pagesURLs(context.Background(), []string{"https://93.184.215.14/"}, public); err == nil {
		t.Error("a spec without = was taken")
	}
	for _, bad := range []string{"docs.vendor.com=https://p.example", "https://docs.vendor.com=ftp://p.example", "https://docs.vendor.com?x=1=https://p.example"} {
		if _, err := pagesURLs(context.Background(), []string{bad}, public); err == nil {
			t.Errorf("%q was taken", bad)
		}
	}
}

// fix refuses a local -pages-url before its first run, through the shared candidate flags.
func TestFixRefusesLocalPagesURL(t *testing.T) {
	s, suiteDir := fixSuite(t)
	runs := 0
	fake := func(ctx context.Context, s *suite.Suite, o runOptions) (verdict.Run, *rec.Record, error) {
		runs++
		return verdict.Run{}, &rec.Record{}, nil
	}
	a := fixArgs{O: runOptions{Case: "use/calc", RunDir: filepath.Join(t.TempDir(), "fix"), SuiteDir: suiteDir}, N: 2,
		Cand: candidateArgs{PagesURL: stringList{"https://docs.vendor.test=http://localhost:3000"}}}
	if _, err := runFix(context.Background(), os.Stderr, s.lower(), a, fake); err == nil || !strings.Contains(err.Error(), "-pages https://docs.vendor.test=./out") || exitCode(err) != 2 {
		t.Errorf("refusal %v", err)
	}
	if runs != 0 {
		t.Errorf("%d runs made", runs)
	}
}

// run takes fix's candidate inputs for one trial run: the proxy gets the candidate with no
// cassette, the record lists every input with its content's hash, and a selection is refused.
func TestRunWithCandidates(t *testing.T) {
	b := &replayBackend{name: "fake-run-candidates", caps: sandbox.Capabilities{StrictEgress: true, Sidecars: true, OfflineExec: true, ProxyMounts: true}}
	sandbox.Register(b)
	t.Cleanup(func() { sandbox.Unregister(b.name) })
	s, suiteDir := fixSuite(t)
	pages := t.TempDir()
	if err := os.WriteFile(filepath.Join(pages, "quote.md"), []byte("# GROUND_HD\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	shimFile := filepath.Join(t.TempDir(), "shim.json")
	sb, _ := json.Marshal([]map[string]any{{"name": "g", "match": map[string]any{"method": "POST", "pattern": map[string]any{"host": "api.vendor.test", "path": "/v1/calc"}, "status": 400},
		"respond": map[string]any{"body_json": []string{"valid: GROUND_HD"}}}})
	if err := os.WriteFile(shimFile, sb, 0o644); err != nil {
		t.Fatal(err)
	}
	wrapper := t.TempDir()
	if err := os.WriteFile(filepath.Join(wrapper, "vendor"), []byte("#!/bin/sh\nexec /usr/bin/vendor --hint \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	o := runOptions{Case: "use/calc", RunDir: filepath.Join(t.TempDir(), "run"), SuiteDir: suiteDir, Reference: true, Sandbox: b.name}
	a := candidateArgs{Pages: stringList{"https://docs.vendor.test/=" + pages}, Shims: stringList{shimFile}, Files: stringList{wrapper + "=" + runner.OverridesBin},
		PagesURL: stringList{"https://docs.vendor.test/blog/=https://pr-3.preview.vendor.app/blog/"}, Resolve: staticResolver("93.184.215.14")}
	o, err := withCandidates(context.Background(), s.lower(), o, a, nil)
	if err != nil {
		t.Fatal(err)
	}
	if o.Replay == nil || o.Replay.Cassette != "" || len(o.Replay.Pages) != 1 || len(o.Replay.Shims) != 1 || len(o.Replay.PageURLs) != 1 || len(o.Replay.Files) != 1 {
		t.Fatalf("replay %+v", o.Replay)
	}
	_, r, err := runSuiteCase(context.Background(), s.lower(), o)
	if err != nil {
		t.Fatal(err)
	}
	flags := map[string]rec.Candidate{}
	for _, c := range r.Candidates {
		flags[c.Flag] = c
	}
	if c := flags["-pages"]; !strings.HasSuffix(c.Value, "="+pages) || len(c.SHA256) != 64 {
		t.Errorf("-pages %+v", c)
	}
	if c := flags["-shim"]; c.Value != shimFile || len(c.SHA256) != 64 {
		t.Errorf("-shim %+v", c)
	}
	if c := flags["-pages-url"]; c.Value != "https://docs.vendor.test/blog/=https://pr-3.preview.vendor.app/blog/" || c.SHA256 != "" {
		t.Errorf("-pages-url %+v", c)
	}
	if c := flags["-files"]; c.Value != wrapper+"="+runner.OverridesBin || len(c.SHA256) != 64 {
		t.Errorf("-files %+v", c)
	}
	// The files go to the agent's container; the proxy's mounts are the pages' alone.
	placed := false
	for _, m := range b.spec.Mounts {
		placed = placed || m.Container == "/usr/local/overrides"
	}
	for _, m := range b.spec.ProxyMounts {
		if !strings.Contains(m.Container, "/pages") {
			t.Errorf("the proxy got %+v", m)
		}
	}
	if !placed || !strings.HasPrefix(b.spec.Env["PATH"], "/opt/sax/bin:"+runner.OverridesBin+":") { // a reference run: sax-ref first
		t.Errorf("mounts %+v PATH %q", b.spec.Mounts, b.spec.Env["PATH"])
	}
	saved, _ := os.ReadFile(filepath.Join(o.RunDir, "record.json"))
	if !strings.Contains(string(saved), `"candidates"`) {
		t.Error("record.json lost the candidates")
	}
	var cfg proxy.Config
	if err := json.Unmarshal(b.spec.ProxyConfig, &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.Replay == nil || cfg.Replay.Cassette != "" || len(cfg.Replay.Pages) != 1 || len(cfg.Replay.PageURLs) != 1 || len(cfg.Replay.Shims) != 1 {
		t.Errorf("proxy config %+v", cfg.Replay)
	}
	// Without candidates nothing changes: no replay, no list.
	plain, err := withCandidates(context.Background(), s.lower(), runOptions{Case: "use/calc"}, candidateArgs{}, nil)
	if err != nil || plain.Replay != nil || plain.Candidates != nil {
		t.Errorf("no candidates: %+v %v", plain.Replay, err)
	}
	// Candidates are tried on one case.
	if _, err := withCandidates(context.Background(), s.lower(), runOptions{}, a, nil); err == nil || !strings.Contains(err.Error(), "give -case") {
		t.Errorf("a selection with candidates: %v", err)
	}
	// A skill is Claude Code's alone, on every harness the run names.
	skill := filepath.Join(t.TempDir(), "my-skill")
	os.MkdirAll(skill, 0o755)
	os.WriteFile(filepath.Join(skill, "SKILL.md"), []byte("---\nname: my-skill\n---\n"), 0o644)
	if _, err := withCandidates(context.Background(), s.lower(), runOptions{Case: "use/calc"}, candidateArgs{Skills: stringList{skill}}, []string{"claude-code", "codex"}); err == nil {
		t.Error("a skill on codex was taken")
	}
}

// -files is refused before anything runs (exit 2) for a destination outside /work, /home/agent
// and the overrides folder, for .., and for a key-shaped value in a file.
func TestRunRefusesBadCandidateFiles(t *testing.T) {
	s, _ := fixSuite(t)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "w"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	leak := t.TempDir()
	if err := os.WriteFile(filepath.Join(leak, "w"), []byte("KEY=ghp_"+strings.Repeat("a", 30)+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	for spec, want := range map[string]string{
		dir + "=/etc/ssl/proxy":                  "outside where candidate files go",
		dir + "=/usr/local/libexec":              "outside where candidate files go",
		dir + "=/work/../etc":                    "has .. in it",
		dir + "/w=work/w":                        "clean absolute path",
		dir:                                      "wants <host-path>=<dest>",
		leak + "=" + runner.OverridesBin:         "shaped like a key",
		filepath.Join(dir, "missing") + "=/work": "no such file",
	} {
		_, err := withCandidates(context.Background(), s.lower(), runOptions{Case: "use/calc"}, candidateArgs{Files: stringList{spec}}, nil)
		if err == nil || !strings.Contains(err.Error(), want) || exitCode(err) != 2 {
			t.Errorf("%s: %v", spec, err)
		}
	}
}

// A fix's candidate arm records its candidates; the other arms record none.
func TestFixCandidateArmRecordsCandidates(t *testing.T) {
	s, _ := fixSuite(t)
	var seen = map[string][]rec.Candidate{}
	run := func(ctx context.Context, s *suite.Suite, o runOptions) (verdict.Run, *rec.Record, error) {
		seen[filepath.Base(filepath.Dir(o.RunDir))] = o.Candidates
		return verdict.Run{}, &rec.Record{}, nil
	}
	cands := []rec.Candidate{{Flag: "-shim", Value: "/x.json", SHA256: "ab"}}
	rf := fixRuns(s.lower(), runOptions{Case: "use/calc"}, map[string]*runner.Replay{"baseline": {}, "candidate": {}}, cands, run)
	dir := t.TempDir()
	for _, arm := range []string{"baseline", "candidate"} {
		if _, err := rf(context.Background(), measure.RunReq{Case: "use/calc", RunDir: filepath.Join(dir, arm, "0"), Arm: arm}); err != nil {
			t.Fatal(err)
		}
	}
	if len(seen["candidate"]) != 1 || len(seen["baseline"]) != 0 {
		t.Errorf("candidates by arm %+v", seen)
	}
}

// -files are checked against the product's secret formats before anything runs.
func TestCandidateFilesUseKeyPatterns(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "notes.txt")
	if err := os.WriteFile(p, []byte("token acme_live_ABCDEFGHIJKLMNOP\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := candidateFiles([]string{p + "=/work/notes.txt"}, detect.Config{}); err != nil {
		t.Fatalf("without patterns: %v", err)
	}
	if _, err := candidateFiles([]string{p + "=/work/notes.txt"}, detect.Config{Formats: []detect.Format{{Name: "key-1", Pattern: `acme_live_[A-Z]{16}`}}}); err == nil {
		t.Error("a file holding a secret format's match was accepted")
	}
}

// A plan (-plan, created with -plan-usd) caps run at what's left of one number for several
// commands, and refuses what the person must decide: -yes, a live key, a model with no price, a
// harness or model the plan wasn't approved for, and an estimate over what's left.
func TestRunPlan(t *testing.T) {
	if os.Getenv("SAX_COST_CHILD") != "" {
		return
	}
	plan := filepath.Join(t.TempDir(), "plan.json")
	runCmd := func(args ...string) (int, string) {
		dir := filepath.Join(t.TempDir(), "run")
		c := exec.Command(os.Args[0], "-test.run=^TestRunCostChild$")
		c.Env = append(os.Environ(), "SAX_COST_CHILD=1", "SAX_COST_ARGS="+strings.Join(append([]string{"-case", "use/paid", "-run-dir", dir}, args...), "\x1f"))
		out, err := c.CombinedOutput()
		var ee *exec.ExitError
		code := 0
		if errors.As(err, &ee) {
			code = ee.ExitCode()
		}
		return code, string(out)
	}
	exists := func() bool { _, err := os.Stat(plan); return err == nil }
	for _, tc := range []struct {
		args []string
		exit int
		say  string
	}{
		{[]string{"-plan", plan}, 2, "create it with -plan-usd"},
		{[]string{"-plan-usd", "5"}, 2, "-plan-usd goes with -plan"},
		{[]string{"-plan", plan, "-plan-usd", "5", "-yes"}, 2, "-yes under a plan"},
		{[]string{"-plan", plan, "-plan-usd", "5", "-allow-live"}, 2, "-allow-live under a plan"},
		{[]string{"-plan", plan, "-plan-usd", "5", "-model", "made-up-model", "-harness", "codex"}, 2, "has no price"},
		{[]string{"-plan", plan, "-plan-usd", "5", "-estimate-only"}, 0, "plan " + plan + ": $0.00 of $5.00 spent, $5.00 left"},
		// The estimate (about $0.13) is over the plan: refused as a cap's refusal, no plan made.
		{[]string{"-plan", plan, "-plan-usd", "0.05"}, 3, "is over -max-usd $0.05"},
	} {
		if code, out := runCmd(tc.args...); code != tc.exit || !strings.Contains(out, tc.say) || exists() {
			t.Errorf("%v: exit %d, want %d; plan made %v; output lacks %q:\n%s", tc.args, code, tc.exit, exists(), tc.say, out)
		}
	}
	// A run under the plan holds it and settles what it spent ($0: its sandbox is refused).
	if code, out := runCmd("-plan", plan, "-plan-usd", "5", "-sandbox", "nope"); code != 2 || !exists() || !strings.Contains(out, "$0.00 of $5.00 spent") {
		t.Fatalf("first command: exit %d, plan made %v:\n%s", code, exists(), out)
	}
	for _, tc := range []struct {
		args []string
		exit int
		say  string
	}{
		{[]string{"-plan", plan, "-plan-usd", "9"}, 2, "already holds a plan"},
		{[]string{"-plan", plan, "-model", "claude-opus-5-5"}, 2, "the plan wasn't approved for"},
		{[]string{"-plan", plan, "-judge-model", "claude-opus-5-5"}, 2, "judge (\"/claude-opus-5-5\") differs from the plan"},
		{[]string{"-plan", plan, "-estimate-only", "-max-usd", "1"}, 0, "the runs stop once they've spent $1.00"},
	} {
		if code, out := runCmd(tc.args...); code != tc.exit || !strings.Contains(out, tc.say) {
			t.Errorf("%v: exit %d, want %d; output lacks %q:\n%s", tc.args, code, tc.exit, tc.say, out)
		}
	}
}

// TestPickRepoReadThroughRoot (8c): validate reads a pick study's Repo only through an os.Root on
// the suite's folder. A Repo with a symbolic link on its path, or one that climbs out with "..",
// is never read through: its files aren't scanned, and validate warns so (never silently, never a
// finding that would stop a run); a link inside the Repo pointing out of it is no file of it.
func TestPickRepoReadThroughRoot(t *testing.T) {
	dir, outside := t.TempDir(), t.TempDir()
	os.WriteFile(filepath.Join(outside, "README.md"), []byte("Prints with inkwell.example"), 0o644)
	os.MkdirAll(filepath.Join(dir, "stubs"), 0o755)
	os.Symlink(outside, filepath.Join(dir, "stubs", "linked"))
	os.MkdirAll(filepath.Join(dir, "stubs", "app"), 0o755)
	os.Symlink(filepath.Join(outside, "README.md"), filepath.Join(dir, "stubs", "app", "NOTES.md"))
	os.WriteFile(filepath.Join(dir, "stubs", "app", "main.txt"), []byte("hello"), 0o644)
	sub := filepath.Join(dir, "suite")
	os.MkdirAll(sub, 0o755)
	st := func(id, repo string) PickStudy {
		return PickStudy{ID: id, Peers: []Peer{{Name: "Pressline"}}, Repo: repo, Prompts: []Wording{{ID: "p", Text: "Which print API?"}}}
	}
	s := NewSuite(Product{Name: "Inkwell Print API", Domains: []string{"inkwell.example"}},
		PickStudies(st("linked", "stubs/linked"), st("inner", "stubs/app")))
	f, w := toolChecks(s, dir, "")
	fs, ws := strings.Join(f, "\n"), strings.Join(w, "\n")
	if !strings.Contains(ws, `pick linked: the starting Repo "stubs/linked" wasn't scanned`) || strings.Contains(ws, "pick linked: the starting Repo's") {
		t.Errorf("a linked Repo: warnings\n%s", ws)
	}
	if strings.Contains(ws, "pick inner: the starting Repo's file NOTES.md names") {
		t.Errorf("read a link inside the Repo out of it:\n%s", ws)
	}
	if strings.Contains(fs, "pick linked") || strings.Contains(fs, "pick inner") {
		t.Errorf("findings:\n%s", fs)
	}
	// A Repo that climbs out of the suite's folder (a v1 config's run from a folder below it).
	s = NewSuite(Product{Name: "Inkwell Print API", Domains: []string{"inkwell.example"}}, PickStudies(st("up", "../stubs/app")))
	_, w = toolChecks(s, sub, "")
	if ws := strings.Join(w, "\n"); !strings.Contains(ws, `pick up: the starting Repo "../stubs/app" wasn't scanned`) {
		t.Errorf("a Repo above the suite's folder: warnings\n%s", ws)
	}
}
