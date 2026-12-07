package query

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
)

// Event is one operation of a request as sax's checks see it: a request is one event, or one per
// operation of a batched GraphQL or JSON-RPC body, each with its own body and content type.
type Event struct {
	Body        []byte
	ContentType string
	GraphQL     *Op // the GraphQL operation, or nil
	// JSONRPC is the event's index in a JSON-RPC batch (-1 when the request isn't one).
	JSONRPC int
}

// Split is a request's events. A request carrying one GraphQL operation is one event; its body
// is the operation's own ({"query", ...}, as JSON) unless the request's body is that operation's
// JSON object itself: so a body condition reads the operation's variables whether it came as a
// one-element batch, application/graphql, a form, a multipart body or a GET's ?query=. A batch
// is one event per operation, each a JSON body.
func Split(method string, u *url.URL, body []byte, contentType string) []Event {
	if ops := GraphQLOps(method, u, body, contentType); len(ops) > 0 {
		if len(ops) == 1 {
			// The URL's operation (a ?query=, read beside a body that holds none) is read as its
			// own body, never as the request's: a body of {} must not hide ?variables= from a body
			// condition.
			fromBody := bodyGraphQLOps(body, contentType, "") != nil
			if !fromBody || !jsonObject(body) {
				return []Event{{Body: ops[0].Body, ContentType: "application/json", GraphQL: ops[0].Op, JSONRPC: -1}}
			}
			return []Event{{Body: body, ContentType: contentType, GraphQL: ops[0].Op, JSONRPC: -1}}
		}
		out := make([]Event, len(ops))
		for i, o := range ops {
			out[i] = Event{Body: o.Body, ContentType: "application/json", GraphQL: o.Op, JSONRPC: -1}
		}
		return out
	}
	if pairs := JSONRPCBatch(body, nil); pairs != nil {
		out := make([]Event, len(pairs))
		for i, p := range pairs {
			out[i] = Event{Body: p[0], ContentType: "application/json", JSONRPC: i}
		}
		return out
	}
	return []Event{{Body: body, ContentType: contentType, JSONRPC: -1}}
}

// HeaderVals reads a header's values; "authorization.user", ".password", ".scheme" and ".token"
// decode the Authorization header (user and password from Basic credentials).
func HeaderVals(h http.Header, name string) []any {
	base, sub, _ := strings.Cut(name, ".")
	vs := h.Values(base)
	if sub == "" {
		out := make([]any, len(vs))
		for i, v := range vs {
			out[i] = v
		}
		return out
	}
	var out []any
	for _, v := range vs {
		// The scheme ends at a space or, for lenient servers, a tab.
		v = strings.TrimSpace(v)
		scheme, rest := v, ""
		if i := strings.IndexAny(v, " \t"); i >= 0 {
			scheme, rest = v[:i], strings.TrimSpace(v[i+1:])
		}
		switch strings.ToLower(sub) {
		case "scheme":
			out = append(out, scheme)
		case "token":
			out = append(out, rest)
		case "user", "password":
			if !strings.EqualFold(scheme, "basic") {
				continue
			}
			raw, err := base64.StdEncoding.DecodeString(rest)
			if err != nil {
				// Unpadded, as many clients send it.
				if raw, err = base64.RawStdEncoding.DecodeString(rest); err != nil {
					continue
				}
			}
			u, pw, _ := strings.Cut(string(raw), ":")
			if strings.ToLower(sub) == "user" {
				out = append(out, u)
			} else {
				out = append(out, pw)
			}
		}
	}
	return out
}

// jsonObject reports whether b is one JSON object.
func jsonObject(b []byte) bool {
	var m map[string]json.RawMessage
	return json.Unmarshal(b, &m) == nil
}
