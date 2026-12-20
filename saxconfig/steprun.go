package saxconfig

// Running setup and cleanup steps: each request sent through its credential's client, within the
// bounds steps.go checks at load, its response read, saved and issued. The rules are in
// docs/check/config-suites.md, "Setup and cleanup steps".

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/standardax/sax"
	"github.com/standardax/sax/internal/detect"
	"github.com/standardax/sax/internal/netguard"
	"github.com/standardax/sax/internal/query"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/redact"
	"github.com/standardax/sax/internal/saxhook"
)

// runState is one setup's or cleanup's values as it runs.
type runState struct {
	api       setupAPI
	rec       *sax.Record
	lists     map[string][]string
	issued    []string
	deadline  time.Time
	requests  int
	secret    func(v string) bool // whether v holds a real value the run knows
	client    func(c sax.Credential) (*http.Client, error)
	saved     []string // values saved so far
	partNames []string // credential/part issued so far
	phase     string   // "setup" or "cleanup", for the step log
	note      func(saxhook.Step)
	hide      func(cred, label, v string) error // adds a value to the run's redaction (saxhook.Hide)
	uuid      string                            // {{uuid}}: fresh for each step and item, the same across its retries and polls
	tokens    map[string]string                 // client-credentials tokens this phase obtained, by credential and request; never written anywhere
	expires   map[string]time.Time              // when each token expires (its expires_in, less a margin); zero for no expiry given
	why       map[string]string                 // a run object's ID: why it counted as the run's (runobjects.go)
	// observe, for verify steps, is told each answer a step's request got.
	observe  func(u *url.URL, status int, header http.Header, body []byte)
	header   http.Header // the last answer's headers (attempt)
	body     []byte      // the last answer's body (attemptBy)
	runToken string      // the run's token, for {{run.token}} in a verify step's URL
	// ctx is the steps' context: the run's for verify steps (a canceled run, a lost lease, stops
	// their requests and polls); setup and cleanup run detached.
	ctx context.Context
}

// runVerify runs verify steps for phase, recording each one's last answer with its headers and
// method; a step that fails (its request, its expected status, its poll) is recorded unavailable
// (status 0, with why), never as its last answer, and the others still run. A step whose URL
// names the run's token reads only after the exercise: it has no read before.
func runVerify(api setupAPI, s *sax.Setup, steps []*step, phase string, observe func(name string, q rec.Request)) error {
	rs := newRunState(api, s, nil, false)
	rs.phase = "verify " + phase
	if s != nil && saxhook.SetupContext != nil {
		rs.ctx = saxhook.SetupContext(s)
	}
	if s != nil && saxhook.RunToken != nil {
		rs.runToken = saxhook.RunToken(s)
	}
	if s != nil && saxhook.TokenRecord != nil {
		// A poll's condition may read the run's token: the only part of the record it can.
		if r, ok := saxhook.TokenRecord(rs.runToken).(*sax.Record); ok {
			rs.rec = r
		}
	}
	var errs []error
	for _, st := range steps {
		if st.tokenPath && phase == rec.PhaseBefore {
			continue
		}
		if st.pollUntil != nil && phase == rec.PhaseBefore {
			// A read before is never polled: it reads the state as the work found it.
			cp := *st
			cp.pollUntil = nil
			st = &cp
		}
		q := rec.Request{Event: rec.Event{Phase: phase}, Method: st.method, TokenURL: st.tokenURL}
		rs.observe = func(at *url.URL, code int, h http.Header, b []byte) {
			q.URL, q.Status, q.RespHeader, q.RespBody = at.String(), code, h, b
			q.Polls++
		}
		if err := rs.run(st); err != nil {
			errs = append(errs, fmt.Errorf("verify %q: %w", st.name, err))
			q.Error = err.Error()
			if !answered(q.Status) {
				// No whole answer of the vendor's (a transport error, a 5xx): unavailable. One the
				// step's own condition refused (expect, a poll that ran out) is the vendor's state.
				q.Status, q.RespHeader, q.RespBody = 0, nil, nil
			}
		}
		if q.Polls == 1 || st.pollUntil == nil {
			q.Polls = 0 // a read made once, or retried: not a poll
		}
		if q.URL == "" {
			q.Status, q.RespHeader, q.RespBody = 0, nil, nil
			if q.Error == "" {
				q.Error = "no request was made"
			}
		}
		observe(st.name, q)
	}
	return errors.Join(errs...)
}

// answered reports whether a verify read's status is a whole answer from the vendor: not none,
// not a 5xx.
func answered(status int) bool { return status != 0 && status < 500 }

func runSteps(api setupAPI, s *sax.Setup, r *sax.Record, steps []*step, cleanup bool) error {
	rs := newRunState(api, s, r, cleanup)
	var errs []error
	for _, st := range steps {
		var err error
		switch {
		case st.hook != nil:
			err = st.hook(s, r)
		default:
			err = rs.run(st)
		}
		if err != nil {
			err = fmt.Errorf("step %q: %w", st.name, err)
			if !st.continueOnFail {
				return errors.Join(append(errs, err)...)
			}
			errs = append(errs, err)
		}
	}
	if cleanup {
		return errors.Join(errs...)
	}
	return nil
}

// newRunState is the state steps run in: with a sax.Setup s, its clients and log; without one
// (this package's tests), api's client.
func newRunState(api setupAPI, s *sax.Setup, r *sax.Record, cleanup bool) *runState {
	rs := &runState{api: api, rec: r, ctx: context.Background(), lists: map[string][]string{}, tokens: map[string]string{}, expires: map[string]time.Time{}, deadline: time.Now().Add(maxStepsRuntime),
		secret: func(string) bool { return false }, phase: "setup", note: func(saxhook.Step) {},
		hide: func(string, string, string) error { return nil }, why: map[string]string{}}
	if cleanup {
		rs.phase = "cleanup"
	}
	if n, ok := api.(interface{ NoteStep(saxhook.Step) }); ok {
		rs.note = n.NoteStep // this package's tests
	}
	// Without a sax.Setup (this package's tests), the given client, still following no redirect
	// and, unless the tests allow loopback, dialing only public addresses.
	rs.client = func(c sax.Credential) (*http.Client, error) {
		cl := *api.Client(c)
		cl.Timeout = requestTimeout
		cl.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		if !allowLoopback {
			cl.Transport = publicTransport()
		}
		return &cl, nil
	}
	if s != nil {
		rs.secret = func(v string) bool { return saxhook.HoldsSecret(s, v) }
		rs.client = func(c sax.Credential) (*http.Client, error) { return saxhook.StepClient(s, c, requestTimeout) }
		if saxhook.NoteStep != nil {
			rs.note = func(e saxhook.Step) { saxhook.NoteStep(s, e) }
		}
		if saxhook.Hide != nil {
			rs.hide = func(cred, label, v string) error { return saxhook.Hide(s, cred, label, v) }
		}
	}
	return rs
}

func (rs *runState) run(st *step) (err error) {
	defer func() {
		// Setup.Issue and Setup.Client panic on a misuse: the step fails, with sax's message.
		if p := recover(); p != nil {
			err = fmt.Errorf("%v", p)
		}
	}()
	if time.Now().After(rs.deadline) {
		return fmt.Errorf("the steps ran past %s", maxStepsRuntime)
	}
	if err := rs.ctx.Err(); err != nil {
		return fmt.Errorf("the run ended: %w", err)
	}
	if st.method == "" {
		rs.uuid = newUUID()
		return rs.save(st, nil, "")
	}
	items := []string{""}
	if len(st.forEach) > 0 {
		items = rs.items(st)
		if len(items) > maxItems {
			return fmt.Errorf("%d items: at most %d", len(items), maxItems)
		}
	}
	bearer := ""
	if st.auth != nil && st.auth.kind == "client_credentials" && len(items) > 0 {
		// Once for the step, before its items: a refused token request isn't tried per item.
		cl, err := rs.client(st.cred)
		if err != nil {
			return fmt.Errorf("the credential's client: %w", err)
		}
		if bearer, err = rs.token(cl, st); err != nil {
			return err
		}
	}
	var errs []error
	succeeded := false
	// A run_objects step deletes each object it can: one that fails doesn't keep the rest.
	objects := len(st.forEach) == 1 && st.forEach[0].objects != nil
	for _, item := range items {
		rs.uuid = newUUID()
		body, err := rs.send(st, item, bearer)
		if err != nil {
			if st.stopFirst || objects {
				errs = append(errs, err)
				continue
			}
			return err
		}
		if err := rs.save(st, body, item); err != nil {
			return err
		}
		if st.issue != nil {
			if err := rs.issue(st, body, item); err != nil {
				return err
			}
		}
		succeeded = true
		if st.stopFirst {
			break
		}
	}
	if objects {
		return errors.Join(errs...)
	}
	if st.stopFirst && !succeeded {
		if len(items) == 0 {
			return errors.New("no item to try")
		}
		return fmt.Errorf("no item succeeded: %w", errors.Join(errs...))
	}
	return nil
}

// items are the step's for_each values: its sources' in order, each once, those where keeps.
func (rs *runState) items(st *step) []string {
	seen := map[string]bool{}
	var out []string
	add := func(v string) {
		if v == "" || seen[v] {
			return
		}
		if st.where != nil && !st.where(env{r: rs.rec}).Match(v) {
			return
		}
		seen[v] = true
		out = append(out, v)
	}
	for _, src := range st.forEach {
		switch {
		case src.list != "":
			for _, v := range rs.lists[src.list] {
				add(v)
			}
		case src.stateList != "":
			raw := rs.api.State(src.stateList)
			var vs []string
			if strings.HasPrefix(raw, stateListPrefix) && json.Unmarshal([]byte(strings.TrimPrefix(raw, stateListPrefix)), &vs) == nil {
				for _, v := range vs {
					add(v)
				}
			} else {
				add(raw)
			}
		case src.objects != nil:
			for _, v := range rs.objectItems(st, src.objects) {
				add(v)
			}
		case src.record != nil && rs.rec != nil:
			for _, v := range src.record.b(env{r: rs.rec}).(sax.Requests).RespAll(src.resp).All() {
				switch v.Raw().(type) {
				case string, float64:
					add(v.String()) // an expanded object (an ID's whole object) isn't an ID
				}
			}
		}
	}
	return out
}

// stateListPrefix marks a state value Setup.SetList wrote (sax's stateListMark).
const stateListPrefix = "\x1e"

// expand fills a template; esc escapes each value filled in (nil: as it is).
func (rs *runState) expand(t, item string, each map[string]any, esc func(string) (string, error)) (string, error) {
	var firstErr error
	out := tmplRE.ReplaceAllStringFunc(t, func(m string) string {
		x := tmplRE.FindStringSubmatch(m)[1]
		var v string
		switch {
		case x == "runid":
			v = rs.api.RunID()
		case x == "uuid":
			v = rs.uuid
		case x == "run.token":
			v = rs.runToken
		case x == "run_date":
			v = rs.api.RunDate()
		case stateRE.MatchString(x):
			v = rs.api.State(stateRE.FindStringSubmatch(x)[1])
		case x == "item":
			v = item
		case strings.HasPrefix(x, "item."):
			v = field(item, strings.TrimPrefix(x, "item."))
		case strings.HasPrefix(x, "each."):
			v = text(each[strings.TrimPrefix(x, "each.")])
		case partRE.MatchString(x):
			return m // the client swaps it
		}
		if esc != nil {
			e, err := esc(v)
			if err != nil && firstErr == nil {
				firstErr = fmt.Errorf("%s: %w", m, err)
			}
			return e
		}
		return v
	})
	return out, firstErr
}

// urlValueRE is what a value filled into a URL may be: an ID's characters, never empty.
var urlValueRE = regexp.MustCompile(`^[A-Za-z0-9_-]{1,200}$`)

// pathValue is a value filled into a URL: one path segment or query value of letters, digits,
// _ and -, so it can't reach another path, add a parameter, or be decoded into either.
func pathValue(v string) (string, error) {
	if !urlValueRE.MatchString(v) {
		if v == "" {
			return "", errors.New("empty (a state or item not set)")
		}
		return "", errors.New("a value filled into a URL is 1 to 200 letters, digits, _ and -")
	}
	return v, nil
}

func hasControl(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}

func nonEmpty(v string) (string, error) {
	if v == "" {
		return "", errors.New("empty")
	}
	return noControl(v)
}

func noControl(v string) (string, error) {
	if hasControl(v) {
		return "", errors.New("a value may not hold a control character")
	}
	return v, nil
}

func field(item, key string) string {
	var m map[string]any
	if json.Unmarshal([]byte(item), &m) != nil {
		return ""
	}
	return text(m[key])
}

func text(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case json.Number:
		return x.String()
	case bool:
		return strconv.FormatBool(x)
	case nil:
		return ""
	}
	b, _ := json.Marshal(v)
	return string(b)
}

// send makes the step's request for item, with its retries and poll, and returns the response's
// parsed JSON (nil when it isn't JSON). Errors name the step's URL as written, never a body.
func (rs *runState) send(st *step, item, bearer string) (any, error) {
	p, err := rs.expand(st.pathTmpl, item, nil, pathValue)
	if err != nil {
		return nil, fmt.Errorf("%s %s: %w", st.method, st.pathTmpl, err)
	}
	u := &url.URL{Scheme: st.scheme, Host: st.host, Path: unescapePath(p), RawPath: p}
	if len(st.query) > 0 {
		q := url.Values{}
		for _, kv := range st.query {
			v, err := rs.expand(kv[1], item, nil, pathValue)
			if err != nil {
				return nil, err
			}
			q.Add(kv[0], v)
		}
		u.RawQuery = q.Encode()
	}
	if !saxhook.InScope(st.cred, u) {
		return nil, fmt.Errorf("%s %s://%s%s: not in credential %q's scope", st.method, st.scheme, st.host, st.pathTmpl, st.cred.Name)
	}
	var body []byte
	ctype := ""
	switch {
	case st.jsonBody != nil:
		v, err := rs.fill(st.jsonBody, item)
		if err != nil {
			return nil, err
		}
		body, _ = json.Marshal(v)
		ctype = "application/json"
	case st.form != nil:
		f := url.Values{}
		for _, kv := range st.form {
			v, err := rs.expand(kv[1], item, nil, noControl)
			if err != nil {
				return nil, err
			}
			f.Add(kv[0], v)
		}
		body = []byte(f.Encode())
		ctype = "application/x-www-form-urlencoded"
	}
	cl, err := rs.client(st.cred)
	if err != nil {
		return nil, fmt.Errorf("%s: the credential's client: %w", st.method+" "+st.pathTmpl, err)
	}
	what := st.method + " " + st.scheme + "://" + st.host + st.pathTmpl
	start := time.Now()
	// A verify step's poll: each attempt bounded by what's left of its window, an answer only
	// taken while the window is open, and the last answer the vendor gave in it kept when the
	// window closes on an attempt in flight (the poll ran out: a failing condition, not an
	// unavailable read).
	polling := rs.observe != nil && st.pollUntil != nil
	window := start.Add(st.pollMax)
	var last *polled
	for {
		var parsed any
		var status int
		for attempt := 1; ; attempt++ {
			var code int
			var b []byte
			var err error
			if polling {
				code, b, err = rs.attemptBy(window, cl, st, u, body, ctype, item, what, attempt, bearer)
			} else {
				code, b, err = rs.attempt(cl, st, u, body, ctype, item, what, attempt, bearer)
			}
			if polling && last != nil && !time.Now().Before(window) && rs.ctx.Err() == nil {
				// The window closed on this attempt: the vendor's last answer in it stands.
				rs.observe(u, last.code, last.header, last.body)
				return last.ranOut(st, what)
			}
			if err != nil {
				if rs.observe != nil {
					rs.observe(u, 0, nil, nil) // no answer: an earlier attempt's isn't the state now
				}
				return nil, err
			}
			if polling && time.Now().After(window) {
				// The first answer came after the window: none came in it.
				rs.observe(u, 0, nil, nil)
				return nil, fmt.Errorf("%s: no answer within the poll's %s", what, st.pollMax)
			}
			if rs.observe != nil {
				rs.observe(u, code, rs.header, b)
			}
			status = code
			if status == http.StatusUnauthorized && bearer != "" {
				// The API refused the token: a later step obtains a new one.
				delete(rs.tokens, tokenKey(st))
			}
			if slices.Contains(st.retryOn, status) && attempt < st.attempts {
				if err := rs.sleep(st.wait); err != nil {
					return nil, fmt.Errorf("%s: %v", what, err)
				}
				continue
			}
			if !statusOK(status, st.expect) {
				return nil, fmt.Errorf("%s: status %d", what, status)
			}
			if polling && !pollAvailable(status) {
				// Not the vendor's state (a 5xx, a refusal of the credential or the rate): the poll
				// stops, and the read is unavailable.
				return nil, fmt.Errorf("%s: status %d isn't the vendor's state", what, status)
			}
			dec := json.NewDecoder(bytes.NewReader(b))
			dec.UseNumber() // IDs stay exact: no float conversion
			if dec.Decode(&parsed) != nil {
				parsed = nil
			}
			break
		}
		if polling {
			last = &polled{code: status, header: rs.header, body: rs.lastBody(), parsed: parsed}
		}
		// A poll's condition reads only a 2xx answer: another (a 404 before the object exists) is
		// the state, but not the one awaited.
		if st.pollUntil == nil || (!polling || status >= 200 && status < 300) && st.pollUntil(env{r: rs.rec}).Match(parsed) {
			return parsed, nil
		}
		if time.Since(start)+st.pollEvery > st.pollMax {
			if st.pollContinue {
				return parsed, nil
			}
			return nil, fmt.Errorf("%s: the poll's condition didn't hold within %s", what, st.pollMax)
		}
		if err := rs.sleep(st.pollEvery); err != nil {
			return nil, fmt.Errorf("%s: %v", what, err)
		}
	}
}

// polled is a verify poll's last answer in its window.
type polled struct {
	code   int
	header http.Header
	body   []byte
	parsed any
}

// ranOut is what a poll whose window closed returns: its last answer under on_timeout
// "continue", else the condition's failure.
func (p *polled) ranOut(st *step, what string) (any, error) {
	if st.pollContinue {
		return p.parsed, nil
	}
	return nil, fmt.Errorf("%s: the poll's condition didn't hold within %s", what, st.pollMax)
}

// pollAvailable reports whether a polled answer is the vendor's state: not a 5xx, and not a
// refusal of the credential or the rate (401, 403, 407, 408, 429).
func pollAvailable(status int) bool {
	switch status {
	case 401, 403, 407, 408, 429:
		return false
	}
	return status >= 200 && status < 500
}

// lastBody is the body of the last answer attempt read (attemptBy keeps it).
func (rs *runState) lastBody() []byte { return rs.body }

// attemptBy is attempt bounded by by as well as the steps' deadline.
func (rs *runState) attemptBy(by time.Time, cl *http.Client, st *step, u *url.URL, body []byte, ctype, item, what string, n int, bearer string) (int, []byte, error) {
	if rs.deadline.Before(by) {
		by = rs.deadline
	}
	code, b, err := rs.attemptUntil(by, cl, st, u, body, ctype, item, what, n, bearer)
	rs.body = b
	return code, b, err
}

// attempt sends the step's request once and reads its response whole (at most maxResponse).
// Its errors say what failed, never what a URL, header or body held.
func (rs *runState) attempt(cl *http.Client, st *step, u *url.URL, body []byte, ctype, item, what string, n int, bearer string) (int, []byte, error) {
	return rs.attemptUntil(rs.deadline, cl, st, u, body, ctype, item, what, n, bearer)
}

// attemptUntil is attempt bounded by until.
func (rs *runState) attemptUntil(until time.Time, cl *http.Client, st *step, u *url.URL, body []byte, ctype, item, what string, n int, bearer string) (int, []byte, error) {
	ctx, cancel := context.WithDeadline(rs.ctx, until)
	defer cancel()
	var rd io.Reader = http.NoBody
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, st.method, u.String(), rd)
	if err != nil {
		return 0, nil, fmt.Errorf("%s: the request can't be made", what)
	}
	for _, h := range st.headers {
		v, err := rs.expand(h[1], item, nil, noControl)
		if err != nil {
			return 0, nil, err
		}
		req.Header.Set(h[0], v)
	}
	if ctype != "" {
		req.Header.Set("Content-Type", ctype)
	}
	if a := st.auth; a != nil {
		switch a.kind {
		case "basic":
			// Markers in the userinfo: the client sends it as Basic auth, and the credential's swap
			// transport puts the real values in its components.
			pass := ""
			if a.password != "" {
				pass = "{{." + a.password + "}}"
			}
			req.SetBasicAuth("{{."+a.user+"}}", pass)
		case "bearer", "header":
			v := "{{." + a.part + "}}"
			if a.scheme != "" {
				v = a.scheme + " " + v
			}
			req.Header.Set(a.header, v)
		case "client_credentials":
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
	}
	if rs.requests++; rs.requests > maxRequests {
		return 0, nil, fmt.Errorf("%s: more than %d requests in these steps", what, maxRequests)
	}
	if err := publicHost(ctx, u.Hostname()); err != nil {
		return 0, nil, fmt.Errorf("%s: %v", what, err)
	}
	sent := time.Now()
	resp, err := cl.Do(req)
	logged := saxhook.Step{Phase: rs.phase, Name: st.name, Method: st.method, URL: st.written(), Attempt: n,
		Millis: time.Since(sent).Milliseconds()}
	if len(st.forEach) == 1 && st.forEach[0].objects != nil && item != "" {
		logged.Object = &rec.StepObject{Kind: st.forEach[0].objects.k.kind, ID: item, Why: rs.why[item]}
	}
	if err != nil {
		logged.Error = safeErr(err)
		rs.note(logged)
		return 0, nil, fmt.Errorf("%s: %s", what, safeErr(err))
	}
	logged.Status = resp.StatusCode
	rs.header = resp.Header.Clone()
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse+1))
	logged.Millis = time.Since(sent).Milliseconds()
	switch {
	case err != nil:
		logged.Error = "reading the response failed"
	case len(b) > maxResponse:
		logged.Error = "response too large"
	}
	rs.note(logged)
	if err != nil {
		return 0, nil, fmt.Errorf("%s: reading the response failed", what)
	}
	if len(b) > maxResponse {
		return 0, nil, fmt.Errorf("%s: response larger than %d bytes", what, maxResponse)
	}
	return resp.StatusCode, b, nil
}

// sleep waits d, unless that would pass the steps' deadline or the steps' context ends first.
func (rs *runState) sleep(d time.Duration) error {
	if time.Now().Add(d).After(rs.deadline) {
		return fmt.Errorf("the steps would run past %s", maxStepsRuntime)
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-rs.ctx.Done():
		return fmt.Errorf("the run ended: %w", rs.ctx.Err())
	}
}

func unescapePath(p string) string {
	u, err := url.PathUnescape(p)
	if err != nil {
		return p
	}
	return u
}

// safeErr is a transport error without what a URL or a header could carry: its kind only.
func safeErr(err error) string {
	var ne net.Error
	switch {
	case errors.As(err, &ne) && ne.Timeout():
		return "timed out"
	case errors.Is(err, context.Canceled):
		return "canceled"
	}
	var ue *url.Error
	if errors.As(err, &ue) {
		return "the request failed (" + strings.ToLower(ue.Op) + ")"
	}
	return "the request failed"
}

func statusOK(code int, expect []int) bool {
	if len(expect) == 0 {
		return code/100 == 2
	}
	return slices.Contains(expect, code)
}

// publicHost refuses a host that is, or resolves to, a loopback, private, link-local or
// unspecified address: steps reach the vendor's API, never the machine or its network.
// The lookup runs under ctx, so it ends with the steps' deadline.
func publicHost(ctx context.Context, host string) error {
	if allowLoopback {
		return nil
	}
	addrs, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return errors.New("the host doesn't resolve")
	}
	for _, a := range addrs {
		if ip := a.IP; ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsUnspecified() {
			return errors.New("the host resolves to a local or private address")
		}
	}
	return nil
}

// publicTransport dials public addresses only (netguard.Public), checked on the address dialed.
func publicTransport() *http.Transport {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.Proxy = nil
	d := &net.Dialer{Timeout: 10 * time.Second, Control: func(_, address string, _ syscall.RawConn) error {
		ap, err := netip.ParseAddrPort(address)
		if err != nil || !netguard.Public(ap.Addr().Unmap()) {
			return errors.New("refused: not a public address")
		}
		return nil
	}}
	t.DialContext = d.DialContext
	return t
}

func isLoopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// fill is a JSON body with its strings' templates filled.
func (rs *runState) fill(n *node, item string) (any, error) {
	switch n.kind {
	case 's':
		return rs.expand(n.str, item, nil, noControlText)
	case 'o':
		m := map[string]any{}
		for _, k := range n.keys {
			v, err := rs.fill(n.obj[k], item)
			if err != nil {
				return nil, err
			}
			m[k] = v
		}
		return m, nil
	case 'a':
		out := make([]any, len(n.arr))
		for i, x := range n.arr {
			v, err := rs.fill(x, item)
			if err != nil {
				return nil, err
			}
			out[i] = v
		}
		return out, nil
	}
	return n.plain(), nil
}

// noControlText allows newlines and tabs (a body's text), not other control characters.
func noControlText(v string) (string, error) {
	for _, r := range v {
		if (r < 0x20 && r != '\n' && r != '\t' && r != '\r') || r == 0x7f {
			return "", errors.New("a value may not hold a control character")
		}
	}
	return v, nil
}

// save stores the step's saves from its response (or templates).
func (rs *runState) save(st *step, body any, item string) error {
	for _, s := range st.saves {
		var vals []string
		if s.path != "" {
			got, _ := query.GetNamed(body, s.path)
			if len(got) == 0 && !emptyAt(body, s.path) {
				// Not an empty answer: a shape that changed. A guard reading the list would hide nothing.
				return fmt.Errorf("save %s %q: the response has nothing at %q", s.into, s.key, s.path)
			}
			for _, n := range got {
				// The load refuses a path naming a secret's place; a * over an object takes names
				// the path doesn't spell, so they're checked here (and never quoted: they're the
				// response's).
				if slices.ContainsFunc(n.Keys, secretName) {
					return fmt.Errorf("save %s %q: a value at %q is in a secret's place; state and lists are visible to the agent and the record (use issue)", s.into, s.key, s.path)
				}
				v := n.Value
				switch v.(type) {
				case string, float64, json.Number, bool:
				default:
					return fmt.Errorf("save %s %q: the value at %q is an object or a list; save a field of it", s.into, s.key, s.path)
				}
				if t := text(v); t != "" {
					vals = append(vals, t)
				}
			}
		} else {
			v, err := rs.expand(s.value, item, nil, noControl)
			if err != nil {
				return err
			}
			vals = []string{v}
		}
		for _, v := range vals {
			if s.path != "" && !saveTypes[s.typ].MatchString(v) {
				return fmt.Errorf("save %s %q: a value at %q isn't of type %s", s.into, s.key, s.path, s.typ)
			}
			if len(v) > maxSaved || hasControl(v) {
				return fmt.Errorf("save %s %q: a value longer than %d characters or holding a control character", s.into, s.key, maxSaved)
			}
			if rs.secretLike(v) || s.secretFormat != nil && s.secretFormat(v) {
				return fmt.Errorf("save %s %q: a value looks like a secret; state and lists are visible to the agent and the record (use issue)", s.into, s.key)
			}
		}
		rs.saved = append(rs.saved, vals...)
		switch s.into {
		case "state":
			if len(vals) == 0 {
				return fmt.Errorf("save state %q: the response has nothing at %q", s.key, s.path)
			}
			if len(vals) > 1 && !s.first {
				return fmt.Errorf("save state %q: %d values at %q; add \"first\": true to keep the first, or save a list", s.key, len(vals), s.path)
			}
			rs.api.Set(s.key, vals[0])
		case "list":
			rs.lists[s.key] = append(rs.lists[s.key], vals...)
		case "state_list":
			rs.api.SetList(s.key, vals...)
		}
	}
	return nil
}

// emptyAt reports whether path reads nothing because the list it walks is empty ("*.id" on [],
// "items.*.id" on {"items": []}), not because the response has another shape.
func emptyAt(body any, path string) bool {
	prefix, _, ok := strings.Cut(path, "*")
	if !ok {
		return false
	}
	container := body
	if p := strings.TrimSuffix(prefix, "."); p != "" {
		got, _ := query.Get(body, p)
		if len(got) != 1 {
			return false
		}
		container = got[0]
	}
	switch c := container.(type) {
	case []any:
		return len(c) == 0
	case map[string]any:
		return len(c) == 0
	}
	return false
}

// secretLike reports whether v is a value issued so far, or matches a built-in secret format.
func (rs *runState) secretLike(v string) bool {
	if rs.secret(v) || rs.holdsToken(v) || slices.ContainsFunc(rs.issued, func(is string) bool { return overlaps(v, is) }) {
		return true
	}
	return len(detect.Builtin().Detect(v, detect.Position{Where: detect.Text})) > 0
}

// issue issues the step's parts from its response: per element of each, or from the response.
func (rs *runState) issue(st *step, body any, item string) error {
	is := st.issue
	elems := []any{body}
	if is.each != "" {
		got, _ := query.Get(body, is.each)
		elems = got
	}
	parts := map[string]string{}
	for _, el := range elems {
		m, _ := el.(map[string]any)
		for _, p := range is.parts {
			name, err := rs.expand(p[0], item, m, nil)
			if err != nil {
				return err
			}
			got, _ := query.Get(el, p[1])
			v := ""
			if len(got) > 0 {
				v = text(got[0])
			}
			if v == "" {
				if is.required {
					return fmt.Errorf("issue %s: no value for part %s at %q", is.cred.Name, name, p[1])
				}
				continue
			}
			if len(v) < redact.MinLen {
				return fmt.Errorf("issue %s: part %s is shorter than %d characters, too short to redact", is.cred.Name, name, redact.MinLen)
			}
			if !credNameRE.MatchString(name) || len(name) > 64 {
				return fmt.Errorf("issue %s: part name %q: up to 64 letters, digits, '.', '_' and '-'", is.cred.Name, name)
			}
			if len(v) > maxIssuedValue || hasControl(v) {
				return fmt.Errorf("issue %s: part %s is longer than %d characters or holds a control character", is.cred.Name, name, maxIssuedValue)
			}
			if strings.TrimSpace(v) != v {
				return fmt.Errorf("issue %s: part %s starts or ends with whitespace", is.cred.Name, name)
			}
			if rs.holdsToken(v) {
				return fmt.Errorf("issue %s: part %s holds a client-credentials token the steps obtained: it stays with sax", is.cred.Name, name)
			}
			if rs.secret(v) {
				return fmt.Errorf("issue %s: part %s holds a credential's real value", is.cred.Name, name)
			}
			if v == rs.api.RunID() || v == rs.api.RunDate() || slices.Contains(rs.saved, v) {
				return fmt.Errorf("issue %s: part %s equals the run ID, the run's date or a saved value: redacting it would hide them", is.cred.Name, name)
			}
			if _, dup := parts[name]; dup || slices.Contains(rs.partNames, is.cred.Name+"/"+name) {
				return fmt.Errorf("issue %s: part %s issued twice", is.cred.Name, name)
			}
			parts[name] = v
		}
	}
	if len(rs.issued)+len(parts) > maxIssued {
		return fmt.Errorf("issue %s: more than %d parts in a run", is.cred.Name, maxIssued)
	}
	total := 0
	for _, v := range rs.issued {
		total += len(v)
	}
	for _, v := range parts {
		total += len(v)
	}
	if total > maxIssuedBytes {
		return fmt.Errorf("issue %s: more than %d characters issued in a run", is.cred.Name, maxIssuedBytes)
	}
	if len(parts) > 0 {
		rs.api.Issue(is.cred, parts)
		for k, v := range parts {
			rs.issued = append(rs.issued, v)
			rs.partNames = append(rs.partNames, is.cred.Name+"/"+k)
		}
	}
	return nil
}

var credNameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`)

// written is the step's URL as the config writes it, its templates unfilled: what the run's step
// log shows, never a value a template took from a response, the state or an item.
func (st *step) written() string {
	u := st.scheme + "://" + st.host + st.pathTmpl
	for i, kv := range st.query {
		sep := "&"
		if i == 0 {
			sep = "?"
		}
		v := kv[1]
		// A value the config wrote whole, on a key named like a secret, isn't logged: an author
		// may have pasted one there that no credential declares.
		if !strings.Contains(v, "{{") && v != "" && (secretName(kv[0]) || detect.IsSlot(detect.Query, kv[0])) {
			v = "[redacted]"
		}
		u += sep + kv[0] + "=" + v
	}
	return u
}

// newUUID is a random version-4 UUID, for {{uuid}}.
func newUUID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic("sax: no randomness for {{uuid}}: " + err.Error())
	}
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	h := hex.EncodeToString(b[:])
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}

// holdsToken reports whether v is, holds or (8 characters or more) is part of a token this phase
// obtained.
func (rs *runState) holdsToken(v string) bool {
	for _, t := range rs.tokens {
		if overlaps(v, t) {
			return true
		}
	}
	return false
}

// overlaps reports whether v holds secret, or is a part of it at least redact.MinLen long.
func overlaps(v, secret string) bool {
	return strings.Contains(v, secret) || len(v) >= redact.MinLen && strings.Contains(secret, v)
}

// tokenRE is what an access token may hold: printable ASCII, no space (RFC 6750's b64token and
// the opaque tokens servers issue).
var tokenRE = regexp.MustCompile(`^[\x21-\x7e]+$`)

// token is the client-credentials access token for st's credential, obtained once a phase: a
// form POST of grant_type=client_credentials to the credential's exact token URL, the client's ID
// and secret as HTTP Basic markers the swap transport fills, through the step's own client. The
// token stays in this phase's memory: never in the state, a list, an issued part, the step log or
// an error. Errors say what was wrong with the answer, never what it held.
func (rs *runState) token(cl *http.Client, st *step) (string, error) {
	a := st.auth
	key := tokenKey(st)
	if t, ok := rs.tokens[key]; ok && (rs.expires[key].IsZero() || time.Now().Before(rs.expires[key])) {
		return t, nil
	}
	what := "the token request (POST " + a.tokenURL + ")"
	// a.tokenURL is the credential's token_url pattern written out (exactURL): the swap transport
	// fills the client's parts there, and nowhere off its scope.
	u, err := url.Parse(a.tokenURL)
	if err != nil {
		return "", fmt.Errorf("%s: the URL doesn't parse", what)
	}
	f := url.Values{"grant_type": {"client_credentials"}}
	if a.scope != "" {
		f.Set("scope", a.scope)
	}
	if a.audience != "" {
		f.Set("audience", a.audience)
	}
	body := f.Encode()
	ctx, cancel := context.WithDeadline(rs.ctx, rs.deadline)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "POST", a.tokenURL, strings.NewReader(body))
	if err != nil {
		return "", fmt.Errorf("%s: the request can't be made", what)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	req.SetBasicAuth("{{."+a.user+"}}", "{{."+a.password+"}}")
	// Room for the token request and the step's own, so a token isn't obtained for nothing.
	if rs.requests+2 > maxRequests {
		return "", fmt.Errorf("%s: more than %d requests in these steps", what, maxRequests)
	}
	if time.Now().After(rs.deadline) {
		return "", fmt.Errorf("%s: the steps ran past %s", what, maxStepsRuntime)
	}
	rs.requests++
	if err := publicHost(ctx, u.Hostname()); err != nil {
		return "", fmt.Errorf("%s: %v", what, err)
	}
	sent := time.Now()
	resp, err := cl.Do(req)
	logged := saxhook.Step{Phase: rs.phase, Name: st.name + " (token)", Method: "POST", URL: a.tokenURL, Attempt: 1}
	if err != nil {
		logged.Error, logged.Millis = safeErr(err), time.Since(sent).Milliseconds()
		rs.note(logged)
		return "", fmt.Errorf("%s: %s", what, safeErr(err))
	}
	defer resp.Body.Close()
	b, rerr := io.ReadAll(io.LimitReader(resp.Body, maxResponse+1))
	logged.Status, logged.Millis = resp.StatusCode, time.Since(sent).Milliseconds()
	if rerr != nil {
		logged.Error = "reading the response failed"
	}
	rs.note(logged)
	switch {
	case rerr != nil:
		return "", fmt.Errorf("%s: reading the response failed", what)
	case resp.StatusCode/100 != 2:
		return "", fmt.Errorf("%s: status %d", what, resp.StatusCode)
	case len(b) > maxResponse:
		return "", fmt.Errorf("%s: response larger than %d bytes", what, maxResponse)
	}
	var tr struct {
		AccessToken any `json:"access_token"`
		TokenType   any `json:"token_type"`
		ExpiresIn   any `json:"expires_in"`
	}
	if json.Unmarshal(b, &tr) != nil {
		return "", fmt.Errorf("%s: the answer isn't a JSON object", what)
	}
	tok, _ := tr.AccessToken.(string)
	if tok == "" {
		return "", fmt.Errorf("%s: the answer has no access_token", what)
	}
	if len(tok) > maxToken || !tokenRE.MatchString(tok) || strings.Contains(tok, "{{") || strings.Contains(tok, "}}") {
		// Printable ASCII with no space, and never a {{.part}} marker the swap transport would fill.
		return "", fmt.Errorf("%s: the access_token is longer than %d characters, or holds a space, a control or non-ASCII character or {{ }}", what, maxToken)
	}
	if len(tok) < redact.MinLen {
		return "", fmt.Errorf("%s: the access_token is shorter than %d characters", what, redact.MinLen)
	}
	if tt, ok := tr.TokenType.(string); tr.TokenType != nil && (!ok || !strings.EqualFold(tt, "bearer")) {
		return "", fmt.Errorf("%s: token_type isn't bearer: a step sends only bearer tokens", what)
	}
	if err := rs.hide(st.cred.Name, "step_token", tok); err != nil {
		return "", fmt.Errorf("%s: %v", what, err)
	}
	rs.tokens[key] = tok
	delete(rs.expires, key)
	if secs, ok := tr.ExpiresIn.(float64); ok && secs > 0 {
		// Obtained again once within 10 seconds of expiring, or past half its life if it's that short.
		life := time.Duration(secs * float64(time.Second))
		rs.expires[key] = sent.Add(life - min(10*time.Second, life/2))
	}
	return tok, nil
}

// tokenKey names a client-credentials token: its credential and the request's scope and audience.
func tokenKey(st *step) string {
	return st.cred.Name + "\x00" + st.auth.scope + "\x00" + st.auth.audience
}
