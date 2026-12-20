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
// on the same key, setup, earlier runs in the same window) used the limit up, which is the test's fault. It voids a
// failed run only when the failure plausibly follows from it (rateLimitCause); otherwise it's shown and the run is
// graded on its evidence. A refusal is the agent's when the run's own burst inside the attempt explains it, or when it
// continues a throttle the agent's own burst set off.

// burstWindow and burstRequests are the agent's own burst: burstRequests of its requests to the host within
// burstWindow, the refusal included.
const (
	burstWindow   = 10 * time.Second
	burstRequests = 10
)

// continueSlack is added to a throttle's bound (the window that tripped, or the wait the refusal gave) for a refusal
// to continue it: the vendor's clock and ours differ a little.
const continueSlack = time.Second

// A judged 429: the stream index of a refusal on the product's hosts and whether the run's own traffic explains it.
type judged429 struct {
	i    int
	host string
	n    int // the run's requests to the host in burstWindow up to it, the refusal included
	ours bool
}

// judge429s judges every 429 the product's hosts answered the run with, in the order sent (none in a keyless run,
// where every answer is the vendor's to a key it doesn't know; never an edge's bot wall). A refusal is the run's own
// when its burst explains it (agentBurst), or when it continues a throttle such a refusal set off on the same host:
// sent within that refusal's bound (the window that tripped, or the wait it gave when longer, plus continueSlack),
// with no answer from the vendor on the host but 429s since. Otherwise it's ours: other traffic used the limit up.
func judge429s(stream []streamReq, hosts []string) []judged429 {
	type throttle struct {
		at, bound time.Duration
	}
	open := map[string]*throttle{}
	var out []judged429
	for i, sq := range stream {
		q := sq.q
		host := rateLimitHost(q, hosts)
		if host == "" {
			continue
		}
		if q.Status != 429 || edgeRefusal(q) {
			if q.Status != 429 && reachedVendor(q) {
				delete(open, host) // the vendor answered on the merits: any throttle has ended
			}
			continue
		}
		n, tripped := agentBurst(stream, i, host)
		j := judged429{i: i, host: host, n: n}
		switch {
		case tripped > 0:
			open[host] = &throttle{at: q.At, bound: max(tripped, retryAfter(q.RespHeader)) + continueSlack}
		case open[host] != nil && q.At-open[host].at <= open[host].bound:
			// Still the agent's own throttle: measured from the refusal that set it off, never extended by this one.
		default:
			j.ours = true
		}
		out = append(out, j)
	}
	return out
}

// rateLimitFault is the fault for the 429s on the product's hosts that the run's own traffic doesn't explain
// (judge429s), every host's, each cited (at most 20); false when there's none. Its effect is void until the grader
// knows whether one of them caused the failure (settleRateLimit).
func rateLimitFault(rr *rec.Record, hosts []string) (verdict.Fault, bool) {
	if rr.Keyless != nil {
		return verdict.Fault{}, false
	}
	stream := requestStream(rr)
	var ev []verdict.Event
	var first *judged429
	for _, j := range judge429s(stream, hosts) {
		if !j.ours {
			continue
		}
		if first == nil {
			first = &j
		}
		if len(ev) < maxRateLimitEvidence {
			ev = append(ev, stream[j.i].ref)
		}
	}
	if first == nil {
		return verdict.Fault{}, false
	}
	return verdict.Fault{Kind: verdict.FaultSetup, Subkind: verdict.SubRateLimit, Effect: verdict.FaultVoid, Note: rateLimitNote(*first), Evidence: ev}, true
}

// rateLimitNote says, in words, what a 429 of ours was.
func rateLimitNote(j judged429) string {
	return fmt.Sprintf("the vendor rate-limited the agent on %s when it had sent %s there in %s, the refused one included: the account's other traffic "+
		"(other attempts on the same key, setup, earlier runs) used the limit up; run fewer attempts on the key at once",
		j.host, plural(j.n, "request"), burstWindow)
}

// maxRateLimitEvidence is how many 429s the rate-limit fault cites.
const maxRateLimitEvidence = 20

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
	ask := askTurns(rr)
	for i, q := range rr.Requests {
		if ask[q.Turn] {
			continue // a follow-up's request (an Ask turn's) isn't the task's traffic
		}
		out = append(out, streamReq{q, verdict.Event{Kind: "request", Index: i}})
	}
	if rr.Exercise != nil {
		for i, q := range rr.Exercise.Requests {
			out = append(out, streamReq{q, verdict.Event{Kind: "exercise_request", Index: i}})
		}
	}
	// A line is written when its request ends: sorted by when each was sent.
	slices.SortStableFunc(out, func(a, b streamReq) int { return cmp.Compare(a.q.At, b.q.At) })
	return out
}

// agentBurst counts the run's own requests to host (requestStream: the agent's and the exercised app's) that reached
// the vendor in the window before the 429 at index i, the 429 included, and reports whether they explain it:
// burstRequests within burstWindow, or more than a limit the answer states (rateLimitsOf) within that limit's window.
// Under a limit of L the run's own L-th request is let through, so the refusal is its alone only when it had already
// sent L before it. tripped is the window of the stated limit that explains it, the shortest first, or for the burst
// rule unnamedWindow; 0 when nothing does.
func agentBurst(stream []streamReq, i int, host string) (n int, tripped time.Duration) {
	at := stream[i].q.At
	count := func(w time.Duration) int {
		c := 0
		for j, sq := range stream {
			q := sq.q
			// Sent before it, or at the same instant and recorded no later: never a request after the 429. A request
			// the vendor's API never saw isn't counted (reachedVendor).
			if d := at - q.At; (d > 0 || d == 0 && j <= i) && d <= w && rateLimitHost(q, []string{host}) == host &&
				(j == i || reachedVendor(q)) {
				c++
			}
		}
		return c
	}
	n = count(burstWindow)
	for _, l := range rateLimitsOf(stream[i].q.RespHeader, stream[i].q.RespBody) {
		if count(l.window) > l.limit {
			return n, l.window
		}
	}
	if n >= burstRequests {
		return n, unnamedWindow // a limit the vendor didn't state: its window is a guess, the common minute
	}
	return n, 0
}

// A stated rate limit: at most limit requests in window.
type statedLimit struct {
	limit  int
	window time.Duration
}

// unnamedWindow is the window of a limit whose answer names none: the longest common one, a minute, so that a
// per-minute limit the agent overran alone isn't blamed on other traffic. A wait the answer gives (retryAfter) is the
// time until the limit frees up, never more than the window, so a longer one lengthens it (up to maxWaitWindow).
// Only a limit stated per window of a size it doesn't name (X-RateLimit-Limit-Window) takes a shorter wait as its
// window, at least minWindow: a sandbox that allows one request per window and says "retry after 1 s" resets
// within about a second, so a request the agent sent 15 s earlier didn't use it.
const (
	unnamedWindow = time.Minute
	minWindow     = time.Second
	maxWaitWindow = 24 * time.Hour
)

// retryAfter is the wait a 429 gives in whole or decimal seconds (Retry-After, or the non-standard X-Retry-After):
// 0 when it gives none, an HTTP date, or nothing above 0.
func retryAfter(h map[string][]string) time.Duration {
	for _, k := range []string{"Retry-After", "X-Retry-After"} {
		for name, vs := range h {
			if !strings.EqualFold(name, k) || len(vs) == 0 {
				continue
			}
			if f, err := strconv.ParseFloat(strings.TrimSpace(vs[0]), 64); err == nil && f > 0 && f <= maxWindowSeconds {
				return time.Duration(f * float64(time.Second))
			}
		}
	}
	return 0
}

// limitHeaders are the headers that name a rate limit's size, the first number in their value; each may carry a
// suffix (limitSuffixes) naming its window, as in X-RateLimit-Limit-Minute.
var limitHeaders = []string{"RateLimit-Limit", "X-RateLimit-Limit", "X-Rate-Limit-Limit"}

// limitSuffixes are the suffixes of limitHeaders read, with the window each names (0: none named; perWindow: a
// window of a size it doesn't name). Others (-Month,
// -Year, -Tokens) are ignored: an account's quota, or not a count of requests.
var limitSuffixes = map[string]time.Duration{
	"": 0, "-second": time.Second, "-minute": time.Minute, "-hour": time.Hour, "-day": 24 * time.Hour,
	"-window": perWindow, "-requests": 0,
}

var (
	firstNumberRE = regexp.MustCompile(`\d+`)
	windowParamRE = regexp.MustCompile(`(?i)\bw=(\d+)`)
	quotaParamRE  = regexp.MustCompile(`(?i)\bq=(\d+)`)
)

// perWindow marks a limit stated per window of a size the header doesn't name (limitSuffixes).
const perWindow time.Duration = -1

// maxWindowSeconds bounds a `w=` window (a year), so a huge one can't overflow a Duration.
const maxWindowSeconds = 366 * 24 * 3600

// rateLimitsOf is every limit a 429's headers state, each above 0, with its window: each RateLimit-Policy item with
// a quota and a window; each limit header's, with its suffix's window, or for a bare RateLimit-Limit its own `w=`
// seconds or its policy item's (rateLimitWindow), else unnamedWindow or the longer wait the answer gives; a
// per-window limit (-Window) takes the wait, at least minWindow, as its window. A window the 429's body names in
// words (bodyWindow) is the window of every limit whose header names none.
func rateLimitsOf(h map[string][]string, body []byte) []statedLimit {
	unnamed, window := unnamedWindow, unnamedWindow
	if ra := retryAfter(h); ra > 0 {
		unnamed = max(unnamedWindow, min(ra, maxWaitWindow))
		window = min(max(ra, minWindow), unnamed)
	}
	if w := bodyWindow(body); w > 0 {
		unnamed, window = w, w // the refusal's own words name the window the headers don't
	}
	policies := policyItems(h)
	var out []statedLimit
	for _, p := range policies {
		if p.quota > 0 && p.window > 0 {
			out = append(out, statedLimit{limit: p.quota, window: p.window})
		}
	}
	for name, vs := range h {
		for _, base := range limitHeaders {
			if len(name) < len(base) || !strings.EqualFold(name[:len(base)], base) {
				continue
			}
			w, ok := limitSuffixes[strings.ToLower(name[len(base):])]
			if !ok {
				continue
			}
			for _, v := range vs {
				n, err := strconv.Atoi(firstNumberRE.FindString(v))
				if err != nil || n <= 0 {
					continue
				}
				lw := w
				if lw == 0 && len(name) == len(base) && strings.EqualFold(base, "RateLimit-Limit") {
					lw = rateLimitWindow(v, n, policies)
				}
				switch lw {
				case 0:
					lw = unnamed
				case perWindow:
					lw = window
				}
				out = append(out, statedLimit{limit: n, window: lw})
			}
		}
	}
	// In a fixed order, whatever the header map's: shortest window first, then smallest limit.
	slices.SortFunc(out, func(a, b statedLimit) int {
		return cmp.Or(cmp.Compare(a.window, b.window), cmp.Compare(a.limit, b.limit))
	})
	return out
}

// bodyWindowRE finds a window named in words ("rate limit exceeded: 1 per second", "Per Minute limit").
var bodyWindowRE = regexp.MustCompile(`(?i)\bper[ _-]?(second|minute|hour|day)\b`)

// bodyWindows are the windows bodyWindowRE's units name.
var bodyWindows = map[string]time.Duration{"second": time.Second, "minute": time.Minute, "hour": time.Hour, "day": 24 * time.Hour}

// bodyWindow is the window a 429's body names in words, when it names exactly one unit (its first 4 KiB read); 0
// otherwise (none, or several: the body can't say which limit tripped).
func bodyWindow(body []byte) time.Duration {
	if len(body) > 4096 {
		body = body[:4096]
	}
	var w time.Duration
	for _, m := range bodyWindowRE.FindAllSubmatch(body, -1) {
		u := bodyWindows[strings.ToLower(string(m[1]))]
		if w != 0 && u != w {
			return 0
		}
		w = u
	}
	return w
}

// A RateLimit-Policy item: its quota and window (0: none it names).
type policyItem struct {
	quota  int
	window time.Duration
}

// policyItems are RateLimit-Policy's items, comma-separated, in the order sent: each one's quota (its q= or, in the
// older form, its first number) and its w= window (seconds, above 0, at most maxWindowSeconds).
func policyItems(h map[string][]string) []policyItem {
	var out []policyItem
	for name, vs := range h {
		if !strings.EqualFold(name, "RateLimit-Policy") {
			continue
		}
		for _, v := range vs {
			for _, item := range strings.Split(v, ",") {
				var p policyItem
				if m := quotaParamRE.FindStringSubmatch(item); m != nil {
					p.quota, _ = strconv.Atoi(m[1])
				} else if n, err := strconv.Atoi(strings.TrimSpace(strings.SplitN(item, ";", 2)[0])); err == nil {
					p.quota = n
				}
				p.window = windowParam(item)
				out = append(out, p)
			}
		}
	}
	return out
}

// rateLimitWindow is the window of a bare RateLimit-Limit whose value is v and limit n: its own w=, else the
// window of the one RateLimit-Policy item whose quota is n (the first such), else the only item's when the policy
// has one; 0 when none says (never a window guessed from another limit's item).
func rateLimitWindow(v string, n int, policies []policyItem) time.Duration {
	if w := windowParam(v); w > 0 {
		return w
	}
	for _, p := range policies {
		if p.quota == n && p.window > 0 {
			return p.window
		}
	}
	if len(policies) == 1 {
		return policies[0].window
	}
	return 0
}

// windowParam is the w= seconds a header item names, 0 for none, 0 or more than maxWindowSeconds.
func windowParam(item string) time.Duration {
	if m := windowParamRE.FindStringSubmatch(item); m != nil {
		if s, err := strconv.Atoi(m[1]); err == nil && s > 0 && s <= maxWindowSeconds {
			return time.Duration(s) * time.Second
		}
	}
	return 0
}

// reachedVendor reports whether the vendor's API saw q, as far as the record shows: it was answered (not the
// proxy's own 502 for a host it couldn't reach, nor after a failed lookup), not from sax fix's cassette, and not by
// an edge's bot wall in front of the API.
func reachedVendor(q rec.Request) bool {
	return q.Lookup == "" && q.Status != 0 && q.Replay != "hit" && !(q.Status >= 400 && edgeRefusal(q)) &&
		!(q.Status == 502 && string(q.RespBody) == rec.BadGatewayBody)
}

// edgeMarks are the headers a CDN or WAF sets on a request it challenged or blocked itself.
var edgeMarks = []string{"Cf-Mitigated", "X-Vercel-Mitigated", "X-Amzn-Waf-Action", "X-Datadome", "X-Iinfo", "X-Px-Block"}

// edgeRefusal reports whether a 429 is an edge's bot wall rather than the API's rate limit: an HTML page, or a CDN or
// WAF mitigation header. A bot wall is the product's to fix, never the test's load.
func edgeRefusal(q rec.Request) bool {
	if edgeMitigated(q) {
		return true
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

// edgeMitigated reports whether a CDN or WAF says it challenged or blocked q itself (edgeMarks). An HTML answer
// alone doesn't say so for a 401 or 403: many APIs' servers answer a bad key with an HTML error page.
func edgeMitigated(q rec.Request) bool {
	for name := range q.RespHeader {
		for _, m := range edgeMarks {
			if strings.EqualFold(name, m) {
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
