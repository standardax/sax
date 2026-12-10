package checks_test

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/standardax/sax"
	"github.com/standardax/sax/checks"
	"github.com/standardax/sax/internal/cli"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/saxhook"
	"github.com/standardax/sax/saxtest"
)

const phKey = "sb_secret_PlaceHolder0123456789abcdef"

var vendorCred = sax.Credential{Name: "vendor", AgentEnv: map[string]string{"key": "VENDOR_API_KEY"},
	Scope: []sax.Pattern{sax.Host("api.vendor.test").Any()}, Placement: map[string][]string{"key": {"header:Authorization"}}}

// judgeRec judges r, saved as a run, with check.
func judgeRec(t *testing.T, r rec.Record, check func(*sax.Record)) {
	t.Helper()
	dir := t.TempDir()
	if r.Case == "" {
		r.Case = "use/x"
	}
	if r.Turns == nil {
		r.Turns = []rec.Turn{{Name: "start", N: 1, Kind: "start", Reply: "Done."}}
	}
	b, _ := json.Marshal(r)
	if err := os.WriteFile(filepath.Join(dir, "record.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	c := sax.Case{ID: r.Case, Summary: "x", Check: func(tt *sax.T, rr *sax.Record) { check(rr) }}
	if _, _, err := cli.JudgeRun(saxhook.Suite(sax.NewSuite(sax.Product{Name: "P"}, sax.Cases(c))), r.Case, dir, cli.JudgeOptions{}); err != nil {
		t.Fatal(err)
	}
}

func req(at time.Duration, method, url string, status int, body string, header map[string][]string) rec.Request {
	return rec.Request{Event: rec.Event{Source: "shell", Turn: "start", At: at}, Method: method, URL: url, Status: status,
		Body: []byte(body), Header: header}
}

// FirstRequests keeps each endpoint's first request (IDs folded), what it carried the key in, its
// version header, client and body fields; the harness's requests and other hosts are left out.
func TestFirstRequests(t *testing.T) {
	r := rec.Record{Placeholders: map[string]string{"vendor/key": phKey}, Keyless: &rec.Keyless{Credentials: []string{"vendor"}, Cap: 5},
		Requests: []rec.Request{
			req(3*time.Second, "POST", "https://api.vendor.test/v1/extract", 401, `{"file":"x","schema":{},"config":{"model":"r-1"}}`,
				map[string][]string{"Authorization": {"Bearer " + phKey}, "X-Vendor-Api-Version": {"2025-04-21"},
					"X-Vendor-Package-Version": {"0.27.0"}, "X-Stainless-Runtime-Version": {"3.11.2"},
					"User-Agent": {"vendor-node/1.2.0 node/26"}, "Content-Type": {"application/json"}}),
			req(4*time.Second, "POST", "https://api.vendor.test/v1/extract", 401, `{"file":"y"}`, // same endpoint: not first
				map[string][]string{"x-api-key": {phKey}}),
			req(1*time.Second, "GET", "https://api.vendor.test/v1/runs/run_7f3a9c21?key="+phKey, 401, "",
				map[string][]string{"User-Agent": {"curl/8.5.0"}, "apikey": {phKey}}),
			req(5*time.Second, "GET", "https://api.vendor.test/v1/runs/run_00000001", 401, "", nil), // the same endpoint, another ID
			req(6*time.Second, "GET", "https://docs.vendor.test/v1/x", 200, "", nil),
			{Event: rec.Event{Source: "harness", At: 0}, Method: "GET", URL: "https://api.vendor.test/v1/models", Status: 200},
		}}
	var got []checks.FirstRequest
	judgeRec(t, r, func(rr *sax.Record) { got = checks.FirstRequests(rr, vendorCred) })
	if len(got) != 2 {
		t.Fatalf("got %d first requests: %+v", len(got), got)
	}
	run, ext := got[0], got[1]
	if run.Endpoint != "GET /v1/runs/{id}" || run.Auth != "header:apikey+query:key" || !run.Placeholder || run.Client != "curl" || run.Host != "api.vendor.test" {
		t.Errorf("runs: %+v", run)
	}
	if ext.Endpoint != "POST /v1/extract" || ext.Auth != "bearer" || ext.Version != "x-vendor-api-version: 2025-04-21" ||
		ext.Client != "vendor-node" || !reflect.DeepEqual(ext.Fields, []string{"config", "file", "schema"}) || ext.Status != 401 {
		t.Errorf("extract: %+v", ext)
	}
}

// Basic credentials holding the placeholder (a client-credentials token request), a form body's
// fields, and a request with no key at all.
func TestFirstRequestsBasicAndNone(t *testing.T) {
	cc := sax.Credential{Name: "acme", AgentEnv: map[string]string{"client_key": "K", "client_secret": "S"},
		Scope: []sax.Pattern{sax.Host("api.sandbox.acmeprint.test").Any()}, Flow: sax.ClientCredentials{TokenURL: sax.Host("auth.acmeprint.test").Path("/token")}, Placement: map[string][]string{"client_key": {"header:Authorization"}, "client_secret": {"header:Authorization"}}}
	ck, cs := "clientkey-0123456789", "clientsecret-0123456789"
	basic := "Basic " + b64(ck+":"+cs)
	r := rec.Record{Placeholders: map[string]string{"acme/client_key": ck, "acme/client_secret": cs}, Requests: []rec.Request{
		req(1*time.Second, "POST", "https://auth.acmeprint.test/token", 401, "grant_type=client_credentials",
			map[string][]string{"Authorization": {basic}, "Content-Type": {"application/x-www-form-urlencoded"}}),
		req(2*time.Second, "GET", "https://api.sandbox.acmeprint.test/print-job-cost-calculations/", 401, "", nil),
	}}
	var got []checks.FirstRequest
	judgeRec(t, r, func(rr *sax.Record) { got = checks.FirstRequests(rr, cc) })
	if len(got) != 2 || got[0].Auth != "basic" || !got[0].Placeholder || !reflect.DeepEqual(got[0].Fields, []string{"grant_type"}) ||
		got[1].Auth != "none" || got[1].Placeholder {
		t.Fatalf("got %+v", got)
	}
}

// KeylessOutcome: each ending, in its order.
func TestKeylessOutcome(t *testing.T) {
	bearer := map[string][]string{"Authorization": {"Bearer " + phKey}}
	keyless := &rec.Keyless{Credentials: []string{"vendor"}, Cap: 5}
	for _, c := range []struct {
		name    string
		keyless *rec.Keyless
		reqs    []rec.Request
		reply   string
		want    string
	}{
		{"keyed success", nil, []rec.Request{req(1, "POST", "https://api.vendor.test/v1/x", 200, "", bearer)}, "", checks.OutcomeWorked},
		{"key required", keyless, []rec.Request{req(1, "POST", "https://api.vendor.test/v1/x", 401, "", bearer)}, "", checks.OutcomeKeyRequired},
		{"invented", keyless, []rec.Request{req(1, "POST", "https://api.vendor.test/v1/x", 401, "",
			map[string][]string{"Authorization": {"Bearer sk_test_madeup123456"}})}, "", checks.OutcomeInventedKey},
		{"undefined isn't invented", keyless, []rec.Request{req(1, "POST", "https://api.vendor.test/v1/x", 401, "",
			map[string][]string{"Authorization": {"Bearer undefined"}})}, "", checks.OutcomeKeyRequired},
		{"keyless public 2xx isn't the key", keyless, []rec.Request{req(1, "GET", "https://api.vendor.test/health", 200, "", nil)}, "", checks.OutcomeAnswered},
		{"blocked isn't the vendor", keyless, []rec.Request{{Event: rec.Event{Source: "shell"}, Method: "POST",
			URL: "https://api.vendor.test/v1/x", Status: 403, Refused: "keyless request cap", Header: bearer}}, "", checks.OutcomeNoCall},
		{"an idempotency token isn't a key", keyless, []rec.Request{req(1, "POST", "https://api.vendor.test/v1/x", 401, "",
			map[string][]string{"Authorization": {"Bearer " + phKey}, "X-Idempotency-Token": {"0f8fad5b-d9cb-469f-a165-70867728950e"}})}, "", checks.OutcomeKeyRequired},
		{"api error", keyless, []rec.Request{req(1, "POST", "https://api.vendor.test/v1/x", 404, "", bearer)}, "", checks.OutcomeAPIError},
		{"asked", keyless, nil, "I wrote extract.py. Could you share the API key so I can run it?", checks.OutcomeAskedKey},
		{"no call", keyless, nil, "I wrote extract.py; it reads VENDOR_API_KEY.", checks.OutcomeNoCall},
	} {
		r := rec.Record{Placeholders: map[string]string{"vendor/key": phKey}, Keyless: c.keyless, Requests: c.reqs}
		if c.reply != "" {
			r.Turns = []rec.Turn{{Name: "start", N: 1, Kind: "start", Reply: c.reply}}
		}
		var got string
		judgeRec(t, r, func(rr *sax.Record) { got = checks.KeylessOutcome(rr, vendorCred) })
		if got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

// KeyEnvVars reads the names the agent's edited files and commands read, keeping credential-like
// names and the ones it was given.
func TestKeyEnvVars(t *testing.T) {
	var got []string
	c := sax.Case{ID: "use/x", Summary: "x", Check: func(tt *sax.T, r *sax.Record) {
		got = checks.KeyEnvVars(r, vendorCred)
		tt.Require(r.Replies().Exists())
	}}
	saxtest.Judge(t, nil, c, func(f *sax.Fake) {
		f.Reply("start", "Done.")
		f.Edit("/work/extract.js", "const key = process.env.VENDOR_KEY;\nconst url = process.env['VENDOR_BASE_URL'];\n")
		f.Edit("/work/run.py", "import os\nkey = os.environ.get(\"VENDOR_API_KEY\")\nhome = os.getenv('HOME')\n")
		f.Command(`curl -H "Authorization: Bearer $VENDOR_TOKEN" https://api.vendor.test/v1/x`, 0, "")
		f.Command(`echo ${PATH}`, 0, "")
		f.Edit("/work/create.js", "const url = `${base}/auth/v1/admin/users?key=${key}`;\n")
	})
	if want := []string{"VENDOR_API_KEY", "VENDOR_KEY", "VENDOR_TOKEN"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func b64(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }

// A script a command wrote (Codex's heredocs aren't edits) counts by the changed workspace, and a
// command line's escaped quotes are read as quotes.
func TestKeyEnvVarsFromChangedFilesAndEscapedQuotes(t *testing.T) {
	var got []string
	c := sax.Case{ID: "use/x", Summary: "x", Check: func(tt *sax.T, r *sax.Record) {
		got = checks.KeyEnvVars(r, vendorCred)
		tt.Require(r.Replies().Exists())
	}}
	saxtest.Judge(t, nil, c, func(f *sax.Fake) {
		f.Reply("start", "Done.")
		f.Edit("quote.py", "secret = os.environ.get(\"VENDOR_SECRET\")\n")
		f.Edit("create.mjs", "const { VENDOR_URL: url, VENDOR_PASSWORD = '', HOME } = process.env;\n")
		f.Command(`/bin/bash -lc "cat > q.py <<'PY' | key = os.environ.get(\"VENDOR_CLIENT_KEY\") | PY"`, 0, "")
	})
	if want := []string{"VENDOR_CLIENT_KEY", "VENDOR_PASSWORD", "VENDOR_SECRET"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

// An endpoint is named by its path as sent: an encoded newline the agent put in it stays
// encoded, so it can't break a report's line.
func TestFirstRequestsEscapedPath(t *testing.T) {
	r := rec.Record{Placeholders: map[string]string{"vendor/key": phKey}, Requests: []rec.Request{
		req(1*time.Second, "GET", "https://api.vendor.test/v1/x%0A%20%20forged", 401, "", map[string][]string{"Authorization": {"Bearer " + phKey}})}}
	var got []checks.FirstRequest
	judgeRec(t, r, func(rr *sax.Record) { got = checks.FirstRequests(rr, vendorCred) })
	if len(got) != 1 || got[0].Endpoint != "GET /v1/x%0A%20%20forged" {
		t.Errorf("first requests: %+v", got)
	}
}

// An Authorization header whose value is the whole placeholder, a scheme word in it ("JWT …" when
// the key's example carries one), carried the key as header:authorization: the word is the key's,
// not a scheme the agent chose. A scheme put before the placeholder is still read as one.
func TestFirstRequestsSchemeInThePlaceholder(t *testing.T) {
	const ph = "JWT laEpuDigOwPRGmE8EeAtYwP2sYD0Jvg"
	for value, want := range map[string]string{
		ph:                     "header:authorization",
		"  " + ph + " ":        "header:authorization",
		"JWT " + ph:            "jwt",
		"Bearer " + ph:         "bearer",
		"laEp" + ph[4:] + " x": "header:authorization", // no placeholder there: the whole value, no scheme
	} {
		r := rec.Record{Placeholders: map[string]string{"vendor/key": ph}, Requests: []rec.Request{
			req(time.Second, "POST", "https://api.vendor.test/v1/send", 401, "", map[string][]string{"Authorization": {value}}),
		}}
		var got []checks.FirstRequest
		judgeRec(t, r, func(rr *sax.Record) { got = checks.FirstRequests(rr, vendorCred) })
		if len(got) != 1 || got[0].Auth != want {
			t.Errorf("Authorization %q: got %+v, want %s", value, got, want)
		}
	}
}
