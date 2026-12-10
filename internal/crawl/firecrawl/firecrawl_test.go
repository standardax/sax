package firecrawl

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/standardax/sax/internal/crawl"
)

// originHost is the origin's host.
var originHost = strings.TrimPrefix(origin, "https://")

// testID is a made-up job ID, in the form the repository's ID check takes.
const testID = "0199a213-81c0-7000-8000-000000000001"

// testKey is a made-up key, built at run time.
var testKey = "fc-" + strings.Repeat("7e", 16)

type recorded struct {
	method, host, path, query, auth string
	body                            []byte
}

// fake is a local stand-in for Firecrawl's v2 crawl API. Each knob shapes one answer.
type fake struct {
	mu         sync.Mutex
	reqs       []recorded
	createSt   int      // POST /v2/crawl's status (default 200)
	id         string   // the ID create answers (default testID)
	statuses   []string // poll statuses in turn; the last repeats (default completed)
	pollCodes  []int    // poll HTTP statuses in turn before the statuses (5xx, 429)
	credits    any      // creditsUsed (default the pages' count); "omit" leaves it out
	chunks     [][]entry
	next       func(i int) string // the next link after chunk i ("" none; default the real shape)
	polls      int
	echoKey    bool
	completed  any  // the pages the job reports completed (default 3)
	readDone   int  // the pages a page read reports completed (default completed)
	pollData   bool // a poll's answer carries the first pages too, as a bare GET's does
	refuseSkip int  // a poll with a skip is answered with this status (400, 422)
	bareIsPoll bool // a GET with no skip is a poll too (sax polls bare after a refused skip)
}

type entry struct {
	html, source, final string
	status              int
	err                 string
}

func (f *fake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reqs = append(f.reqs, recorded{r.Method, r.Host, r.URL.Path, r.URL.RawQuery, r.Header.Get("Authorization"), b})
	id := f.id
	if id == "" {
		id = testID
	}
	switch {
	case r.Method == "POST" && r.URL.Path == "/v2/crawl":
		if f.createSt != 0 && f.createSt != 200 {
			w.WriteHeader(f.createSt)
			fmt.Fprint(w, `<html>bad gateway</html>`)
			return
		}
		fmt.Fprintf(w, `{"success": true, "id": %q, "url": "https://evil.example/status"}`, id)
	case r.Method == "DELETE":
		fmt.Fprint(w, `{"status": "cancelled"}`)
	case r.Method == "GET" && r.URL.Path == "/v2/crawl/"+id:
		f.get(w, r)
	default:
		http.NotFound(w, r)
	}
}

func (f *fake) creditsValue() any {
	if f.credits != nil {
		return f.credits
	}
	n := 0
	for _, c := range f.chunks {
		n += len(c)
	}
	return n
}

// get answers GET /v2/crawl/{id} as Firecrawl does: the job's status (the next of statuses for each
// poll, the last repeating, after pollCodes' errors), with the pages from skip on and a next link.
// A poll is a call whose skip isn't a page read's (none, or a multiple of 10, as the fake's next
// links give): sax polls past every page.
func (f *fake) get(w http.ResponseWriter, r *http.Request) {
	i := 0
	skip, poll := r.URL.Query().Get("skip"), false
	if skip != "" {
		fmt.Sscan(skip, &i)
		poll = i%10 != 0
		i /= 10
	}
	if poll && f.refuseSkip != 0 {
		w.WriteHeader(f.refuseSkip)
		fmt.Fprint(w, `{"success": false, "error": "skip out of range"}`)
		return
	}
	if skip == "" && (f.refuseSkip != 0 || f.bareIsPoll) && f.polls < 100 {
		poll = true // after a refused skip, sax polls bare: count these as polls until the job ends
	}
	if poll && f.pollData {
		i = 0
	}
	if poll {
		n := f.polls
		f.polls++
		if n < len(f.pollCodes) {
			w.WriteHeader(f.pollCodes[n])
			fmt.Fprint(w, `<html>busy</html>`)
			return
		}
	}
	st := f.statuses[min(max(f.polls-1-len(f.pollCodes), 0), len(f.statuses)-1)]
	if f.echoKey {
		st = "completed"
	}
	var data []map[string]any
	if i < len(f.chunks) {
		for _, e := range f.chunks[i] {
			m := map[string]any{"sourceURL": e.source, "url": e.final, "statusCode": e.status}
			if e.err != "" {
				m["error"] = e.err
			}
			html := e.html
			if f.echoKey {
				html += " " + testKey
			}
			data = append(data, map[string]any{"rawHtml": html, "markdown": "ignored", "metadata": m})
		}
	}
	completed := f.completed
	if completed == nil {
		completed = 3
	}
	if !poll && f.readDone != 0 {
		completed = f.readDone
	}
	ans := map[string]any{"status": st, "total": 9, "completed": completed, "data": data}
	if f.credits != "omit" {
		ans["creditsUsed"] = f.creditsValue()
	}
	next := ""
	switch {
	case f.next != nil:
		next = f.next(i)
	case i+1 < len(f.chunks):
		next = fmt.Sprintf(origin+"/v2/crawl/%s?skip=%d", testID, (i+1)*10)
	}
	if next != "" {
		ans["next"] = next
	}
	json.NewEncoder(w).Encode(ans)
}

func (f *fake) requests() []recorded {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]recorded(nil), f.reqs...)
}

func (f *fake) count(method string) int {
	n := 0
	for _, r := range f.requests() {
		if r.method == method {
			n++
		}
	}
	return n
}

// toFake sends every request to srv, as the request names it: the host the client asked for is
// recorded by the fake from the Host header.
type toFake struct{ srv *httptest.Server }

func (t toFake) RoundTrip(r *http.Request) (*http.Response, error) {
	u, _ := url.Parse(t.srv.URL)
	r2 := r.Clone(r.Context())
	r2.URL.Scheme, r2.URL.Host = u.Scheme, u.Host
	r2.Host = r.URL.Host
	return http.DefaultTransport.RoundTrip(r2)
}

func publicResolve(context.Context, string) ([]netip.Addr, error) {
	return []netip.Addr{netip.MustParseAddr("23.0.0.10")}, nil
}

// clock is a test clock that sleeping advances.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) sleep(_ context.Context, d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func newFake(t *testing.T, f *fake) (*crawl.Service, *clock) {
	t.Helper()
	if f.statuses == nil {
		f.statuses = []string{"scraping", "completed"}
	}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	clk := &clock{t: time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)}
	return New(Options{Key: crawl.Key(testKey), MaxUSD: 1, Transport: toFake{srv}, Resolve: publicResolve, Sleep: clk.sleep, Now: clk.now}), clk
}

func testJob(clk *clock) crawl.Job {
	return crawl.Job{Seeds: []string{"https://acme.example/"}, Hosts: []string{"acme.example", "www.acme.example"},
		Exclude: []string{"/login", "/careers"}, MaxPages: 10, MaxBytes: 1 << 20, Deadline: clk.now().Add(5 * time.Minute)}
}

func goodChunks() [][]entry {
	return [][]entry{
		{{html: "<html>a</html>", source: "https://acme.example/", final: "https://acme.example/", status: 200},
			{html: "<html>b</html>", source: "https://acme.example/b", final: "https://acme.example/b", status: 200}},
		{{html: "<html>c</html>", source: "https://acme.example/c", status: 200}},
	}
}

// The create body sends every field that can change the bill, and nothing else.
func TestFirecrawlCreateBody(t *testing.T) {
	f := &fake{chunks: goodChunks()}
	s, clk := newFake(t, f)
	if _, err := s.Crawl(context.Background(), testJob(clk)); err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	json.Unmarshal(f.requests()[0].body, &got)
	b, _ := json.Marshal(got)
	want := `{"allowExternalLinks":false,"allowSubdomains":false,"crawlEntireDomain":true,"excludePaths":["^/[Ll][Oo][Gg][Ii][Nn]($|/)","^/[Cc][Aa][Rr][Ee][Ee][Rr][Ss]($|/)",` +
		`"\\.(` + strings.Join(func() []string {
		var o []string
		for _, e := range crawl.AssetExtensions {
			o = append(o, anyCase(e))
		}
		return o
	}(), "|") + `)$"],"ignoreQueryParameters":true,"ignoreRobotsTxt":false,"limit":10,"maxDiscoveryDepth":3,` +
		`"scrapeOptions":{"formats":["rawHtml"],"onlyMainContent":false,"parsers":[],"proxy":"basic"},"sitemap":"include","url":"https://acme.example/"}`
	if string(b) != want {
		t.Errorf("create body:\n%s\nwant\n%s", b, want)
	}
}

// The key reaches only the fixed origin, as a bearer header, whatever the environment says; the
// client's own transport has no proxy and speaks HTTP/1.1.
func TestServiceKeyOnlyToOrigin(t *testing.T) {
	t.Setenv("FIRECRAWL_API_URL", "https://evil.example")
	t.Setenv("HTTPS_PROXY", "http://evil.example:8080")
	t.Setenv("ALL_PROXY", "http://evil.example:8080")
	f := &fake{chunks: goodChunks()}
	s, clk := newFake(t, f)
	res, err := s.Crawl(context.Background(), testJob(clk))
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range f.requests() {
		if r.host != originHost || r.auth != "Bearer "+testKey {
			t.Errorf("%s %s to %s with %q", r.method, r.path, r.host, r.auth)
		}
		if strings.Contains(r.path+r.query, "evil") {
			t.Errorf("a URL the service returned was requested: %+v", r)
		}
	}
	if len(res.Pages) != 3 || res.Pages[2].URL != "https://acme.example/c" {
		t.Errorf("pages: %+v", res.Pages)
	}
}

// Entries Firecrawl marks as errors, or with no status, are dropped and counted.
func TestFirecrawlDropsErrored(t *testing.T) {
	f := &fake{chunks: [][]entry{{
		{html: "<html>ok</html>", source: "https://acme.example/", final: "https://acme.example/", status: 200},
		{html: "<html>x</html>", source: "https://acme.example/e", final: "https://acme.example/e", status: 200, err: "timeout"},
		{html: "<html>y</html>", source: "https://acme.example/z", final: "https://acme.example/z", status: 0},
		{html: "<html>n</html>", source: "https://acme.example/n", final: "https://acme.example/n", status: -1},
	}}}
	s, clk := newFake(t, f)
	res, err := s.Crawl(context.Background(), testJob(clk))
	if err != nil || len(res.Pages) != 1 || res.Skipped["status"] != 3 {
		t.Errorf("err %v, %d pages, skipped %v", err, len(res.Pages), res.Skipped)
	}
}

// A next link is followed only when it's exactly this job's next page at Firecrawl's origin, and it
// is never requested as given: the request is rebuilt from the origin, the ID and the skip.
func TestFirecrawlNext(t *testing.T) {
	ok := origin + "/v2/crawl/" + testID + "?skip=10"
	if n, err := nextSkip(ok, testID, -1); err != nil || n != 10 {
		t.Errorf("good next: %d %v", n, err)
	}
	if n, err := nextSkip("https://"+strings.ToUpper(originHost[:5])+originHost[5:]+":443/v2/crawl/"+testID+"?skip=10", testID, 0); err != nil || n != 10 {
		t.Errorf("good next, other spelling: %d %v", n, err)
	}
	for _, bad := range []string{
		"https://evil.example/v2/crawl/" + testID + "?skip=10",
		"https://" + originHost + ":8443/v2/crawl/" + testID + "?skip=10",
		"http://" + originHost + "/v2/crawl/" + testID + "?skip=10",
		"https://user@" + originHost + "/v2/crawl/" + testID + "?skip=10",
		origin + "/v2/crawl/" + testID + "?skip=10#x",
		origin + "/v2/crawl/" + testID + "?skip=10#",
		origin + "/v2/crawl/0199a213-81c0-7000-8000-000000000002?skip=10",
		origin + "/v2/crawl/" + testID + "/errors?skip=10",
		origin + "/v2/crawl/" + testID + "?skip=10&url=x",
		origin + "/v2/crawl/" + testID + "?skip=10&skip=20",
		origin + "/v2/crawl/" + testID + "?%73kip=10",
		origin + "/v2/crawl/" + testID + "?skip=-1",
		origin + "/v2/crawl/" + testID + "?skip=5",
		origin + "/v2/crawl/" + testID + "?skip=",
	} {
		if _, err := nextSkip(bad, testID, 5); err == nil {
			t.Errorf("followed %s", bad)
		}
	}
	f := &fake{chunks: goodChunks(), next: func(i int) string {
		if i == 0 {
			return "https://evil.example/v2/crawl/" + testID + "?skip=10"
		}
		return ""
	}}
	s, clk := newFake(t, f)
	if _, err := s.Crawl(context.Background(), testJob(clk)); err == nil {
		t.Error("a bad next didn't end the read")
	}
	for _, r := range f.requests() {
		if r.host != originHost {
			t.Errorf("requested %s", r.host)
		}
	}
	f = &fake{chunks: goodChunks(), next: func(i int) string { return ok }} // the same skip again
	s, clk = newFake(t, f)
	if _, err := s.Crawl(context.Background(), testJob(clk)); err == nil {
		t.Error("a next that doesn't advance didn't end the read")
	}
}

// Create is sent once, never retried: a 502 keeps the job's reservation spent and says a job may be
// running; an ID that isn't a UUID too.
func TestCreateNotRetried(t *testing.T) {
	for _, f := range []*fake{{createSt: 502}, {id: "../../v1/other"}} {
		s, clk := newFake(t, f)
		res, err := s.Crawl(context.Background(), testJob(clk))
		if err == nil || !strings.Contains(err.Error(), "check its dashboard") || f.count("POST") != 1 || len(f.requests()) != 1 || res.SpendUSD != 0.05 {
			t.Errorf("err %v, %d requests, spend %v", err, len(f.requests()), res.SpendUSD)
		}
		if strings.Contains(fmt.Sprint(err), "bad gateway") {
			t.Errorf("a body in the error: %v", err)
		}
	}
}

// At the job's deadline, sax cancels it on a fresh context and reads what's done; on Ctrl-C it
// cancels it and reads nothing.
func TestFirecrawlDeadlineAndCtrlC(t *testing.T) {
	f := &fake{chunks: goodChunks(), statuses: []string{"scraping"}}
	s, clk := newFake(t, f)
	res, err := s.Crawl(context.Background(), testJob(clk))
	if err != nil || f.count("DELETE") != 1 || len(res.Pages) != 3 || res.Stopped != "time" {
		t.Errorf("deadline: err %v, deletes %d, pages %d, stopped %q", err, f.count("DELETE"), len(res.Pages), res.Stopped)
	}
	if res.SpendUSD != 0.05 {
		t.Errorf("a job not seen to complete is charged its limit: %v", res.SpendUSD)
	}
	f = &fake{chunks: goodChunks(), statuses: []string{"scraping"}}
	s, clk = newFake(t, f)
	ctx, cancel := context.WithCancel(context.Background())
	s.Run = func(orig crawl.JobRunner) crawl.JobRunner {
		return func(c context.Context, sj crawl.ServiceJob, ev func([]crawl.Line)) (crawl.JobResult, error) {
			return orig(c, sj, func(ls []crawl.Line) { cancel(); ev(ls) })
		}
	}(s.Run)
	res, err = s.Crawl(ctx, testJob(clk))
	reads := 0
	for _, r := range f.requests() {
		if r.method == "GET" {
			reads++
		}
	}
	if !errors.Is(err, context.Canceled) && !strings.Contains(fmt.Sprint(err), "interrupted") || f.count("DELETE") != 1 || reads != 0 || len(res.Pages) != 0 {
		t.Errorf("ctrl-c: err %v, deletes %d, reads %d, pages %d", err, f.count("DELETE"), reads, len(res.Pages))
	}
	// The interrupted job keeps its reservation spent, its count and its stop.
	if res.Jobs != 1 || res.SpendUSD != 0.05 || res.Stopped != "time" {
		t.Errorf("ctrl-c: jobs %d, spend %v, stopped %q", res.Jobs, res.SpendUSD, res.Stopped)
	}
}

// A poll past the limit's credits cancels a running job; a completed one over it is read and
// charged in full.
func TestFirecrawlOverrun(t *testing.T) {
	f := &fake{chunks: goodChunks(), statuses: []string{"scraping"}, credits: 11}
	s, clk := newFake(t, f)
	res, err := s.Crawl(context.Background(), testJob(clk))
	if err != nil || res.Stopped != "spend" || f.count("DELETE") != 1 || len(res.Pages) != 0 || res.SpendUSD != 0.055 {
		t.Errorf("running: err %v stopped %q deletes %d pages %d spend %v", err, res.Stopped, f.count("DELETE"), len(res.Pages), res.SpendUSD)
	}
	f = &fake{chunks: goodChunks(), statuses: []string{"completed"}, credits: 30}
	s, clk = newFake(t, f)
	var warns []string
	s.Warn = func(w string) { warns = append(warns, w) }
	res, err = s.Crawl(context.Background(), testJob(clk))
	if err != nil || f.count("DELETE") != 0 || len(res.Pages) != 3 || res.SpendUSD != 0.15 || len(warns) != 1 {
		t.Errorf("completed: err %v deletes %d pages %d spend %v warns %q", err, f.count("DELETE"), len(res.Pages), res.SpendUSD, warns)
	}
	// Completed pages past the limit, with no count: charged at the page price, the crawl stopped.
	f = &fake{chunks: goodChunks(), statuses: []string{"scraping"}, credits: "omit", completed: 12}
	s, clk = newFake(t, f)
	warns = nil
	s.Warn = func(w string) { warns = append(warns, w) }
	res, err = s.Crawl(context.Background(), testJob(clk))
	if err != nil || res.Stopped != "spend" || f.count("DELETE") != 1 || res.SpendUSD != 0.06 || len(warns) != 1 {
		t.Errorf("running, no count: err %v stopped %q deletes %d spend %v warns %q", err, res.Stopped, f.count("DELETE"), res.SpendUSD, warns)
	}
	f = &fake{chunks: goodChunks(), statuses: []string{"completed"}, credits: "omit", completed: 15}
	s, clk = newFake(t, f)
	res, err = s.Crawl(context.Background(), testJob(clk))
	if err != nil || res.Stopped != "spend" || len(res.Pages) != 3 || res.SpendUSD != 0.075 {
		t.Errorf("completed, no count: err %v stopped %q pages %d spend %v", err, res.Stopped, len(res.Pages), res.SpendUSD)
	}
	// The page read's completed count is charged too: the highest seen, 14 over the poll's 3.
	f = &fake{chunks: goodChunks(), statuses: []string{"completed"}, credits: "omit", readDone: 14}
	s, clk = newFake(t, f)
	res, err = s.Crawl(context.Background(), testJob(clk))
	if err != nil || res.Stopped != "spend" || res.SpendUSD != 0.07 {
		t.Errorf("completed on the read: err %v stopped %q spend %v", err, res.Stopped, res.SpendUSD)
	}
	// A count written as a float, or past an int's range, is read and saturates.
	for _, c := range []struct {
		completed any
		spend     float64
	}{{json.RawMessage("1e2"), 0.5}, {json.RawMessage("1e30"), 5e6}} {
		f = &fake{chunks: goodChunks(), statuses: []string{"scraping"}, credits: "omit", completed: c.completed}
		s, clk = newFake(t, f)
		res, err = s.Crawl(context.Background(), testJob(clk))
		if err != nil || res.Stopped != "spend" || res.SpendUSD != c.spend {
			t.Errorf("completed %s: err %v stopped %q spend %v", c.completed, err, res.Stopped, res.SpendUSD)
		}
	}
	// Two hosts: the first job past its limit ends the crawl; the second is never created.
	f = &fake{chunks: goodChunks(), statuses: []string{"scraping"}, credits: "omit", completed: 12}
	s, clk = newFake(t, f)
	j := testJob(clk)
	j.Seeds, j.Hosts, j.MaxPages = append(j.Seeds, "https://docs.acme.example/"), append(j.Hosts, "docs.acme.example"), 20
	res, err = s.Crawl(context.Background(), j)
	if err != nil || res.Stopped != "spend" || f.count("POST") != 1 || f.count("DELETE") != 1 || res.SpendUSD != 0.06 {
		t.Errorf("two hosts: err %v stopped %q posts %d deletes %d spend %v", err, res.Stopped, f.count("POST"), f.count("DELETE"), res.SpendUSD)
	}
}

// A completed job with no count, or a failed one, keeps its reservation; a 401 ends the job at
// once; three 5xx in a row end it, fewer don't; a 429 backs off.
func TestFirecrawlStatuses(t *testing.T) {
	f := &fake{chunks: goodChunks(), credits: "omit"}
	s, clk := newFake(t, f)
	if res, err := s.Crawl(context.Background(), testJob(clk)); err != nil || res.SpendUSD != 0.05 {
		t.Errorf("no count: err %v spend %v", err, res.SpendUSD)
	}
	f = &fake{statuses: []string{"failed"}}
	s, clk = newFake(t, f)
	if res, err := s.Crawl(context.Background(), testJob(clk)); err == nil || res.SpendUSD != 0.05 {
		t.Errorf("failed: err %v spend %v", err, res.SpendUSD)
	}
	f = &fake{pollCodes: []int{401}}
	s, clk = newFake(t, f)
	if res, err := s.Crawl(context.Background(), testJob(clk)); !errors.Is(err, crawl.ErrUnauthorized) || len(f.requests()) != 2 || res.SpendUSD != 0.05 || res.Jobs != 1 {
		t.Errorf("401 on a poll: err %v, %d requests, spend %v, jobs %d", err, len(f.requests()), res.SpendUSD, res.Jobs)
	}
	f = &fake{chunks: goodChunks(), pollCodes: []int{502, 503, 429, 500}}
	s, clk = newFake(t, f)
	if res, err := s.Crawl(context.Background(), testJob(clk)); err != nil || len(res.Pages) != 3 {
		t.Errorf("two 5xx, a 429, a 5xx: err %v", err)
	}
	f = &fake{pollCodes: []int{502, 503, 500}}
	s, clk = newFake(t, f)
	if _, err := s.Crawl(context.Background(), testJob(clk)); err == nil || f.count("DELETE") != 1 {
		t.Errorf("three 5xx: err %v, deletes %d", err, f.count("DELETE"))
	}
	f = &fake{statuses: []string{"paused"}}
	s, clk = newFake(t, f)
	if _, err := s.Crawl(context.Background(), testJob(clk)); err == nil {
		t.Error("an unknown status was taken")
	}
}

// The key, echoed by the service in a status, a page URL or page HTML, is in nothing returned.
func TestCrawlerKeyRedacted(t *testing.T) {
	f := &fake{statuses: []string{"weird " + testKey}}
	s, clk := newFake(t, f)
	if _, err := s.Crawl(context.Background(), testJob(clk)); err == nil || strings.Contains(err.Error(), testKey) {
		t.Errorf("the key in an error: %v", err)
	}
	f = &fake{echoKey: true, chunks: [][]entry{{{html: "<html>k</html>", source: "https://acme.example/?k=" + testKey, final: "https://acme.example/" + testKey, status: 200}}}}
	s, clk = newFake(t, f)
	res, err := s.Crawl(context.Background(), testJob(clk))
	b, _ := json.Marshal(res)
	if strings.Contains(string(b)+fmt.Sprint(err), testKey) {
		t.Errorf("the key in %s %v", b, err)
	}
	f = &fake{chunks: [][]entry{{{html: "<html>k " + testKey + "</html>", source: "https://acme.example/", final: "https://acme.example/", status: 200}}}}
	s, clk = newFake(t, f)
	res, _ = s.Crawl(context.Background(), testJob(clk))
	b, _ = json.Marshal(res)
	if strings.Contains(string(b), testKey) || len(res.Pages) != 1 {
		t.Errorf("the key in page HTML: %s", b)
	}
}

// Reading stops at 2 × limit pages and at the job's bytes; the call cap sends DELETE.
func TestFirecrawlBounds(t *testing.T) {
	var many []entry
	for i := range 50 {
		many = append(many, entry{html: "<html>p</html>", source: fmt.Sprintf("https://acme.example/%d", i), final: fmt.Sprintf("https://acme.example/%d", i), status: 200})
	}
	f := &fake{chunks: [][]entry{many}, credits: 10}
	s, clk := newFake(t, f)
	res, _ := s.Crawl(context.Background(), testJob(clk))
	if len(res.Pages) != 20 {
		t.Errorf("%d pages kept from 50 returned, limit 10", len(res.Pages))
	}
	j := testJob(clk)
	j.MaxBytes = 30
	f = &fake{chunks: [][]entry{many}, credits: 10}
	s, _ = newFake(t, f)
	res, _ = s.Crawl(context.Background(), j)
	if res.Bytes > 30 || res.Stopped != "bytes" {
		t.Errorf("bytes %d stopped %q", res.Bytes, res.Stopped)
	}
	f = &fake{statuses: []string{"scraping"}}
	s, clk = newFake(t, f)
	j = testJob(clk)
	j.Deadline = clk.now().Add(24 * time.Hour)
	j.MaxPages = 5
	_, err := s.Crawl(context.Background(), j)
	if err == nil || f.count("DELETE") != 1 || len(f.requests()) > 1+maxPolls+1 || f.polls <= j.MaxPages+100 {
		t.Errorf("call cap: err %v, %d requests, %d deletes", err, len(f.requests()), f.count("DELETE"))
	}
}

// The service client: no redirect followed, an answer over 16 MiB refused, an error naming no URL,
// a non-public address refused at dial time, no proxy and HTTP/1.1 only.
func TestServiceClient(t *testing.T) {
	var hits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		switch r.URL.Path {
		case "/redirect":
			http.Redirect(w, r, "https://evil.example/", http.StatusFound)
		case "/big":
			w.Write([]byte(`{"a":"`))
			w.Write([]byte(strings.Repeat("x", crawl.ServiceAnswerMax)))
			w.Write([]byte(`"}`))
		case "/array":
			w.Write([]byte(`[1]`))
		case "/two":
			w.Write([]byte(`{} {}`))
		}
	}))
	t.Cleanup(srv.Close)
	c := crawl.NewServiceClient(origin, crawl.Key(testKey), crawl.ClientOptions{Transport: toFake{srv}})
	var out map[string]any
	if st, _, err := c.Do(context.Background(), "GET", "/redirect", "/redirect", nil, nil, &out); err == nil || st != 302 || hits != 1 {
		t.Errorf("redirect: %d %v, %d hits", st, err, hits)
	}
	for _, p := range []string{"/big", "/array", "/two"} {
		if _, _, err := c.Do(context.Background(), "GET", p, p, nil, nil, &out); err == nil {
			t.Errorf("%s taken", p)
		}
	}
	if _, _, err := c.Do(context.Background(), "GET", "x", "@evil.example/", nil, nil, &out); err == nil {
		t.Error("a path that isn't one was sent")
	}
	bad := crawl.NewServiceClient(origin, crawl.Key(testKey), crawl.ClientOptions{Transport: failing{}})
	_, _, err := bad.Do(context.Background(), "GET", "/v2/crawl/{id}", "/v2/crawl/x", url.Values{"skip": {"10"}}, nil, &out)
	if err == nil || strings.Contains(err.Error(), "skip") || strings.Contains(err.Error(), originHost) || !strings.Contains(err.Error(), "/v2/crawl/{id}") {
		t.Errorf("error: %v", err)
	}
	private := crawl.NewServiceClient(origin, crawl.Key(testKey), crawl.ClientOptions{Resolve: func(context.Context, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
	}})
	if _, _, err := private.Do(context.Background(), "GET", "/", "/", nil, nil, nil); err == nil || !strings.Contains(err.Error(), "non-public") {
		t.Errorf("a private address: %v", err)
	}
}

type failing struct{}

func (failing) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("connection reset")
}

// A poll the service holds open ends at the job's deadline, so the cancel and the final read keep
// their time: the job ends within its deadline plus their 70 seconds (here, at once).
func TestFirecrawlPollHeldOpen(t *testing.T) {
	if testing.Short() {
		t.Skip("waits out a 16-second job deadline in real time")
	}
	release := make(chan struct{})
	var mu sync.Mutex
	canceled := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		held := !canceled
		if r.Method == "DELETE" {
			canceled = true
		}
		mu.Unlock()
		switch {
		case r.Method == "POST":
			fmt.Fprintf(w, `{"id": %q}`, testID)
		case r.Method == "GET" && held:
			select {
			case <-release:
			case <-r.Context().Done():
			}
		default:
			fmt.Fprint(w, `{"status": "scraping", "data": []}`)
		}
	}))
	t.Cleanup(func() { close(release); srv.Close() })
	s := New(Options{Key: crawl.Key(testKey), MaxUSD: 1, Transport: toFake{srv}, Resolve: publicResolve})
	start := time.Now()
	j := crawl.Job{Seeds: []string{"https://acme.example/"}, Hosts: []string{"acme.example"}, MaxPages: 5, MaxBytes: 1 << 20,
		Deadline: start.Add(16 * time.Second)}
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	res, _ := s.Crawl(ctx, j)
	if d := time.Since(start); d > 30*time.Second || res.Stopped != "time" {
		t.Errorf("took %v, stopped %q", d, res.Stopped)
	}
}

// A key refused at create made no job: the error says so, with no "may be running", and nothing is
// charged or counted.
func TestFirecrawlRefusedKeyAtCreate(t *testing.T) {
	for _, code := range []int{401, 403} {
		f := &fake{createSt: code}
		s, clk := newFake(t, f)
		res, err := s.Crawl(context.Background(), testJob(clk))
		if !errors.Is(err, crawl.ErrUnauthorized) || strings.Contains(err.Error(), "may be running") || f.count("POST") != 1 ||
			res.SpendUSD != 0 || res.Jobs != 0 {
			t.Errorf("%d: err %v, spend %v, jobs %d", code, err, res.SpendUSD, res.Jobs)
		}
	}
}

// A poll asks for the pages past twice the limit, so it downloads none; page reads start at the
// first page. Polls count against the poll cap, not the reads', and a poll whose answer carries
// pages anyway still reads only its status.
func TestFirecrawlPollsSkipThePages(t *testing.T) {
	for _, pollData := range []bool{false, true} {
		f := &fake{chunks: goodChunks(), statuses: []string{"scraping", "scraping", "completed"}, pollData: pollData}
		s, clk := newFake(t, f)
		res, err := s.Crawl(context.Background(), testJob(clk))
		if err != nil || len(res.Pages) != 3 {
			t.Fatalf("pollData %v: err %v, %d pages", pollData, err, len(res.Pages))
		}
		polls, reads := 0, 0
		for _, r := range f.requests() {
			if r.method != "GET" {
				continue
			}
			q, _ := url.ParseQuery(r.query)
			switch skip := q.Get("skip"); {
			case skip == "21":
				polls++
			case reads == 0 && skip == "", reads > 0 && skip == "10":
				reads++
			default:
				t.Errorf("a GET with query %q", r.query)
			}
		}
		if polls != 3 || reads != 2 {
			t.Errorf("pollData %v: %d polls, %d reads", pollData, polls, reads)
		}
	}
}

// Firecrawl refusing a poll's skip (a 4xx other than 401, 403 or 429) before any skip poll worked
// makes the job's later polls bare, as before the skip: one skip poll, then bare ones, and the crawl
// completes. A service that refuses every poll gets one skip poll and one bare one, then the job is
// canceled and its reservation kept: no loop.
func TestFirecrawlPollSkipRefused(t *testing.T) {
	for _, code := range []int{400, 404, 422} {
		f := &fake{chunks: goodChunks(), refuseSkip: code}
		s, clk := newFake(t, f)
		res, err := s.Crawl(context.Background(), testJob(clk))
		if err != nil || len(res.Pages) != 3 {
			t.Errorf("%d: err %v, %d pages", code, err, len(res.Pages))
		}
		var skips, bare int
		for _, r := range f.requests() {
			if r.method == "GET" && strings.Contains(r.query, "skip=21") {
				skips++
			} else if r.method == "GET" && r.query == "" {
				bare++
			}
		}
		if skips != 1 || bare < 2 {
			t.Errorf("%d: %d skip polls, %d bare GETs", code, skips, bare)
		}
	}
	f := &fake{pollCodes: []int{400, 400}, bareIsPoll: true}
	s, clk := newFake(t, f)
	res, err := s.Crawl(context.Background(), testJob(clk))
	if err == nil || f.count("GET") != 2 || f.count("DELETE") != 1 || res.SpendUSD != 0.05 {
		t.Errorf("every poll refused: err %v, %d GETs, %d DELETEs, spend %v", err, f.count("GET"), f.count("DELETE"), res.SpendUSD)
	}
}
