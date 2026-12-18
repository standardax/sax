package proxy

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/standardax/sax/internal/pattern"
	"github.com/standardax/sax/internal/rec"
)

// newSpender is the proxy's one spender, without GradeVendorUSD.
func newSpender(cfg Config) *spender {
	return newSpending(cfg, &hostReader{file: cfg.HostSpendFile}).agent
}

func readSpend(t *testing.T, dir string) Spend {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, SpendFile))
	if err != nil {
		t.Fatal(err)
	}
	var s Spend
	if err := json.Unmarshal(b, &s); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestVendorSpendCap(t *testing.T) {
	cfg := viaJSON(t, Config{VendorUSD: 0.05, Charges: []Charge{
		{Method: "POST", To: spec("api.mail.test", "/emails/*"), USD: 0.01},
		{Method: "POST", To: spec("api.mail.test", "/emails/batch"), USD: 0.01, PerItem: "@root"},
		{Method: "POST", To: spec("api.mail.test", "/broadcasts"), USD: 0.01, PerItem: "audience.members"},
	}})
	e := newEnv(t, cfg, map[string]http.HandlerFunc{"api.mail.test": func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "fail") {
			http.Error(w, `{"error":"bad"}`, 422)
			return
		}
		echo(w, r)
	}})
	if s := readSpend(t, e.dir); s.USD != 0 || s.CapUSD != 0.05 {
		t.Fatalf("before any request: %+v", s)
	}
	steps := []struct {
		path, body string
		status     int
	}{
		{"/emails/one", `{"to":"a"}`, 200},                             // 0.01
		{"/emails/batch", `[{"to":"a"},{"to":"b"},{"to":"c"}]`, 200},   // 0.03 per item, the most specific charge
		{"/emails/fail", `{"to":"a"}`, 422},                            // refused upstream: not charged
		{"/emails/batch", `[{"to":"a"},{"to":"b"}]`, 402},              // 0.06 would pass the cap
		{"/emails/two", `{"to":"a"}`, 200},                             // 0.05 exactly: allowed
		{"/emails/three", `{"to":"a"}`, 402},                           // over
		{"/other", `{}`, 200},                                          // no charge
		{"/broadcasts", `{"audience":{"members":[1,2,3,4,5,6]}}`, 402}, // a nested batch
	}
	for i, s := range steps {
		resp, body := e.post("https://api.mail.test"+s.path, "application/json", []byte(s.body))
		if resp.StatusCode != s.status {
			t.Fatalf("step %d %s: %d %s, want %d", i, s.path, resp.StatusCode, body, s.status)
		}
		if s.status == 402 && (string(body) != rec.SpendCapBody) {
			t.Errorf("the cap's refusal: %s", body)
		}
	}
	ls := e.lines(len(steps))
	if stop(ls[3].Request) != rec.RefusedSpendCap || ls[3].Request.Status != 402 || stop(ls[0].Request) != "" {
		t.Errorf("lines: %+v / %+v", ls[3].Request, ls[0].Request)
	}
	s := readSpend(t, e.dir)
	if s.Charged != 3 || s.Blocked != 3 || s.USD < 0.0499 || s.USD > 0.0501 {
		t.Errorf("spend %+v", s)
	}
}

// Without a cap, charges are counted and nothing is refused; a body a per-item charge can't read
// is refused only under a cap, and without one marks the spend uncounted.
func TestChargesWithoutACap(t *testing.T) {
	cfg := viaJSON(t, Config{Charges: []Charge{{To: spec("api.mail.test", "/batch"), USD: 1, PerItem: "items"}}})
	e := newEnv(t, cfg, map[string]http.HandlerFunc{"api.mail.test": echo})
	for i := 0; i < 3; i++ {
		if resp, _ := e.post("https://api.mail.test/batch", "application/json", []byte(`{"items":[1,2]}`)); resp.StatusCode != 200 {
			t.Fatalf("refused without a cap: %d", resp.StatusCode)
		}
	}
	if resp, _ := e.post("https://api.mail.test/batch", "application/json", []byte(`{"items":[1]}`), "Content-Encoding", "br"); resp.StatusCode != 200 {
		t.Errorf("an unreadable body without a cap: %d", resp.StatusCode)
	}
	if resp, _ := e.post("https://api.mail.test/batch", "application/json", []byte(`{"other":1}`)); resp.StatusCode != 200 {
		t.Errorf("a body without the array, without a cap: %d", resp.StatusCode)
	}
	e.lines(5) // a request is settled as its line is written
	// The unreadable body and the one without the array couldn't be counted: each is charged what
	// it can count ($0, then $1) and marks the spend uncounted, as several candidates do.
	if s := readSpend(t, e.dir); s.USD != 7 || s.Charged != 5 || s.Blocked != 0 || s.Uncounted != 2 {
		t.Errorf("spend %+v", s)
	}
	capped := viaJSON(t, Config{VendorUSD: 100, Charges: cfg.Charges})
	e = newEnv(t, capped, map[string]http.HandlerFunc{"api.mail.test": echo})
	if resp, _ := e.post("https://api.mail.test/batch", "application/json", []byte(`{"items":[1]}`), "Content-Encoding", "br"); resp.StatusCode != 402 {
		t.Errorf("an uncountable body under a cap: %d", resp.StatusCode)
	}
	if resp, _ := e.post("https://api.mail.test/batch", "application/x-protobuf", []byte("\x0a\x02\x08\x01")); resp.StatusCode != 402 {
		t.Errorf("a body without the array under a cap: %d", resp.StatusCode)
	}
	if resp, _ := e.post("https://api.mail.test/batch", "application/json", []byte(`{"items":[1,2]}`)); resp.StatusCode != 200 {
		t.Errorf("a countable body under a cap: %d", resp.StatusCode)
	}
}

// A charge priced by a number in the request body (a crawl's limit) is known before the call: the
// cap refuses the request that would pass it, and lets through one that reaches it exactly. A body
// without a number there, or with a negative one, can't be counted: refused under a cap, paid once
// without one. A form body's number (a string) counts.
func TestBodyPricedCharges(t *testing.T) {
	charges := []Charge{{Method: "POST", To: spec("api.crawl.test", "/crawl"), USD: 0.01, PerBody: "limit", Unit: "pages"}}
	sent := 0
	e := newEnv(t, viaJSON(t, Config{VendorUSD: 0.25, Charges: charges}), map[string]http.HandlerFunc{"api.crawl.test": func(w http.ResponseWriter, r *http.Request) {
		sent++
		echo(w, r)
	}})
	steps := []struct {
		ct, body string
		status   int
	}{
		{"application/json", `{"url":"x","limit":10}`, 200},    // $0.10
		{"application/json", `{"url":"x","limit":20}`, 402},    // $0.30 would pass the cap: never sent
		{"application/x-www-form-urlencoded", "limit=15", 200}, // $0.25 exactly
		{"application/json", `{"url":"x","limit":1}`, 402},     // over
		{"application/json", `{"url":"x"}`, 402},               // no number: uncountable under a cap
		{"application/json", `{"limit":-3}`, 402},              // a negative number: uncountable
	}
	for i, st := range steps {
		if resp, body := e.post("https://api.crawl.test/crawl", st.ct, []byte(st.body)); resp.StatusCode != st.status {
			t.Fatalf("step %d: %d %s, want %d", i, resp.StatusCode, body, st.status)
		}
	}
	ls := e.lines(len(steps))
	if stop(ls[1].Request) != rec.RefusedSpendCap || stop(ls[0].Request) != "" {
		t.Errorf("lines: %+v / %+v", ls[1].Request, ls[0].Request)
	}
	if s := readSpend(t, e.dir); sent != 2 || s.Charged != 2 || s.Blocked != 4 || s.USD < 0.2499 || s.USD > 0.2501 {
		t.Errorf("sent %d, spend %+v", sent, s)
	}

	e = newEnv(t, viaJSON(t, Config{Charges: charges}), map[string]http.HandlerFunc{"api.crawl.test": echo})
	for _, body := range []string{`{"limit":100}`, `{"url":"x"}`} {
		if resp, _ := e.post("https://api.crawl.test/crawl", "application/json", []byte(body)); resp.StatusCode != 200 {
			t.Fatalf("refused without a cap: %d", resp.StatusCode)
		}
	}
	e.lines(2)
	if s := readSpend(t, e.dir); s.Charged != 2 || s.USD < 1.0099 || s.USD > 1.0101 {
		t.Errorf("without a cap: %+v", s)
	}
	// A number whose cost overflows is uncountable, never an infinite spend.
	s := &spender{}
	big := Charge{To: spec("api.crawl.test", "/crawl"), USD: 10, PerBody: "limit"}
	gr := guardReq{header: http.Header{"Content-Type": {"application/json"}}, body: []byte(`{"limit": 1e308}`), bodyOK: true}
	if c, ok := s.cost(big, gr); ok || c != 10 {
		t.Errorf("an overflowing cost: %v %v", c, ok)
	}
	if err := (&Config{OutDir: t.TempDir(), Charges: []Charge{{To: spec("a.test", "/x"), PerBody: "a", PerItem: "b"}}}).Validate(); err == nil {
		t.Error("per_body and per_item accepted")
	}
}

func TestChargeConfig(t *testing.T) {
	for _, c := range []Config{
		{OutDir: "x", VendorUSD: 5},
		{OutDir: "x", VendorUSD: -1, Charges: []Charge{{To: pattern.Spec{Host: "h"}, USD: 1}}},
		{OutDir: "x", Charges: []Charge{{USD: 1}}},
		{OutDir: "x", Charges: []Charge{{To: pattern.Spec{Host: "h"}, USD: -1}}},
	} {
		if err := c.Validate(); err == nil {
			t.Errorf("config %+v accepted", c)
		}
	}
}

// A charge priced from the response counts the number at its path in a 2xx response's JSON (a
// page count), after the vendor answered: the cap stops the calls after the one that passed it,
// never that one. A response whose count can't be read is uncounted, and under a cap closes it.
func TestResponsePricedCharges(t *testing.T) {
	cfg := viaJSON(t, Config{VendorUSD: 0.25, Charges: []Charge{
		{Method: "POST", To: spec("api.docs.test", "/parse"), USD: 0.01, PerResponse: "usage.num_pages", Unit: "pages"},
	}})
	pages := []string{`{"usage":{"num_pages":10}}`, `{"usage":{"num_pages":20}}`}
	n := 0
	e := newEnv(t, cfg, map[string]http.HandlerFunc{"api.docs.test": func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if n < len(pages) {
			io.WriteString(w, pages[n])
		} else {
			io.WriteString(w, `{"usage":{}}`)
		}
		n++
	}})
	for i, want := range []int{200, 200, 402} {
		resp, body := e.post("https://api.docs.test/parse", "application/json", []byte(`{}`))
		if resp.StatusCode != want {
			t.Fatalf("call %d: %d %s, want %d", i, resp.StatusCode, body, want)
		}
		if i < len(pages) && string(body) != pages[i] {
			t.Errorf("call %d: the agent got %q", i, body)
		}
	}
	// $0.10, then $0.20: the second passed the cap of $0.25 and was charged; the third was refused.
	if s := readSpend(t, e.dir); s.Charged != 2 || s.Blocked != 1 || s.USD < 0.2999 || s.USD > 0.3001 {
		t.Errorf("spend %+v", s)
	}

	// Without a count, under a cap, the spend is unknown: later charged calls are refused.
	cfg = viaJSON(t, Config{VendorUSD: 5, Charges: []Charge{{Method: "POST", To: spec("api.docs.test", "/parse"), USD: 0.01, PerResponse: "usage.num_pages"}}})
	e = newEnv(t, cfg, map[string]http.HandlerFunc{"api.docs.test": func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"pages":"?"}`)
	}})
	for i, want := range []int{200, 402} {
		if resp, _ := e.post("https://api.docs.test/parse", "application/json", []byte(`{}`)); resp.StatusCode != want {
			t.Fatalf("uncounted call %d: %d, want %d", i, resp.StatusCode, want)
		}
	}
	if s := readSpend(t, e.dir); s.Uncounted != 1 || s.Blocked != 1 || s.USD != 0 {
		t.Errorf("uncounted spend %+v", s)
	}
	if err := (&Config{OutDir: t.TempDir(), Charges: []Charge{{To: spec("a.test", "/x"), PerItem: "a", PerResponse: "b"}}}).Validate(); err == nil || !strings.Contains(err.Error(), "one of per_item, per_body and per_response") {
		t.Errorf("per_item and per_response: %v", err)
	}
}

// A Meter counts charges on the host as the proxy does: Grader.Client's requests are spend too,
// refused with the proxy's 402 past its cap and never sent.
func TestSwapTransportMeter(t *testing.T) {
	sent := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sent++
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"usage":{"num_pages":3}}`)
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	m := NewMeter([]Charge{{Method: "POST", To: pattern.Spec{Host: u.Host, Path: "/batch"}, USD: 0.5, PerItem: "items"},
		{Method: "POST", To: pattern.Spec{Host: u.Host, Path: "/parse"}, USD: 0.1, PerResponse: "usage.num_pages"}}, 1.5)
	c := &http.Client{Transport: &SwapTransport{Creds: func() []Credential { return nil }, Meter: m}}
	for i, step := range []struct {
		path, body string
		want       int
	}{{"/batch", `{"items":[1,2]}`, 200}, {"/parse", `{}`, 200}, {"/batch", `{"items":[1]}`, 402}, {"/other", `{}`, 200}} {
		resp, err := c.Post(srv.URL+step.path, "application/json", strings.NewReader(step.body))
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != step.want {
			t.Fatalf("step %d: %d %s, want %d", i, resp.StatusCode, b, step.want)
		}
	}
	if s := m.Spend(); sent != 3 || s.Charged != 2 || s.Blocked != 1 || s.USD < 1.2999 || s.USD > 1.3001 {
		t.Errorf("sent %d, spend %+v", sent, s)
	}
}

// Under a cap, response-priced requests go one at a time: two sent together can't both pass the
// cap, since the second waits for the first's count.
func TestResponsePricedOneAtATime(t *testing.T) {
	cfg := viaJSON(t, Config{VendorUSD: 0.15, Charges: []Charge{{Method: "POST", To: spec("api.docs.test", "/parse"), USD: 0.01, PerResponse: "pages"}}})
	var mu sync.Mutex
	inflight, most := 0, 0
	e := newEnv(t, cfg, map[string]http.HandlerFunc{"api.docs.test": func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		inflight++
		if inflight > most {
			most = inflight
		}
		mu.Unlock()
		time.Sleep(50 * time.Millisecond)
		mu.Lock()
		inflight--
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"pages": 10}`)
	}})
	var wg sync.WaitGroup
	codes := make([]int, 4)
	for i := range codes {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			resp, _ := e.post("https://api.docs.test/parse", "application/json", []byte(`{}`))
			codes[i] = resp.StatusCode
		}(i)
	}
	wg.Wait()
	ok := 0
	for _, c := range codes {
		if c == 200 {
			ok++
		}
	}
	// $0.10 each: the first is under the cap, the second passes it, the rest are refused.
	if most != 1 || ok != 2 {
		t.Errorf("at most %d at once, %d answered: %v", most, ok, codes)
	}
	if s := readSpend(t, e.dir); s.Charged != 2 || s.Blocked != 2 {
		t.Errorf("spend %+v", s)
	}
}

// A response-priced request waiting its turn under a cap gives up when its context ends (the
// agent left, the proxy shuts down), uncounted: nothing was sent or refused.
func TestResponsePricedWaitEndsWithTheRequest(t *testing.T) {
	s := newSpender(Config{OutDir: t.TempDir(), VendorUSD: 1, Charges: []Charge{{Method: "POST", To: spec("api.docs.test", "/parse"), USD: 0.01, PerResponse: "pages"}}})
	u, _ := url.Parse("https://api.docs.test/parse")
	settle, ok := s.charge(guardReq{method: "POST", host: "api.docs.test", u: u, q: url.Values{}, header: http.Header{}, ctx: context.Background()})
	if !ok {
		t.Fatal("the first request was refused")
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan bool, 1)
	go func() {
		_, ok := s.charge(guardReq{method: "POST", host: "api.docs.test", u: u, q: url.Values{}, header: http.Header{}, ctx: ctx})
		done <- ok
	}()
	time.Sleep(20 * time.Millisecond)
	cancel()
	select {
	case ok := <-done:
		if ok {
			t.Error("a canceled request was let through")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the waiting request didn't end with its context")
	}
	settle(nil, false)
	if sp := readSpend(t, s.file.dir); sp.Blocked != 0 {
		t.Errorf("a canceled request counted as refused: %+v", sp)
	}
}

// A paid 2xx the proxy then refuses to deliver (a body it can't read in a credential's scope) is
// still charged: the vendor served it. Priced from the response, the count it can't read leaves
// the spend unknown, which closes the cap.
func TestUndeliveredResponseIsCharged(t *testing.T) {
	br := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Encoding", "br")
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte("\x0b\x02\x80{}\x03"))
	}
	cfg := Config{Credentials: []Credential{staticCred()}, VendorUSD: 2,
		Charges: []Charge{{Method: "POST", To: spec("api.vendor.test", "/v1/orders"), USD: 1}}}
	e := newEnv(t, cfg, map[string]http.HandlerFunc{"api.vendor.test": br})
	for i, want := range []int{502, 502, 402} {
		if resp, _ := e.post("https://api.vendor.test/v1/orders", "application/json", []byte(`{}`), "Authorization", "Bearer "+phKey); resp.StatusCode != want {
			t.Fatalf("call %d: %d, want %d", i, resp.StatusCode, want)
		}
	}
	if s := readSpend(t, e.dir); s.Charged != 2 || s.USD != 2 || e.upstreamCount() != 2 {
		t.Errorf("spend %+v, upstream %d", s, e.upstreamCount())
	}

	cfg = Config{Credentials: []Credential{staticCred()}, VendorUSD: 5,
		Charges: []Charge{{Method: "POST", To: spec("api.vendor.test", "/v1/parse"), USD: 0.01, PerResponse: "pages"}}}
	e = newEnv(t, cfg, map[string]http.HandlerFunc{"api.vendor.test": br})
	for i, want := range []int{502, 402} {
		if resp, _ := e.post("https://api.vendor.test/v1/parse", "application/json", []byte(`{}`), "Authorization", "Bearer "+phKey); resp.StatusCode != want {
			t.Fatalf("priced call %d: %d, want %d", i, resp.StatusCode, want)
		}
	}
	if s := readSpend(t, e.dir); s.Uncounted != 1 || s.Blocked != 1 {
		t.Errorf("priced spend %+v", s)
	}
}

// A per-response count whose price overflows is uncounted (closing the cap), and spend.json keeps
// its last good content rather than going empty.
func TestResponsePricedOverflow(t *testing.T) {
	cfg := viaJSON(t, Config{VendorUSD: 5, Charges: []Charge{{Method: "POST", To: spec("api.docs.test", "/parse"), USD: 10, PerResponse: "pages"}}})
	e := newEnv(t, cfg, map[string]http.HandlerFunc{"api.docs.test": func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"pages":1e308}`)
	}})
	for i, want := range []int{200, 402} {
		if resp, _ := e.post("https://api.docs.test/parse", "application/json", []byte(`{}`)); resp.StatusCode != want {
			t.Fatalf("call %d: %d, want %d", i, resp.StatusCode, want)
		}
	}
	if s := readSpend(t, e.dir); s.Uncounted != 1 || s.Blocked != 1 || math.IsInf(s.USD, 0) {
		t.Errorf("spend %+v", s)
	}
}

// The proxy and Grader.Client's Meter share one cap (HostSpendFile, Meter.SharedWith): what one
// side spent or holds is out of the other's reach, both ways, and either side refuses when it
// can't read the other.
func TestSharedVendorCap(t *testing.T) {
	hostFile := filepath.Join(t.TempDir(), "host-spend.json")
	cfg := viaJSON(t, Config{VendorUSD: 1, HostSpendFile: hostFile,
		Charges: []Charge{{Method: "POST", To: spec("api.mail.test", "/send"), USD: 0.4}}})
	e := newEnv(t, cfg, map[string]http.HandlerFunc{"api.mail.test": func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{}`)
	}})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, `{}`) }))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	m := NewMeter([]Charge{{Method: "POST", To: pattern.Spec{Host: u.Host, Path: "/send"}, USD: 0.4}}, 1)
	posted := 0
	m.SharedWith(func() (Spend, error) {
		var s Spend
		b, err := os.ReadFile(filepath.Join(e.dir, SpendFile))
		if err == nil {
			err = json.Unmarshal(b, &s)
		}
		return s, err
	}, func(h HostSpend) error {
		posted++
		b, _ := json.Marshal(h)
		return os.WriteFile(hostFile, b, 0o600)
	})
	c := &http.Client{Transport: &SwapTransport{Creds: func() []Credential { return nil }, Meter: m}}
	host := func() int {
		resp, err := c.Post(srv.URL+"/send", "application/json", strings.NewReader(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	agent := func() int {
		resp, _ := e.post("https://api.mail.test/send", "application/json", []byte(`{}`))
		return resp.StatusCode
	}
	// $0.40 each: the host's first, the agent's, then neither side gets a third.
	if got := host(); got != 200 {
		t.Fatalf("host's first: %d", got)
	}
	if got := agent(); got != 200 {
		t.Fatalf("agent's first: %d", got)
	}
	if got := agent(); got != 402 {
		t.Fatalf("the agent passed the shared cap: %d", got)
	}
	if got := host(); got != 402 {
		t.Fatalf("the host passed the shared cap: %d", got)
	}
	if s := m.Spend(); s.Charged != 1 || s.Blocked != 1 || posted == 0 {
		t.Errorf("meter %+v, posted %d", s, posted)
	}

	// A host file that can't be read refuses the proxy's charges, and so does one gone after it was
	// seen (being replaced); one never written is nothing spent.
	os.WriteFile(hostFile, []byte(`{"usd":`), 0o600)
	sp := newSpender(Config{VendorUSD: 10, HostSpendFile: hostFile, Charges: cfg.Charges})
	if sp.reserve(0.4) {
		t.Error("an unreadable host spend was taken as none")
	}
	os.Remove(hostFile)
	if sp.reserve(0.4) {
		t.Error("a host file gone after it was seen was taken as nothing spent")
	}
	if fresh := newSpender(Config{VendorUSD: 10, HostSpendFile: hostFile, Charges: cfg.Charges}); !fresh.reserve(0.4) {
		t.Error("no host spend refused a charge")
	}
	// A proxy spend that can't be read (or is uncounted), or a post that fails, refuses the host's.
	for name, share := range map[string]func(*Meter){
		"unreadable": func(m *Meter) {
			m.SharedWith(func() (Spend, error) { return Spend{}, errors.New("gone") }, func(HostSpend) error { return nil })
		},
		"uncounted": func(m *Meter) {
			m.SharedWith(func() (Spend, error) { return Spend{Uncounted: 1}, nil }, func(HostSpend) error { return nil })
		},
		"post fails": func(m *Meter) {
			m.SharedWith(func() (Spend, error) { return Spend{}, nil }, func(HostSpend) error { return errors.New("no") })
		},
	} {
		m := NewMeter(cfg.Charges, 10)
		share(m)
		if m.s.reserve(0.4) {
			t.Errorf("%s: the host charged", name)
		}
		if m.s.reserved != 0 {
			t.Errorf("%s: %v left reserved", name, m.s.reserved)
		}
	}
}

// Charges racing on both sides for the last of a shared cap never pass it together: each side
// posts what it holds before it reads the other's.
func TestSharedVendorCapRace(t *testing.T) {
	dir := t.TempDir()
	hostFile := filepath.Join(dir, "host-spend.json")
	charges := []Charge{{Method: "POST", To: spec("api.mail.test", "/send"), USD: 0.1}}
	for round := 0; round < 20; round++ {
		os.Remove(hostFile)
		out := t.TempDir()
		p := newSpender(Config{VendorUSD: 1, OutDir: out, HostSpendFile: hostFile, Charges: charges})
		m := NewMeter(charges, 1)
		m.SharedWith(func() (Spend, error) {
			var s Spend
			b, err := os.ReadFile(filepath.Join(out, SpendFile))
			if err == nil {
				err = json.Unmarshal(b, &s)
			}
			return s, err
		}, func(h HostSpend) error {
			b, _ := json.Marshal(h)
			tmp := hostFile + ".tmp"
			if err := os.WriteFile(tmp, b, 0o600); err != nil {
				return err
			}
			return os.Rename(tmp, hostFile)
		})
		var wg sync.WaitGroup
		var mu sync.Mutex
		total := 0.0
		for i := 0; i < 30; i++ {
			s := p
			if i%2 == 1 {
				s = m.s
			}
			wg.Add(1)
			go func() {
				defer wg.Done()
				if s.reserve(0.1) {
					s.settle(0.1, true)
					mu.Lock()
					total += 0.1
					mu.Unlock()
				}
			}()
		}
		wg.Wait()
		if total > 1+1e-9 {
			t.Fatalf("round %d: $%.2f charged under a $1 cap", round, total)
		}
	}
}

// A per-response charge on an event stream doesn't hold the stream up to read a count: the agent
// gets the first event while the stream is still open, and the response is uncounted.
func TestPerResponseStreamNotHeld(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	cfg := viaJSON(t, Config{VendorUSD: 5, Charges: []Charge{{Method: "POST", To: spec("api.docs.test", "/parse"), USD: 0.01, PerResponse: "usage.num_pages"}}})
	e := newEnv(t, cfg, map[string]http.HandlerFunc{"api.docs.test": func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "data: first\n\n")
		w.(http.Flusher).Flush()
		<-release
	}})
	req, _ := http.NewRequest("POST", "https://api.docs.test/parse", strings.NewReader(`{}`))
	req.Header.Set("Content-Type", "application/json")
	got := make(chan string, 1)
	go func() {
		resp, err := e.client.Do(req)
		if err != nil {
			got <- err.Error()
			return
		}
		defer resp.Body.Close()
		line, _ := bufio.NewReader(resp.Body).ReadString('\n')
		got <- line
	}()
	select {
	case line := <-got:
		if line != "data: first\n" {
			t.Errorf("got %q", line)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the stream was held up")
	}
}

// Reading the cap's other side (the host's file, which may be retried with sleeps) doesn't hold
// the spender's lock: a request refused meanwhile isn't held up by it.
func TestPeerReadOutsideTheLock(t *testing.T) {
	s := newSpender(Config{OutDir: t.TempDir(), VendorUSD: 1, Charges: []Charge{{Method: "POST", To: spec("api.docs.test", "/x"), USD: 0.01}}})
	reading, release := make(chan struct{}), make(chan struct{})
	s.peer = func() (float64, bool) {
		close(reading)
		<-release
		return 0, true
	}
	done := make(chan bool)
	go func() { done <- s.reserve(0.01) }()
	<-reading
	refused := make(chan struct{})
	go func() { s.refuse(); close(refused) }()
	select {
	case <-refused:
	case <-time.After(2 * time.Second):
		t.Error("refuse waited for the peer's read")
	}
	close(release)
	if !<-done {
		t.Error("the reservation was refused")
	}
	<-refused
}

// A request whose one charge can't count it (a count in the query that isn't a list: a server
// merging the query and the body may read either), with no
// cap, pays the charge once and marks the spend uncounted, as several candidates do.
func TestOneUncountableChargeWithoutCap(t *testing.T) {
	cfg := viaJSON(t, Config{Charges: []Charge{{Method: "POST", To: spec("api.docs.test", "/batch"), USD: 0.01, PerItem: "items"}}})
	e := newEnv(t, cfg, map[string]http.HandlerFunc{"api.docs.test": func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{}`)
	}})
	if resp, body := e.post("https://api.docs.test/batch?items=3", "application/json", []byte(`{"items":[1]}`)); resp.StatusCode != 200 {
		t.Fatalf("%d %s", resp.StatusCode, body)
	}
	if s := readSpend(t, e.dir); s.Uncounted != 1 || s.Charged != 1 || s.USD < 0.0099 || s.USD > 0.0101 {
		t.Errorf("spend %+v", s)
	}
}
