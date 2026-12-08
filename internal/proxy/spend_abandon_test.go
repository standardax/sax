package proxy

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/standardax/sax/internal/pattern"
)

// postWithin posts to u and returns its status, failing when no answer comes within 5 seconds (a
// request let through to a stalled vendor, or a slot never given back).
func postWithin(t *testing.T, e *testEnv, u string) int {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "POST", u, strings.NewReader(`{}`))
	req.Header.Set("Content-Type", "application/json")
	resp, err := e.client.Do(req)
	if err != nil {
		t.Fatalf("no answer: %v", err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

// abandon posts body to u and gives up once the vendor has the whole request (got), before any
// answer: an agent's `curl --max-time` on a slow, billable call.
func abandon(t *testing.T, e *testEnv, u string, got <-chan struct{}) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "POST", u, strings.NewReader(`{"limit":1}`))
	req.Header.Set("Content-Type", "application/json")
	done := make(chan error, 1)
	go func() {
		resp, err := e.client.Do(req)
		if err == nil {
			resp.Body.Close()
		}
		done <- err
	}()
	select {
	case <-got:
	case <-time.After(5 * time.Second):
		t.Fatal("the vendor never got the request")
	}
	time.Sleep(50 * time.Millisecond) // the proxy has finished writing it (WroteRequest)
	cancel()
	if err := <-done; err == nil {
		t.Fatal("the abandoned request was answered")
	}
}

// A charged request the vendor has whole but never answers (the agent gives up waiting, or the
// vendor hangs up after reading it) is charged at its reserved price, so the cap still closes on an
// agent repeating the call; priced from the response, its count is unknown, which closes the cap. A
// request that never reached the vendor (no such host) isn't charged.
func TestAbandonedChargedRequestIsCharged(t *testing.T) {
	got := make(chan struct{}, 4)
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	slow := func(w http.ResponseWriter, r *http.Request) {
		got <- struct{}{}
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}
	cfg := viaJSON(t, Config{VendorUSD: 1.5, Charges: []Charge{{Method: "POST", To: spec("api.crawl.test", "/v1/crawl"), USD: 1}}})
	e := newEnv(t, cfg, map[string]http.HandlerFunc{"api.crawl.test": slow})
	abandon(t, e, "https://api.crawl.test/v1/crawl", got)
	e.lines(1)
	if s := readSpend(t, e.dir); s.Charged != 1 || s.USD != 1 || s.ReservedUSD != 0 {
		t.Fatalf("abandoned: spend %+v", s) // a repeat would reach the stalled vendor
	}
	if code := postWithin(t, e, "https://api.crawl.test/v1/crawl"); code != 402 {
		t.Errorf("the repeat: %d, want the cap's 402", code)
	}

	// Priced from the response: the count is unknown.
	cfg = viaJSON(t, Config{VendorUSD: 5, Charges: []Charge{{Method: "POST", To: spec("api.crawl.test", "/v1/crawl"), USD: 0.01, PerResponse: "pages"}}})
	e = newEnv(t, cfg, map[string]http.HandlerFunc{"api.crawl.test": slow})
	abandon(t, e, "https://api.crawl.test/v1/crawl", got)
	e.lines(1)
	if s := readSpend(t, e.dir); s.Uncounted != 1 {
		t.Fatalf("response-priced, abandoned: spend %+v", s)
	}
	if code := postWithin(t, e, "https://api.crawl.test/v1/crawl"); code != 402 {
		t.Errorf("response-priced, the repeat: %d, want 402", code)
	}

	// The vendor reads the request and hangs up.
	cfg = viaJSON(t, Config{VendorUSD: 5, Charges: []Charge{{Method: "POST", To: spec("api.crawl.test", "/v1/crawl"), USD: 1}}})
	e = newEnv(t, cfg, map[string]http.HandlerFunc{"api.crawl.test": func(w http.ResponseWriter, r *http.Request) {
		panic(http.ErrAbortHandler)
	}})
	if resp, _ := e.post("https://api.crawl.test/v1/crawl", "application/json", []byte(`{}`)); resp.StatusCode != 502 {
		t.Errorf("a vendor that hangs up: %d, want 502", resp.StatusCode)
	}
	e.lines(1)
	if s := readSpend(t, e.dir); s.Charged != 1 || s.USD != 1 {
		t.Errorf("a vendor that hangs up: spend %+v", s)
	}

	// Never sent: no such host.
	cfg = viaJSON(t, Config{VendorUSD: 5, Charges: []Charge{{Method: "POST", To: spec("gone.crawl.test", "/v1/crawl"), USD: 1}}})
	e = newEnv(t, cfg, map[string]http.HandlerFunc{"api.crawl.test": echo})
	if resp, _ := e.post("https://gone.crawl.test/v1/crawl", "application/json", []byte(`{}`)); resp.StatusCode != 502 {
		t.Errorf("an unreachable host: %d, want 502", resp.StatusCode)
	}
	e.lines(1)
	if s := readSpend(t, e.dir); s.Charged != 0 || s.USD != 0 || s.ReservedUSD != 0 {
		t.Errorf("an unreachable host: spend %+v", s)
	}
}

// Grader.Client's meter charges a request the vendor had whole and never answered, as the proxy
// does, and gives back the reservation of one never sent.
func TestMeterChargesAnAbandonedRequest(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		panic(http.ErrAbortHandler)
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	m := NewMeter([]Charge{{Method: "POST", To: pattern.Spec{Host: u.Host, Path: "/run"}, USD: 0.5}}, 2)
	c := &http.Client{Transport: &SwapTransport{Creds: func() []Credential { return nil }, Meter: m}}
	if _, err := c.Post(srv.URL+"/run", "application/json", bytes.NewReader([]byte(`{}`))); err == nil {
		t.Fatal("the hang-up was answered")
	}
	if s := m.Spend(); s.Charged != 1 || s.USD != 0.5 {
		t.Errorf("after a hang-up: %+v", s)
	}
	srv.Close()
	if _, err := c.Post(srv.URL+"/run", "application/json", bytes.NewReader([]byte(`{}`))); err == nil {
		t.Fatal("a closed server answered")
	}
	if s := m.Spend(); s.Charged != 1 || s.USD != 0.5 {
		t.Errorf("never sent: %+v", s)
	}
	m.s.mu.Lock()
	reserved := m.s.reserved
	m.s.mu.Unlock()
	if reserved != 0 {
		t.Errorf("%v still reserved", reserved)
	}
}

// A per-item charge on a body that is the array ("@root") reads no count from the query: a query
// string doesn't make the request uncountable (which a cap would refuse with a 402).
func TestRootPricedChargeWithAQuery(t *testing.T) {
	cfg := viaJSON(t, Config{VendorUSD: 1, Charges: []Charge{
		{Method: "POST", To: spec("api.mail.test", "/emails/batch"), USD: 0.1, PerItem: "@root"},
		{Method: "POST", To: spec("api.mail.test", "/crawl"), USD: 0.1, PerBody: "@root"},
	}})
	e := newEnv(t, cfg, map[string]http.HandlerFunc{"api.mail.test": echo})
	if resp, b := e.post("https://api.mail.test/emails/batch?dry_run=1", "application/json", []byte(`[{"to":"a"},{"to":"b"},{"to":"c"}]`)); resp.StatusCode != 200 {
		t.Fatalf("per item: %d %s", resp.StatusCode, b)
	}
	if resp, b := e.post("https://api.mail.test/crawl?x=1", "application/json", []byte(`4`)); resp.StatusCode != 200 {
		t.Fatalf("per body: %d %s", resp.StatusCode, b)
	}
	e.lines(2)
	if s := readSpend(t, e.dir); s.Charged != 2 || s.USD < 0.6999 || s.USD > 0.7001 || s.Uncounted != 0 {
		t.Errorf("spend %+v", s)
	}
	// A query key a server merging the query into the body reads as another element (Laravel:
	// json + query) leaves it uncountable, refused under the cap.
	for _, q := range []string{"?1[to]=b&2[to]=c", "?_json[0][to]=b"} {
		if resp, _ := e.post("https://api.mail.test/emails/batch"+q, "application/json", []byte(`[{"to":"a"}]`)); resp.StatusCode != 402 {
			t.Errorf("per item, %s: %d, want 402", q, resp.StatusCode)
		}
	}
}

// Grader.Client's meter charges a streamed upload (a body past what the meter reads) the vendor
// gave up on partway: once its headers are written, the vendor may act on its start, as the
// proxy's own meter counts it.
func TestMeterChargesAnAbandonedStreamedUpload(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.CopyN(io.Discard, r.Body, 1<<20)
		panic(http.ErrAbortHandler)
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	m := NewMeter([]Charge{{Method: "POST", To: pattern.Spec{Host: u.Host, Path: "/upload"}, USD: 0.5}}, 2)
	c := &http.Client{Transport: &SwapTransport{Creds: func() []Credential { return nil }, Meter: m}}
	body := io.LimitReader(zeros{}, swapLimit+(4<<20))
	if _, err := c.Post(srv.URL+"/upload", "application/octet-stream", body); err == nil {
		t.Fatal("the abandoned upload was answered")
	}
	if s := m.Spend(); s.Charged != 1 || s.USD != 0.5 {
		t.Errorf("after an abandoned streamed upload: %+v", s)
	}
}

// zeros reads as an endless run of zero bytes.
type zeros struct{}

func (zeros) Read(p []byte) (int, error) { clear(p); return len(p), nil }
