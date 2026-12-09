package sax

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/standardax/sax/internal/rec"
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
	if !strings.HasSuffix(run.Assertions[0].File, "e2e_test.go") || run.Assertions[0].Line == 0 {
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
