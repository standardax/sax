package proxy

import (
	"io"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/standardax/sax/internal/pattern"
	"github.com/standardax/sax/internal/query"
	"github.com/standardax/sax/internal/rec"
)

// One evaluator: the same requests, through a running proxy holding one guard and through Blocks
// with that guard, get the same answer, and the record says what the evaluator says: allowed, a
// guard's block (Blocked), or sax's own refusal (Refused: a path, query, query key, header or
// body read two ways). Blocks' answer is true exactly when the proxy didn't send the request on.
func TestAdmissionSharedByProxyAndBlocks(t *testing.T) {
	const host = "api.vendor.test"
	orders := Guard{Name: "no deletes", Method: "DELETE", To: []pattern.Spec{spec(host, "/v1/orders/{id}")}}
	q := spec(host, "/v1/run")
	q.Query = map[string]string{"action": "delete"}
	action := Guard{Name: "no delete action", Method: "*", To: []pattern.Spec{q}}
	channel := Guard{Name: "no prod channel", Method: "POST", To: []pattern.Spec{spec(host, "/v1/messages")},
		Body: []Cond{{Path: "channel", Match: query.Matcher{Op: "eq", Value: "prod"}}}}
	mode := Guard{Name: "no prod mode", Method: "*", To: []pattern.Spec{spec(host, "/*")},
		Headers: []Cond{{Path: "X-Mode", Match: query.Matcher{Op: "eq", Value: "prod"}}}}
	mutation := Guard{Name: "no mutations", Method: "POST", To: []pattern.Spec{spec(host, "/graphql")}, GraphQL: &GraphQLCond{Kind: "mutation"}}
	for _, c := range []struct {
		name        string
		g           Guard
		method, url string
		ct, body    string
		hdr         []string
		blocked     string
		refused     string
	}{
		{"allowed", orders, "GET", "/v1/orders/1", "", "", nil, "", ""},
		{"guard", orders, "DELETE", "/v1/orders/1", "", "", nil, "no deletes", ""},
		{"method override", orders, "POST", "/v1/orders/1", "", "", []string{"X-HTTP-Method-Override", "DELETE"}, "no deletes", ""},
		{"dot segment", orders, "GET", "/v1/x/../orders/1", "", "", nil, "", rec.RefusedPath},
		{"encoded slash", orders, "GET", "/v1/orders%2F1", "", "", nil, "", rec.RefusedPath},
		{"other host's dots", orders, "GET", "/v1/x/../y", "", "", nil, "", rec.RefusedPath},
		{"query twice", action, "GET", "/v1/run?action=view&action=delete", "", "", nil, "", rec.RefusedQuery},
		{"query unparsable", action, "GET", "/v1/run?action=%zz", "", "", nil, "", rec.RefusedQuery},
		{"query key case", action, "GET", "/v1/run?Action=delete", "", "", nil, "", rec.RefusedQuery},
		{"query allowed", action, "GET", "/v1/run?action=view", "", "", nil, "", ""},
		{"query guard", action, "GET", "/v1/run?action=delete", "", "", nil, "no delete action", ""},
		{"body overlay", action, "POST", "/v1/run", "application/json", `{"action":"delete"}`, nil, "no delete action", ""},
		{"body guard", channel, "POST", "/v1/messages", "application/json", `{"channel":"prod"}`, nil, "no prod channel", ""},
		{"body allowed", channel, "POST", "/v1/messages", "application/json", `{"channel":"dev"}`, nil, "", ""},
		{"form twice", channel, "POST", "/v1/messages", "application/x-www-form-urlencoded", "channel=dev&channel=prod", nil, "", rec.RefusedBody},
		{"header guard", mode, "GET", "/x", "", "", []string{"X-Mode", "prod"}, "no prod mode", ""},
		{"header underscore", mode, "GET", "/x", "", "", []string{"X_Mode", "prod"}, "", rec.RefusedHeader},
		{"websocket", mutation, "GET", "/graphql", "", "", []string{"Upgrade", "websocket", "Connection", "Upgrade"}, "no mutations", ""},
		{"graphql allowed", mutation, "POST", "/graphql", "application/json", `{"query":"query { a }"}`, nil, "", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			build := func() *http.Request {
				req, _ := http.NewRequest(c.method, "https://"+host+c.url, strings.NewReader(c.body))
				if c.ct != "" {
					req.Header.Set("Content-Type", c.ct)
				}
				for i := 0; i+1 < len(c.hdr); i += 2 {
					req.Header[c.hdr[i]] = append(req.Header[c.hdr[i]], c.hdr[i+1])
				}
				return req
			}
			blocks, err := Blocks(c.g, build())
			if err != nil {
				t.Fatal(err)
			}
			e := newEnv(t, Config{Guards: []Guard{c.g}}, map[string]http.HandlerFunc{host: func(w http.ResponseWriter, r *http.Request) {
				io.WriteString(w, "ok")
			}})
			resp, _ := e.do(build())
			l := e.lines(1)[0].Request
			sent := e.upstreamCount() > 0
			if l.Blocked != c.blocked || l.Refused != c.refused {
				t.Errorf("recorded blocked %q refused %q (status %d), want blocked %q refused %q", l.Blocked, l.Refused, resp.StatusCode, c.blocked, c.refused)
			}
			if blocks == sent || (resp.StatusCode == http.StatusForbidden) == sent {
				t.Errorf("Blocks %v, the proxy sent it %v (status %d)", blocks, sent, resp.StatusCode)
			}
		})
	}
}

// The evaluator is pure: a policy answers the same request the same way however often it's asked,
// and a Proxy built by hand (no New) gathers its policy on first use.
func TestAdmissionDeterministic(t *testing.T) {
	g := Guard{Name: "no deletes", Method: "DELETE", To: []pattern.Spec{spec("api.vendor.test", "/v1/orders/{id}")}}
	pol := newPolicy(&Config{Guards: []Guard{g}})
	u, _ := url.Parse("https://api.vendor.test/v1/orders/1")
	r, _ := http.NewRequest("DELETE", u.String(), nil)
	for i := 0; i < 3; i++ {
		a := pol.admission(admitIn{r: r, target: "api.vendor.test:443", host: "api.vendor.test", u: u, q: u.Query(), header: http.Header{}, complete: true})
		if a.refusal == nil || a.refusal.Blocked != "no deletes" || !a.refusal.guards || !a.built {
			t.Fatalf("try %d: %+v", i, a.refusal)
		}
	}
	p := &Proxy{cfg: Config{Guards: []Guard{g}}}
	if !p.policy().guardsHost("api.vendor.test") || p.policy() != p.policy() {
		t.Error("a hand-built Proxy's policy")
	}
	// Its first requests can arrive together: one policy, gathered once (-race checks the write).
	q := &Proxy{cfg: Config{Guards: []Guard{g}}}
	got := make([]*policy, 8)
	var wg sync.WaitGroup
	for i := range got {
		wg.Add(1)
		go func() { defer wg.Done(); got[i] = q.policy() }()
	}
	wg.Wait()
	for _, x := range got {
		if x != got[0] || x == nil {
			t.Fatal("concurrent first use gathered more than one policy")
		}
	}
	bad := admitIn{r: r, target: "api.vendor.test:99999", host: "api.vendor.test", u: u, q: u.Query(), header: http.Header{}}
	if a := pol.admission(bad); a.refusal == nil || a.refusal.status != http.StatusBadRequest || a.built {
		t.Errorf("an odd port: %+v", a)
	}
}

// Blocks compiles a copy of its guard: callers may evaluate one guard from many goroutines (a
// parallel test), and its matchers (Body, Headers, a pattern's QueryMatch and its Excepts', any
// nested Of) stay as the caller wrote them (-race checks the writes).
func TestBlocksConcurrentOnOneGuard(t *testing.T) {
	re := query.Matcher{Op: "regex", Value: "^del"}
	q := spec("api.vendor.test", "/v1/run")
	q.QueryMatch = map[string]query.Matcher{"action": {Op: "any_of", Of: []query.Matcher{re}}}
	ex := spec("api.vendor.test", "/v1/run")
	ex.QueryMatch = map[string]query.Matcher{"dry": {Op: "regex", Value: "^yes$"}}
	q.Except = []pattern.Spec{ex}
	g := Guard{Name: "no delete", Method: "*", To: []pattern.Spec{q},
		Headers: []Cond{{Path: "X-Mode", Match: query.Matcher{Op: "not", Of: []query.Matcher{{Op: "regex", Value: "^safe$"}}}}}}
	urls := map[string]bool{
		"https://api.vendor.test/v1/run?action=delete":         true,
		"https://api.vendor.test/v1/run?action=view":           false,
		"https://api.vendor.test/v1/run?action=delete&dry=yes": false,
	}
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		for u, want := range urls {
			wg.Add(1)
			go func() {
				defer wg.Done()
				r, _ := http.NewRequest("GET", u, nil)
				r.Header.Set("X-Mode", "live")
				got, err := Blocks(g, r)
				if err != nil || got != want {
					t.Errorf("%s: %v, %v; want %v", u, got, err, want)
				}
			}()
		}
	}
	wg.Wait()
	if !reflect.DeepEqual(g.To[0].QueryMatch["action"], query.Matcher{Op: "any_of", Of: []query.Matcher{re}}) ||
		!reflect.DeepEqual(g.Headers[0].Match.Of[0], query.Matcher{Op: "regex", Value: "^safe$"}) {
		t.Error("Blocks wrote compiled matchers into the caller's guard")
	}
}
