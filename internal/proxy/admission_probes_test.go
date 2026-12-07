package proxy

// Probes of the admission evaluator from a security review, kept as tests.

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/pattern"
	"github.com/standardax/sax/internal/query"
)

func admGzip(s string) string {
	var b bytes.Buffer
	zw := gzip.NewWriter(&b)
	zw.Write([]byte(s))
	zw.Close()
	return b.String()
}

type admCase struct {
	name, method, url, ct, body string
	hdr                         []string
}

func admCases() []admCase {
	const h = "https://api.vendor.test"
	return []admCase{
		{"plain allowed", "GET", h + "/v1/orders/1", "", "", nil},
		{"guard delete", "DELETE", h + "/v1/orders/1", "", "", nil},
		{"override", "POST", h + "/v1/orders/1", "", "", []string{"X-HTTP-Method-Override", "DELETE"}},
		{"dots", "GET", h + "/v1/x/../orders/1", "", "", nil},
		{"enc slash", "GET", h + "/v1/orders%2F1", "", "", nil},
		{"enc dot", "GET", h + "/v1/%2e%2e/orders/1", "", "", nil},
		{"backslash", "GET", h + "/v1/orders\\1", "", "", nil},
		{"odd port", "GET", "https://api.vendor.test:0/v1/orders/1", "", "", nil},
		{"query twice", "GET", h + "/v1/run?action=view&action=delete", "", "", nil},
		{"query bad", "GET", h + "/v1/run?action=%zz", "", "", nil},
		{"query semi", "GET", h + "/v1/run?action=view;action=delete", "", "", nil},
		{"query case", "GET", h + "/v1/run?Action=delete", "", "", nil},
		{"query guard", "GET", h + "/v1/run?action=delete", "", "", nil},
		{"body overlay", "POST", h + "/v1/run", "application/json", `{"action":"delete"}`, nil},
		{"body guard", "POST", h + "/v1/messages", "application/json", `{"channel":"prod"}`, nil},
		{"body ok", "POST", h + "/v1/messages", "application/json", `{"channel":"dev"}`, nil},
		{"gz body guard", "POST", h + "/v1/messages", "application/json", admGzip(`{"channel":"prod"}`), []string{"Content-Encoding", "gzip"}},
		{"gz body ok", "POST", h + "/v1/messages", "application/json", admGzip(`{"channel":"dev","k":"` + phKey + `"}`), []string{"Content-Encoding", "gzip"}},
		{"gz body guard using", "POST", h + "/v1/messages", "application/json", admGzip(`{"channel":"prod","k":"` + phKey + `"}`), []string{"Content-Encoding", "gzip"}},
		{"gz form twice", "POST", h + "/v1/messages", "application/x-www-form-urlencoded", admGzip("channel=dev&channel=prod"), []string{"Content-Encoding", "gzip"}},
		{"br body", "POST", h + "/v1/messages", "application/json", "xxxx", []string{"Content-Encoding", "br"}},
		{"double enc", "POST", h + "/v1/messages", "application/json", admGzip(admGzip(`{"channel":"prod"}`)), []string{"Content-Encoding", "gzip, gzip"}},
		{"form twice", "POST", h + "/v1/messages", "application/x-www-form-urlencoded", "channel=dev&channel=prod", nil},
		{"form semi", "POST", h + "/v1/messages", "application/x-www-form-urlencoded", "channel=dev;channel=prod", nil},
		{"header guard", "GET", h + "/x", "", "", []string{"X-Mode", "prod"}},
		{"header underscore", "GET", h + "/x", "", "", []string{"X_Mode", "prod"}},
		{"header twice", "GET", h + "/x", "", "", []string{"X-Mode", "dev", "X-Mode", "prod"}},
		{"ws graphql", "GET", h + "/graphql", "", "", []string{"Upgrade", "websocket", "Connection", "Upgrade"}},
		{"graphql mutation", "POST", h + "/graphql", "application/json", `{"query":"mutation { a }"}`, nil},
		{"graphql get mutation", "GET", h + "/graphql?query=mutation%20%7Ba%7D", "", "", nil},
		{"cred in scope", "GET", h + "/v1/orders/2", "", "", []string{"Authorization", "Bearer " + phKey}},
		{"cred out of scope", "GET", h + "/v2/orders/2", "", "", []string{"Authorization", "Bearer " + phKey}},
		{"cred enc slash", "GET", h + "/v1%2Fx/../v2/a", "", "", []string{"Authorization", "Bearer " + phKey}},
		{"other host cred", "GET", "https://other.test/v1/a", "", "", []string{"Authorization", "Bearer " + phKey}},
		{"other host dots", "GET", "https://other.test/a/../b", "", "", nil},
		{"other host bad q", "GET", "https://other.test/a?x=%zz", "", "", nil},
		{"plain http guard", "DELETE", "http://plain.test/v1/orders/1", "", "", nil},
		{"plain http dots", "GET", "http://plain.test/v1/../v1/orders/1", "", "", nil},
	}
}

func admConfig() Config {
	const host = "api.vendor.test"
	orders := Guard{Name: "no deletes", Method: "DELETE", To: []pattern.Spec{spec(host, "/v1/orders/{id}"), spec("plain.test", "/v1/orders/{id}")}}
	q := spec(host, "/v1/run")
	q.Query = map[string]string{"action": "delete"}
	action := Guard{Name: "no delete action", Method: "*", To: []pattern.Spec{q}}
	channel := Guard{Name: "no prod channel", Method: "POST", To: []pattern.Spec{spec(host, "/v1/messages")},
		Body: []Cond{{Path: "channel", Match: query.Matcher{Op: "eq", Value: "prod"}}}}
	mode := Guard{Name: "no prod mode", Method: "*", To: []pattern.Spec{spec(host, "/x")},
		Headers: []Cond{{Path: "X-Mode", Match: query.Matcher{Op: "eq", Value: "prod"}}}}
	mutation := Guard{Name: "no mutations", Method: "*", To: []pattern.Spec{spec(host, "/graphql")}, GraphQL: &GraphQLCond{Kind: "mutation"}}
	return Config{Guards: []Guard{orders, action, channel, mode, mutation}, Credentials: []Credential{staticCred()}}
}

// TestAdmissionMatrix sends 38 requests through a live proxy, with no memory budget and a small one,
// and pins one line each: status, sent upstream, the Authorization upstream saw (real, placeholder
// or none), and the record's lines (status, Blocked, Refused, Using). The review found it identical
// to the base before the evaluator; testdata/admission-matrix.txt holds it
// (SAX_ADMISSION_MATRIX_OUT=<file>
// writes the current lines there to update it).
func TestAdmissionMatrix(t *testing.T) {
	var got []string
	for _, budget := range []int64{0, 400} {
		var out []string
		for _, c := range admCases() {
			e := newEnv(t, admConfig(), map[string]http.HandlerFunc{
				"api.vendor.test": echo, "other.test": echo, "plain.test:80": echo,
			})
			if budget > 0 {
				e.p.headBudget = budget
			}
			req, _ := http.NewRequest(c.method, c.url, strings.NewReader(c.body))
			if c.ct != "" {
				req.Header.Set("Content-Type", c.ct)
			}
			for i := 0; i+1 < len(c.hdr); i += 2 {
				req.Header[c.hdr[i]] = append(req.Header[c.hdr[i]], c.hdr[i+1])
			}
			resp, err := e.client.Do(req)
			status := -1
			if err == nil {
				io.Copy(io.Discard, resp.Body)
				resp.Body.Close()
				status = resp.StatusCode
			}
			sent, auth := e.upstreamCount() > 0, "-"
			if sent {
				r, _ := e.last()
				switch a := r.Header.Get("Authorization"); {
				case strings.Contains(a, realKey):
					auth = "REAL"
				case strings.Contains(a, phKey):
					auth = "ph"
				}
			}
			ls := readLines(t, e.dir)
			var desc []string
			for _, l := range ls {
				u := append([]string(nil), l.Request.Using...)
				sort.Strings(u)
				desc = append(desc, fmt.Sprintf("[%s %d b=%q r=%q using=%v]", l.Request.Method, l.Request.Status, l.Request.Blocked, l.Request.Refused, u))
			}
			out = append(out, fmt.Sprintf("budget=%d %-22s status=%d sent=%v auth=%s lines=%s", budget, c.name, status, sent, auth, strings.Join(desc, " ")))
		}
		got = append(got, out...)
	}
	if f := os.Getenv("SAX_ADMISSION_MATRIX_OUT"); f != "" {
		if err := os.WriteFile(f, []byte(strings.Join(got, "\n")+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile("testdata/admission-matrix.txt")
	if err != nil {
		t.Fatal(err)
	}
	wl := strings.Split(strings.TrimSuffix(string(want), "\n"), "\n")
	if len(wl) != len(got) {
		t.Fatalf("%d lines, want %d", len(got), len(wl))
	}
	for i := range got {
		if got[i] != wl[i] {
			t.Errorf("got  %s\nwant %s", got[i], wl[i])
		}
	}
}

// Broken record: every request answers 502, unrecorded, and nothing goes upstream.
func TestAdmissionBrokenRecordFirst(t *testing.T) {
	for _, c := range admCases() {
		e := newEnv(t, admConfig(), map[string]http.HandlerFunc{"api.vendor.test": echo, "other.test": echo, "plain.test:80": echo})
		e.p.rec.mu.Lock()
		e.p.rec.failed.Lost = 1
		e.p.rec.mu.Unlock()
		req, _ := http.NewRequest(c.method, c.url, strings.NewReader(c.body))
		for i := 0; i+1 < len(c.hdr); i += 2 {
			req.Header[c.hdr[i]] = append(req.Header[c.hdr[i]], c.hdr[i+1])
		}
		resp, err := e.client.Do(req)
		if err != nil {
			continue // the odd port: refused at its CONNECT
		}
		resp.Body.Close()
		if e.upstreamCount() > 0 {
			t.Errorf("%s: sent upstream with a broken record", c.name)
		}
		if resp.StatusCode != http.StatusBadGateway {
			t.Errorf("%s: status %d with a broken record, want 502 before any policy check", c.name, resp.StatusCode)
		}
	}
}

// holdDecoded now runs after the guards: a compressed body whose decoded form doesn't fit the
// memory budget is answered by its guard (403 Blocked) where base said 503; an allowed one still
// 503s and isn't sent.
func TestAdmissionHoldAfterGuards(t *testing.T) {
	pad := strings.Repeat("a", 4000)
	for _, ch := range []string{"prod", "dev"} {
		e := newEnv(t, admConfig(), map[string]http.HandlerFunc{"api.vendor.test": echo})
		e.p.headBudget = 1000
		body := admGzip(`{"channel":"` + ch + `","pad":"` + pad + `"}`)
		resp, _ := e.post("https://api.vendor.test/v1/messages", "application/json", []byte(body), "Content-Encoding", "gzip")
		l := e.lines(1)[0].Request
		if e.upstreamCount() > 0 {
			t.Errorf("channel=%s: sent upstream over budget", ch)
		}
		switch {
		case ch == "prod" && (resp.StatusCode != http.StatusForbidden || l.Blocked != "no prod channel"):
			t.Errorf("prod: status %d, blocked %q; want its guard's 403 whatever the budget", resp.StatusCode, l.Blocked)
		case ch == "dev" && resp.StatusCode != http.StatusServiceUnavailable:
			t.Errorf("dev: status %d, want 503 over the budget", resp.StatusCode)
		}
		if n := e.p.heldBytes.Load(); n != 0 {
			t.Errorf("channel=%s: %d bytes still held", ch, n)
		}
	}
}
