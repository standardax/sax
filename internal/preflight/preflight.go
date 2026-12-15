// Package preflight checks a keyed run's test account before any attempt: one cheap read-only
// request per check, sent through sax's own proxy (internal/proxy) in this process, so it's
// recorded and redacted as an agent's would be and the request carries only the key's
// placeholder, which the proxy swaps for the real value within the key's scope. A check the
// account fails (the key refused, no credit, an expectation unmet) is a setup failure; one that
// got no usable answer is inconclusive. Either blocks the run (sax-check's agentRuns).
package preflight

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/standardax/sax/internal/detect"
	"github.com/standardax/sax/internal/pattern"
	"github.com/standardax/sax/internal/proxy"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/redact"
	"github.com/standardax/sax/internal/runfiles"
	"github.com/standardax/sax/internal/verdict"
)

// Bounds on what one preflight sends and reads.
const (
	MaxChecks     = 5                // checks per credential
	MaxConditions = 10               // conditions per check
	MaxJSONBody   = 16 << 10         // a POST check's JSON body
	maxRespBody   = 1 << 20          // a response read for its conditions
	requestTime   = 20 * time.Second // one request, its retry aside
	totalTime     = 60 * time.Second // the whole preflight
	maxReason     = 160              // a reason's characters
)

// Check is one request and what its answer must be.
type Check struct {
	Name    string
	Method  string // GET, HEAD or POST
	URL     string // https, on one of Key.Hosts
	Headers map[string]string
	JSON    []byte // a POST's body
	// Expect are the statuses that pass; empty: any 2xx.
	Expect []int
	// Require are conditions on the JSON body; all must hold.
	Require []Cond
	// Why says what the check is for ("the test account needs credits"), in its failure.
	Why string
	// Default marks sax's own check (no declared one): only 401, 402 and 403 fail it, and a
	// guard blocking it skips it.
	Default bool
	// Basic, for a key of several parts (Key.Parts), names the parts sent as HTTP Basic's user
	// and password ("" for none). A key's parts also go where a header value holds {{.part}}, or
	// a query value is exactly {{.part}}.
	Basic *Basic
}

// Basic names the parts a check sends as HTTP Basic's user and password.
type Basic struct{ User, Password string }

// Cond is one condition on a response's JSON body: the values at Path (internal/query's path
// language) compared by Op (eq, gt, gte, lt, lte, present, absent, contains) with Value.
type Cond struct {
	Path  string
	Op    string
	Value any
}

// Key is the credential the checks use: its real value (for the proxy alone), its
// placeholder, where the proxy may swap it, the hosts it's scoped to, and where a request puts
// the placeholder: a header (Header, with "{{.key}}" in HeaderValue), else a query parameter,
// else HTTP Basic's user.
type Key struct {
	Credential  string
	Real        string
	Placeholder string
	Placement   []string
	Hosts       []string
	Header      string
	HeaderValue string
	Query       string
	BasicUser   bool
	BasicPass   bool
	// Parts, when set, are a credential of several parts (a config suite's) in place of Real,
	// Placeholder and Placement, the one part "key"; the checks place them (Check.Basic and
	// {{.part}} markers), and Header, Query, BasicUser and BasicPass aren't read.
	Parts []Part
	// Scope, when set, is the credential's scope in place of every path on Hosts: a check must be
	// in it, and the proxy swaps only there.
	Scope []pattern.Spec
}

// Part is one part of a credential: its name, real value (for the proxy alone), placeholder and
// placement.
type Part struct {
	Name, Real, Placeholder string
	Placement               []string
}

// parts are the key's parts: Parts, else the one part "key".
func (k Key) parts() []Part {
	if len(k.Parts) > 0 {
		return k.Parts
	}
	return []Part{{Name: "key", Real: k.Real, Placeholder: k.Placeholder, Placement: k.Placement}}
}

// scrub is scrubbed of every real value of the key, in any of its encodings (escaped, base64,
// inside HTTP Basic, two parts as a Basic pair).
func (s Spec) scrub(str string) string {
	var set redact.Set
	for _, p := range s.Key.parts() {
		set = append(set, redact.Secret{Value: p.Real})
	}
	str = redact.New([]redact.Set{set}, redact.Options{Encoded: true}).String(str)
	for _, p := range s.Key.parts() {
		str = scrub(str, p.Real)
	}
	return scrub(str, "")
}

// Spec is one preflight.
type Spec struct {
	Dir     string // where the proxy writes its record (made 0700); preflight.json goes beside it
	Key     Key
	Checks  []Check
	Guards  []proxy.Guard
	Formats detect.Config
	// UserAgent and Accept are sent on every check (the static probe's, so the key is the only
	// difference from its unauthenticated read).
	UserAgent string
	Logf      func(format string, args ...any)

	// For tests: hook adjusts the proxy before it serves; retryWait is the pause before a retry.
	hook      func(*proxy.Proxy)
	retryWait time.Duration
	reqTime   time.Duration
}

// attempt is one request a check sent, and what came back to the client.
type attempt struct {
	start  time.Time // when it was sent: the proxy's line for it arrived after, and before the next attempt
	status int
	header http.Header
	body   []byte
	err    error
}

// Run runs the checks and returns the outcome; it never returns the real value in any field.
func Run(ctx context.Context, s Spec) runfiles.Preflight {
	out := runfiles.Preflight{SchemaVersion: verdict.SchemaVersion}
	if len(s.Checks) == 0 {
		out.Result = runfiles.PreflightSkipped
		return out
	}
	ctx, cancel := context.WithTimeout(ctx, totalTime)
	defer cancel()
	fail := func(msg string) runfiles.Preflight {
		out.Result, out.Message = runfiles.PreflightInconclusive, msg
		for _, c := range s.Checks {
			out.Checks = append(out.Checks, row(s, c, 0, runfiles.PreflightInconclusive, msg))
		}
		return out
	}
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		return fail("the preflight's folder couldn't be made: " + s.scrub(err.Error()))
	}
	// An earlier preflight's record (the proxy appends) is never read as this one's.
	for _, f := range []string{"requests.jsonl", proxy.RecordStatusFile, proxy.RecordErrorFile, "issued.json", "ca.pem"} {
		if err := os.Remove(filepath.Join(s.Dir, f)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fail("an earlier preflight's record couldn't be cleared: " + s.scrub(err.Error()))
		}
	}
	for _, c := range s.Checks {
		if why := s.refuse(c); why != "" {
			return fail(why)
		}
	}
	p, err := proxy.New(s.proxyConfig())
	if err != nil {
		return fail("the preflight's proxy couldn't start: " + s.scrub(err.Error()))
	}
	p.Logf = func(string, ...any) {}
	if s.Logf != nil {
		p.Logf = s.Logf
	}
	if s.hook != nil {
		s.hook(p)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		p.Shutdown(context.Background())
		return fail("the preflight's proxy couldn't listen: " + err.Error())
	}
	served := make(chan struct{})
	go func() { _ = p.Serve(ln); close(served) }()
	client := s.client(p, ln.Addr().String())
	attempts := make([][]attempt, len(s.Checks))
	for i, c := range s.Checks {
		attempts[i] = s.send(ctx, client, c)
	}
	sctx, scancel := context.WithTimeout(context.Background(), 10*time.Second)
	p.Shutdown(sctx)
	scancel()
	<-served
	_ = os.Remove(filepath.Join(s.Dir, "ca.pem")) // a run's CA is a run folder's marker (runfiles.ProxyCAFile)
	lines, lost := readRecord(s.Dir)
	if lost {
		return fail("the preflight's record lost lines, so its answers can't be trusted")
	}
	var all []attempt
	for _, as := range attempts {
		all = append(all, as...)
	}
	k := 0
	for i, c := range s.Checks {
		var ls []*proxy.Line
		for range attempts[i] {
			ls = append(ls, lineFor(lines, all, k))
			k++
		}
		res, reason, status := judge(s, c, attempts[i], ls)
		out.Checks = append(out.Checks, row(s, c, status, res, reason))
		for _, l := range ls {
			if l == nil {
				continue
			}
			for _, u := range l.Unrecognized {
				out.Warnings = append(out.Warnings, "preflight "+c.Name+": "+u.Warning())
			}
		}
	}
	out.Result, out.Message = overall(out.Checks)
	return out
}

// refuse says why c can't be sent, or "": a read (GET, HEAD or POST), over https, on one of the
// key's hosts, so the key is never put in a request the proxy wouldn't swap it in.
func (s Spec) refuse(c Check) string {
	u, err := url.Parse(c.URL)
	if err != nil || u.Scheme != "https" || u.User != nil {
		return fmt.Sprintf("preflight %s: its URL isn't an https URL", c.Name)
	}
	if c.Method != http.MethodGet && c.Method != http.MethodHead && c.Method != http.MethodPost {
		return fmt.Sprintf("preflight %s: %s isn't a read", c.Name, c.Method)
	}
	if p := u.Port(); p != "" && p != "443" {
		return fmt.Sprintf("preflight %s: its URL isn't on port 443", c.Name)
	}
	low := strings.ToLower(u.EscapedPath()) + "/"
	for _, bad := range []string{"/../", "/./", "%2f", "%5c", "%00", ";", "\\"} {
		if strings.Contains(low, bad) {
			return fmt.Sprintf("preflight %s: its path holds %q, which a server may read another way", c.Name, bad)
		}
	}
	if len(s.Key.Scope) > 0 {
		for _, sc := range s.Key.Scope {
			if _, ok := sc.MatchOn(u.Scheme, u.Host, cmpOr(u.Path, "/"), u.Query()); ok {
				return ""
			}
		}
		return fmt.Sprintf("preflight %s: %s isn't in credential %s's scope", c.Name, u.Hostname(), s.Key.Credential)
	}
	for _, h := range s.Key.Hosts {
		if pattern.HostMatchOn(h, u.Host, u.Scheme) {
			return ""
		}
	}
	return fmt.Sprintf("preflight %s: %s isn't one of the key's hosts", c.Name, u.Hostname())
}

func row(s Spec, c Check, status int, result, reason string) runfiles.PreflightCheck {
	u := c.URL
	if pu, err := url.Parse(c.URL); err == nil {
		pu.RawQuery, pu.Fragment, pu.User = "", "", nil
		u = pu.String()
	}
	return runfiles.PreflightCheck{Name: c.Name, Credential: s.Key.Credential, Method: c.Method, URL: u, Status: status,
		Result: result, Reason: s.scrub(reason)}
}

// overall: any setup failure is the result (its message the first's), else any inconclusive
// check, else a pass when any check passed, else skipped.
func overall(cs []runfiles.PreflightCheck) (string, string) {
	for _, want := range []string{runfiles.PreflightSetupFailure, runfiles.PreflightInconclusive} {
		for _, c := range cs {
			if c.Result == want {
				return want, c.Reason
			}
		}
	}
	for _, c := range cs {
		if c.Result == runfiles.PreflightPass {
			return runfiles.PreflightPass, ""
		}
	}
	msg := ""
	if len(cs) > 0 {
		msg = cs[0].Reason
	}
	return runfiles.PreflightSkipped, msg
}

func (s Spec) proxyConfig() proxy.Config {
	scope := s.Key.Scope
	if len(scope) == 0 {
		for _, h := range s.Key.Hosts {
			scope = append(scope, pattern.Spec{Host: h, Path: "/*"})
		}
	}
	parts := map[string]proxy.Part{}
	for _, p := range s.Key.parts() {
		parts[p.Name] = proxy.Part{Placeholder: p.Placeholder, Real: p.Real, Placement: p.Placement}
	}
	return proxy.Config{
		Listen:      "127.0.0.1:0",
		OutDir:      s.Dir,
		Credentials: []proxy.Credential{{Name: s.Key.Credential, Flow: "static", Scope: scope, Parts: parts}},
		Guards:      s.Guards,
		Formats:     s.Formats,
	}
}

// client sends through the proxy at addr, trusting its CA, and follows no redirect: a redirect
// to a sign-in page would read as a pass, and one would carry the key further.
func (s Spec) client(p *proxy.Proxy, addr string) *http.Client {
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(p.CACertPEM())
	pu := &url.URL{Scheme: "http", Host: addr}
	return &http.Client{
		Transport: &http.Transport{Proxy: http.ProxyURL(pu), TLSClientConfig: &tls.Config{RootCAs: pool}, DisableCompression: true},
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// send sends c, again once after a pause when a GET or HEAD got no answer, a 5xx or a 429.
func (s Spec) send(ctx context.Context, client *http.Client, c Check) []attempt {
	var as []attempt
	for try := 0; try < 2; try++ {
		a := s.once(ctx, client, c)
		as = append(as, a)
		retry := a.err != nil || a.status >= 500 || a.status == http.StatusTooManyRequests
		if !retry || try == 1 || (c.Method != http.MethodGet && c.Method != http.MethodHead) || ctx.Err() != nil {
			break
		}
		wait := s.retryWait
		if wait == 0 {
			wait = 2 * time.Second
		}
		select {
		case <-time.After(wait):
		case <-ctx.Done():
		}
	}
	return as
}

func (s Spec) once(ctx context.Context, client *http.Client, c Check) attempt {
	rt := s.reqTime
	if rt == 0 {
		rt = requestTime
	}
	rctx, cancel := context.WithTimeout(ctx, rt)
	defer cancel()
	start := time.Now()
	req, err := s.request(rctx, c)
	if err != nil {
		return attempt{start: start, err: err}
	}
	resp, err := client.Do(req)
	if err != nil {
		return attempt{start: start, err: err}
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, maxRespBody))
	return attempt{start: start, status: resp.StatusCode, header: resp.Header, body: b}
}

// request builds c's request with the key's placeholder where Key says.
func (s Spec) request(ctx context.Context, c Check) (*http.Request, error) {
	u, err := url.Parse(c.URL)
	if err != nil {
		return nil, err
	}
	k := s.Key
	switch {
	case len(k.Parts) > 0:
		if u.RawQuery != "" {
			q := u.Query()
			for key, vs := range q {
				for i, v := range vs {
					vs[i] = k.fill(v)
				}
				q[key] = vs
			}
			u.RawQuery = q.Encode()
		}
	case k.Header == "" && k.Query != "":
		q := u.Query()
		q.Set(k.Query, k.Placeholder)
		u.RawQuery = q.Encode()
	}
	var body io.Reader
	if len(c.JSON) > 0 {
		body = bytes.NewReader(c.JSON)
	}
	req, err := http.NewRequestWithContext(ctx, c.Method, u.String(), body)
	if err != nil {
		return nil, err
	}
	if s.UserAgent != "" {
		req.Header.Set("User-Agent", s.UserAgent)
	}
	req.Header.Set("Accept", "application/json")
	if len(c.JSON) > 0 {
		req.Header.Set("Content-Type", "application/json")
	}
	for name, v := range c.Headers {
		if len(k.Parts) > 0 {
			v = k.fill(v)
		}
		req.Header.Set(name, v)
	}
	switch {
	case len(k.Parts) > 0:
		if c.Basic != nil {
			req.SetBasicAuth(k.placeholder(c.Basic.User), k.placeholder(c.Basic.Password))
		}
	case k.Header != "":
		req.Header.Set(k.Header, strings.ReplaceAll(k.HeaderValue, "{{.key}}", k.Placeholder))
	case k.Query != "":
	case k.BasicUser:
		req.SetBasicAuth(k.Placeholder, "")
	case k.BasicPass:
		req.SetBasicAuth("", k.Placeholder)
	}
	return req, nil
}

// fill is v with each {{.part}} marker of the key's parts replaced by that part's placeholder.
func (k Key) fill(v string) string {
	for _, p := range k.Parts {
		v = strings.ReplaceAll(v, "{{."+p.Name+"}}", p.Placeholder)
	}
	return v
}

// placeholder is the placeholder of the part named name ("" for none).
func (k Key) placeholder(name string) string {
	for _, p := range k.Parts {
		if p.Name == name {
			return p.Placeholder
		}
	}
	return ""
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// readRecord reads the proxy's lines, and whether the record lost any.
func readRecord(dir string) ([]proxy.Line, bool) {
	if b, err := os.ReadFile(filepath.Join(dir, proxy.RecordStatusFile)); err == nil {
		if st, err := proxy.ReadRecordStatus(b); err != nil || st.Lost > 0 {
			return nil, true
		}
	}
	f, err := os.Open(filepath.Join(dir, "requests.jsonl"))
	if err != nil {
		return nil, !errors.Is(err, os.ErrNotExist)
	}
	defer f.Close()
	var out []proxy.Line
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64<<10), 64<<20)
	for sc.Scan() {
		var l proxy.Line
		if json.Unmarshal(sc.Bytes(), &l) != nil {
			return nil, true
		}
		out = append(out, l)
	}
	return out, sc.Err() != nil
}

// lineFor is attempt k's line: the last line that arrived after it was sent and before the next
// attempt was (attempts are sent one at a time, so each has at most one), or nil.
func lineFor(lines []proxy.Line, all []attempt, k int) *proxy.Line {
	var found *proxy.Line
	for i := range lines {
		t := lines[i].T
		if t.Before(all[k].start) || k+1 < len(all) && !t.Before(all[k+1].start) {
			continue
		}
		found = &lines[i]
	}
	return found
}

// judge decides one check from its last attempt and that attempt's line.
func judge(s Spec, c Check, as []attempt, ls []*proxy.Line) (result, reason string, status int) {
	host := hostOf(c.URL)
	last := as[len(as)-1]
	var line *rec.Request
	if l := ls[len(ls)-1]; l != nil {
		line = &l.Request
	}
	inc := func(why string) (string, string, int) { return runfiles.PreflightInconclusive, why, last.status }
	switch {
	case line != nil && line.Blocked != "" && c.Default:
		return runfiles.PreflightSkipped, fmt.Sprintf("the default check's request to %s is blocked by guard %q: declare credential.preflight on a read the guards allow", host, line.Blocked), 0
	case line != nil && line.Blocked != "":
		return inc(fmt.Sprintf("guard %q blocked the preflight's request to %s", line.Blocked, host))
	case line != nil && line.Refused != "":
		return inc(fmt.Sprintf("sax refused the preflight's request to %s (%s)", host, line.Refused))
	case last.err != nil:
		return inc(fmt.Sprintf("%s didn't answer the preflight (%s)", host, netReason(last.err, line)))
	case line == nil:
		return inc(fmt.Sprintf("the proxy didn't record the preflight's request to %s", host))
	case len(line.Unswapped) > 0:
		return inc(fmt.Sprintf("sax didn't put the key in the preflight's request to %s where the proxy swaps it (%s): check credential.placement", host, line.Unswapped[0].Where))
	case challenge(last):
		return inc(fmt.Sprintf("a bot wall answered the preflight on %s (%d), so the key couldn't be checked", host, last.status))
	case last.status >= 500 || last.status == http.StatusTooManyRequests:
		return inc(fmt.Sprintf("%s answered the preflight %d, twice when it could retry", host, last.status))
	}
	if !slices.Contains(line.Using, s.Key.Credential) {
		return inc(fmt.Sprintf("the preflight's request to %s didn't carry the key where the proxy swaps it: check credential.placement", host))
	}
	st := last.status
	if c.Default && st >= 300 && st < 400 {
		return inc(fmt.Sprintf("%s answered the preflight with a redirect (%d), which can't tell a working key", host, st))
	}
	if (st == http.StatusUnauthorized || st == http.StatusForbidden) && strings.HasPrefix(strings.ToLower(last.header.Get("Content-Type")), "text/html") {
		return inc(fmt.Sprintf("%s answered the preflight %d with a web page, which may be its edge's block rather than the key's refusal", host, st))
	}
	if c.Default {
		switch st {
		case http.StatusUnauthorized, http.StatusForbidden:
			return runfiles.PreflightSetupFailure, fmt.Sprintf("the test account's key was refused on %s (%d)", host, st), st
		case http.StatusPaymentRequired:
			return runfiles.PreflightSetupFailure, fmt.Sprintf("the test account can't pay on %s (402): it may have no credits left", host), st
		}
		return runfiles.PreflightPass, "", st
	}
	if !expected(c.Expect, st) {
		why := ""
		if c.Why != "" {
			why = " (" + c.Why + ")"
		}
		switch st {
		case http.StatusUnauthorized, http.StatusForbidden:
			return runfiles.PreflightSetupFailure, fmt.Sprintf("the test account's key was refused on %s (%d)%s", host, st, why), st
		case http.StatusPaymentRequired:
			return runfiles.PreflightSetupFailure, fmt.Sprintf("the test account can't pay on %s (402)%s", host, why), st
		}
		return runfiles.PreflightSetupFailure, fmt.Sprintf("%s: %s %s answered %d, not %s%s", c.Name, c.Method, host, st, expectText(c.Expect), why), st
	}
	if len(c.Require) > 0 {
		var doc any
		if err := json.Unmarshal(last.body, &doc); err != nil {
			return runfiles.PreflightSetupFailure, fmt.Sprintf("%s: %s didn't answer JSON, so its conditions can't hold", c.Name, host), st
		}
		for _, cd := range c.Require {
			if ok, got := Holds(cd, doc); !ok {
				why := ""
				if c.Why != "" {
					why = ": " + c.Why
				}
				return runfiles.PreflightSetupFailure, fmt.Sprintf("%s: %s on %s%s", c.Name, describe(cd, got), host, why), st
			}
		}
	}
	return runfiles.PreflightPass, "", st
}

func expected(want []int, st int) bool {
	if len(want) == 0 {
		return st >= 200 && st < 300
	}
	return slices.Contains(want, st)
}

func expectText(want []int) string {
	if len(want) == 0 {
		return "a 2xx"
	}
	var ss []string
	for _, w := range want {
		ss = append(ss, strconv.Itoa(w))
	}
	return strings.Join(ss, " or ")
}

func hostOf(u string) string {
	if pu, err := url.Parse(u); err == nil {
		return pu.Hostname()
	}
	return u
}

// netReason says why there was no answer, from the line when the proxy recorded one, never the
// client's error text (which may name the proxy's address).
func netReason(err error, line *rec.Request) string {
	switch {
	case line != nil && line.Lookup != "":
		return "its name didn't resolve: " + line.Lookup
	case line != nil && line.Refused == rec.RefusedAddress:
		return "its address isn't one sax connects to"
	case errors.Is(err, context.DeadlineExceeded):
		return "timed out"
	}
	return "no answer"
}

// challenge reports whether an answer is a bot wall's challenge, by the markers the static
// probe reads (its user-agent checks).
func challenge(a attempt) bool {
	h := a.header
	if h == nil {
		return false
	}
	if strings.Contains(strings.ToLower(h.Get("cf-mitigated")), "challenge") || h.Get("x-vercel-mitigated") != "" || h.Get("x-amzn-waf-action") != "" {
		return true
	}
	body := strings.ToLower(string(a.body[:min(len(a.body), 4000)]))
	return strings.Contains(body, "just a moment...") && strings.Contains(body, "challenge") ||
		strings.Contains(body, "vercel security checkpoint") || strings.Contains(body, "_incapsula_resource") ||
		strings.Contains(body, "captcha-delivery.com") || strings.Contains(body, "px-captcha")
}

// scrub keeps a reason safe to keep and show: the real value never in it, no control
// characters, at most maxReason characters.
func scrub(s, real string) string {
	if real != "" {
		s = strings.ReplaceAll(s, real, "[redacted]")
	}
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
	if r := []rune(s); len(r) > maxReason {
		s = string(r[:maxReason-1]) + "…"
	}
	return s
}
