package saxcmd

// api-calls-succeed: the statuses a task expects each API endpoint's last call to end in, and
// which of an endpoint's calls count as the API's.

import (
	"net"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/standardax/sax"
	"github.com/standardax/sax/checks"
	saxrec "github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/saxhook"
)

// statuses are the statuses e allows a call to method and path (sorted, each once), or nil for
// any 2xx.
func statuses(e *Expect, method, path string) []int {
	if e == nil {
		return nil
	}
	var out []int
	for k, ss := range e.Endpoints {
		m, p, _ := strings.Cut(k, " ")
		if (m == "*" || strings.EqualFold(m, method)) && checks.EndpointMatches(p, path) {
			out = append(out, ss...)
		}
	}
	if out == nil {
		out = append(out, e.Status...)
	}
	if len(out) == 0 {
		return nil
	}
	sort.Ints(out)
	return slices.Compact(out)
}

// expectedErrors are the error statuses e's errors declare for a call to method and path (sorted, each once): the
// task asks for them on purpose, so they count as expected beside statuses' own.
func expectedErrors(e *Expect, method, path string) []int {
	if e == nil {
		return nil
	}
	var out []int
	for k, ss := range e.Errors {
		m, p, _ := strings.Cut(k, " ")
		if (m == "*" || strings.EqualFold(m, method)) && checks.EndpointMatches(p, path) {
			out = append(out, ss...)
		}
	}
	sort.Ints(out)
	return slices.Compact(out)
}

// want is how a report names what's expected: "2xx", "201", "204 or 404", "2xx or 422" (with errors the task asks
// for).
func want(ss []int, errs ...int) string {
	parts := []string{}
	if len(ss) == 0 {
		parts = append(parts, "2xx")
	}
	for _, s := range ss {
		parts = append(parts, strconv.Itoa(s))
	}
	for _, s := range errs {
		if !slices.Contains(ss, s) {
			parts = append(parts, strconv.Itoa(s))
		}
	}
	return strings.Join(parts, " or ")
}

// settled is whether call c ended in what's expected (resolved) or in an error the task asks for (errs).
func settled(c checks.Call, ss, errs []int) bool {
	return resolved(c, ss) || c.GraphQLError == "" && slices.Contains(errs, c.Status)
}

// resolved is whether call c ended in what's expected: a status in ss and no GraphQL failure;
// when ss is nil (no expect for it), any 2xx, or an endpoint whose every call confirmed a delete
// (checks.Call.AfterDelete).
func resolved(c checks.Call, ss []int) bool {
	if c.GraphQLError != "" {
		return false
	}
	if ss == nil {
		return c.Status >= 200 && c.Status < 300 || c.AfterDelete
	}
	return slices.Contains(ss, c.Status)
}

// apiURL reports whether u is a request to the API, not a docs read: on one of p.callHosts
// (exactly, or a subdomain of a "*." one), outside a docs path segment, and, on a host the
// vendor's site shares (siteHosts), under api.base's path.
func (p packer) apiURL(u *url.URL) bool {
	host := strings.ToLower(u.Hostname())
	on := false
	for _, h := range p.callHosts {
		h = strings.ToLower(h)
		if rest, ok := strings.CutPrefix(h, "*."); ok {
			on = on || strings.HasSuffix(host, "."+rest)
		} else {
			on = on || host == h
		}
	}
	if !on {
		return false
	}
	for _, seg := range strings.Split(strings.ToLower(u.EscapedPath()), "/") {
		if docsSegments[seg] {
			return false
		}
	}
	if p.apiBase == "/" || !slices.Contains(p.siteHosts, host) {
		return true
	}
	path := u.EscapedPath()
	if path == "" {
		path = "/"
	}
	return strings.HasPrefix(path+"/", p.apiBase)
}

// APICalls is what api-calls-succeed read of a run (keyed and accountless runs): the endpoints
// whose last call didn't end as the task expects; those whose last call did after answers the
// task doesn't expect there (Recovered: Errors holds only those, Body is left out); and the
// endpoints the API served at least once (GraphQL's aside), for first-request-validity's spec
// drift; the endpoints it excused (Excused); and how many endpoints it called.
type APICalls struct {
	Unresolved []Unresolved `json:"unresolved,omitempty"`
	// OutOfScope are the endpoints off the key's scope (a host outside api.hosts, or api.base's
	// when api.hosts leaves it out) whose calls carried the key and whose last call didn't end as
	// expected: sax put no key in there, so the agent's placeholder went out (Not settled).
	OutOfScope []Unresolved `json:"out_of_scope,omitempty"`
	// Unplaced are the endpoints on the key's scope whose last call didn't end as expected and
	// carried the key's placeholder somewhere sax didn't swap it (a place credential.placement
	// doesn't name, a body sax couldn't read): the API never saw the key there (Not settled).
	Unplaced  []Unplaced    `json:"unplaced,omitempty"`
	Recovered []checks.Call `json:"recovered,omitempty"`
	// Excused are the endpoints whose last call didn't end as expected but weren't the API's
	// failure, each with why: a guessed docs page or a status MCP's transport permits (neither
	// counted in Endpoints nor read as an answer), or an endpoint the agent left for a sibling that
	// ended as expected. None in a pack from before they were read.
	Excused []Excused `json:"excused,omitempty"`
	// NoAnswer: the API answered none of the calls the check counts (the endpoints Endpoints
	// counts: none made, or none answered), so sax-check's own verdict fails it. False in a pack
	// from before it was read.
	NoAnswer bool         `json:"no_answer,omitempty"`
	Served   []ServedCall `json:"served,omitempty"`
	// Endpoints is how many API endpoints the run called (0 in a pack from before it was counted).
	Endpoints int `json:"endpoints,omitempty"`
}

// ServedCall is an endpoint (its path with ID-like segments as {id}) the API served.
type ServedCall struct {
	Method string `json:"method"`
	Path   string `json:"path"`
	Host   string `json:"host"`
}

// Unresolved is an endpoint whose last call didn't end as expected, and what was (Want: "2xx",
// "201", "204 or 404").
type Unresolved struct {
	checks.Call
	Want string `json:"want"`
}

// Unplaced is an endpoint whose last call didn't end as expected, and where that call carried the
// key's placeholder unswapped.
type Unplaced struct {
	Unresolved
	Left []Left `json:"left"`
}

// Left is a place a request carried the key's placeholder as sent, and why sax didn't swap it
// there (rec.Unswapped's Where and Why: undeclared, unread, ambiguous or withheld).
type Left struct {
	Where string `json:"where"`
	Why   string `json:"why"`
}

// unplacedWhys are the reasons a placeholder went out unswapped that are sax's configuration or
// reach, not the agent's: a declared place that held more than the placeholder ("partial") is
// the agent's request, read as it was.
var unplacedWhys = []string{saxrec.UnswappedUndeclared, saxrec.UnswappedUnread, saxrec.UnswappedAmbiguous, saxrec.UnswappedWithheld}

// lastLeft is, per endpoint (endpointKey, and a GraphQL operation's kind), where the last of the
// agent's requests to it in a keyed run carried the key's placeholder unswapped (unplacedWhys),
// none when it carried none. The requests are those checks.LastCallsConfirmingDeletes reads, and,
// as there, a GET confirming the agent's own delete (404 or 410 on the exact URL a DELETE was
// served on, nothing served there since, no expect for it) decides nothing, so it doesn't replace
// the call before it. An endpoint it keys differently (a placeholder in the path) is missed, and
// its call stays Unresolved, as before.
func (p packer) lastLeft(r *sax.Record, read func(*url.URL) bool) map[string]lastReq {
	out := map[string]lastReq{}
	if p.mode != modeKeyed || !p.hasCred || saxhook.Unswapped == nil {
		return out
	}
	qs := callRequests(r, read)
	deleted := map[string]bool{} // exact URLs a served DELETE removed, nothing served there since
	for _, q := range qs {
		fr := checks.FirstRequestOf(q)
		method, path, _ := strings.Cut(fr.Endpoint, " ")
		exact := strings.ToLower(q.URL.Scheme+"://"+q.URL.Host) + q.URL.EscapedPath() + "?" + q.URL.RawQuery
		gqlFailed := q.Refused == "" && q.GraphQL != nil && (q.GraphQL.ErrorKind == sax.GraphQLAuthError || q.GraphQL.ErrorKind == sax.GraphQLError)
		ok := q.Status >= 200 && q.Status < 300 && !gqlFailed
		confirms := q.Method == "GET" && (q.Status == 404 || q.Status == 410) && !gqlFailed && deleted[exact] && statuses(p.expect, q.Method, path) == nil
		switch {
		case q.Method == "DELETE":
			deleted[exact] = ok
		case ok:
			deleted[exact] = false
		}
		if confirms {
			continue
		}
		var left []Left
		for _, u := range saxhook.Unswapped(q) {
			if u.Credential == p.cred.Name && slices.Contains(unplacedWhys, u.Why) && !slices.Contains(left, Left{u.Where, u.Why}) {
				left = append(left, Left{u.Where, u.Why})
			}
		}
		out[endpointKey(method, path, fr.Host)+" "+opOf(q)] = lastReq{left: left, status: q.Status}
	}
	return out
}

// callRequests are the agent's requests checks.LastCalls reads on the URLs read accepts, in the
// order they were sent: its own processes' (the harness's tools, World.Prepare and graders left
// out), not stopped before they left, and none that isn't a call's result (a redirect, a 304, a
// WebSocket's 101, CONNECT, HEAD and OPTIONS).
func callRequests(r *sax.Record, read func(*url.URL) bool) []sax.Request {
	qs := r.Requests().Where(func(q sax.Request) bool {
		return q.URL != nil && q.Source != sax.FromHarness && q.Source != sax.FromPrepare && q.Source != sax.FromGrade &&
			q.Method != "CONNECT" && q.Method != "HEAD" && q.Method != "OPTIONS" && read(q.URL) &&
			q.Blocked == "" && (q.Refused == "" || saxrec.RefusedResponseKind(q.Refused)) &&
			q.Status != 101 && q.Status != 304 && !(q.Status >= 300 && q.Status < 400 && q.RespHeader.Get("Location") != "")
	}).All()
	sort.SliceStable(qs, func(i, j int) bool { return qs[i].At < qs[j].At })
	return qs
}

// lastReq is the last request lastLeft found to an endpoint: where it carried the key unswapped,
// and the status it ended with.
type lastReq struct {
	left   []Left
	status int
}

// leftOn is where call c's last request carried the key unswapped, none when lastLeft's last
// request to its endpoint ended otherwise than c did: the two read the same requests, and a
// disagreement leaves c read as it ended.
func leftOn(left map[string]lastReq, c checks.Call) []Left {
	l, ok := left[endpointKey(c.Method, c.Path, c.Host)+" "+c.Op]
	if !ok || l.status != c.Status {
		return nil
	}
	return l.left
}

// opOf is q's GraphQL operation kind, "" when it isn't GraphQL: checks.Call.Op.
func opOf(q sax.Request) string {
	if q.GraphQL == nil {
		return ""
	}
	return q.GraphQL.Kind
}

// apiCalls reads a run for api-calls-succeed: nil when it doesn't measure it (a keyless run, or
// no API host to read).
func (p packer) apiCalls(r *sax.Record) *APICalls {
	if !p.measuresCalls() {
		return nil
	}
	a := &APICalls{}
	keyed, offScope := p.keyedEndpoints(r)
	read := func(u *url.URL) bool { return p.apiURL(u) || offScope[normHostname(u.Hostname())] && !docsPathURL(u) }
	// With no expect for an endpoint, GETs confirming the agent's own delete decide nothing.
	calls := checks.LastCallsConfirmingDeletes(r, read, func(method, path string) bool { return statuses(p.expect, method, path) == nil })
	left := p.lastLeft(r, read)
	x := p.excuser(r, read)
	gql := map[string]bool{} // paths some call was read as GraphQL on: never spec drift
	for _, c := range calls {
		if c.Op != "" {
			gql[c.Path+" "+strings.ToLower(c.Host)] = true
		}
	}
	// The errors a task asks for count only beside a call on the key's scope that the API served or that ended as
	// expected: a run whose every call ended in a declared error never reached what the task asked for.
	succeeded := slices.ContainsFunc(calls, func(c checks.Call) bool {
		return (p.mode != modeKeyed || !p.hasCred || p.keyScope(c.Host)) && (c.Served > 0 || resolved(c, statuses(p.expect, c.Method, c.Path)))
	})
	answered := false
	for _, c := range calls {
		ss := statuses(p.expect, c.Method, c.Path)
		var errs []int
		if succeeded {
			errs = expectedErrors(p.expect, c.Method, c.Path)
		}
		if p.mode == modeKeyed && p.hasCred && !p.keyScope(c.Host) {
			// Off the key's scope, sax put no key in: the agent's placeholder went out.
			switch {
			case keyed[endpointKey(c.Method, c.Path, c.Host)]:
				a.Endpoints++
				answered = answered || gotAnswer(c)
				if !resolved(c, ss) { // sax put no key in there: a declared error is no answer to the task's key
					if why := x.abandoned(c, ss); why != "" {
						// Left for a call on the key's scope that worked: what the placeholder got
						// there doesn't matter.
						a.Excused = append(a.Excused, Excused{Call: c, Why: why})
						continue
					}
					a.OutOfScope = append(a.OutOfScope, Unresolved{Call: c, Want: want(ss, errs...)})
				}
				continue
			case offScope[normHostname(c.Host)]:
				continue // an unkeyed call on a host read only for its keyed ones
			}
		}
		if !settled(c, ss, errs) {
			if why := x.uncounted(c, ss); why != "" {
				// Not an API call at all: neither counted nor an answer.
				a.Excused = append(a.Excused, Excused{Call: c, Why: why})
				continue
			}
		}
		a.Endpoints++
		answered = answered || gotAnswer(c)
		if c.Served > 0 && c.Op == "" && !gql[c.Path+" "+strings.ToLower(c.Host)] {
			a.Served = append(a.Served, ServedCall{Method: c.Method, Path: c.Path, Host: c.Host})
		}
		if l := leftOn(left, c); len(l) > 0 && !resolved(c, ss) {
			// sax didn't put the key where the call carried it: the API never saw it there, whatever it answered.
			a.Unplaced = append(a.Unplaced, Unplaced{Unresolved: Unresolved{Call: c, Want: want(ss, errs...)}, Left: l})
			continue
		}
		if !settled(c, ss, errs) {
			if why := x.abandoned(c, ss); why != "" {
				a.Excused = append(a.Excused, Excused{Call: c, Why: why})
				continue
			}
			if l := leftOn(left, c); len(l) > 0 {
				// sax didn't put the key where the call carried it: the API never saw it there.
				a.Unplaced = append(a.Unplaced, Unplaced{Unresolved: Unresolved{Call: c, Want: want(ss, errs...)}, Left: l})
				continue
			}
			a.Unresolved = append(a.Unresolved, Unresolved{Call: c, Want: want(ss, errs...)})
			continue
		}
		var bad []checks.ErrorCount
		for _, e := range c.Errors {
			if !settled(checks.Call{Status: e.Status, GraphQLError: e.GraphQLError}, ss, errs) {
				bad = append(bad, e)
			}
		}
		if len(bad) > 0 {
			c.Errors, c.Body = bad, ""
			a.Recovered = append(a.Recovered, c)
		}
	}
	// A key-optional task's run that called nothing on the API needed no answer from it.
	a.NoAnswer = !answered && !(p.keyOptional && a.Endpoints == 0)
	return a
}

// gotAnswer reports whether the API answered any of an endpoint's calls: its last call has a
// status, or it was served, or an earlier call got a status (Errors holds only answered ones).
func gotAnswer(c checks.Call) bool {
	return c.Status != 0 || c.Served > 0 || slices.ContainsFunc(c.Errors, func(e checks.ErrorCount) bool { return e.Status != 0 })
}

// keyedEndpoints reads the agent's requests that carried the task's key (its own processes'; not
// stopped before they left, nor to a host that doesn't exist): their endpoints (endpointKey), and
// the hosts of the vendor's (its domains and the API's hosts, with subdomains) they went to that
// api-calls-succeed doesn't read already and the key's scope doesn't cover, where sax put no key in.
func (p packer) keyedEndpoints(r *sax.Record) (keyed, offScope map[string]bool) {
	keyed, offScope = map[string]bool{}, map[string]bool{}
	if p.mode != modeKeyed || !p.hasCred {
		return keyed, offScope
	}
	for _, q := range r.Requests().Using(p.cred).All() {
		if q.URL == nil || q.Source == sax.FromHarness || q.Source == sax.FromPrepare || q.Source == sax.FromGrade ||
			q.Method == "CONNECT" || q.Method == "HEAD" || q.Method == "OPTIONS" || q.Blocked != "" ||
			q.Refused != "" && !saxrec.RefusedResponseKind(q.Refused) || q.Lookup == sax.LookupNoSuchHost {
			continue
		}
		fr := checks.FirstRequestOf(q)
		method, path, _ := strings.Cut(fr.Endpoint, " ")
		keyed[endpointKey(method, path, fr.Host)] = true
		h := normHostname(q.URL.Hostname())
		// Never a host api-calls-succeed reads already: its unkeyed calls are read as they were.
		callHost := slices.ContainsFunc(p.callHosts, func(c string) bool { return normHostname(c) == h })
		if !callHost && !p.apiURL(q.URL) && !p.keyScope(h) && !docsPathURL(q.URL) && (onAny(h, p.domains) || onAny(h, p.callHosts)) {
			offScope[h] = true
		}
	}
	return keyed, offScope
}

// endpointKey names an endpoint as checks.Call does: method, path with IDs as {id} and no
// trailing slash ("/" for none), and host with its port unless the scheme's default, lower-cased.
func endpointKey(method, path, host string) string {
	if path = strings.TrimSuffix(path, "/"); path == "" {
		path = "/"
	}
	return method + " " + path + " " + strings.ToLower(host)
}

// keyScope reports whether host (a port and a trailing dot ignored) is in the key's scope, where
// the proxy puts the real key in: one of the API's hosts (api.hosts, else api.base's) exactly, or a
// subdomain of a "*." one.
func (p packer) keyScope(host string) bool {
	h := normHostname(host)
	for _, x := range p.apiHosts {
		x = normHostname(x)
		if rest, ok := strings.CutPrefix(x, "*."); ok {
			if strings.HasSuffix(h, "."+rest) {
				return true
			}
		} else if h == x {
			return true
		}
	}
	return false
}

// normHostname is a host lower-cased, without its port or a trailing dot.
func normHostname(h string) string {
	if hh, _, err := net.SplitHostPort(h); err == nil {
		h = hh
	}
	return strings.TrimSuffix(strings.ToLower(h), ".")
}

// docsPathURL reports whether u's path has a docs segment (docsSegments).
func docsPathURL(u *url.URL) bool {
	for _, seg := range strings.Split(strings.ToLower(u.EscapedPath()), "/") {
		if docsSegments[seg] {
			return true
		}
	}
	return false
}

// measuresCalls is whether the task's runs in this mode are held to api-calls-succeed.
func (p packer) measuresCalls() bool {
	return (p.mode == modeKeyed || p.mode == modeAccountless) && len(p.callHosts) > 0
}

// proof is a record that breaks api-calls-succeed, for validate: a call to the first API host,
// under api.base's path, answered with a status the task doesn't expect there.
func (p packer) proof() sax.Proof {
	host := p.callHosts[0]
	if rest, ok := strings.CutPrefix(host, "*."); ok {
		host = "sax-check." + rest // a subdomain: what a "*." host matches
	}
	base := "/"
	if !strings.HasPrefix(p.callHosts[0], "*.") && slices.Contains(p.siteHosts, strings.ToLower(host)) {
		base = p.apiBase
	}
	path := base + "sax-check-proof"
	ss, errs := statuses(p.expect, "POST", path), expectedErrors(p.expect, "POST", path)
	status := 0 // no answer: never a status a task can expect
	for _, s := range append([]int{500}, statusRange()...) {
		if !settled(checks.Call{Status: s}, ss, errs) {
			status = s
			break
		}
	}
	return func(f *sax.Fake) { f.Request("POST", "https://"+host+path, status, "") }
}

// statusRange is every HTTP status, 100 to 599.
func statusRange() []int {
	out := make([]int, 0, 500)
	for s := 100; s <= 599; s++ {
		out = append(out, s)
	}
	return out
}
