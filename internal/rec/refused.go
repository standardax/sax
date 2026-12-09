package rec

import "encoding/json"

// The kinds of Request.Refused and ToolCall.Refused: why sax itself refused a request, as opposed
// to a guard (Blocked, which only ever holds a guard's name). Each is what the proxy writes.
const (
	// RefusedPath: a path servers could read as another resource (a ".." segment, an encoded "/"),
	// on a host a guard, charge, MCP endpoint or scope names.
	RefusedPath = "ambiguous path"
	// RefusedQuery: a query key a pattern reads given twice or spelled otherwise, or a query Go
	// can't parse on a host a pattern reads.
	RefusedQuery = "ambiguous query"
	// RefusedBody: a form body servers split or decode differently, or one spelling a key read
	// beside the query otherwise than exactly.
	RefusedBody = "ambiguous body"
	// RefusedHeader: a header a guard reads, spelled with "_" beside or instead of "-".
	RefusedHeader = "ambiguous header"
	// RefusedWebSocket: a WebSocket upgrade on a path a charge names (its frames aren't counted).
	RefusedWebSocket = "uncounted websocket"
	// RefusedKeylessCap: a request past a keyless credential's cap.
	RefusedKeylessCap = "keyless request cap"
	// RefusedSpendCap: a charged request past Limits.VendorUSD (the proxy's 402).
	RefusedSpendCap = "vendor spend cap"
	// RefusedUnreadableGrant: a likely token grant whose body the proxy couldn't read.
	RefusedUnreadableGrant = "unreadable token request"
	// RefusedResponse: an upstream response the proxy wouldn't deliver (a 502): one in a
	// credential's scope it couldn't read to keep real values out, or a partial one.
	RefusedResponse = "unreadable response"
	// RefusedTokenResponse: a token response the proxy couldn't substitute (a 502).
	RefusedTokenResponse = "token substitution failed"
	// RefusedUpgrade: an upstream switching to a protocol other than a WebSocket, or to a
	// WebSocket with an extension (a 502).
	RefusedUpgrade = "refused upgrade"
	// RefusedAddress: a host the proxy never connects to (loopback, a private or link-local
	// address, the proxy itself): the egress filter's 502, at the dial or the CONNECT. The request
	// never left.
	RefusedAddress = "address not allowed"
)

// RefusedKinds are every Refused kind, in a fixed order.
var RefusedKinds = []string{RefusedPath, RefusedQuery, RefusedBody, RefusedHeader, RefusedWebSocket,
	RefusedKeylessCap, RefusedSpendCap, RefusedUnreadableGrant, RefusedResponse, RefusedTokenResponse, RefusedUpgrade,
	RefusedAddress}

// legacyRefusals are the kinds a record before schema version 3 wrote in Blocked: the proxy's
// own refusals, which version 3 moved to Refused. The 502 kinds were never written then.
var legacyRefusals = map[string]bool{RefusedPath: true, RefusedQuery: true, RefusedBody: true, RefusedHeader: true,
	RefusedWebSocket: true, RefusedKeylessCap: true, RefusedSpendCap: true, RefusedUnreadableGrant: true}

// UnmarshalJSON reads r; a record written before schema version 3 has its proxy refusals, which
// it wrote in Blocked, moved to Refused (its requests', its tool calls' and its Grade commands'
// requests'), so Blocked holds guards' names alone in every version read.
func (r *Record) UnmarshalJSON(b []byte) error {
	type plain Record
	if err := json.Unmarshal(b, (*plain)(r)); err != nil {
		return err
	}
	if r.SchemaVersion < 3 {
		r.moveLegacyRefusals()
	}
	return nil
}

// moveLegacyRefusals moves Blocked to Refused wherever it holds one of legacyRefusals.
func (r *Record) moveLegacyRefusals() {
	moveRequests := func(qs []Request) {
		for i := range qs {
			if legacyRefusals[qs[i].Blocked] && qs[i].Refused == "" {
				qs[i].Refused, qs[i].Blocked = qs[i].Blocked, ""
			}
		}
	}
	moveRequests(r.Requests)
	for i := range r.ToolCalls {
		if t := &r.ToolCalls[i]; legacyRefusals[t.Blocked] && t.Refused == "" {
			t.Refused, t.Blocked = t.Blocked, ""
		}
	}
	for _, g := range r.Graded {
		moveRequests(g.Requests) // the slice is shared with the map's value: changed in place
	}
}

// RefusedResponseKind reports whether kind is a response's refusal (a 502): the request reached
// the upstream, and the proxy refused its answer.
func RefusedResponseKind(kind string) bool {
	return kind == RefusedResponse || kind == RefusedTokenResponse || kind == RefusedUpgrade
}

// The bodies the agent gets when the proxy refuses (internal/proxy's forbid and badGateway), byte
// for byte: one 403 and one 502 whatever stopped the request, naming no guard nor refusal kind.
// Here so sax's fakes (FakeEvent.Blocked, Refused) write the same bytes as the proxy, which
// TestRefusalsTellTheAgentNothing compares its responses to.
const (
	ForbiddenBody  = `{"error":{"code":"forbidden","message":"forbidden by network policy"}}`
	BadGatewayBody = `{"error":{"code":"upstream_error","message":"bad gateway"}}`
)

// The kinds of Request.Lookup: why the proxy couldn't look a request's host up.
const (
	// LookupNoSuchHost: the name doesn't exist (NXDOMAIN), or has no address.
	LookupNoSuchHost = "no such host"
	// LookupFailed: the lookup failed another way (a timeout, a resolver's failure).
	LookupFailed = "lookup failed"
)
