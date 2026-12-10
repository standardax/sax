// Package crawl is sax-check's site crawl: what a crawler is asked for (Job) and returns (Result),
// the one filter that decides which returned pages are kept (Filter), and the inventory written from
// them (inventory.json, with crawl.json as its evidence). A crawler decides how a page is reached;
// sax decides, in Filter, what is kept, the same way for every crawler (docs/check/crawl.md).
package crawl

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/standardax/sax/internal/mcptool"
	"github.com/standardax/sax/internal/probe"
	"github.com/standardax/sax/internal/redact"
)

// The crawl's caps (vendor.json's crawl block): each default and the most it may be set to.
const (
	DefaultMaxPages   = 100
	MaxPagesCeiling   = 1000
	DefaultMaxMB      = 32
	MaxMBCeiling      = 128
	DefaultMaxMinutes = 5
	MaxMinutesCeiling = 15
	// DefaultMaxAgeDays and MaxAgeDaysCeiling bound how old an inventory a run reads may be before it
	// warns (crawl.max_age_days): reuse only, never a cap on a crawl.
	DefaultMaxAgeDays = 7
	MaxAgeDaysCeiling = 365
	// MaxDepth is how many links deep a crawler follows from a seed.
	MaxDepth = 3
	// PageMaxBody is the most of one page's body the filter reads: the probe's page cap.
	PageMaxBody = probe.PageMaxBody
	// RulesVersion is the version of the scope and filter rules, part of an inventory's content
	// hash: a change to what's kept makes older inventories stale.
	RulesVersion = 1
)

// Job is what sax asks a crawler for. Every field comes from vendor.json and sax-check's flags,
// never from crawled text; a crawler treats it as limits it must not exceed and never chooses a
// host.
type Job struct {
	Seeds    []string // in-scope HTTPS URLs, the home page first
	Hosts    []string // the hosts in scope (Scope.Hosts)
	Exclude  []string // path prefixes never wanted (Scope.Exclude)
	MaxPages int
	MaxDepth int
	Deadline time.Time
	MaxBytes int64
}

// Page is one page a crawler read. Everything in it is untrusted.
type Page struct {
	// SourceURL is the URL asked for, "" when the crawler doesn't report it; URL the final one,
	// after any redirect the crawler followed.
	SourceURL, URL string
	// Status is the answer's status, 0 when the crawler doesn't report one.
	Status int
	// ContentType is the answer's, "" when the crawler doesn't report one.
	ContentType string
	Body        []byte
	Truncated   bool
	// cut is set only by this package's service layer, which cut Body at PageMaxBody (redactJob): a
	// crawler's own Truncated isn't trusted, this is.
	cut bool
	// XRobots is the answer's X-Robots-Tag, when the crawler reports headers.
	XRobots string
}

// Result is what a crawler returns.
type Result struct {
	Pages []Page
	// Stopped is why the crawl ended: done, pages, requests, bytes, time, blocked or spend.
	Stopped string
	// Skipped counts what the crawler itself left out, by reason (Reasons).
	Skipped  map[string]int
	Requests int // the requests a crawler sent itself, when it sends them
	Bytes    int64
	Credits  float64 // what a crawl service reported it used
	Evidence []Line  // crawl.json's lines about the crawler's own calls
	// SpendUSD is what a paid crawl was charged (Service.charge); Jobs how many hosted jobs ran.
	SpendUSD float64
	Jobs     int
}

// Crawler crawls a site within a Job.
type Crawler interface {
	Crawl(ctx context.Context, j Job) (Result, error)
}

// Line is one entry of crawl.json: a call a crawler made ("call": its method, the path's template,
// status, bytes and the job's ID) or a page it returned ("page": a kept page's URL and status, a
// dropped one's scheme, host and path and the reason). Never a body, a header or a query value.
type Line struct {
	Kind   string `json:"kind"`
	Method string `json:"method,omitempty"`
	Path   string `json:"path,omitempty"`
	Job    string `json:"job,omitempty"`
	URL    string `json:"url,omitempty"`
	Status int    `json:"status,omitempty"`
	Bytes  int64  `json:"bytes,omitempty"`
	Reason string `json:"reason,omitempty"`
}

// Evidence is crawl.json.
type Evidence struct {
	SchemaVersion int    `json:"schema_version"`
	Crawler       string `json:"crawler"`
	// Stopped is the crawler's own stop (Result.Stopped).
	Stopped string `json:"stopped,omitempty"`
	Lines   []Line `json:"lines"`
	// OffScopeHosts are the hosts on domains whose pages were out of scope (Filtered.OffScopeHosts):
	// names read from pages, not recommendations.
	OffScopeHosts []string `json:"off_scope_hosts,omitempty"`
	// LinesDropped counts the lines past the file's cap.
	LinesDropped int `json:"lines_dropped,omitempty"`
	// SpendUSD and Jobs are what a paid crawl was charged and how many hosted jobs ran
	// (Result.SpendUSD, Result.Jobs), written when the crawl ends, failed or not.
	SpendUSD float64 `json:"spend_usd,omitempty"`
	Jobs     int     `json:"jobs,omitempty"`
}

// maxCallLines is the most call lines crawl.json keeps.
const maxCallLines = 20000

// callLines are a crawler's own lines as crawl.json keeps them: calls only, each its method, the
// path's template and the job's ID cleaned, scrubbed of the crawler's key and cut, its status and
// bytes; never a URL or reason.
func callLines(ls []Line, key *redact.Redactor) []Line {
	field := func(s string, n int) string { return cut(key.String(mcptool.CleanMax(s, -1)), n) }
	out := []Line{}
	for _, l := range ls[:min(len(ls), maxCallLines)] {
		out = append(out, Line{Kind: "call", Method: field(l.Method, 10), Path: field(l.Path, 100), Job: field(l.Job, 128),
			Status: l.Status, Bytes: l.Bytes})
	}
	return out
}

// Reasons are the reasons a page is left out, the keys of an inventory's skipped.
var Reasons = []string{"sign_in", "out_of_scope", "blocked", "status", "not_html", "noindex", "duplicate",
	"over_limit", "robots", "too_big", "external"}

// stops are Result.Stopped's values.
var stops = []string{"done", "pages", "requests", "bytes", "time", "blocked", "spend"}

// Options are a crawl's inputs besides the crawler.
type Options struct {
	Crawler string // the crawler's name, recorded in the inventory
	Scope   *Scope
	Seeds   []string // in scope, the home page first
	Limits  Limits
	// Deadline is when the crawl must end (zero: the context's deadline). A hosted crawl's context
	// runs on past it, for its cancel and final read.
	Deadline    time.Time
	Facts       Facts
	Now         time.Time
	ContentHash string
	// Key is a hosted crawler's key, "" for none: scrubbed from everything the crawl writes after
	// sax's own decoding and cleaning (a path's escapes, a page's entities, dropped format
	// characters), and a page whose URL holds it isn't kept.
	Key Key
}

// Run asks c to crawl, filters what it returns and builds the inventory. A crawler's error with no
// page returned gives no inventory, only the evidence; with pages, both and the error.
func Run(ctx context.Context, c Crawler, o Options) (*Inventory, *Evidence, error) {
	if o.Scope == nil {
		return nil, nil, errors.New("crawl: no scope")
	}
	j := Job{Seeds: o.Seeds, Hosts: o.Scope.Hosts(), Exclude: o.Scope.Exclude(), MaxPages: o.Limits.MaxPages,
		MaxDepth: MaxDepth, MaxBytes: o.Limits.MaxBytes}
	j.Deadline = o.Deadline
	if dl, ok := ctx.Deadline(); ok && j.Deadline.IsZero() {
		j.Deadline = dl
	}
	res, err := c.Crawl(ctx, j)
	key := keyRedactor(o.Key)
	if err != nil && key != nil {
		// Cleaned whole first, so a key a dropped character split is joined before the scrub.
		if msg := mcptool.CleanMax(err.Error(), -1); key.String(msg) != msg {
			err = errors.New(key.String(msg))
		}
	}
	ev := &Evidence{SchemaVersion: 1, Crawler: o.Crawler, Lines: callLines(res.Evidence, key), SpendUSD: res.SpendUSD,
		Jobs: res.Jobs}
	if slices.Contains(stops, res.Stopped) {
		ev.Stopped = res.Stopped
	}
	if err != nil && len(res.Pages) == 0 {
		return nil, ev, err
	}
	f := Filter(res, o.Scope.withKey(key), o.Limits)
	facts := o.Facts
	facts.key = key
	ev.Lines, ev.OffScopeHosts, ev.LinesDropped = append(ev.Lines, f.Lines...), f.OffScopeHosts, f.LinesDropped
	inv := &Inventory{SchemaVersion: 1, CrawledAt: o.Now.UTC().Format(time.RFC3339), Crawler: o.Crawler,
		ContentHash: o.ContentHash, Stopped: stopped(res.Stopped, f), Requests: res.Requests, Credits: res.Credits,
		Bytes: res.Bytes, SpendUSD: res.SpendUSD, Skipped: f.Skipped, Pages: Entries(f.Kept, facts)}
	return inv, ev, err
}

// keyRedactor replaces a crawler key's forms (raw, escaped, JSON, base64); nil for no key.
func keyRedactor(k Key) *redact.Redactor {
	if k == "" {
		return nil
	}
	return redact.New([]redact.Set{{{Value: string(k)}}}, redact.Options{})
}

// stopped is the crawl's stop: the crawler's, a value it doesn't know read as done, and done read
// as pages or bytes when the filter's caps were reached.
func stopped(s string, f Filtered) string {
	if !slices.Contains(stops, s) {
		s = "done"
	}
	switch {
	case s == "done" && f.PagesFull:
		return "pages"
	case s == "done" && f.BytesFull:
		return "bytes"
	}
	return s
}
