// Package probe reads a vendor's public surfaces the way an agent would meet them, with no
// credentials and no agent: robots.txt, the docs and pricing pages, an unknown path, the API's
// unauthenticated answer, an OpenAPI spec, and an MCP server's handshake and tool list. It is sax-check's static
// layer (docs/check/README.md).
//
// Every request goes through Client, which keeps the probe's safety envelope
// (docs/guarantees.md, "The static probe"): GET and HEAD with no body, and POST only for an MCP
// handshake, discovery or tools/list message (mcpMessage); no credential header (a Request has no field that could carry one); HTTPS
// only; public addresses only, checked on every dial; one request a second to any host;
// robots.txt obeyed for every page read; an identifying user agent, except where a check tests how
// a site treats another one (blocking_layer, default-client-ua); and every request kept as
// evidence. probe never imports sax.
package probe

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/standardax/sax/internal/netguard"
	"github.com/standardax/sax/internal/pattern"
	"github.com/standardax/sax/internal/proxyenv"
	"github.com/standardax/sax/internal/query"
	"github.com/standardax/sax/internal/sse"
)

// UserAgent is the probe's own user agent, and RobotsToken the robots.txt token it obeys.
const (
	UserAgent   = "sax-check/1 (+https://github.com/standardax/sax; public reads only)"
	RobotsToken = "sax-check"
)

// Options configure a Client. The zero value is the envelope's defaults.
type Options struct {
	// PerHost is the least time between two requests to one host (default 1s).
	PerHost time.Duration
	// Timeout bounds one request, its body read included (default 20s).
	Timeout time.Duration
	// MaxBody is the most of a body read (default 512 KiB); the rest is left unread.
	MaxBody int64
	// MaxRequests caps the requests one Client sends, robots.txt reads included (default 300).
	MaxRequests int
	// AllowLoopback lets the client reach loopback addresses over plain HTTP: for tests against
	// a local fake site only. sax-check never sets it.
	AllowLoopback bool
	// LoopbackOnly reads a dev server on this machine (sax-check discover brief -local): every
	// address a host resolves to must be loopback, any other is refused at the dial (so a redirect
	// or a link off the machine is never followed), plain HTTP and any port are allowed, and
	// AllowLoopback's public addresses are not. Never set with Proxy.
	LoopbackOnly bool
	// LoopbackPort, with LoopbackOnly, is the one port it may dial (the dev server's), so a redirect
	// or a link can't reach another service on the machine.
	LoopbackPort string
	// Capture, when set, is called with every request and what came back (refused ones too), so a
	// reader can use what the probe read without reading it again (sax-check discover brief).
	Capture func(Request, *Response)
	// Proxy, set only inside sax's own sandbox (DetectSandboxProxy), sends every request through
	// the run's proxy, which dials only public addresses for them (the egress-policy header),
	// instead of dialing directly.
	Proxy *SandboxProxy
	// ProxyEnv names a proxy variable set (ProxyVar) when the probe connects directly: the report
	// says so when nothing answered.
	ProxyEnv string
}

// Request is one request a check asks for. It has no header fields beyond these, so no
// credential can be sent.
type Request struct {
	Method string // GET (default), HEAD or POST (an MCP handshake message only)
	URL    string
	// UserAgent is the user agent sent (default UserAgent). Only checks that test how a site
	// treats a user agent set another.
	UserAgent string
	Accept    string
	// Body is a POST's JSON-RPC message.
	Body []byte
	// MCPProtocol and MCPSession are the MCP-Protocol-Version and Mcp-Session-Id headers.
	MCPProtocol, MCPSession string
	// Check names the check that sent it, for the evidence.
	Check string
	// NoRobots skips the robots.txt check: MCP POSTs and the OAuth metadata documents
	// (.well-known), which are API documents, not pages.
	NoRobots bool
	// NoFollow keeps a redirect as the answer.
	NoFollow bool
	// RobotsAlso is a further robots.txt token that must be allowed too (the tested user
	// agent's own, for blocking_layer).
	RobotsAlso string
	// MaxBody raises the client's body cap for this request (an OpenAPI spec), up to 16 MiB.
	MaxBody int64
}

// Hop is one redirect followed.
type Hop struct {
	URL      string `json:"url"`
	Status   int    `json:"status"`
	Location string `json:"location"`
}

// Exchange is one request as evidence: what was sent and what came back. The body itself is kept
// only as an excerpt.
type Exchange struct {
	N         int               `json:"n"`
	Check     string            `json:"check"`
	Method    string            `json:"method"`
	URL       string            `json:"url"`
	UserAgent string            `json:"user_agent"`
	Accept    string            `json:"accept,omitempty"`
	Hops      []Hop             `json:"redirects,omitempty"`
	FinalURL  string            `json:"final_url,omitempty"`
	Status    int               `json:"status,omitempty"`
	Header    map[string]string `json:"header,omitempty"`
	Size      int               `json:"size,omitempty"`
	Truncated bool              `json:"truncated,omitempty"`
	Excerpt   string            `json:"excerpt,omitempty"`
	ElapsedMS int64             `json:"elapsed_ms,omitempty"`
	// Error is a failure to get an answer; Refused is the envelope refusing to send it
	// (robots.txt, a private address, the request cap).
	Error   string `json:"error,omitempty"`
	Refused string `json:"refused,omitempty"`
}

// Response is an Exchange with its body.
type Response struct {
	Exchange
	Body []byte
}

// OK reports whether the request got an answer.
func (r *Response) OK() bool { return r.Error == "" && r.Refused == "" && r.Status != 0 }

// keptHeaders are the response headers evidence keeps.
var keptHeaders = []string{"content-type", "server", "location", "vary", "www-authenticate", "cf-mitigated",
	"x-vercel-mitigated", "x-amzn-waf-action", "x-datadome", "cf-ray", "x-cache", "via", "mcp-session-id",
	"deprecation", "sunset", "link", "payment-required"}

// Client is the probe's HTTP client, with the safety envelope.
type Client struct {
	o     Options
	hc    *http.Client
	mu    sync.Mutex
	ex    []Exchange
	last  map[string]time.Time
	rob   map[string]*robotsFile
	sleep func(context.Context, time.Duration) error
	// resolve looks a host up (tests point names at a local server); port, when set, replaces
	// every dial's port.
	resolve func(ctx context.Context, host string) ([]netip.Addr, error)
	port    string
	sent    int // requests sent, every redirect hop included, for MaxRequests
}

// New returns a client with o's envelope.
func New(o Options) *Client {
	if o.PerHost <= 0 {
		o.PerHost = time.Second
	}
	if o.Timeout <= 0 {
		o.Timeout = 20 * time.Second
	}
	if o.MaxBody <= 0 {
		o.MaxBody = 512 << 10
	}
	if o.MaxRequests <= 0 {
		o.MaxRequests = 300
	}
	c := &Client{o: o, last: map[string]time.Time{}, rob: map[string]*robotsFile{}, sleep: sleepCtx,
		resolve: func(ctx context.Context, host string) ([]netip.Addr, error) {
			return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		}}
	d := &net.Dialer{Timeout: 10 * time.Second}
	tr := &http.Transport{
		Proxy: nil, // straight to the site: the envelope checks the address it dials
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, err
			}
			if c.o.LoopbackOnly && c.o.LoopbackPort != "" && port != c.o.LoopbackPort {
				return nil, fmt.Errorf("port %s isn't the dev server's (%s)", port, c.o.LoopbackPort)
			}
			ips, err := c.resolve(ctx, host)
			if err != nil {
				return nil, err
			}
			for _, ip := range ips {
				if !c.allowedAddr(ip) {
					return nil, fmt.Errorf("%s resolves to %s, not a public address", host, ip)
				}
			}
			if len(ips) == 0 {
				return nil, fmt.Errorf("%s has no address", host)
			}
			if c.port != "" {
				port = c.port
			}
			// Each checked address in turn, as a browser would: a host whose first address
			// doesn't answer (an IPv6 one on an IPv4-only network) is still read.
			var errs []error
			for _, ip := range ips {
				conn, err := d.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
				if err == nil {
					return conn, nil
				}
				errs = append(errs, err)
				if ctx.Err() != nil {
					break
				}
			}
			return nil, errors.Join(errs...)
		},
		TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12},
		// A custom DialContext and TLSClientConfig turn HTTP/2 off unless asked: a WAF may answer
		// an HTTP/1.1-only client otherwise than a real agent's.
		ForceAttemptHTTP2:     true,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: o.Timeout,
		MaxIdleConnsPerHost:   2,
	}
	if o.Proxy != nil {
		throughProxy(tr, o.Proxy)
	}
	c.hc = &http.Client{Transport: tr, Timeout: o.Timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return c
}

// Exchanges is every request sent or refused so far, in order.
func (c *Client) Exchanges() []Exchange {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]Exchange(nil), c.ex...)
}

// KeepPace carries from's per-host pacing into c: a client that reads hosts another just read
// (the brief's discovery before the probe) still waits PerHost after from's last request to each.
func (c *Client) KeepPace(from *Client) {
	if from == nil || from == c {
		return
	}
	from.mu.Lock()
	last := make(map[string]time.Time, len(from.last))
	for h, t := range from.last {
		last[h] = t
	}
	from.mu.Unlock()
	c.mu.Lock()
	defer c.mu.Unlock()
	for h, t := range last {
		if t.After(c.last[h]) {
			c.last[h] = t
		}
	}
}

// allowedAddr reports whether the envelope may dial ip: public unicast only, by the same filter as
// the proxy's upstream dials (netguard.Public); loopback too under AllowLoopback.
func (c *Client) allowedAddr(ip netip.Addr) bool {
	if c.o.LoopbackOnly {
		return ip.Zone() == "" && ip.Unmap().IsLoopback()
	}
	if ip.Zone() == "" && ip.Unmap().IsLoopback() {
		return c.o.AllowLoopback
	}
	return netguard.Public(ip)
}

// The params of the MCP messages the probe sends. Their JSON names are the keys a message's params
// may hold (mcpParams); a string field takes a string, a map field an object.
type (
	initializeParams struct {
		ProtocolVersion string            `json:"protocolVersion"`
		Capabilities    map[string]any    `json:"capabilities"`
		ClientInfo      map[string]string `json:"clientInfo"`
	}
	discoverParams struct {
		Meta map[string]any `json:"_meta"`
	}
	listParams struct {
		Cursor string         `json:"cursor,omitempty"`
		Meta   map[string]any `json:"_meta,omitempty"`
	}
)

// mcpParams are the JSON-RPC methods a POST may carry (the MCP handshake, discovery and the tool
// list), each with its params' type (nil: none).
var mcpParams = map[string]reflect.Type{
	"initialize":                reflect.TypeFor[initializeParams](),
	"server/discover":           reflect.TypeFor[discoverParams](),
	"notifications/initialized": nil,
	"tools/list":                reflect.TypeFor[listParams](),
}

// paramField is the field of params type t whose JSON name is key.
func paramField(t reflect.Type, key string) (reflect.StructField, bool) {
	if t == nil {
		return reflect.StructField{}, false
	}
	for i := range t.NumField() {
		f := t.Field(i)
		if name, _, _ := strings.Cut(f.Tag.Get("json"), ","); name == key {
			return f, true
		}
	}
	return reflect.StructField{}, false
}

// maxPostBody is the largest MCP message the probe sends.
const maxPostBody = 16 << 10

// mcpMessage checks a POST's body is one MCP message the probe may send, and returns its method:
// one JSON object, no duplicate keys, no trailing data; only jsonrpc, id, method and params; a
// numeric id except on the notification; params an object holding only its method's keys, a
// string cursor, and a _meta of io.modelcontextprotocol/ keys.
func mcpMessage(b []byte) (string, error) {
	refuse := func(why string) (string, error) {
		return "", errors.New("a POST must be an MCP handshake, discovery or tools/list message: " + why)
	}
	if len(b) > maxPostBody {
		return refuse("the body is over 16 KiB")
	}
	if err := oneObjectNoDuplicates(b); err != nil {
		return refuse(err.Error())
	}
	var m map[string]json.RawMessage
	if json.Unmarshal(b, &m) != nil {
		return refuse("not a JSON object")
	}
	for k := range m {
		if k != "jsonrpc" && k != "id" && k != "method" && k != "params" {
			return refuse("an unknown key " + strconv.Quote(k))
		}
	}
	var version, method string
	if json.Unmarshal(m["jsonrpc"], &version) != nil || version != "2.0" || json.Unmarshal(m["method"], &method) != nil {
		return refuse("no jsonrpc 2.0 or method")
	}
	allowed, ok := mcpParams[method]
	if !ok {
		return refuse("the method " + strconv.Quote(method) + " isn't one of initialize, server/discover, notifications/initialized, tools/list")
	}
	var id float64
	switch {
	case method == "notifications/initialized" && m["id"] != nil:
		return refuse("a notification has no id")
	case method != "notifications/initialized" && (json.Unmarshal(m["id"], &id) != nil || !numeric(m["id"])):
		return refuse("a request's id must be a number")
	}
	if p, ok := m["params"]; ok {
		var params map[string]json.RawMessage
		if json.Unmarshal(p, &params) != nil || params == nil {
			return refuse("params isn't an object")
		}
		for k, v := range params {
			f, known := paramField(allowed, k)
			if !known {
				return refuse(method + " doesn't take " + strconv.Quote(k))
			}
			var ok bool
			if f.Type.Kind() == reflect.String {
				var s string
				ok = json.Unmarshal(v, &s) == nil
			} else {
				var o map[string]json.RawMessage
				ok = json.Unmarshal(v, &o) == nil && o != nil
				for mk := range o {
					ok = ok && (k != "_meta" || strings.HasPrefix(mk, "io.modelcontextprotocol/"))
				}
			}
			if !ok {
				return refuse(strconv.Quote(k) + " has the wrong form")
			}
		}
	}
	return method, nil
}

// numeric reports a JSON number (not null, which unmarshals into a float64 too).
func numeric(r json.RawMessage) bool {
	r = bytes.TrimSpace(r)
	return len(r) > 0 && (r[0] == '-' || r[0] >= '0' && r[0] <= '9')
}

// oneObjectNoDuplicates checks b is one JSON object with no key repeated in any object, objects
// nested at most 16 deep, and nothing after it.
func oneObjectNoDuplicates(b []byte) error {
	if t := bytes.TrimLeft(b, " \t\r\n"); len(t) == 0 || t[0] != '{' { // JSON's own whitespace only
		return errors.New("not a JSON object")
	}
	var why string
	ok := query.ObjectKeys(b, func(depth int, keys []string) bool {
		if depth > 16 {
			why = "nested too deep"
			return false
		}
		seen := make(map[string]bool, len(keys))
		for _, k := range keys {
			if seen[k] {
				why = "the key " + strconv.Quote(k) + " twice"
				return false
			}
			seen[k] = true
		}
		return true
	})
	switch {
	case why != "":
		return errors.New(why)
	case !ok:
		return errors.New("not one JSON object")
	}
	return nil
}

// envelope refuses a request outside the probe's safety envelope, before anything is sent.
func (c *Client) envelope(q Request) error {
	switch q.Method {
	case "GET", "HEAD":
		if len(q.Body) > 0 {
			return errors.New("a GET or HEAD carries no body")
		}
	case "POST":
		if _, err := mcpMessage(q.Body); err != nil {
			return err
		}
	default:
		return fmt.Errorf("method %s isn't allowed: GET, HEAD and the MCP handshake's POST only", q.Method)
	}
	u, err := url.Parse(q.URL)
	if err != nil || u.Host == "" {
		return fmt.Errorf("not an absolute URL: %q", q.URL)
	}
	if u.User != nil {
		return errors.New("a URL with credentials in it isn't allowed")
	}
	switch {
	case u.Scheme == "https":
	case u.Scheme == "http" && (c.o.AllowLoopback || c.o.LoopbackOnly):
	default:
		return fmt.Errorf("%s: HTTPS only", q.URL)
	}
	// Through the sandbox's proxy the probe dials no site itself: an address in the URL is
	// checked here (and the proxy checks every name's).
	if ip, err := netip.ParseAddr(strings.Trim(u.Hostname(), "[]")); err == nil && c.o.Proxy != nil && !c.allowedAddr(ip) {
		return fmt.Errorf("%s: %s isn't a public address", q.URL, ip)
	}
	// HTTPS's own port only: a public reader has no business on a host's SSH or admin port.
	if p := u.Port(); p != "" && p != "443" && !c.o.AllowLoopback && !c.o.LoopbackOnly {
		return fmt.Errorf("%s: port %s isn't allowed, HTTPS's port 443 only", q.URL, p)
	}
	return nil
}

// Do sends q within the envelope and returns what came back. A request the envelope refuses, or
// one that got no answer, is still kept as evidence, with Refused or Error set. Options.Capture
// sees each.
func (c *Client) Do(ctx context.Context, q Request) *Response {
	r := c.do(ctx, q)
	if c.o.Capture != nil {
		c.o.Capture(q, r)
	}
	return r
}

func (c *Client) do(ctx context.Context, q Request) *Response {
	if q.Method == "" {
		q.Method = "GET"
	}
	if q.UserAgent == "" {
		q.UserAgent = UserAgent
	}
	r := &Response{Exchange: Exchange{Check: q.Check, Method: q.Method, URL: q.URL, UserAgent: q.UserAgent, Accept: q.Accept}}
	if err := c.envelope(q); err != nil {
		r.Refused = err.Error()
		return c.keep(r)
	}
	orig, _ := url.Parse(q.URL)
	cur := q.URL
	// cut ends the exchange at the probe's deadline: never sent (refused) before its first
	// request went out, cut (an error) after.
	cut := func() *Response {
		if len(r.Hops) == 0 {
			r.Refused = DeadlinePassed
		} else {
			r.Error = DeadlinePassed
		}
		return c.keep(r)
	}
	for hop := 0; ; hop++ {
		u, _ := url.Parse(cur)
		if deadlinePassed(ctx) {
			return cut()
		}
		if !q.NoRobots && (q.Method == "GET" || q.Method == "HEAD") {
			if why := c.robotsRefuse(ctx, u, q.RobotsAlso); why != "" {
				if deadlinePassed(ctx) {
					return cut()
				}
				r.Refused = why
				return c.keep(r)
			}
		}
		start := time.Now() // the whole exchange, the wait for the answer's headers included
		resp, err := c.send(ctx, q, cur)
		if err != nil {
			switch {
			case errors.Is(err, errCap):
				r.Refused = err.Error()
			case errors.Is(err, errNotSent) && deadlinePassed(ctx):
				return cut()
			case deadlinePassed(ctx):
				r.Error = DeadlinePassed
			default:
				r.Error = err.Error()
			}
			return c.keep(r)
		}
		loc := resp.Header.Get("Location")
		var next *url.URL
		// A POST (an MCP message) follows only a 307 or 308, which keep it a POST: clients turn
		// it into a GET on a 301, 302 or 303.
		followable := q.Method != "POST" || resp.StatusCode == 307 || resp.StatusCode == 308
		if redirectStatus(resp.StatusCode) && loc != "" && !q.NoFollow && hop < 4 && followable {
			n, err := u.Parse(loc)
			if err != nil {
				resp.Body.Close()
				r.Error = "a redirect to an unreadable Location: " + loc
				return c.keep(r)
			}
			// A POST stays on the origin it was sent to, or that origin's www. pair (a domain and
			// its www. form, over HTTPS on 443), each hop checked against the URL first asked:
			// otherwise it answers with the redirect itself.
			if q.Method != "POST" || sameOrigin(orig, n) || wwwPair(orig, n) {
				next = n
			}
		}
		if next != nil {
			resp.Body.Close()
			if resp.StatusCode == 303 {
				q.Method, q.Body, q.MCPProtocol = "GET", nil, "" // "see other": fetched with GET, no MCP headers
			}
			if !sameOrigin(u, next) {
				q.MCPSession = "" // the session is the server's own: never sent to another origin
				// An own-origin read skips robots.txt; another origin's pages obey that origin's.
				if q.Check != "robots.txt" {
					q.NoRobots = false
				}
			}
			r.Hops = append(r.Hops, Hop{URL: cur, Status: resp.StatusCode, Location: next.String()})
			if err := c.envelope(Request{Method: q.Method, URL: next.String(), Body: q.Body}); err != nil {
				r.Refused = "redirect: " + err.Error()
				return c.keep(r)
			}
			cur = next.String()
			continue
		}
		limit := c.o.MaxBody
		if q.MaxBody > limit {
			limit = min(q.MaxBody, 16<<20)
		}
		var body []byte
		var trunc bool
		var rerr error
		switch id, sse := postID(q), isSSE(resp.Header.Get("Content-Type")); {
		case sse && q.Method == "POST" && id == "":
			// A notification over SSE: no answer is owed, and a stream held open would run to the
			// timeout. Its headers are the answer.
		case sse && q.Method == "POST":
			body, trunc, rerr = readSSE(resp.Body, limit, id)
		default:
			body, trunc, rerr = readCapped(resp.Body, limit)
		}
		resp.Body.Close()
		r.ElapsedMS = time.Since(start).Milliseconds()
		if c.o.Proxy != nil && rerr == nil {
			if msg, own := proxysOwnAnswer(q.Method, resp.StatusCode, resp.Header.Get("Content-Type"), body, trunc); own {
				// The proxy answered, not the site: no answer from it (Status stays 0).
				r.Error = fmt.Sprintf("the proxy answered %d for %s, not the site (%s)", resp.StatusCode, u.Host, msg)
				return c.keep(r)
			}
		}
		if rerr != nil {
			// A body cut short is no answer (a robots.txt cut mid-file isn't the whole file);
			// what arrived is kept as evidence.
			r.Error = rerr.Error()
			if deadlinePassed(ctx) {
				r.Error = DeadlinePassed
			}
		}
		r.FinalURL, r.Status, r.Body, r.Size, r.Truncated = cur, resp.StatusCode, body, len(body), trunc
		r.Header = map[string]string{}
		for _, h := range keptHeaders {
			if v := resp.Header.Values(h); len(v) > 0 {
				r.Header[h] = strings.Join(v, ", ")
			}
		}
		r.Excerpt = excerpt(body, 600)
		return c.keep(r)
	}
}

var errCap = errors.New("the probe's request cap was reached")

// errNotSent wraps a context's end during the pacing wait: the request never went out.
var errNotSent = errors.New("not sent")

// DeadlinePassed is an exchange's Refused (never sent) or Error (cut), and a check's Summary,
// when the probe's deadline (its context's) passed first.
const DeadlinePassed = "the probe's deadline passed"

// deadlinePassed reports whether ctx ended at its deadline (not an interruption).
func deadlinePassed(ctx context.Context) bool {
	return errors.Is(ctx.Err(), context.DeadlineExceeded)
}

// wwwPair says whether a and b are a domain and its www. form, either way round, both over HTTPS
// on port 443: the one cross-origin redirect an MCP POST follows. The bare domain has a dot, isn't
// an IP address and doesn't start with www. itself, so no chain of hops walks off the pair.
func wwwPair(a, b *url.URL) bool {
	if !strings.EqualFold(a.Scheme, "https") || !strings.EqualFold(b.Scheme, "https") || a.User != nil || b.User != nil {
		return false
	}
	ha, hb := hostKey(a), hostKey(b)
	if strings.Contains(ha, ":") || strings.Contains(hb, ":") || strings.Contains(ha, "[") || strings.Contains(hb, "[") {
		return false // another port, or an IPv6 literal
	}
	bare := ""
	switch {
	case ha == "www."+hb:
		bare = hb
	case hb == "www."+ha:
		bare = ha
	default:
		return false
	}
	if bare == "" || strings.HasPrefix(bare, "www.") || strings.HasPrefix(bare, ".") || !strings.Contains(bare, ".") {
		return false
	}
	if _, err := netip.ParseAddr(bare); err == nil {
		return false
	}
	return true
}

// hostKey is the host pacing and robots.txt are kept by: lower case, no trailing dot, and the
// port only when it isn't the scheme's default ("Docs.Example.com.:443" is "docs.example.com").
func hostKey(u *url.URL) string { return pattern.CanonHost(u.Scheme, u.Host) }

// redirectStatus says whether the probe follows a status's Location: 301, 302, 303, 307, 308.
func redirectStatus(code int) bool {
	switch code {
	case 301, 302, 303, 307, 308:
		return true
	}
	return false
}

// sameOrigin says whether a and b share scheme, host and port, a default port spelled or not.
func sameOrigin(a, b *url.URL) bool {
	return strings.EqualFold(a.Scheme, b.Scheme) && hostKey(a) == hostKey(b)
}

// send makes one HTTP request, after the host's pacing wait.
func (c *Client) send(ctx context.Context, q Request, raw string) (*http.Response, error) {
	u, _ := url.Parse(raw)
	if err := c.pace(ctx, hostKey(u)); err != nil {
		return nil, err
	}
	var body io.Reader
	if len(q.Body) > 0 {
		body = bytes.NewReader(q.Body)
	}
	req, err := http.NewRequestWithContext(ctx, q.Method, raw, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", q.UserAgent)
	if q.Accept != "" {
		req.Header.Set("Accept", q.Accept)
	}
	if q.Method == "POST" {
		req.Header.Set("Content-Type", "application/json")
		if q.Accept == "" {
			req.Header.Set("Accept", "application/json, text/event-stream")
		}
	}
	if q.MCPProtocol != "" {
		req.Header.Set("MCP-Protocol-Version", q.MCPProtocol)
	}
	// Mcp-Method mirrors the checked body's method on a 2026-07-28 POST: no caller sets a header.
	if q.Method == "POST" && q.MCPProtocol == "2026-07-28" {
		if m, err := mcpMessage(q.Body); err == nil {
			req.Header.Set("Mcp-Method", m)
		}
	}
	if q.MCPSession != "" {
		req.Header.Set("Mcp-Session-Id", q.MCPSession)
	}
	if c.o.Proxy != nil {
		// Read and stripped by the sandbox's proxy, never sent on to the site.
		req.Header.Set(proxyenv.EgressHeader, proxyenv.EgressPublicOnly)
	}
	return c.hc.Do(req)
}

// pace waits until host may get another request, and counts it against the cap. A canceled ctx
// ends the wait, and the request it was for, never sent, isn't counted.
func (c *Client) pace(ctx context.Context, host string) error {
	c.mu.Lock()
	if c.sent >= c.o.MaxRequests {
		c.mu.Unlock()
		return errCap
	}
	c.sent++
	host = strings.ToLower(host)
	wait := time.Duration(0)
	if t, ok := c.last[host]; ok {
		wait = c.o.PerHost - time.Since(t)
	}
	c.last[host] = time.Now().Add(max(wait, 0))
	c.mu.Unlock()
	if wait > 0 {
		if err := c.sleep(ctx, wait); err != nil {
			c.mu.Lock()
			c.sent--
			c.mu.Unlock()
			return fmt.Errorf("%w: %w", errNotSent, err)
		}
	}
	if ctx.Err() != nil {
		c.mu.Lock()
		c.sent--
		c.mu.Unlock()
		return fmt.Errorf("%w: %w", errNotSent, ctx.Err())
	}
	return nil
}

// sleepCtx waits d, or until ctx ends.
func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (c *Client) keep(r *Response) *Response {
	c.mu.Lock()
	defer c.mu.Unlock()
	r.N = len(c.ex) + 1
	c.ex = append(c.ex, r.Exchange)
	return r
}

func readCapped(rd io.Reader, n int64) ([]byte, bool, error) {
	b, err := io.ReadAll(io.LimitReader(rd, n+1))
	if int64(len(b)) > n {
		return b[:n], true, err
	}
	return b, false, err
}

// isSSE reports whether a content type is an SSE stream's (text/event-stream, parameters aside).
func isSSE(contentType string) bool {
	mt, _, err := mime.ParseMediaType(contentType)
	return err == nil && mt == "text/event-stream"
}

// postID is a POST's JSON-RPC id as digits (the envelope allows only a numeric one), "" for a
// notification or any other request.
func postID(q Request) string {
	if q.Method != "POST" {
		return ""
	}
	var m struct {
		ID json.Number `json:"id"`
	}
	if json.Unmarshal(q.Body, &m) != nil {
		return ""
	}
	return m.ID.String()
}

// readSSE reads an MCP POST's SSE answer up to the message event that answers request id
// (rpcAnswer, internal/sse) and stops there: a server may hold the stream open after its answer.
// Past n bytes the read stops, truncated. An answer the server ends the stream inside is an error
// (the standard drops the event); one the probe's own cap or timeout cuts still counts, by choice.
func readSSE(rd io.Reader, n int64, id string) ([]byte, bool, error) {
	answers := func(e sse.Event) bool { return e.Type == "message" && rpcAnswer([]byte(e.Data), id) != nil }
	p := &sse.Parser{}
	p.On = func(e sse.Event) { p.Stop = p.Stop || answers(e) }
	var buf bytes.Buffer
	err := p.Consume(io.TeeReader(io.LimitReader(rd, n+1), &buf))
	e, ok := p.Pending()
	switch {
	case int64(buf.Len()) > n:
		return buf.Bytes()[:n], rpcResponse(buf.Bytes()[:n], id) == nil, nil
	case p.Stop || err != nil && ok && answers(e):
		return buf.Bytes(), false, nil
	case ok && answers(e):
		return buf.Bytes(), false, errors.New("the event stream ended inside the answer's event, before its blank line: the event-stream standard drops it")
	}
	return buf.Bytes(), false, err
}

// excerpt is the start of a body as text, for evidence.
func excerpt(b []byte, n int) string {
	s := strings.ToValidUTF8(string(b), "")
	if len(s) > n {
		s = s[:n]
		s = strings.ToValidUTF8(s, "") + "…"
	}
	return s
}
