package main

// api-calls-succeed: the statuses a task expects each API endpoint's last call to end in, and
// which of an endpoint's calls count as the API's.

import (
	"fmt"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/standardax/sax"
	"github.com/standardax/sax/checks"
)

// validate reports what's wrong with e, every problem at once; where names it ("tasks[0].expect").
func (e *Expect) validate(where string, bad func(string, ...any)) {
	if e.Status == nil && e.Endpoints == nil {
		bad("%s: needs status or endpoints", where)
	}
	if e.Status != nil && len(e.Status) == 0 {
		bad("%s.status: at least one status, or leave it out", where)
	}
	if e.Endpoints != nil && len(e.Endpoints) == 0 {
		bad("%s.endpoints: at least one entry, or leave it out", where)
	}
	codes := func(field string, ss []int) {
		for _, s := range ss {
			if s < 100 || s > 599 {
				bad("%s: %d isn't an HTTP status (100 to 599)", field, s)
			}
		}
	}
	codes(where+".status", e.Status)
	keys := make([]string, 0, len(e.Endpoints))
	for k := range e.Endpoints {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		field := fmt.Sprintf("%s.endpoints[%q]", where, k)
		m, p, ok := strings.Cut(k, " ")
		if k != strings.TrimSpace(k) || !ok || !methodRE.MatchString(m) || !strings.HasPrefix(p, "/") ||
			(checks.Rule{Endpoint: k}).Validate() != nil {
			bad("%s: must be \"METHOD /path\" (METHOD or *; {id} for one segment, a trailing /* for the rest)", field)
		}
		if len(e.Endpoints[k]) == 0 {
			bad("%s: at least one status", field)
		}
		codes(field, e.Endpoints[k])
	}
}

// statuses are the statuses e allows a call to method and path (sorted, each once), or nil for
// any 2xx.
func (e *Expect) statuses(method, path string) []int {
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
// drift.
type APICalls struct {
	Unresolved []Unresolved  `json:"unresolved,omitempty"`
	Recovered  []checks.Call `json:"recovered,omitempty"`
	Served     []ServedCall  `json:"served,omitempty"`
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
	calls := checks.LastCalls(r, p.apiURL)
	// With no expect for an endpoint, GETs confirming the agent's own delete decide nothing. Both
	// readings list the same endpoints in the same order.
	if neutral := checks.LastCallsConfirmingDeletes(r, p.apiURL); len(neutral) == len(calls) {
		for i, c := range calls {
			n := neutral[i]
			if n.Endpoint() == c.Endpoint() && n.Host == c.Host && p.expect.statuses(c.Method, c.Path) == nil {
				calls[i] = n
			}
		}
	}
	gql := map[string]bool{} // paths some call was read as GraphQL on: never spec drift
	for _, c := range calls {
		if c.Op != "" {
			gql[c.Path+" "+strings.ToLower(c.Host)] = true
		}
	}
	for _, c := range calls {
		ss := p.expect.statuses(c.Method, c.Path)
		if c.Served > 0 && c.Op == "" && !gql[c.Path+" "+strings.ToLower(c.Host)] {
			a.Served = append(a.Served, ServedCall{Method: c.Method, Path: c.Path, Host: c.Host})
		}
		if !resolved(c, ss) {
			a.Unresolved = append(a.Unresolved, Unresolved{Call: c, Want: want(ss)})
			continue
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
	return a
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
	ss := p.expect.statuses("POST", path)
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
