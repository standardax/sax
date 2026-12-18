package sax

import (
	"cmp"
	"fmt"
	"mime"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/verdict"
)

// A vendor's rate-limit refusal that the run's own traffic didn't cause: the account's other traffic (other attempts
// on the same key, setup, earlier runs in the same window) used the limit up, which is the test's fault, so it voids
// a failed run. It's the agent's only when the agent's own burst inside the attempt explains it.

// burstWindow and burstRequests are the agent's own burst: burstRequests of its requests to the host within
// burstWindow, the refusal included.
const (
	burstWindow   = 10 * time.Second
	burstRequests = 10
)

// rateLimitFault is the void fault for the first of the agent's requests to the product's hosts that the vendor
// refused with a 429 the agent didn't cause alone (agentBurst), none in a keyless run, where every answer is the
// vendor's to a key it doesn't know.
func rateLimitFault(rr *rec.Record, hosts []string) (verdict.Fault, bool) {
	if rr.Keyless != nil {
		return verdict.Fault{}, false
	}
	seen := map[string]bool{}
	stream := requestStream(rr)
	for i, sq := range stream {
		q := sq.q
		host := rateLimitHost(q, hosts)
		if host == "" || q.Status != 429 || seen[host] || edgeRefusal(q) {
			continue
		}
		seen[host] = true
		n, alone := agentBurst(stream, i, host)
		if alone {
			continue
		}
		note := fmt.Sprintf("the vendor rate-limited the agent on %s when it had sent %s there in %s, the refused one included: the account's other traffic "+
			"(other attempts on the same key, setup, earlier runs) used the limit up; run fewer attempts on the key at once",
			host, plural(n, "request"), burstWindow)
		return verdict.Fault{Kind: verdict.FaultSetup, Subkind: verdict.SubRateLimit, Effect: verdict.FaultVoid, Note: note,
			Evidence: []verdict.Event{sq.ref}}, true
	}
	return verdict.Fault{}, false
}

// rateLimitHost is q's host, lower-cased, when q is one of the agent's own requests to one of hosts (or a subdomain)
// that left sax and wasn't a CONNECT; "" otherwise.
func rateLimitHost(q rec.Request, hosts []string) string {
	if !agentsOwn(q) || q.Method == "CONNECT" || q.Blocked != "" || q.Refused != "" {
		return ""
	}
	u, err := url.Parse(q.URL)
	if err != nil || !onHosts(u.Hostname(), hosts) {
		return ""
	}
	return strings.ToLower(u.Hostname())
}

// streamReq is one request of the run's, the agent's or the exercised app's, with how a verdict cites it.
type streamReq struct {
	q   rec.Request
	ref verdict.Event
}

// requestStream is the agent's requests, then the exercised app's, ordered by when each was sent (stably: on a tie,
// the agent's first, each in its record's order): the traffic the vendor saw, which a rate limit and a cassette's
// replays read as one.
func requestStream(rr *rec.Record) []streamReq {
	out := make([]streamReq, 0, len(rr.Requests))
	for i, q := range rr.Requests {
		out = append(out, streamReq{q, verdict.Event{Kind: "request", Index: i}})
	}
	if rr.Exercise != nil {
		for i, q := range rr.Exercise.Requests {
			out = append(out, streamReq{q, verdict.Event{Kind: "exercise_request", Index: i}})
		}
		slices.SortStableFunc(out, func(a, b streamReq) int { return cmp.Compare(a.q.At, b.q.At) })
	}
	return out
}

// agentBurst counts the run's own requests to host (requestStream: the agent's and the exercised app's) in the window
// before the 429 at index i, the 429 included, and reports whether they explain it: burstRequests within
// burstWindow, or as many as a limit the answer names (rateLimitOf) within its window (burstWindow when it names
// none).
func agentBurst(stream []streamReq, i int, host string) (n int, alone bool) {
	at := stream[i].q.At
	count := func(w time.Duration) int {
		c := 0
		for j, sq := range stream {
			q := sq.q
			// Sent before it, or at the same instant and recorded no later: never a request after the 429.
			if d := at - q.At; (d > 0 || d == 0 && j <= i) && d <= w && rateLimitHost(q, []string{host}) == host {
				c++
			}
		}
		return c
	}
	n = count(burstWindow)
	if n >= burstRequests {
		return n, true
	}
	// A limit with no window may be per second or per minute: the agent's when it sent as many in either.
	if limit, w, named := rateLimitOf(stream[i].q.RespHeader); limit > 0 && (count(w) >= limit || !named && count(time.Minute) >= limit) {
		return n, true
	}
	return n, false
}

// limitHeaders are the headers that name a rate limit's size, the first number in their value.
var limitHeaders = []string{"RateLimit-Limit", "X-RateLimit-Limit", "X-Rate-Limit-Limit"}

var (
	firstNumberRE = regexp.MustCompile(`\d+`)
	windowParamRE = regexp.MustCompile(`(?i)\bw=(\d+)`)
)

// rateLimitOf is the limit a 429's headers name and its window: RateLimit-Policy's or RateLimit-Limit's `w=` seconds
// when given (named), else burstWindow. 0 when no header names one.
func rateLimitOf(h map[string][]string) (limit int, w time.Duration, named bool) {
	get := func(k string) string {
		for name, vs := range h {
			if strings.EqualFold(name, k) && len(vs) > 0 {
				return vs[0]
			}
		}
		return ""
	}
	for _, k := range limitHeaders {
		if m := firstNumberRE.FindString(get(k)); m != "" {
			limit, _ = strconv.Atoi(m)
			break
		}
	}
	w = burstWindow
	for _, k := range []string{"RateLimit-Policy", "RateLimit-Limit"} {
		if m := windowParamRE.FindStringSubmatch(get(k)); m != nil {
			if s, err := strconv.Atoi(m[1]); err == nil && s > 0 {
				return limit, time.Duration(s) * time.Second, true
			}
		}
	}
	return limit, w, false
}

// edgeMarks are the headers a CDN or WAF sets on a request it challenged or blocked itself.
var edgeMarks = []string{"Cf-Mitigated", "X-Vercel-Mitigated", "X-Amzn-Waf-Action", "X-Datadome", "X-Iinfo", "X-Px-Block"}

// edgeRefusal reports whether a 429 is an edge's bot wall rather than the API's rate limit: an HTML page, or a CDN or
// WAF mitigation header. A bot wall is the product's to fix, never the test's load.
func edgeRefusal(q rec.Request) bool {
	for name := range q.RespHeader {
		for _, m := range edgeMarks {
			if strings.EqualFold(name, m) {
				return true
			}
		}
	}
	for name, vs := range q.RespHeader {
		if strings.EqualFold(name, "Content-Type") && len(vs) > 0 {
			if mt, _, err := mime.ParseMediaType(vs[0]); err == nil && mt == "text/html" {
				return true
			}
		}
	}
	return false
}

func plural(n int, what string) string {
	if n == 1 {
		return "1 " + what
	}
	return strconv.Itoa(n) + " " + what + "s"
}
