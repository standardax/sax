package main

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

// want is how a report names what's expected: "2xx", "201", "204 or 404".
func want(ss []int) string {
	if len(ss) == 0 {
		return "2xx"
	}
	parts := make([]string, len(ss))
	for i, s := range ss {
		parts[i] = strconv.Itoa(s)
	}
	return strings.Join(parts, " or ")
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
// drift; and how many endpoints it called.
type APICalls struct {
	Unresolved []Unresolved `json:"unresolved,omitempty"`
	// OutOfScope are the endpoints off the key's scope (a host outside api.hosts, or api.base's
	// when api.hosts leaves it out) whose calls carried the key and whose last call didn't end as
	// expected: sax put no key in there, so the agent's placeholder went out (Not settled).
	OutOfScope []Unresolved  `json:"out_of_scope,omitempty"`
	Recovered  []checks.Call `json:"recovered,omitempty"`
	// Elsewhere are endpoints the agent called wrong (recoveredElsewhere: a 404 or 410 on a path
	// with no ID, or a 405, never served) before a later call to another endpoint succeeded: friction,
	// never a failure. Body is left out.
	Elsewhere []Elsewhere `json:"elsewhere,omitempty"`
	// NoAnswer: the API answered none of the calls the run made that the check counts (none made,
	// or none answered), so sax-check's own verdict fails it. False in a pack from before it was read.
	NoAnswer bool         `json:"no_answer,omitempty"`
	Served   []ServedCall `json:"served,omitempty"`
	// Endpoints is how many API endpoints the run called (0 in a pack from before it was counted).
	Endpoints int `json:"endpoints,omitempty"`
}

// Elsewhere is an endpoint the agent called wrong, and By the endpoint whose later call succeeded
// ("GET /v2/query on api.acme.example").
type Elsewhere struct {
	checks.Call
	By string `json:"by"`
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
	gql := map[string]bool{} // paths some call was read as GraphQL on: never spec drift
	for _, c := range calls {
		if c.Op != "" {
			gql[c.Path+" "+strings.ToLower(c.Host)] = true
		}
	}
	var ok []checks.Call // in-scope calls served a 2xx, in the run's order: what can recover a wrong endpoint
	answered := false
	for _, c := range calls {
		ss := statuses(p.expect, c.Method, c.Path)
		counted := !(p.mode == modeKeyed && p.hasCred && !p.keyScope(c.Host)) || keyed[endpointKey(c.Method, c.Path, c.Host)]
		answered = answered || counted && (c.Status != 0 || c.Served > 0 || len(c.Errors) > 0)
		if p.mode == modeKeyed && p.hasCred && !p.keyScope(c.Host) {
			// Off the key's scope, sax put no key in: the agent's placeholder went out.
			switch {
			case keyed[endpointKey(c.Method, c.Path, c.Host)]:
				a.Endpoints++
				if !resolved(c, ss) {
					a.OutOfScope = append(a.OutOfScope, Unresolved{Call: c, Want: want(ss)})
				}
				continue
			case offScope[normHostname(c.Host)]:
				continue // an unkeyed call on a host read only for its keyed ones
			}
		}
		a.Endpoints++
		if c.Served > 0 && c.Op == "" && !gql[c.Path+" "+strings.ToLower(c.Host)] {
			a.Served = append(a.Served, ServedCall{Method: c.Method, Path: c.Path, Host: c.Host})
		}
		if !resolved(c, ss) {
			a.Unresolved = append(a.Unresolved, Unresolved{Call: c, Want: want(ss)})
			continue
		}
		if c.Status >= 200 && c.Status < 300 && c.GraphQLError == "" && !c.AfterDelete {
			ok = append(ok, c)
		}
		var errs []checks.ErrorCount
		for _, e := range c.Errors {
			if !resolved(checks.Call{Status: e.Status, GraphQLError: e.GraphQLError}, ss) {
				errs = append(errs, e)
			}
		}
		if len(errs) > 0 {
			c.Errors, c.Body = errs, ""
			a.Recovered = append(a.Recovered, c)
		}
	}
	a.Unresolved, a.Elsewhere = p.recoveredElsewhere(a.Unresolved, ok)
	a.NoAnswer = !answered
	return a
}

// recoveredElsewhere moves out of unresolved the endpoints the agent called wrong and then
// recovered from on another endpoint: friction, not failure. Called wrong: with no expect for it,
// never served, its last call answered 405 (the method isn't there), or 404 or 410 on a path with no
// ID (the path isn't there; a missing resource's 404 is a failure). Recovered: a later call (Seq)
// to another endpoint, in the key's scope, was served a 2xx (ok), whatever its method. It's a status
// rule: the later call succeeded, not that it got the task's answer.
func (p packer) recoveredElsewhere(unresolved []Unresolved, ok []checks.Call) (left []Unresolved, moved []Elsewhere) {
	sort.Slice(ok, func(i, j int) bool { return ok[i].Seq < ok[j].Seq })
	for _, u := range unresolved {
		wrong := u.Status == 405 || (u.Status == 404 || u.Status == 410) && !strings.Contains(u.Path, "{id}")
		if !wrong || u.Served > 0 || u.GraphQLError != "" || statuses(p.expect, u.Method, u.Path) != nil {
			left = append(left, u)
			continue
		}
		i := sort.Search(len(ok), func(i int) bool { return ok[i].Seq > u.Seq }) // the first success after it
		if i == len(ok) {
			left = append(left, u)
			continue
		}
		by := ok[i]
		c := u.Call
		c.Body = ""
		moved = append(moved, Elsewhere{Call: c, By: by.Endpoint() + " on " + by.Host})
	}
	return left, moved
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
	ss := statuses(p.expect, "POST", path)
	status := 0 // no answer: never a status a task can expect
	for _, s := range append([]int{500}, statusRange()...) {
		if !resolved(checks.Call{Status: s}, ss) {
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
