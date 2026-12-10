// Package firecrawl is sax-check's Firecrawl crawler: whole-site crawl jobs on Firecrawl's v2 API
// (POST /v2/crawl, then GET /v2/crawl/{id} until it ends, then its pages), one per seed host
// through crawl.Service, which splits the pages, time and budget and redacts the key. Its origin,
// request and parsing are fixed here: no flag, variable or config changes where the key goes.
package firecrawl

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/standardax/sax/internal/crawl"
	"github.com/standardax/sax/internal/mcptool"
)

// origin is Firecrawl's API, the only place the key is sent.
const origin = "https://api.firecrawl.dev"

// Origin is where the key goes, for sax-check to print.
func Origin() string { return origin }

// DefaultKeyVar is the variable the key is read from when -crawler-secret isn't given.
const DefaultKeyVar = "FIRECRAWL_API_KEY"

// Firecrawl's price at its highest published pay-as-you-go rate (a top-up of 1,000 credits for $5),
// read on PriceRead, and what a page costs in credits with the options sax sends (rawHtml, no PDF
// parsing, no JSON format). A cheaper plan is capped conservatively; a raised price weakens the cap
// until this changes.
const (
	USDPerCredit   = 0.005
	CreditsPerPage = 1
	PriceRead      = "2026-12-09"
)

// Price is crawl.Service's price for Firecrawl.
var Price = crawl.Price{MicrosPerPage: crawl.Micros(USDPerCredit * CreditsPerPage), MicrosPerCredit: crawl.Micros(USDPerCredit),
	CreditsPerPage: CreditsPerPage}

// Options are a crawl's key and budget, and Go-only knobs tests set (never a flag, variable or
// config field).
type Options struct {
	Key      crawl.Key
	MaxUSD   float64
	Warn     func(string)
	Evidence func([]crawl.Line)

	Transport http.RoundTripper
	Resolve   func(ctx context.Context, host string) ([]netip.Addr, error)
	Sleep     func(ctx context.Context, d time.Duration)
	Now       func() time.Time
}

// New is Firecrawl as a crawl.Crawler.
func New(o Options) *crawl.Service {
	r := &runner{c: crawl.NewServiceClient(origin, o.Key, crawl.ClientOptions{Transport: o.Transport, Resolve: o.Resolve}),
		sleep: o.Sleep, now: o.Now}
	if r.now == nil {
		r.now = time.Now
	}
	if r.sleep == nil {
		r.sleep = func(ctx context.Context, d time.Duration) {
			t := time.NewTimer(d)
			defer t.Stop()
			select {
			case <-ctx.Done():
			case <-t.C:
			}
		}
	}
	return &crawl.Service{Run: r.run, Price: Price, Budget: crawl.BudgetMicros(o.MaxUSD), Key: o.Key, Resolve: o.Resolve,
		Warn: o.Warn, Evidence: o.Evidence, Now: o.Now}
}

type runner struct {
	c     *crawl.ServiceClient
	sleep func(ctx context.Context, d time.Duration)
	now   func() time.Time
}

// How often a running job is polled, at most how long a 429 or 5xx backs off to, and how long a
// cancel and the final read after a deadline get.
const (
	pollEvery   = 5 * time.Second
	pollMax     = 30 * time.Second
	cancelTime  = 10 * time.Second
	finalRead   = 60 * time.Second
	maxFailures = 3
)

// createBody is POST /v2/crawl's body: every field that can change the bill is sent, never left to
// a default. Never sent: a prompt, a webhook, headers, actions, a location, a robots user agent.
type createBody struct {
	URL                   string        `json:"url"`
	Limit                 int           `json:"limit"`
	MaxDiscoveryDepth     int           `json:"maxDiscoveryDepth"`
	ExcludePaths          []string      `json:"excludePaths"`
	AllowSubdomains       bool          `json:"allowSubdomains"`
	AllowExternalLinks    bool          `json:"allowExternalLinks"`
	CrawlEntireDomain     bool          `json:"crawlEntireDomain"`
	IgnoreQueryParameters bool          `json:"ignoreQueryParameters"`
	Sitemap               string        `json:"sitemap"`
	IgnoreRobotsTxt       bool          `json:"ignoreRobotsTxt"`
	ScrapeOptions         scrapeOptions `json:"scrapeOptions"`
}

type scrapeOptions struct {
	Formats         []string `json:"formats"`
	OnlyMainContent bool     `json:"onlyMainContent"`
	Parsers         []string `json:"parsers"`
	Proxy           string   `json:"proxy"`
}

// body is a job's create body.
func body(sj crawl.ServiceJob) createBody {
	return createBody{URL: sj.Seed, Limit: sj.Limit, MaxDiscoveryDepth: crawl.MaxDepth, ExcludePaths: excludePaths(sj.Exclude),
		CrawlEntireDomain: true, IgnoreQueryParameters: true, Sitemap: "include",
		ScrapeOptions: scrapeOptions{Formats: []string{"rawHtml"}, Parsers: []string{}, Proxy: "basic"}}
}

// excludePaths are Firecrawl's path rules for what sax never wants: each prefix anchored on a
// segment boundary, and the asset extensions, matched without regard to case by character classes
// (the service's regex dialect may not take Go's flags).
func excludePaths(prefixes []string) []string {
	out := []string{}
	for _, p := range prefixes {
		if p = "/" + strings.Trim(p, "/"); p != "/" {
			out = append(out, "^"+anyCase(p)+"($|/)")
		}
	}
	var ext []string
	for _, e := range crawl.AssetExtensions {
		ext = append(ext, anyCase(e))
	}
	return append(out, `\.(`+strings.Join(ext, "|")+`)$`)
}

// anyCase is s as a regex matching it in any case: [Ll] for a letter, the rest quoted.
func anyCase(s string) string {
	var b strings.Builder
	for _, r := range s {
		if l, u := unicode.ToLower(r), unicode.ToUpper(r); l != u && r < 128 {
			b.WriteString("[" + string(u) + string(l) + "]")
		} else {
			b.WriteString(regexp.QuoteMeta(string(r)))
		}
	}
	return b.String()
}

// jobIDRE is a Firecrawl job ID: a UUID.
var jobIDRE = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// statusAnswer is what a poll reads of GET /v2/crawl/{id}?skip=<past every page>: its data and
// next, if any come, are ignored.
type statusAnswer struct {
	Status      string   `json:"status"`
	CreditsUsed *float64 `json:"creditsUsed"`
	Completed   *float64 `json:"completed"`
}

// pagesAnswer is GET /v2/crawl/{id} read for its pages, after the job ended.
type pagesAnswer struct {
	CreditsUsed *float64 `json:"creditsUsed"`
	Completed   *float64 `json:"completed"`
	Next        string   `json:"next"`
	Data        []struct {
		RawHTML  string `json:"rawHtml"`
		Metadata struct {
			SourceURL  string          `json:"sourceURL"`
			URL        string          `json:"url"`
			StatusCode int             `json:"statusCode"`
			Error      json.RawMessage `json:"error"`
		} `json:"metadata"`
	} `json:"data"`
}

// job is one job's state: its page reads (at most Limit + 100) and polls (at most maxPolls; the
// deadline bounds them first), its result.
type job struct {
	r            *runner
	sj           crawl.ServiceJob
	jr           crawl.JobResult
	reads, polls int
	// bare: polls send no skip, after Firecrawl refused one (a 4xx other than 401, 403 or 429)
	// before any skip poll worked: a poll then downloads the pages done so far, as before, and
	// ignores them. skipOK: a skip poll worked.
	bare, skipOK bool
}

// maxPolls is the most status polls of one job: more than max_minutes' ceiling allows at pollEvery.
const maxPolls = 1000

var errCallCap = errors.New("the job's call cap was reached")

// call sends one call within the job's cap, and records it as crawl.json's line.
func (j *job) call(ctx context.Context, method, tmpl, path string, q url.Values, body, out any) (int, error) {
	n, max := &j.reads, j.sj.Limit+100
	if _, ok := out.(*statusAnswer); ok {
		n, max = &j.polls, maxPolls
	}
	if *n >= max {
		return 0, errCallCap
	}
	*n++
	return j.send(ctx, method, tmpl, path, q, body, out)
}

// send sends one call and records it as crawl.json's line.
func (j *job) send(ctx context.Context, method, tmpl, path string, q url.Values, body, out any) (int, error) {
	st, n, err := j.r.c.Do(ctx, method, tmpl, path, q, body, out)
	j.jr.Evidence = append(j.jr.Evidence, crawl.Line{Kind: "call", Method: method, Path: tmpl, Status: st, Bytes: n, Job: j.jr.ID})
	return st, err
}

// cancel sends DELETE on a fresh context, the crawl's own may be done, and past the call cap: best
// effort, since the job's limit bounds it anyway.
func (j *job) cancel() {
	ctx, done := context.WithTimeout(context.Background(), cancelTime)
	defer done()
	_, _ = j.send(ctx, http.MethodDelete, "/v2/crawl/{id}", "/v2/crawl/"+j.jr.ID, nil, nil, nil)
}

// run creates one job, once (never retried: an unknown outcome may have started one), polls it
// until it ends, its deadline or Ctrl-C, and reads its pages.
func (r *runner) run(ctx context.Context, sj crawl.ServiceJob, evidence func([]crawl.Line)) (crawl.JobResult, error) {
	j := &job{r: r, sj: sj, jr: crawl.JobResult{Result: crawl.Result{Skipped: map[string]int{}}}}
	if sj.Limit < 1 {
		return j.jr, errors.New("firecrawl: a job's limit is at least 1")
	}
	var created struct {
		ID string `json:"id"`
	}
	_, err := j.call(ctx, http.MethodPost, "/v2/crawl", "/v2/crawl", nil, body(sj), &created)
	if errors.Is(err, crawl.ErrUnauthorized) {
		// The key was refused: no job was made (crawl.Service charges it nothing).
		return j.jr, fmt.Errorf("creating the crawl job for %s: %w (%w)", mcptool.CleanMax(sj.Seed, 200), err, crawl.ErrNotCreated)
	}
	if err != nil || !jobIDRE.MatchString(created.ID) {
		why := "an ID that isn't Firecrawl's"
		if err != nil {
			why = err.Error()
		}
		return j.jr, fmt.Errorf("creating the crawl job for %s: %s; a job may be running on Firecrawl: check its dashboard",
			mcptool.CleanMax(sj.Seed, 200), why)
	}
	j.jr.ID = created.ID
	j.jr.Evidence[len(j.jr.Evidence)-1].Job = created.ID
	if evidence != nil {
		evidence(j.jr.Evidence)
	}
	return j.poll(ctx)
}

// poll waits for the job to end: Ctrl-C cancels it unread; its deadline cancels it and reads what's
// done within finalRead; a poll past the limit's credits cancels it (stopped: spend); completed is
// read; failed, cancelled or a status sax doesn't know is an error that keeps the reservation.
func (j *job) poll(ctx context.Context) (crawl.JobResult, error) {
	wait, failures := pollEvery, 0
	for {
		if ctx.Err() != nil {
			j.cancel()
			j.jr.Stopped = "time"
			return j.jr, fmt.Errorf("interrupted: the job was canceled on Firecrawl, unread: %w", ctx.Err())
		}
		if !j.sj.Deadline.IsZero() && !j.r.now().Before(j.sj.Deadline) {
			j.cancel()
			j.jr.Stopped = "time"
			rctx, done := context.WithTimeout(ctx, finalRead)
			defer done()
			return j.jr, j.read(rctx)
		}
		var st statusAnswer
		pctx, done := ctx, func() {}
		if !j.sj.Deadline.IsZero() {
			// A poll in flight ends at the job's deadline, so the cancel and final read keep their time.
			pctx, done = context.WithTimeout(ctx, j.sj.Deadline.Sub(j.r.now()))
		}
		// Past every page the job can return (2 × Limit, read's cap), so a poll downloads none.
		q := url.Values{"skip": {strconv.Itoa(2*j.sj.Limit + 1)}}
		if j.bare {
			q = nil
		}
		code, err := j.call(pctx, http.MethodGet, "/v2/crawl/{id}", "/v2/crawl/"+j.jr.ID, q, nil, &st)
		late := pctx.Err() != nil && ctx.Err() == nil
		done()
		if late {
			continue // the deadline: cancel and read at the loop's top
		}
		switch {
		case !j.bare && !j.skipOK && err != nil && code >= 400 && code < 500 && code != 429 && !errors.Is(err, crawl.ErrUnauthorized):
			j.bare = true // its skip refused before one worked: poll without one from now on
			continue
		case err == nil:
			wait, failures = pollEvery, 0
			j.skipOK = j.skipOK || !j.bare
		case errors.Is(err, crawl.ErrUnauthorized):
			return j.jr, err
		case code == 429 || code >= 500 || code == 0 && !errors.Is(err, errCallCap) && ctx.Err() == nil:
			if code == 429 {
				failures = 0 // a 429 isn't a failure, and breaks a run of them
			} else if failures++; failures >= maxFailures {
				j.cancel()
				return j.jr, fmt.Errorf("polling the job: %d failures in a row: %w", failures, err)
			}
			wait = min(wait*2, pollMax)
			j.r.sleep(ctx, j.untilDeadline(wait))
			continue
		case ctx.Err() != nil:
			continue
		default:
			j.cancel()
			return j.jr, fmt.Errorf("polling the job: %w", err)
		}
		j.credits(st.CreditsUsed)
		j.completed(st.Completed)
		switch st.Status {
		case "scraping":
			if c := st.CreditsUsed; c != nil && *c > float64(j.sj.Limit)*CreditsPerPage || j.jr.CompletedPages > j.sj.Limit {
				j.cancel()
				j.jr.Stopped = "spend"
				return j.jr, nil
			}
		case "completed":
			j.jr.Completed, j.jr.Stopped = true, "done"
			return j.jr, j.read(ctx)
		case "failed", "cancelled":
			return j.jr, fmt.Errorf("the job ended %s on Firecrawl", st.Status)
		default:
			j.cancel()
			return j.jr, errors.New("the job's status isn't one sax-check knows")
		}
		j.r.sleep(ctx, j.untilDeadline(wait))
	}
}

// credits keeps the highest valid count reported, so a later lower one can't shrink the charge.
func (j *job) credits(c *float64) {
	if c != nil && (j.jr.Credits == nil || *c > *j.jr.Credits) {
		j.jr.Credits = c
	}
}

// completed keeps the most pages the job was reported to have completed, a number read as any JSON
// number (1e3 too), saturating at a billion: charged like pages returned (crawl.Service), so a
// later lower count can't shrink the charge. A count that isn't positive is ignored.
func (j *job) completed(c *float64) {
	if c != nil && !math.IsNaN(*c) && *c > 0 {
		j.jr.CompletedPages = max(j.jr.CompletedPages, int(min(*c, 1e9)))
	}
}

// untilDeadline is d, or less when the job's deadline comes first.
func (j *job) untilDeadline(d time.Duration) time.Duration {
	if j.sj.Deadline.IsZero() {
		return d
	}
	return max(min(d, j.sj.Deadline.Sub(j.r.now())), 0)
}

// read reads the job's pages: GET /v2/crawl/{id}, then each next, rebuilt from the origin, the
// job's ID and the next's skip (a growing integer), never requested as given. It stops at 2 ×
// Limit pages returned or the job's bytes.
func (j *job) read(ctx context.Context) error {
	var q url.Values
	last := -1
	for {
		var pg pagesAnswer
		if _, err := j.call(ctx, http.MethodGet, "/v2/crawl/{id}", "/v2/crawl/"+j.jr.ID, q, nil, &pg); err != nil {
			return fmt.Errorf("reading the job's pages: %w", err)
		}
		j.credits(pg.CreditsUsed)
		j.completed(pg.Completed)
		for _, e := range pg.Data {
			if j.jr.Returned >= 2*j.sj.Limit {
				return nil
			}
			j.jr.Returned++
			m := e.Metadata
			if m.StatusCode <= 0 || errorSet(m.Error) {
				j.jr.Skipped["status"]++
				continue
			}
			if j.jr.Bytes+int64(len(e.RawHTML)) > j.sj.MaxBytes {
				j.jr.Stopped = "bytes"
				return nil
			}
			j.jr.Bytes += int64(len(e.RawHTML))
			j.jr.Pages = append(j.jr.Pages, crawl.Page{SourceURL: m.SourceURL, URL: cmp.Or(m.URL, m.SourceURL),
				Status: m.StatusCode, Body: []byte(e.RawHTML)})
		}
		if pg.Next == "" {
			return nil
		}
		n, err := nextSkip(pg.Next, j.jr.ID, last)
		if err != nil {
			return err
		}
		last, q = n, url.Values{"skip": {strconv.Itoa(n)}}
	}
}

// errorSet reports whether an entry's metadata.error is set: anything but absent, null or "".
func errorSet(raw json.RawMessage) bool {
	s := strings.TrimSpace(string(raw))
	return s != "" && s != "null" && s != `""`
}

// skipRE is next's whole query: skip and a base-10 number.
var skipRE = regexp.MustCompile(`^skip=[0-9]{1,15}$`)

// nextSkip is the skip a next URL asks for, when it is exactly https://api.firecrawl.dev (port 443
// or none) /v2/crawl/<id>?skip=<n>, n past last, with no user, fragment or other query; an error
// otherwise.
func nextSkip(raw, id string, last int) (int, error) {
	bad := errors.New("the job's next page link isn't one sax-check follows")
	u, err := url.Parse(raw)
	if err != nil || strings.Contains(raw, "#") || u.Scheme != "https" || u.User != nil || u.Opaque != "" ||
		!strings.EqualFold(u.Hostname(), strings.TrimPrefix(origin, "https://")) || u.Port() != "" && u.Port() != "443" ||
		u.EscapedPath() != "/v2/crawl/"+id || !skipRE.MatchString(u.RawQuery) {
		return 0, bad
	}
	n, err := strconv.Atoi(strings.TrimPrefix(u.RawQuery, "skip="))
	if err != nil || n <= last {
		return 0, bad
	}
	return n, nil
}
