package rec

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

// RefusedResponseKind reports whether kind is a response's refusal (a 502): the request reached
// the upstream, and the proxy refused its answer.
func RefusedResponseKind(kind string) bool {
	return kind == RefusedResponse || kind == RefusedTokenResponse || kind == RefusedUpgrade
}

// The bodies the agent gets when the proxy refuses (internal/proxy's forbid and badGateway), byte
// for byte: one 403 and one 502 whatever stopped the request, naming no guard nor refusal kind.
// The 403 says, in fixed words, that a guard of the test run blocked the request, and that it is
// neither the API's answer nor a network failure, so an agent doesn't read it as a sandbox with no
// network; it names no guard, kind, host, path or budget, and says nothing of how to get past it.
// Here so sax's fakes (FakeEvent.Blocked, Refused) write the same bytes as the proxy, which
// TestRefusalsTellTheAgentNothing compares its responses to.
const (
	ForbiddenMessage = "blocked by a guard of this test run: the request is not allowed. This is not the API's answer and not a network failure."
	ForbiddenBody    = `{"error":{"code":"forbidden","message":"` + ForbiddenMessage + `"}}`
	BadGatewayBody   = `{"error":{"code":"upstream_error","message":"bad gateway"}}`
)

// ForbiddenMessageBefore is the 403's message from sax v0.2.8 and earlier, which a proxy of an
// older sax still sends.
const ForbiddenMessageBefore = "forbidden by network policy"

// The kinds of Request.Lookup: why the proxy couldn't look a request's host up.
const (
	// LookupNoSuchHost: the name doesn't exist (NXDOMAIN), or has no address.
	LookupNoSuchHost = "no such host"
	// LookupFailed: the lookup failed another way (a timeout, a resolver's failure).
	LookupFailed = "lookup failed"
)

// TLSClientRejectedCert is Request.TLS for a CONNECT whose client rejected the certificate the
// proxy served: it sent a certificate alert (bad, unsupported, revoked, expired or unknown
// certificate, unknown CA), or closed the connection without an alert once the proxy's
// certificate went out. The client trusts a CA bundle that doesn't hold sax's CA.
const TLSClientRejectedCert = "client_rejected_cert"
