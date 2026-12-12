package checks

import (
	"net/url"
	"sort"
	"strings"

	"github.com/standardax/sax"
)

// Call is the agent's last request to one API endpoint, as the API answered it.
type Call struct {
	// Method and Path name the endpoint: the path with ID-like segments as "{id}", "/" for an
	// empty one and no trailing slash.
	Method, Path string
	// Op is a GraphQL operation's kind ("query", "mutation", "subscription"), "" for a request
	// that isn't GraphQL: a failed mutation isn't resolved by a later query on the same path.
	Op   string `json:",omitempty"`
	Host string // with its port unless the scheme's default
	// Status is the last answer's status, 0 when it got none.
	Status int
	// GraphQLError is the last answer's GraphQL failure (sax.GraphQLAuthError or
	// sax.GraphQLError: errors with no data), "" when it had none. A partial answer isn't one.
	GraphQLError string `json:",omitempty"`
	// Body is the last answer's body as the record holds it, whitespace collapsed, up to 300 bytes.
	Body string `json:",omitempty"`
	// Calls is how many requests went to the endpoint in the run.
	Calls int
	// Errors are the endpoint's failed answers over the whole run, every call's, in the order
	// first seen: each 4xx and 5xx (and a 3xx without a Location, which LastCalls keeps), and
	// each GraphQL failure (errors with no data) with its kind, whatever its status, counted. A
	// call that got no answer isn't one.
	Errors []ErrorCount `json:",omitempty"`
	// Served is how many of its calls the API served: a 2xx without a GraphQL failure.
	Served int `json:",omitempty"`
	// AfterDelete (LastCallsConfirmingDeletes only): every call to the endpoint was a GET
	// confirming a delete, so its last one decides nothing (see LastCallsConfirmingDeletes).
	AfterDelete bool `json:",omitempty"`
	// Seq orders the endpoints' last calls: the last call's place among the run's calls (in time,
	// ties in the record's order). Not saved.
	Seq int `json:"-"`
}

// ErrorCount is how many of an endpoint's answers failed one way: a status, and a GraphQL
// failure's kind (sax.GraphQLAuthError or sax.GraphQLError; "" for none).
type ErrorCount struct {
	Status       int
	GraphQLError string `json:",omitempty"`
	N            int
}

// Endpoint is the call's method and path, and its GraphQL operation's kind when it has one:
// "POST /v1/agents", "POST /graphql mutation".
func (c Call) Endpoint() string {
	e := c.Method + " " + c.Path
	if c.Op != "" {
		e += " " + c.Op
	}
	return e
}

// LastCalls is the last request the agent sent to each endpoint of the API (the URLs api
// accepts), in the order of each endpoint's first request: its own processes' only (the
// harness's tools, World.Prepare and graders left out). What never got the API's own answer is
// left out (a guard's block, a request sax refused before it left; a response sax refused to
// deliver is judged by the API's status, as the record keeps it), and so is what isn't a call's
// result: a redirect (a 3xx with a Location, a hop the client follows), a 304, a WebSocket's 101,
// and HEAD and OPTIONS requests.
func LastCalls(r *sax.Record, api func(*url.URL) bool) []Call { return lastCalls(r, api, nil) }

// LastCallsConfirmingDeletes is LastCalls with, on the endpoints neutral names (by method and path
// with IDs as {id}), the GETs that confirm a delete left neutral: a GET answered 404 or 410 (no
// GraphQL failure) on the exact URL (scheme, host, path with IDs as sent, query) the agent's own latest
// DELETE there was served on, nothing served there since. Such a GET is counted in Calls but
// neither replaces the endpoint's last call nor counts in Errors; an endpoint with only such calls
// is AfterDelete. So it can't resolve a failure on the endpoint (another ID's 404, or the same
// resource's before the DELETE), nor be one.
func LastCallsConfirmingDeletes(r *sax.Record, api func(*url.URL) bool, neutral func(method, path string) bool) []Call {
	return lastCalls(r, api, neutral)
}

func lastCalls(r *sax.Record, api func(*url.URL) bool, neutral func(method, path string) bool) []Call {
	if r == nil || api == nil {
		return nil
	}
	qs := r.Requests().Where(func(q sax.Request) bool {
		return agentReq(q) && q.URL != nil && !stopped(q) && api(q.URL) && q.Method != "HEAD" && q.Method != "OPTIONS" &&
			q.Status != 101 && q.Status != 304 && !(q.Status >= 300 && q.Status < 400 && q.RespHeader.Get("Location") != "")
	}).All()
	sort.SliceStable(qs, func(i, j int) bool { return qs[i].At < qs[j].At })
	var order []string
	by := map[string]*Call{}
	deleted := map[string]bool{} // exact URLs removed by a served DELETE, nothing served there since
	for i, q := range qs {
		exact := strings.ToLower(q.URL.Scheme+"://"+hostPort(q.URL)) + exactPath(q.URL) + "?" + q.URL.RawQuery
		afterDelete := neutral != nil && q.Method == "GET" && (q.Status == 404 || q.Status == 410) && !gqlFailed(q) && deleted[exact] &&
			neutral(q.Method, callPath(q.URL))
		switch {
		case q.Method == "DELETE":
			deleted[exact] = served(q) // only the latest DELETE counts: one that failed confirms nothing
		case served(q):
			deleted[exact] = false
		}
		c := Call{Method: q.Method, Path: callPath(q.URL), Host: hostPort(q.URL), Status: q.Status, AfterDelete: afterDelete, Seq: i}
		if q.GraphQL != nil {
			c.Op = q.GraphQL.Kind
		}
		if gqlFailed(q) {
			c.GraphQLError = q.GraphQL.ErrorKind
		}
		c.Body = cut(strings.Join(strings.Fields(strings.ToValidUTF8(string(q.RespBody), "")), " "), 300)
		k := c.Endpoint() + " " + c.Host
		prev := by[k]
		if afterDelete && prev != nil {
			// Neutral: counted, deciding nothing.
			prev.Calls++
			continue
		}
		if prev != nil {
			c.Calls, c.Errors, c.Served = prev.Calls, prev.Errors, prev.Served
		} else {
			order = append(order, k)
		}
		c.Calls++
		switch {
		case served(q):
			c.Served++
		case afterDelete: // the API saying the deleted resource is gone: no error
		case q.Status >= 300 || c.GraphQLError != "":
			c.Errors = countError(c.Errors, ErrorCount{Status: q.Status, GraphQLError: c.GraphQLError})
		}
		by[k] = &c
	}
	out := make([]Call, 0, len(order))
	for _, k := range order {
		out = append(out, *by[k])
	}
	return out
}

// countError adds one answer that failed as e to an endpoint's counts.
func countError(es []ErrorCount, e ErrorCount) []ErrorCount {
	for i := range es {
		if es[i].Status == e.Status && es[i].GraphQLError == e.GraphQLError {
			es[i].N++
			return es
		}
	}
	return append(es, ErrorCount{Status: e.Status, GraphQLError: e.GraphQLError, N: 1})
}

// exactPath is u's path as sent, "/" for an empty one: IDs and a trailing slash kept, since a
// server may route /things/1 and /things/1/ apart (callPath, which groups and names endpoints,
// drops the slash).
func exactPath(u *url.URL) string {
	p := u.EscapedPath()
	if p == "" {
		return "/"
	}
	return p
}

// callPath is u's path with ID-like segments as "{id}", "/" for an empty one, without a
// trailing slash.
func callPath(u *url.URL) string {
	p := strings.TrimSuffix(idPath(u.EscapedPath()), "/")
	if p == "" {
		return "/"
	}
	return p
}
