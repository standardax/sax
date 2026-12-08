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
func LastCalls(r *sax.Record, api func(*url.URL) bool) []Call {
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
	for _, q := range qs {
		c := Call{Method: q.Method, Path: callPath(q.URL), Host: hostPort(q.URL), Status: q.Status}
		if q.GraphQL != nil {
			c.Op = q.GraphQL.Kind
		}
		if gqlFailed(q) {
			c.GraphQLError = q.GraphQL.ErrorKind
		}
		c.Body = cut(strings.Join(strings.Fields(strings.ToValidUTF8(string(q.RespBody), "")), " "), 300)
		k := c.Endpoint() + " " + c.Host
		if prev := by[k]; prev != nil {
			c.Calls = prev.Calls
		} else {
			order = append(order, k)
		}
		c.Calls++
		by[k] = &c
	}
	out := make([]Call, 0, len(order))
	for _, k := range order {
		out = append(out, *by[k])
	}
	return out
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
