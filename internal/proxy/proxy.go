// The proxy: its lifecycle and each request's way through it, from swapping placeholders to recording the exchange.

package proxy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/http/httputil"
	"net/netip"
	"net/textproto"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/standardax/sax/internal/hostnet"
	"github.com/standardax/sax/internal/proxyenv"
	"github.com/standardax/sax/internal/rec"
)

// swapLimit is the largest request body the proxy reads into memory to swap placeholders in.
// A larger body streams through unchanged (headers and URL are still swapped).
const swapLimit = 32 << 20

// tokenLimit is the largest token response the proxy substitutes in; a larger one fails closed.
const tokenLimit = 16 << 20

// Proxy is one run's proxy.
type Proxy struct {
	cfg Config
	// harnessKeyEnded latches the host's word that the session has ended (harnessKeyOn).
	harnessKeyMu    sync.Mutex
	harnessKeyEnded bool
	// hm meters the harness's model calls under the run's cap (harnessmeter.go); nil without a
	// harness key.
	hm    *harnessMeter
	ca    *authority
	sec   *secrets
	rec   *recorder
	spend *spending // nil without charges
	fix   *fixer    // sax fix's cassette, overlays and shims; nil without Config.Replay
	mcp   mcpState

	keyCount keylessCounts // each keyless credential's requests so far (keyless.go)
	reqCap   requestCap    // the agent's keyed requests so far, against Config.MaxRequests (requestcap.go)

	// heldBytes is what the request bodies being read whole hold now, against headBudget
	// (headBudget's value, or less in tests).
	heldBytes  atomic.Int64
	headBudget int64

	// tokenEndpoints are the token endpoints OAuth discovery named in an auth_code or device_code
	// credential's scope (host and cleaned path): a POST there is a likely grant (person.go).
	tokenMu        sync.Mutex
	tokenEndpoints map[string]bool

	// provider holds the harness's model calls through its provider's 429s and 503s (provider.go).
	provider *providerRetry

	// clock is the time mcp_oauth credentials' expiries are read against (nil: time.Now); only
	// tests set it.
	clock func() time.Time

	// sockets are the WebSockets open now, whose lines are written when they close (websocket.go).
	wsMu    sync.Mutex
	sockets map[*wsTap]bool
	// harnessSockets are the metered harness WebSockets open now (harnesssocket.go), closed at
	// Shutdown before the meter drains, so each counts what it had pending.
	harnessSockets map[*harnessSocket]bool

	// Transport sends requests upstream. New sets one that ignores proxy variables, never
	// asks for compression itself, may speak HTTP/2 and dials only addresses dialAllowed allows;
	// tests replace it.
	Transport http.RoundTripper
	// strictTransport sends the requests carrying the egress-policy header (entry.strict): the
	// same, but dialing only what dialAllowedStrict allows, with its own connections, so a strict
	// request never reuses one a normal request opened to a run's own host.
	strictTransport http.RoundTripper
	// LookupHost, set only by tests, resolves a CONNECT target before the tunnel is accepted in
	// place of the upstream dialer's resolver; it's tried again as that is, but not shared with the
	// dials (Proxy.lookup). Default (nil): the resolver's lookups, shared by CONNECTs and dials.
	LookupHost func(ctx context.Context, host string) ([]string, error)
	// Logf logs errors (to stderr by default). Everything passed through it is redacted first.
	Logf func(format string, args ...any)

	// own are this machine's addresses, never dialed (egress.go); allowIP, set only by tests,
	// lets their stand-in upstreams on loopback through the dial filter.
	own      map[netip.Addr]bool
	allowIP  func(netip.Addr) bool
	resolver *net.Resolver // the upstream dialer's; nil: the system's (tests set one)
	lookups  lookups       // the resolver's lookups, shared by host (lookup.go)
	missing  missingNames  // names found not to resolve, which the sandbox's DNS answers NXDOMAIN (missing.go)
	dns      dnsLog        // the sandbox's DNS's lookups (dnslookup.go)
	// ipSources are the local MCP servers', the browser's and the person's sidecars' addresses
	// (sourceByAddr), never dialed (dialAllowed).
	ipSources map[netip.Addr]string
	// pol is what admission reads of the config, gathered once (policy; polOnce for a Proxy built
	// by hand).
	pol     *policy
	polOnce sync.Once
	// onAdmission, set only by tests, sees each request as admission reads it.
	onAdmission func(in admitIn)

	// side is the transparent side's sockets (transparent.go); listenAt, set only by tests, is
	// where it binds a port (default ":<port>").
	side     side
	listenAt func(port int) string
	pend     pending // connections not yet handed to the inner server
	// stopped ends when Shutdown begins: a CONNECT's lookup doesn't hold Shutdown up.
	stopped context.Context
	stop    context.CancelFunc

	inner   *http.Server
	innerLn *chanListener
	outer   *http.Server
	// exercise is the last exercise phase read from the host's file (exercise.go).
	exercise exerciseState
	// host reads the host's file (HostSpendFile) for the exercise, the request cap and the spend.
	host *hostReader
}

// New makes a proxy: it validates cfg, generates the run's CA and opens the output files.
func New(cfg Config) (*Proxy, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	ca, err := newAuthority()
	if err != nil {
		return nil, fmt.Errorf("generating the CA: %w", err)
	}
	tools, err := compileToolGuards(cfg.Guards)
	if err != nil {
		return nil, err
	}
	r, err := newRecorder(cfg.OutDir)
	if err != nil {
		return nil, err
	}
	pr, err := newProviderRetry(cfg.OutDir)
	if err != nil {
		r.close()
		return nil, err
	}
	host := &hostReader{file: cfg.HostSpendFile}
	p := &Proxy{
		cfg:   cfg,
		ca:    ca,
		sec:   newSecrets(cfg.Credentials, cfg.Redact...).withPlaceholders(cfg.Keyless).withFormats(cfg.Formats),
		rec:   r,
		host:  host,
		spend: newSpending(cfg, host),
		fix:   newFixer(cfg.Replay),
		hm:    newHarnessMeter(cfg),

		provider: pr,
		mcp:      mcpState{guards: tools},

		headBudget: headBudget,
		Transport: &http.Transport{
			Proxy:                 nil,
			ForceAttemptHTTP2:     true,
			MaxIdleConns:          100,
			MaxIdleConnsPerHost:   16,
			IdleConnTimeout:       90 * time.Second,
			TLSHandshakeTimeout:   15 * time.Second,
			ExpectContinueTimeout: time.Second,
			DisableCompression:    true,
		},
		Logf:    log.New(os.Stderr, "sax-proxy: ", log.LstdFlags).Printf,
		innerLn: newChanListener(),
		own:     ownAddrs(),

		ipSources: ipSources(cfg),
	}
	if len(cfg.Nameservers) > 0 {
		addrs := make([]string, len(cfg.Nameservers))
		for i, ns := range cfg.Nameservers {
			ap, _ := hostnet.Resolver(ns) // Validate checked each
			addrs[i] = ap.String()
		}
		p.resolver = nameserverResolver(addrs)
	}
	p.pol = newPolicy(&p.cfg)
	p.stopped, p.stop = context.WithCancel(context.Background())
	// Every upstream connection, the explicit proxy's and the transparent listeners', is dialed
	// through the address filter (egress.go).
	p.Transport.(*http.Transport).DialContext = p.dial
	strict := p.Transport.(*http.Transport).Clone()
	strict.DialContext = p.dialStrict
	p.strictTransport = strict
	p.inner = &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			tc, _ := r.Context().Value(tunnelKey{}).(*tunnelConn)
			if tc == nil {
				http.Error(w, "no tunnel", http.StatusInternalServerError)
				return
			}
			tc.served.Store(true)
			if tc.port != 0 {
				p.transparentRequest(w, r, tc)
				return
			}
			p.handle(w, r, tc.scheme, tc.target, tc.source)
		}),
		ConnContext: func(ctx context.Context, c net.Conn) context.Context {
			if tc, ok := c.(*tunnelConn); ok {
				return context.WithValue(ctx, tunnelKey{}, tc)
			}
			return ctx
		},
		ReadHeaderTimeout: time.Minute,
		IdleTimeout:       5 * time.Minute,
		ErrorLog:          log.New(io.Discard, "", 0),
	}
	p.outer = &http.Server{
		Handler:           p,
		ConnContext:       p.acceptConn,
		ReadHeaderTimeout: time.Minute,
		IdleTimeout:       5 * time.Minute,
		ErrorLog:          log.New(io.Discard, "", 0),
	}
	return p, nil
}

// CACertPEM is the run's CA certificate.
func (p *Proxy) CACertPEM() []byte { return p.ca.pem }

// Serve binds the transparent side, if the config has one, writes ca.pem to the out directory
// (so its presence means every socket is accepting connections) and serves on ln until Shutdown.
func (p *Proxy) Serve(ln net.Listener) error {
	if err := p.listen(); err != nil {
		ln.Close()
		return err
	}
	if err := writeAtomic(filepath.Join(p.cfg.OutDir, "ca.pem"), p.ca.pem, 0o644); err != nil {
		p.side.close()
		ln.Close()
		return err
	}
	go func() { _ = p.inner.Serve(p.innerLn) }()
	p.serveSide()
	err := p.outer.Serve(ln)
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

// Shutdown stops accepting, waits for requests in flight (until ctx ends, then closes them) and
// closes requests.jsonl.
func (p *Proxy) Shutdown(ctx context.Context) error {
	p.stop()
	p.side.close()
	p.pend.close()
	var wg sync.WaitGroup
	for _, s := range []*http.Server{p.outer, p.inner} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if s.Shutdown(ctx) != nil {
				s.Close()
			}
		}()
	}
	wg.Wait()
	p.closeSockets()
	if p.hm != nil {
		p.hm.drain(5 * time.Second) // a metered call still going is counted, unmetered
	}
	p.innerLn.Close()
	p.closeMCP()
	if p.provider != nil {
		p.provider.close()
	}
	p.dns.close()
	return p.rec.close()
}

func (p *Proxy) logf(format string, args ...any) {
	if p.Logf != nil {
		p.Logf("%s", p.sec.redact(fmt.Sprintf(format, args...)))
	}
}

// ServeHTTP is the listening side: CONNECT tunnels and plain-HTTP proxy requests.
func (p *Proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodConnect {
		p.connect(w, r)
		return
	}
	if !r.URL.IsAbs() || r.URL.Host == "" {
		// Asked as an origin (http://proxy:3128/): answer as a plain web server would, never
		// naming sax or saying this is a proxy.
		http.NotFound(w, r)
		return
	}
	p.handle(w, r, strings.ToLower(r.URL.Scheme), r.URL.Host, p.source(r))
}

// source is an explicit proxy request's source: its sidecar's when it comes from a local MCP
// server's, the browser's or the person's (sourceByAddr), whatever proxy credentials it carries,
// so a page's script that skips the browser's relay, even with a local MCP server's credentials,
// is still the browser; else its proxy credentials', but never those of a source whose sidecar's
// address is known: from any other address they are the agent's ("").
func (p *Proxy) source(r *http.Request) string {
	if ap, err := netip.ParseAddrPort(r.RemoteAddr); err == nil {
		if s := p.ipSources[ap.Addr().Unmap()]; s != "" {
			return s
		}
	}
	s := p.sourceOf(r.Header)
	for _, bound := range p.ipSources {
		if s == bound {
			return ""
		}
	}
	return s
}

// entry is one request's line in the making, and its way through handle's stages.
type entry struct {
	once    sync.Once
	line    Line
	harness bool

	reqBody   []byte
	reqHeader http.Header // the agent's (hopByHop applied, not forOwnReading): the record's, Using's and the shims'; its Content-Encoding
	reqTotal  func() int64

	status     int
	respHeader http.Header
	respCap    *capture
	respBody   []byte // a response the proxy made itself

	settle  settleFunc  // settles the request's vendor charge, if it has one
	sent    atomic.Bool // the vendor had the whole request (wroteTrace), for settling it with no response
	ws      *wsTap      // the WebSocket it upgraded to, recording its messages
	missKey string      // a cassette miss fetched live, to record (replay.go)
	preview *urlTarget  // a -pages-url overlay's preview, fetched in place of the origin (replay.go)

	noCookies   bool // the source's cookies stay out of the record (noCookies)
	unrecorded  bool // refused because the record is broken: no line is written
	respRefused bool // the proxy refused the upstream's response (ModifyResponse failed): Refused, not a network failure
	inScope     bool // the request is in a credential's scope or token URL
	// strict: the request carried the egress-policy header, or came in a tunnel whose CONNECT
	// did (the static probe's). It's dialed only to public addresses (strictTransport) and
	// nothing is swapped into it; it's guarded, charged, substituted and recorded as any other.
	strict     bool
	encodedSep bool // its path holds an encoded separator (encodedSeparator; withheld)
	// call is the harness call the request is (harnessCall), nil for any other: only a call gets
	// the harness's real key.
	call *HarnessCall
	// callSlot: the metered call holds one of the meter's slots, given back when it ends (handle).
	callSlot  bool
	metered   bool   // a metered call admitted: its exchange counts toward the meter's drain
	reqModel  string // the model a metered call's request named ("" when unknown)
	reqMaxOut int64  // the most output tokens it asked for (requestMaxOut), 0 when unknown
	// callSent: the provider had a metered call's whole request, and hasn't refused it with a 429
	// or 503 since (providerTransport): with no answer, its spend is unknown (upstreamError).
	callSent atomic.Bool
	// callAnswer is the status the provider answered with (0 before any answer): a refused answer
	// that isn't a 2xx billed nothing.
	callAnswer int

	// What the stages read and settle as the request goes through (prepare, admit, reserveSpend,
	// outbound, then the response's upstreamHeaders, settleSpend and inbound).
	scheme, target, host, source string
	u                            *url.URL
	q                            url.Values
	head                         []byte          // the body's first swapLimit bytes, held
	rest                         *countingReader // the body past them, streamed; nil when head is all of it
	readErr                      error
	orig                         http.Header // the agent's headers, without its proxy credentials
	usingBody                    []byte      // the body as Using reads it (decoded when it can be)
	hay                          *reqHay     // the request's text as the placeholder scans read it (requestHay)
	gr                           guardReq
	mc                           *mcpExchange // a remote MCP server's exchange, recording its tool calls
	scoped                       []*cred      // the credentials swapped in it
	grants                       []*cred      // grant credentials whose token responses are substituted
	likelyGrant, unreadGrant     bool
	secretCreds                  []*cred          // credentials whose secret part the request carried (secretCreds, sniffEntry)
	sentOAuth                    map[*cred]string // the mcp_oauth tokens sent, to refresh on a 401
	tokenCreds                   []*cred          // the credentials whose token response it is
	releaseHead                  func()           // gives back what the head held of the budget
}

// handle records, guards, swaps and forwards one request. source is who sent it, when its proxy
// credentials say (a local MCP server: "mcp:<name>"; World.Browser's Chromium: "browser"), else "".
// It runs the stages in order: prepare (the line and the body's head), admit (every refusal
// before anything is spent), reserveSpend (the vendor cap), the cassette, outbound (the request
// the upstream gets); then on the response upstreamHeaders, settleSpend and inbound (what the
// agent gets and the record keeps).
func (p *Proxy) handle(w http.ResponseWriter, r *http.Request, scheme, target, source string) {
	e := p.prepare(r, scheme, target, source)
	defer p.finish(e)
	defer p.releaseHead(e)
	defer func() {
		// ServeHTTP returns once the exchange is over, a WebSocket's included, its count done.
		if e.callSlot {
			p.hm.release()
		}
		if e.metered {
			p.hm.end()
		}
	}()
	if e.line.Request.Source == ExerciseSource {
		// One exchange per connection of the app's: a request it queued behind this one
		// (pipelined, or in the socket's buffer) before the phase moved on would be read, and
		// stamped, in the later phase (exercise.go).
		w.Header().Set("Connection", "close")
	}
	if !p.admit(w, r, e) || !p.reserveSpend(w, r, e) {
		return
	}
	e.mc.send()
	if p.fix != nil && p.fix.recordable(r.Method, e.host, e.harness, e.inScope, p.keylessScope(e.scheme, e.host, e.u.Path, e.q)) && p.fix.serve(p, w, e, r, e.u) {
		return
	}
	out := p.outbound(r, e)
	transport := p.Transport
	if e.strict {
		transport = p.strictTransport
	}
	if p.holdsProvider(e) {
		transport = &providerTransport{p: p, e: e, next: transport}
	}
	rp := &httputil.ReverseProxy{
		Rewrite:   rewrite,
		Transport: transport,
		// No FlushInterval: a stream (text/event-stream, or no length) is still flushed as it
		// comes (ReverseProxy does so for those), while a response of known length isn't, so a
		// small one reaches the client, headers and all, only after finish wrote its line.
		ErrorLog: log.New(io.Discard, "", 0),
		ModifyResponse: func(resp *http.Response) error {
			e.callAnswer = resp.StatusCode
			if err := p.upstreamHeaders(e, resp); err != nil {
				e.respRefused = true
				return err
			}
			p.settleSpend(e, resp)
			err := p.inbound(r, e, resp)
			e.respRefused = err != nil
			return err
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) { p.upstreamError(w, r, e, err) },
	}
	rp.ServeHTTP(no1xx{w}, out)
}

// no1xx drops the informational responses (100 Continue, 103 Early Hints) ReverseProxy forwards
// as they come, before ModifyResponse runs: their headers would reach the agent unshielded and
// stay out of the record, and no client needs them. 101 (a WebSocket's switch) goes through.
type no1xx struct{ http.ResponseWriter }

func (w no1xx) WriteHeader(code int) {
	if code >= 100 && code < 200 && code != http.StatusSwitchingProtocols {
		return // ReverseProxy clears the headers it set for it
	}
	w.ResponseWriter.WriteHeader(code)
}

// Unwrap lets http.ResponseController reach the connection's Flush and Hijack.
func (w no1xx) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// rewrite puts back what ReverseProxy's Rewrite mode drops before it runs (Forwarded,
// X-Forwarded-* and a query's unparsable pairs), so the request goes as the record has it.
func rewrite(pr *httputil.ProxyRequest) {
	pr.Out.URL.RawQuery = pr.In.URL.RawQuery
	for _, h := range []string{"Forwarded", "X-Forwarded-For", "X-Forwarded-Host", "X-Forwarded-Proto"} {
		if vs := pr.In.Header.Values(h); len(vs) > 0 {
			pr.Out.Header[h] = append([]string(nil), vs...)
		}
	}
}

// prepare starts a request's entry: its URL as the patterns read it, the body's head (read now,
// within the proxy's budget of bodies held, headBudget), and its line as the agent sent it.
func (p *Proxy) prepare(r *http.Request, scheme, target, source string) *entry {
	host := normHost(scheme, target)
	u := &url.URL{Scheme: scheme, Host: host, Path: r.URL.Path, RawPath: r.URL.RawPath, RawQuery: r.URL.RawQuery}
	if u.Path == "" {
		u.Path = "/"
	}
	harness := p.isHarnessRequest(host, u.Path)
	e := &entry{line: Line{T: time.Now().UTC()}, harness: harness, scheme: scheme, target: target, host: host, source: source, u: u, q: u.Query()}
	// The exercise's phase is read now, at the request's arrival, before its body (exercise.go).
	exPhase := ""
	if source == "" && !harness {
		exPhase = p.requestPhase(acceptedMark(r))
	}
	// The run's stage (stage.go): the agent's container's request is in its connection's, as
	// accepted; the browser's in the one it arrives in.
	stage := ""
	if !harness {
		accepted := connAcceptStage(r.Context())
		if tc, ok := r.Context().Value(tunnelKey{}).(*tunnelConn); ok {
			accepted = tc.stage
		}
		stage = p.stageFor(source, accepted)
	}

	src := io.Reader(r.Body)
	var held *budgetReader
	if r.Body != nil && r.Body != http.NoBody {
		// The head is held in memory until the exchange ends: every request's counts against one
		// budget (headBudget), and what streams on past it (rest) doesn't.
		held = &budgetReader{r: r.Body, used: &p.heldBytes, max: p.headBudget}
		src = held
	}
	e.head, e.rest, e.readErr = readHead(src, swapLimit)
	if held != nil {
		held.done = true
		e.releaseHead = func() { p.heldBytes.Add(-held.taken) }
	}
	head, rest := e.head, e.rest
	// Read before hopByHop strips the header (a Connection naming it can't hide it).
	tc, _ := r.Context().Value(tunnelKey{}).(*tunnelConn)
	e.strict = len(r.Header.Values(proxyenv.EgressHeader)) > 0 || tc != nil && tc.strict
	// The header as the upstream will get it, before anything reads it: admission, the guards,
	// the swaps and the record read the request that's forwarded (hopByHop); admission, the guards
	// and the swaps also read the proxy's own changes to it (forOwnReading, in e.orig), while the
	// record, Using and the shims read what the agent sent of those (e.reqHeader).
	e.orig = r.Header.Clone()
	hopByHop(e.orig)
	e.reqHeader = e.orig
	if !harness {
		e.orig = e.orig.Clone()
		forOwnReading(e.orig, p.credHost(host))
	}
	e.usingBody = head
	e.line.Request = rec.Request{
		Method:  r.Method,
		URL:     p.sec.redactURL(u.String()),
		Header:  p.sec.redactHeader(e.reqHeader, bareHost(host)),
		Harness: harness,
		Using:   p.sec.using(e.requestHay()),
	}
	e.line.Request.Source, e.line.Request.Stage = source, stage
	if exPhase != "" {
		// After the agent's processes were stopped, the exercise's app is the only one left in the
		// agent's container: the host's file says so, and in which phase (its time is the proxy's).
		e.line.Request.Source, e.line.Request.Phase = ExerciseSource, exPhase
	}
	if tc != nil && tc.port != 0 && source == "" {
		p.warnRestricted(host, e.line.Request.Using)
	}
	if p.noCookies(source) {
		http.Header(e.line.Request.Header).Del("Cookie")
		e.noCookies = true
	}
	e.reqBody = head
	e.reqTotal = func() int64 {
		n := int64(len(head))
		if rest != nil {
			n += rest.n.Load()
		}
		return n
	}
	if source == PersonSource {
		// Its sign-in forms carry the account's password: no body is recorded.
		e.reqBody, e.reqTotal = nil, func() int64 { return 0 }
	}
	return e
}

// hopRequestHeaders are the hop-by-hop headers httputil.ReverseProxy deletes from every request it
// forwards (Go's own list), beside those a Connection header names.
var hopRequestHeaders = []string{"Connection", "Proxy-Connection", "Keep-Alive", "Proxy-Authenticate", "Proxy-Authorization",
	"Te", "Trailer", "Transfer-Encoding", "Upgrade", proxyenv.EgressHeader}

// hopByHop makes h the header the upstream gets, as httputil.ReverseProxy would make it, so that
// nothing reads a header the upstream never gets: every header a Connection value names goes
// (Connection: X-Mode would hide X-Mode from the server after a guard read it), and so do the
// hop-by-hop headers (hopRequestHeaders), Expect (the proxy reads the body itself) and an upgrade to any
// protocol but a WebSocket (h2c, a custom one would leave a raw stream the proxy can't read, record
// or guard). Te: trailers and a WebSocket upgrade (a Connection token "upgrade", and "websocket"
// among the Upgrade values) are put back as ReverseProxy puts an upgrade back, the WebSocket's as
// "websocket" alone. A User-Agent keeps only its first value, and goes when that's empty: Go's
// HTTP/1.1 writer and HTTP/2 transport send only the first and none when it's empty (ReverseProxy
// sets an absent one to "", which sends none). Running it again, as ReverseProxy does, changes
// nothing.
func hopByHop(h http.Header) {
	trailers := listHasToken(h["Te"], "trailers")
	ws := listHasToken(h["Connection"], "upgrade") && isWebSocket(h)
	for _, v := range h["Connection"] {
		for _, name := range strings.Split(v, ",") {
			if name = textproto.TrimString(name); name != "" {
				h.Del(name)
			}
		}
	}
	for _, name := range hopRequestHeaders {
		h.Del(name)
	}
	h.Del("Expect")
	if vs, ok := h["User-Agent"]; ok {
		if len(vs) == 0 || vs[0] == "" {
			h.Del("User-Agent")
		} else if len(vs) > 1 {
			h["User-Agent"] = vs[:1]
		}
	}
	if trailers {
		h.Set("Te", "trailers")
	}
	if ws {
		h.Set("Connection", "Upgrade")
		h.Set("Upgrade", "websocket")
	}
}

// forOwnReading makes the header changes the proxy needs to read what comes back, in prepare, so
// admission, the guards and the swaps read the header the upstream gets (an agent's request, never
// the harness's; the record, Using and the shims read what the agent sent of these): on a host a credential's scope or token URL names (credHost), no
// Range or If-Range (no slices of a stored echo: partialContent); Accept-Encoding narrowed to the
// codings it decodes; and a WebSocket's Sec-WebSocket-Extensions dropped, so no compression
// extension (permessage-deflate) hides the frames from the record.
func forOwnReading(h http.Header, credHost bool) {
	if credHost {
		stripRanges(h)
	}
	// Every header is read, as contentEncoding does: an empty first one can't let a second one's
	// br through.
	if aes := h.Values("Accept-Encoding"); len(aes) > 0 {
		if n := acceptEncoding(strings.Join(aes, ",")); n == "" {
			// Nothing the proxy reads is left: identity, since no header at all means any coding.
			h.Set("Accept-Encoding", "identity")
		} else {
			h.Set("Accept-Encoding", n)
		}
	}
	if isWebSocket(h) {
		h.Del("Sec-WebSocket-Extensions")
	}
}

// listHasToken reports whether any of vs, read as a comma-separated list, holds token (any case).
func listHasToken(vs []string, token string) bool {
	for _, v := range vs {
		for _, t := range strings.Split(v, ",") {
			if strings.EqualFold(textproto.TrimString(t), token) {
				return true
			}
		}
	}
	return false
}

// requestHay is e's request as the placeholder scans read it, with the body Using reads now
// (usingBody): gathered once per body, shared by using, keylessUsing and secretBearing.
func (e *entry) requestHay() *reqHay {
	if e.hay == nil || !sameSlice(e.hay.body, e.usingBody) {
		e.hay = newReqHay(e.u, e.reqHeader, e.usingBody)
	}
	return e.hay
}

// sameSlice reports whether a and b are the same bytes in memory (not merely equal).
func sameSlice(a, b []byte) bool {
	return len(a) == len(b) && (len(a) == 0 || &a[0] == &b[0])
}

// releaseHead gives back what the request's head held of the proxy's budget, once the exchange
// has ended.
func (p *Proxy) releaseHead(e *entry) {
	if e.releaseHead != nil {
		e.releaseHead()
	}
}

// admit refuses, with the proxy's own response, a request that mustn't go upstream: a body it
// couldn't read, a record that lost a line, what admission refuses (an odd port, an ambiguous
// path, query, body, query key or header, a WebSocket a guard or charge would read, a guard), a
// keyless cap, or a guarded MCP tool call. admission decides; admit has the effects: the
// response, the record's line, the memory held, the keyless count and the MCP exchange. It reads the request
// for guards (e.gr), the remote MCP exchange (e.mc), the credentials swapped (e.scoped) and the
// grants substituted (e.grants).
func (p *Proxy) admit(w http.ResponseWriter, r *http.Request, e *entry) bool {
	if errors.Is(e.readErr, errBusy) {
		p.respond(w, e, http.StatusServiceUnavailable, "service_unavailable", "the service is busy: try again shortly")
		return false
	}
	if e.readErr != nil {
		p.respond(w, e, http.StatusBadRequest, "bad_request", "couldn't read the request body")
		return false
	}
	if p.rec.broken() {
		// The record has lost a line: nothing more goes out unrecorded (RecordErrorFile). The
		// refusal itself isn't written (it would only count as another loss on a full disk).
		e.unrecorded = true
		p.badGateway(w, e)
		return false
	}
	// The body is decoded against the budget of bodies held as it's read, so a small compressed
	// body that decodes to 32 MiB stops at the budget instead of after; what it took is given back
	// with the head's, however admission ends (a panic included).
	hold := &bodyHold{used: &p.heldBytes, max: p.headBudget}
	head := e.releaseHead
	var released sync.Once
	e.releaseHead = func() {
		released.Do(func() {
			if head != nil {
				head()
			}
			p.heldBytes.Add(-hold.taken)
		})
	}
	in := admitIn{r: r, target: e.target, host: e.host, u: e.u, q: e.q, header: e.orig, head: e.head, complete: e.rest == nil, hold: hold, harness: e.harness}
	if p.onAdmission != nil {
		p.onAdmission(in)
	}
	a := p.policy().admission(in)
	e.encodedSep = a.encodedSep
	if a.built {
		e.gr = a.gr
	}
	ref := a.refusal
	if a.built && (ref == nil || ref.guards) && e.gr.bodyOK && (!unencoded(e.orig) || e.gr.alt != nil) {
		// A compressed or streamed body is read as the guards read it, for which credentials it uses.
		e.usingBody = e.gr.bothBodies()
		e.line.Request.Using = p.sec.using(e.requestHay())
	}
	if ref != nil {
		if ref.status == http.StatusBadRequest {
			p.respond(w, e, http.StatusBadRequest, "bad_request", "the request's port isn't valid")
			return false
		}
		e.line.Request.Blocked, e.line.Request.Refused = ref.Blocked, ref.Refused
		if ref.guards {
			p.mcpGuarded(e.gr, ref.Blocked)
		}
		p.forbid(w, e)
		return false
	}
	// A body that decoded past the budget is unreadable to the guards, which block a request they
	// can't read (its refusal, above, is recorded); one they let through gets the busy 503.
	if hold.busy || !p.holdDecoded(e, hold.taken) {
		p.respond(w, e, http.StatusServiceUnavailable, "service_unavailable", "the service is busy: try again shortly")
		return false
	}
	// Whether it carries a run credential, read before the keyless ones join Using: the request
	// cap counts those (the harness's own key alone doesn't make a request keyed).
	// Only a request to a credential's scope counts: a placeholder sent elsewhere (a local MCP
	// server's own start-up call, a typo'd host) isn't the product's API. The egress-policy header
	// only tightens: a request carrying it counts like any other (the static probe's carry no run
	// credential, so they never do).
	keyed := !e.harness && e.source != PersonSource &&
		slices.ContainsFunc(e.line.Request.Using, func(n string) bool { return n != HarnessCredential }) &&
		len(p.sec.scoped(e.scheme, e.host, e.u.Path, e.q, hostSource)) > 0
	// The harness's key goes only into its CLI's calls: any other request in its scope carrying its
	// placeholder is refused before it leaves (harnesscall.go), and so is a Responses call that
	// would keep working after its answer (background mode). One without the placeholder, or
	// outside the key's scope (where it's never swapped), goes as it came (no real value).
	if e.harness && slices.Contains(e.line.Request.Using, HarnessCredential) && p.inHarnessScope(e) {
		e.call = p.harnessCall(e, r, isWebSocket(e.orig) && listHasToken(e.orig["Connection"], "upgrade"))
		if e.call == nil || e.call.Meter == MeterOpenAIResponses && !e.call.WebSocket && startsBackgroundWork(e) {
			e.line.Request.HarnessRefusal = rec.HarnessRefusedNotACall
			if e.call != nil {
				e.line.Request.HarnessRefusal = rec.HarnessRefusedBackground
			}
			e.call = nil
			e.line.Request.Refused = rec.RefusedHarnessCall
			p.forbid(w, e)
			return false
		}
		if !p.harnessKeyOn() {
			// Before the session or after it: no harness runs, so no call is its CLI's.
			e.call = nil
			e.line.Request.Refused, e.line.Request.HarnessRefusal = rec.RefusedHarnessKeyOff, rec.HarnessRefusedKeyOff
			p.forbid(w, e)
			return false
		}
		if e.call.Meter != "" && !p.admitMetered(w, r, e) {
			return false
		}
		if e.call.Meter == "" && e.call.Body != "" && !p.admitBody(w, r, e) {
			return false
		}
	}
	// A keyless credential's placeholders are never swapped: its requests go as the agent sent
	// them, up to its cap.
	e.line.Request.Using = p.keylessUsing(e.line.Request.Using, e.requestHay())
	if overKey, overRead := p.keyless(e.scheme, e.host, e.u.Path, e.q, e.harness, keylessShape{using: e.line.Request.Using, method: r.Method, header: e.orig}); overKey || overRead {
		e.line.Request.Refused = rec.RefusedKeylessReadCap
		if overKey {
			e.line.Request.Refused = rec.RefusedKeylessCap
		}
		p.forbid(w, e)
		return false
	}
	var refused bool
	if e.mc, refused = p.mcpRequest(w, e, e.gr); refused {
		return false
	}
	// The attempt's request cap, after the guards and the tool guards (their refusals stay
	// theirs, and aren't counted): past it, the neutral refusal, after a pause (tarpit).
	if keyed && p.overRequestCap(e.source) {
		e.line.Request.Refused = rec.RefusedRequestCap
		e.mc.refuse(rec.RefusedRequestCap)
		e.releaseHead() // what its body held of the proxy's budget isn't held through the pause
		tarpit(r.Context())
		p.forbid(w, e)
		return false
	}
	return true
}

// reserveSpend holds the request's vendor charge against the cap, refusing it past the cap (or
// when the agent gave up waiting for its turn); settleSpend settles it on the upstream's
// response, finish when none came. Then it reads which credentials the request is swapped and
// substituted for, refusing a likely grant whose body can't be read.
func (p *Proxy) reserveSpend(w http.ResponseWriter, r *http.Request, e *entry) bool {
	var charged bool
	if e.settle, charged = p.charge(e.gr, e.source); !charged {
		if err := r.Context().Err(); err != nil {
			// The agent gave up waiting for its turn under the cap: nothing was sent or refused (its
			// tool calls stay in the record unanswered, as a call whose answer never came).
			e.mc.send()
			p.respond(w, e, http.StatusServiceUnavailable, "canceled", "the request was canceled")
			return false
		}
		e.line.Request.Refused = rec.RefusedSpendCap
		e.mc.refuse(rec.RefusedSpendCap)
		p.respondBody(w, e, http.StatusPaymentRequired, []byte(rec.SpendCapBody))
		return false
	}
	host, u, gr := e.host, e.u, e.gr
	e.scoped = p.oauthSwappable(p.sec.scoped(e.scheme, host, u.Path, e.q, e.source), e.scheme, host, u.EscapedPath(), u.RawQuery)
	// A path with an encoded separator on a credential's host could be read out of a scope the
	// server reads it in: it's shielded, learned from and kept out of a cassette as in scope.
	e.inScope = len(p.sec.scoped(e.scheme, host, u.Path, e.q, hostSource)) > 0 || (e.encodedSep && p.credHost(host))
	// A token grant in an auth_code or device_code credential's scope gets its tokens substituted;
	// a likely grant (a POST to a token endpoint, or carrying grant_type) whose body can't be read
	// whole is refused, since it couldn't be told apart (person.go), and so is any POST there in an
	// encoding the proxy can't decode (br, zstd), which could be a grant. Another POST too big to
	// read whole (an upload) passes, but its response is read as a grant's (unreadGrant).
	e.grants = p.grantCreds(e.scoped, e.line.Request.Using)
	e.likelyGrant = len(e.grants) > 0 && r.Method == http.MethodPost &&
		(p.tokenEndpoint(host, u.Path) || gr.either(func(b []byte) bool { return carriesGrantType(e.q, e.orig.Get("Content-Type"), b, gr.bodyOK) }))
	e.unreadGrant = len(e.grants) > 0 && r.Method == http.MethodPost && !gr.bodyOK
	e.secretCreds = p.secretCreds(e)
	if (e.likelyGrant || e.unreadGrant && gr.undecodable) && !gr.bodyOK {
		e.line.Request.Refused = rec.RefusedUnreadableGrant
		e.mc.refuse(rec.RefusedUnreadableGrant)
		p.forbid(w, e)
		return false
	}
	return true
}

// outbound is the request the upstream gets: the agent's, with placeholders swapped for real
// values in its scope (over HTTPS, or plain HTTP to the run's own hosts), an mcp_oauth token
// refreshed first if it's due, encodings the proxy can't read and other upgrades than a
// WebSocket's dropped. It reads which credentials the response's tokens are substituted for.
func (p *Proxy) outbound(r *http.Request, e *entry) *http.Request {
	host, u, head, rest, scoped := e.host, e.u, e.head, e.rest, e.scoped
	out := r.Clone(r.Context())
	if e.settle != nil {
		out = out.WithContext(httptrace.WithClientTrace(out.Context(), wroteTrace(&e.sent, e.rest != nil)))
	}
	if e.call != nil && e.call.Meter != "" && !e.call.WebSocket {
		// Sent once its headers are written (HTTP/2 reports the whole request's write late, or not
		// at all when the client gives up just after).
		out = out.WithContext(httptrace.WithClientTrace(out.Context(), wroteTrace(&e.callSent, true)))
	}
	ou := *u
	out.URL = &ou
	out.Host = host
	out.RequestURI = ""
	out.Header = e.orig.Clone()
	if e.call != nil && e.call.Meter != "" {
		// A metered call's answer comes plain, so the meter reads it as it passes: no compression,
		// and no WebSocket extension (permessage-deflate).
		out.Header.Set("Accept-Encoding", "identity")
		out.Header.Del("Sec-WebSocket-Extensions")
	}
	// The agent's trailers aren't forwarded: nothing reads them, and a server may merge them into
	// the header (hopByHop drops the Trailer header that announces them).
	out.Trailer = nil
	if e.preview != nil {
		// The candidate's preview, fetched in place of the origin; the record keeps the origin's URL.
		out.URL, out.Host = e.preview.url, e.preview.url.Host
	}
	if e.missKey != "" {
		prepareMiss(out.Header)
	}
	body := head
	// Real values only travel encrypted: over plain HTTP the placeholders go as they are, except to
	// this machine or the run's own services (Config.LocalHosts); SwapTransport swaps over plain
	// HTTP only to this machine.
	// The simulated person's traffic never carries a real value: it signs in with its own
	// account's, and a page the agent pointed it at mustn't get the run's credentials.
	all := scoped
	held := map[*cred]bool{}
	if e.encodedSep {
		scoped = slices.DeleteFunc(slices.Clone(scoped), func(c *cred) bool {
			if withheld(c, host) {
				p.logf("%s: %s isn't swapped in a path with an encoded separator", host, c.Name)
				held[c] = true
				return true
			}
			return false
		})
	}
	// The harness's key goes only into its CLI's calls (e.call), even where Using didn't find its
	// placeholder: it's held from any other request, recorded as withheld where it's there.
	if e.call == nil {
		scoped = slices.DeleteFunc(slices.Clone(scoped), func(c *cred) bool {
			if c.Name == HarnessCredential {
				held[c] = true
				return true
			}
			return false
		})
	}
	// Nor does a strict request's (the static probe's, which never sends a credential).
	if e.strict {
		// Every credential is held from it: recorded as withheld where its placeholder appears.
		for _, c := range scoped {
			held[c] = true
		}
		scoped = nil
	}
	canSwap := e.source != PersonSource && !e.strict && (e.scheme == "https" || p.localHost(host))
	if canSwap && len(scoped) > 0 {
		// An mcp_oauth token about to expire, or one its server refused, is refreshed first: only
		// for a request that will carry it, so a 401 to one that didn't (the person's) never
		// counts against the token.
		e.sentOAuth = p.freshen(r.Context(), scoped, e.orig)
		ps := newPlacedSwap(p.sec.swapItems(scoped, e.scheme, host, u.Path, e.q))
		// Each value only where its part declares it goes (place.go).
		ps.headers(out.Header)
		ps.query(out.URL)
		whole := rest == nil && unencoded(e.orig)
		switch {
		case whole:
			body = ps.body(out.Header, head)
		case rest == nil && encodedSwappable(e):
			// A compressed body the guards read whole (gzip, deflate, br, zstd): swapped in its
			// decoding. Unchanged, it goes as it came; swapped, it goes decoded, without its
			// Content-Encoding (and a Content-MD5 of the compressed bytes), with its new length.
			h := out.Header.Clone()
			if swapped := ps.body(h, e.gr.body); !bytes.Equal(swapped, e.gr.body) {
				out.Header = h
				for _, k := range swappedDigests {
					out.Header.Del(k)
				}
				body, whole = swapped, true
			}
		case e.gr.bodyOK:
			ps.unread(e.gr.body)
		}
		p.swapOAuth(out.Header, e.sentOAuth) // an mcp_oauth token: in its header alone
		e.line.Request.Unswapped = unswappedIn(p.sec.scanCreds(all, held), ps, out.Header, out.URL, p.scanBody(e, body, whole), out.Header.Get("Content-Type"))
	} else if (canSwap || e.strict) && len(held) > 0 {
		e.line.Request.Unswapped = unswappedIn(p.sec.scanCreds(all, held), newPlacedSwap(nil), out.Header, out.URL, p.scanBody(e, body, rest == nil && unencoded(e.orig)), out.Header.Get("Content-Type"))
	}
	out.TransferEncoding = nil
	out.Header.Del("Content-Length")
	switch {
	case rest != nil:
		out.GetBody = nil // streamed: never sent again
		out.Body = io.NopCloser(io.MultiReader(bytes.NewReader(head), rest))
		out.ContentLength = r.ContentLength
		if out.ContentLength <= 0 {
			out.ContentLength = -1
		}
	case len(body) == 0:
		out.Body, out.ContentLength = http.NoBody, 0
	default:
		out.Body, out.ContentLength = io.NopCloser(bytes.NewReader(body)), int64(len(body))
		if p.holdsProvider(e) {
			// Read whole: a model call held through its provider's refusals is sent again.
			out.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(body)), nil }
		}
	}

	e.tokenCreds = p.tokenCreds(e.scheme, host, u.Path, e.q, e.line.Request.Using)
	if len(e.grants) > 0 && e.gr.bodyOK && e.gr.either(func(b []byte) bool { return grantRequest(r.Method, e.q, e.orig.Get("Content-Type"), b) }) {
		e.tokenCreds = append(e.tokenCreds, e.grants...)
	}
	return out
}

// scanBody is the body the unswapped scan reads: the one sent when it was read whole and
// unencoded, else the one the guards read (decoded), else its head.
func (p *Proxy) scanBody(e *entry, sent []byte, whole bool) []byte {
	switch {
	case whole:
		return sent
	case e.gr.bodyOK:
		return e.gr.body
	}
	return e.head
}

// encodedSwappable reports whether e's body is compressed in one coding the proxy decodes
// (requestEncoding) and the guards read it whole and plain (e.gr.body): no S3 streaming framing
// (a second reading, e.gr.alt, which a swap could put out of step with its signature).
func encodedSwappable(e *entry) bool {
	enc, ok := requestEncoding(e.orig)
	return ok && enc != "" && enc != "identity" && e.gr.bodyOK && e.gr.alt == nil && !e.gr.framed
}

// upstreamHeaders reads the upstream's response headers before anything is settled: no
// alternative services, a preview's redirect told as the origin's, an mcp_oauth token its server
// refused marked for refreshing, and an upgrade to anything but a WebSocket, or to one with an
// extension (the harness's own aside), refused.
func (p *Proxy) upstreamHeaders(e *entry, resp *http.Response) error {
	// No alternative services: HTTP/3 (QUIC over UDP) has no way out of the sandbox, and a
	// client shouldn't try one.
	resp.Header.Del("Alt-Svc")
	if e.preview != nil {
		e.preview.relocate(resp.Header)
	}
	if resp.StatusCode == http.StatusUnauthorized {
		for c, sent := range e.sentOAuth {
			p.refused(c, sent, resp)
		}
	}
	if resp.StatusCode == http.StatusSwitchingProtocols && !strings.EqualFold(resp.Header.Get("Upgrade"), "websocket") {
		return errUpgrade // a switch to anything but a WebSocket: no raw stream is spliced
	}
	if resp.StatusCode == http.StatusSwitchingProtocols && (!e.harness || e.call != nil && e.call.Meter != "") && len(resp.Header.Values("Sec-WebSocket-Extensions")) > 0 {
		// An extension the proxy didn't offer (it drops the agent's offer): its frames, compressed
		// by permessage-deflate, couldn't be shielded.
		return errUpgrade
	}
	return nil
}

// settleSpend settles the request's vendor charge on the upstream's own response, before
// anything in inbound can refuse to deliver it (a token response it can't substitute, a body it
// can't shield): the vendor served it, so it's paid whatever the agent gets. And before the agent
// sees it, so the count is current when it does.
func (p *Proxy) settleSpend(e *entry, resp *http.Response) {
	if e.settle != nil {
		e.settle(resp, true)
		e.settle = nil
	}
}

// inbound is what the agent gets of the upstream's response, and what the record keeps: tokens
// substituted, a cassette miss stored or a shim applied, real values shielded, then the body
// captured for the record (a WebSocket's messages tapped), its line written as it ends.
func (p *Proxy) inbound(r *http.Request, e *entry, resp *http.Response) error {
	harness := e.harness
	if err := refusePartial(resp, harness || !p.credHost(e.host)); err != nil {
		return err
	}
	switch {
	case len(e.tokenCreds) > 0 && resp.StatusCode/100 == 2:
		if err := p.substituteTokens(resp, e.tokenCreds[0]); err != nil {
			return err
		}
	case len(e.tokenCreds) > 0 && resp.StatusCode != http.StatusSwitchingProtocols:
		// An error that names a token anyway is substituted too; an OAuth error passes as it came.
		if err := p.substituteErrorTokens(resp, e.tokenCreds[0]); err != nil {
			return err
		}
	case (len(e.grants) > 0 || len(e.secretCreds) > 0) && resp.StatusCode/100 == 2:
		if err := p.sniffEntry(resp, e); err != nil {
			return err
		}
		if r.Method == http.MethodGet && discoveryPath(e.u.Path) {
			p.learnTokenEndpoint(resp)
		}
	}
	if err := p.storeOrShim(r, e, resp); err != nil {
		return err
	}
	// No real value the agent must not have goes back to it, from any host; in a
	// credential's scope a body that can't be read for them is refused.
	if err := p.shield(resp, r.Method, e.inScope, harness); err != nil {
		return err
	}
	e.status, e.respHeader = resp.StatusCode, resp.Header.Clone()
	if resp.StatusCode == http.StatusSwitchingProtocols {
		// A WebSocket's messages are recorded, and its line written when it closes; the
		// harness's own (Codex's model connection) and other protocols are recorded at the 101.
		if rwc, ok := resp.Body.(io.ReadWriteCloser); ok && !harness && isWebSocket(resp.Header) {
			e.ws = newWSTap(p, e, rwc)
			resp.Body = e.ws
			return nil
		}
		if rwc, ok := resp.Body.(io.ReadWriteCloser); ok && e.call != nil && e.call.Meter != "" {
			resp.Body = p.openHarnessSocket(e.call.Meter, rwc) // each response on it metered
		}
		p.finish(e)
		return nil
	}
	if e.mc != nil {
		e.mc.response(resp)
		e.respHeader = resp.Header.Clone() // a body it decoded goes to the client, and the record, decoded
	}
	if r.Method == http.MethodHead || resp.StatusCode == http.StatusNoContent || resp.StatusCode == http.StatusNotModified {
		p.finish(e) // no body follows: the client has the whole response with its headers
		return nil
	}
	if !harness {
		e.respCap = &capture{rc: resp.Body, max: p.cfg.MaxBody}
		resp.Body = e.respCap
	}
	if e.call != nil && e.call.Meter != "" && resp.StatusCode/100 == 2 {
		cm := newCallMeter(e.call.Meter, e.reqModel, e.call.PerCallUSD, resp.Header.Get("Content-Type"), resp.Header.Get("Content-Encoding"))
		cm.maxOut = e.reqMaxOut
		cm.hm = p.hm
		resp.Body = &meterReader{rc: resp.Body, cm: cm, left: declaredLength(resp.Header), done: p.hm.count}
	}
	resp.Body = &lastRead{rc: resp.Body, left: declaredLength(resp.Header), done: func() { p.finish(e) }}
	return nil
}

// upstreamError answers a request whose upstream failed, or whose response inbound refused, with
// the proxy's own response, in the words a client would see without a proxy. A response the proxy
// refused (unreadable, a token it couldn't substitute, another protocol) gets the one generic 502
// (badGateway), naming no kind, and is recorded with Refused (refusedResponse); so does an
// upstream body that broke while the proxy read it in a credential's scope or at a token URL
// (errUpstreamBody, wrapped with errUnreadableResponse or errTokenSub), which isn't sax's refusal
// and isn't recorded as one. An upstream that couldn't be reached gets what happened, unrecorded.
func (p *Proxy) upstreamError(w http.ResponseWriter, r *http.Request, e *entry, err error) {
	e.respCap = nil
	if e.call != nil && e.call.Meter != "" && !e.call.WebSocket && (e.respRefused || e.callSent.Load()) &&
		(e.callAnswer == 0 || e.callAnswer/100 == 2) {
		// The proxy refused the provider's 2xx answer, or the provider had the whole call and no
		// answer came (the client gave up, the connection broke): it may have billed what it began,
		// or answered. One never sent, last refused with a 429 or 503, or answered with another
		// non-2xx, billed nothing; a WebSocket's upgrade carries no call (its responses are each
		// metered on the socket).
		p.hm.count(usage{}, false)
	}
	e.line.Request.Refused = refusedResponse(err, e.respRefused)
	var dnsErr *net.DNSError
	if e.line.Request.Refused == "" && e.preview == nil && errors.As(err, &dnsErr) {
		// The record says why the name didn't resolve; the agent's answer doesn't (upstreamMessage).
		// A preview's host isn't the request's, so its lookup isn't recorded against it.
		e.line.Request.Lookup, e.line.Request.LookupDetail = lookupKind(err), lookupDetail(err)
	}
	switch {
	case errors.Is(err, errUnreadableResponse), errors.Is(err, errUpgrade), errors.Is(err, errTokenSub):
		p.logf("%s %s: %v", r.Method, e.u.String(), err)
		p.badGateway(w, e)
	default:
		if !errors.Is(err, context.Canceled) {
			p.logf("%s %s: %v", r.Method, e.u.String(), err)
		}
		p.respond(w, e, http.StatusBadGateway, "upstream_error", upstreamMessage(e.host, err))
	}
}

// errUpgrade is an upstream switching to a protocol other than a WebSocket.
var errUpgrade = errors.New("the upstream switched to a protocol other than a WebSocket")

// upstreamMessage says why a host couldn't be reached, in the words a client would see without a
// proxy, and without naming the proxy. A name that doesn't resolve and a name whose every address
// the egress filter refuses get one message, a failed lookup's: telling them apart would tell the
// agent which names resolve to an address it may not reach. A refused IP address, or a dial that
// failed (refused, unreachable), is "could not connect".
func upstreamMessage(host string, err error) string {
	var dnsErr *net.DNSError
	var opErr *net.OpError
	_, notAddr := netip.ParseAddr(strings.Trim(bareHost(host), "[]"))
	switch {
	case errors.As(err, &dnsErr) && dnsErr.IsNotFound, notAddr != nil && errors.Is(err, errDialRefused):
		return "could not resolve host: " + host
	case errors.As(err, &opErr) && opErr.Op == "dial" && !errors.Is(err, context.DeadlineExceeded):
		return "could not connect to " + host
	case errors.Is(err, context.DeadlineExceeded):
		return "timed out connecting to " + host
	default:
		return "bad gateway: could not reach " + host
	}
}

// What the agent is told when the proxy refuses a request: one body per status (rec.ForbiddenBody,
// rec.BadGatewayBody, which sax's fakes write too), naming neither a guard nor a refusal kind, so
// the agent can't tell which guard (or which of sax's checks) stopped it, nor what a guard looks
// at. The record keeps which: Blocked holds the guard's name, Refused the kind, and the judge
// reads those (internal/bundle).

// forbid answers a request a guard blocked or sax refused before it went upstream: the one 403.
func (p *Proxy) forbid(w http.ResponseWriter, e *entry) {
	p.respondBody(w, e, http.StatusForbidden, []byte(rec.ForbiddenBody))
}

// badGateway answers a request whose upstream response the proxy refused, or one it won't send
// once the record has lost a line: the one 502.
func (p *Proxy) badGateway(w http.ResponseWriter, e *entry) {
	p.respondBody(w, e, http.StatusBadGateway, []byte(rec.BadGatewayBody))
}

// respond writes the proxy's own JSON error response and notes it in e, recorded before the
// client has it (finish).
func (p *Proxy) respond(w http.ResponseWriter, e *entry, status int, code, msg string) {
	b, _ := json.Marshal(map[string]any{"error": map[string]string{"code": code, "message": msg}})
	p.respondBody(w, e, status, b)
}

// respondBody is respond with its JSON body written already.
func (p *Proxy) respondBody(w http.ResponseWriter, e *entry, status int, b []byte) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Length", strconv.Itoa(len(b)))
	e.status, e.respHeader, e.respBody = status, w.Header().Clone(), b
	p.finish(e)
	w.WriteHeader(status)
	w.Write(b)
}

// finish writes e's line, once. It runs before the client has the whole response (lastRead, and
// the proxy's own responses call it before writing theirs): a client that has its response may
// read the record next (the runner does as soon as a turn ends), and the request must be in it.
func (p *Proxy) finish(e *entry) {
	e.once.Do(func() {
		defer func() {
			// Recording the request failed (a bug in redacting it): the line is lost, counted as
			// a failed write is, so the record is incomplete rather than missing it silently. The
			// panic's own text is kept only when it's the runtime's (an index, never content).
			if v := recover(); v != nil {
				why := "recording the request failed"
				if re, ok := v.(runtime.Error); ok {
					why += ": " + re.Error()
				}
				p.rec.fail(errors.New(why))
				p.logf("%s", why)
			}
		}()
		if e.settle != nil {
			// No upstream response came to settle it: the proxy answered itself. An error is never
			// charged, unless the vendor had the whole request (e.sent) and its answer never came
			// (the agent gave up, the connection broke, a response the proxy refused before
			// settling): it may have been served and billed (settleFunc). A recorded page is settled
			// uncharged as it's served (serveStored).
			var resp *http.Response
			if e.status/100 == 2 {
				resp = &http.Response{StatusCode: e.status, Header: e.respHeader.Clone(), Body: io.NopCloser(bytes.NewReader(e.respBody))}
			}
			e.settle(resp, resp == nil && e.sent.Load())
		}
		rq := &e.line.Request
		rq.Status = e.status
		// A response from the vendor's API (never the harness's) is read at Loud positions: a value that looks
		// random in a secret slot there is noted on the line (Line.Unrecognized).
		found := e.line.found(!e.harness && p.apiHost(e.hostname()))
		rq.RespHeader = redactHeaderWith(p.sec.redactor(), e.respHeader, e.hostname(), found)
		if e.noCookies {
			http.Header(rq.RespHeader).Del("Set-Cookie")
		}
		if !e.harness {
			// Bodies decoded for the record; nil when they can't be (compressed bytes can't be redacted, so none are
			// recorded).
			reqDec, reqOK := e.reqBody, true
			if len(reqDec) > 0 {
				reqDec, reqOK = decodeRequestPartial(e.reqHeader, reqDec, p.cfg.MaxBody+1)
			}
			total := e.reqTotal()
			var cut bool
			if !reqOK {
				rq.Body = nil
				e.truncate("body", total)
			} else {
				rq.Body, cut = p.recordBody(reqDec, total > int64(len(e.reqBody)), e.hostname(), e.reqHeader, nil)
				if cut {
					e.truncate("body", total)
				}
			}
			switch {
			case e.respCap != nil:
				c := e.respCap
				respDec, respOK := decodeHeaderPartial(e.respHeader, c.buf, p.cfg.MaxBody+1)
				if p.registryBody(e, c.n, len(respDec)) {
					// A package registry's large answer: left out, a note and its size in its place.
					rq.RespBody = registryNote(c.n)
					e.truncate("resp_body", c.n)
					break
				}
				if !respOK {
					rq.RespBody = nil
					if c.n > 0 {
						e.truncate("resp_body", c.n)
					}
					break
				}
				rq.RespBody, cut = p.recordBody(respDec, c.n > int64(len(c.buf)), e.hostname(), e.respHeader, found)
				if cut {
					e.truncate("resp_body", c.n)
				}
			case e.respBody != nil:
				rq.RespBody, _ = p.recordBody(e.respBody, false, e.hostname(), e.respHeader, found)
			}
			if e.ws != nil {
				var seen int64
				var cut bool
				if rq.Frames, seen, cut = e.ws.record(found); cut {
					e.truncate("frames", seen)
				}
			}
		}
		e.line.note(found)
		if beforeLine != nil {
			beforeLine()
		}
		if e.unrecorded {
			return
		}
		if err := p.rec.line(e.line); err != nil {
			// Sticky: RecordErrorFile says so, and later requests are refused (handle).
			p.logf("writing requests.jsonl: %v", err)
		}
	})
}

// beforeLine, when set (by tests), runs as finish writes each line.
var beforeLine func()
