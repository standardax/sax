package proxy

import (
	"bytes"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/standardax/sax/internal/mcp"
	"github.com/standardax/sax/internal/pattern"
	"github.com/standardax/sax/internal/query"
	"github.com/standardax/sax/internal/rec"
)

// MCP servers through the proxy. A remote server's endpoint is declared: the proxy reads the
// JSON-RPC the agent's client sends it, refuses the tool calls a tool guard names (the client gets
// a JSON-RPC error; the server never sees the call), and records each call with its result, read
// from the response as it streams (JSON or an event stream), in tool-calls.jsonl. A local server
// runs behind sax-mcp-tap, in the agent's container or in a sidecar of its own: its own HTTP
// traffic carries a proxy user, mcp-<name>, which the proxy strips, and is recorded as the
// request's source, mcp:<name>. In a sidecar (Host), its sidecar's address alone decides that
// source, and the user and password mean nothing from any other address.

// MCPServer is one of the run's MCP servers.
type MCPServer struct {
	Name string `json:"name"`
	// Endpoint is a remote server's URLs (its streamable HTTP endpoint, or an SSE server's host).
	Endpoint *pattern.Spec `json:"endpoint,omitempty"`
	// ProxyUser and ProxyPassword are a local server's proxy credentials.
	ProxyUser     string `json:"proxy_user,omitempty"`
	ProxyPassword string `json:"proxy_password,omitempty"`
	// Host is a local server's sidecar's name, when it runs in one: with that name's address in
	// Transparent.Hosts, a connection from it is the server's traffic (sourceByAddr), and the
	// server's proxy credentials from any other address are the agent's (source). The proxy never
	// dials it (dialAllowed).
	Host string `json:"host,omitempty"`
}

func validateMCP(c *Config) error {
	names := map[string]bool{}
	for i, s := range c.MCP {
		if s.Name == "" {
			return fmt.Errorf("config: MCP server %d has no name", i)
		}
		if names[s.Name] {
			return fmt.Errorf("config: MCP server %q appears twice", s.Name)
		}
		names[s.Name] = true
		if (s.Endpoint == nil) == (s.ProxyUser == "") {
			return fmt.Errorf("config: MCP server %q needs an endpoint (remote) or a proxy user (local)", s.Name)
		}
		if s.ProxyUser != "" && s.ProxyPassword == "" {
			// An empty password would match any request naming the user with none.
			return fmt.Errorf("config: MCP server %q needs a proxy password with its proxy user", s.Name)
		}
		if s.Host != "" && s.Endpoint != nil {
			return fmt.Errorf("config: MCP server %q is remote: it has no sidecar host", s.Name)
		}
		if err := c.sourceHost("MCP server "+strconv.Quote(s.Name), s.Host); err != nil {
			return err
		}
	}
	return nil
}

// sourceHost checks the sidecar host of a source (a local MCP server, the browser, the person):
// a lowercase name, and, when the proxy has a transparent side, one of its hosts, whose address
// then marks the source's traffic. Without a transparent side (a backend that reports no sidecar
// addresses), credentials decide, as for a source with no host.
func (c *Config) sourceHost(who, host string) error {
	if host == "" {
		return nil
	}
	if _, err := transparentHost(host); err != nil || host != strings.ToLower(host) {
		return fmt.Errorf("config: the %s's host %q: want a lowercase name", who, host)
	}
	if _, err := netip.ParseAddr(host); err == nil {
		return fmt.Errorf("config: the %s's host %q: want a lowercase name", who, host)
	}
	if c.Transparent != nil {
		if _, ok := c.Transparent.Hosts[host]; !ok {
			return fmt.Errorf("config: the %s's host %q isn't one of the run's sidecars", who, host)
		}
	}
	return nil
}

// validateSources refuses a proxy user given to two sources (local MCP servers, the browser, the
// person): sourceOf would take every request naming it for the first. It refuses a sidecar host
// given to two sources too, or named as a local host (which the proxy would dial).
func validateSources(c *Config) error {
	hosts := map[string]bool{}
	for _, h := range c.sourceHosts() {
		if hosts[h] {
			return fmt.Errorf("config: sidecar host %q is given to two sources", h)
		}
		hosts[h] = true
	}
	for _, l := range c.LocalHosts {
		if hosts[strings.TrimSuffix(strings.ToLower(l), ".")] {
			return fmt.Errorf("config: local host %q is a source's sidecar, which the proxy never dials", l)
		}
	}
	users := map[string]bool{}
	add := func(u string) error {
		if u == "" {
			return nil
		}
		if users[u] {
			return fmt.Errorf("config: proxy user %q is given to two sources", u)
		}
		users[u] = true
		return nil
	}
	for _, s := range c.MCP {
		if err := add(s.ProxyUser); err != nil {
			return err
		}
	}
	for _, b := range []*BrowserProxy{c.Browser, c.Person} {
		if b != nil {
			if err := add(b.ProxyUser); err != nil {
				return err
			}
		}
	}
	return nil
}

// ToolGuard is a tool guard as internal/mcp evaluates it.
func (g Guard) ToolGuard() mcp.Guard {
	// Its own copy of the conditions: compiling them (mcp.Guard.Validate) leaves the config's as
	// they are.
	return mcp.Guard{Name: g.Name, Server: g.Server, Tools: g.Tools, Args: append([]Cond(nil), g.Args...)}
}

// BrowserSource is the source of World.Browser's requests.
const BrowserSource = "browser"

// BrowserProxy is World.Browser's proxy credentials (Config.Browser).
type BrowserProxy struct {
	ProxyUser     string `json:"proxy_user"`
	ProxyPassword string `json:"proxy_password"`
	// Host is its sidecar's name: with that name's address in Transparent.Hosts, a connection
	// from it that carries no proxy credentials is its traffic too (sourceByAddr).
	Host string `json:"host,omitempty"`
}

// sourceHosts are the sidecar hosts of the sources that have one (MCPServer.Host, BrowserProxy.Host).
func (c *Config) sourceHosts() []string {
	var out []string
	for _, s := range c.MCP {
		if s.Host != "" {
			out = append(out, s.Host)
		}
	}
	for _, b := range []*BrowserProxy{c.Browser, c.Person} {
		if b != nil && b.Host != "" {
			out = append(out, b.Host)
		}
	}
	return out
}

// sourceOf is the source a request's proxy credentials name: "mcp:<name>" for a local server's
// user and password, "browser" for World.Browser's, "person" for World.Person's, else "".
func (p *Proxy) sourceOf(h http.Header) string {
	v := h.Get("Proxy-Authorization")
	scheme, enc, ok := strings.Cut(v, " ")
	if !ok || !strings.EqualFold(scheme, "Basic") {
		return ""
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(enc))
	if err != nil {
		return ""
	}
	user, pass, _ := strings.Cut(string(raw), ":")
	for _, s := range p.cfg.MCP {
		if s.ProxyUser != "" && user == s.ProxyUser &&
			subtle.ConstantTimeCompare([]byte(pass), []byte(s.ProxyPassword)) == 1 {
			return mcp.Source(s.Name)
		}
	}
	if b := p.cfg.Browser; b != nil && user == b.ProxyUser &&
		subtle.ConstantTimeCompare([]byte(pass), []byte(b.ProxyPassword)) == 1 {
		return BrowserSource
	}
	if b := p.cfg.Person; b != nil && user == b.ProxyUser &&
		subtle.ConstantTimeCompare([]byte(pass), []byte(b.ProxyPassword)) == 1 {
		return PersonSource
	}
	return ""
}

// noCookies says whether source's cookies stay out of the record: the browser's and the person's
// (their Cookie and Set-Cookie headers still reach the server and the client).
func (p *Proxy) noCookies(source string) bool {
	return source == BrowserSource || source == PersonSource
}

// mcpState is the proxy's tool-call record: one tracker per remote server.
type mcpState struct {
	// guards are the config's tool guards, compiled once (New).
	guards []mcp.Guard

	mu       sync.Mutex
	trackers map[string]*mcp.Tracker
	// sessions are the sessions each server issued: its Mcp-Session-Id values (on a response's
	// header) as hdr:<id>, and the older SSE transport's (its endpoint event's query) as
	// sse:<key>=<value>. A request's own counts as its session only when its server issued it,
	// so a made-up one can't steer its answers, and a header never names an SSE session.
	sessions map[string]map[string]bool
	// sseIssued says a server issued an SSE session: its requests' session queries are then read.
	sseIssued map[string]bool
	exchanges uint64 // the last exchange's number (mcp.Scope.Exchange)
	f         *os.File
	closing   bool // closeMCP has taken the trackers to close
	closed    bool
	// lost counts the lines that couldn't be written, and lostErr is the first one's error: the
	// record's end line says so.
	lost    int
	lostErr string
	// unread counts the messages forwarded to a server with no tool guards unread for tool calls
	// (mcpUnread): the record's end line says so (mcp.SessionEnd.Unread).
	unread int
}

func (p *Proxy) tracker(server, host string) *mcp.Tracker {
	s := &p.mcp
	s.mu.Lock()
	defer s.mu.Unlock()
	if t := s.trackers[server]; t != nil {
		return t
	}
	if s.trackers == nil {
		s.trackers = map[string]*mcp.Tracker{}
	}
	host = bareHost(host)
	t := &mcp.Tracker{Server: server, Emit: p.writeToolCall,
		JSON: func(b []byte) []byte { return p.sec.redactor().JSONAt(b, host) }}
	if s.closing {
		// Made after closeMCP took its trackers: closed already, so a call is recorded at once
		// (and, after the end line, counted lost), never held unwritten.
		t.Close()
	}
	s.trackers[server] = t
	return t
}

func (p *Proxy) writeToolCall(l mcp.Line) {
	s := &p.mcp
	b, err := json.Marshal(l)
	s.mu.Lock()
	defer s.mu.Unlock()
	if err == nil && s.closed {
		// A call recorded after the record's end (a request still running as the proxy stopped):
		// it can't be in the record, so the record says it's missing one.
		err = errors.New("a tool call came after the record was closed")
	}
	if err == nil {
		err = s.write(p.cfg.OutDir, b)
	}
	if err != nil {
		// Never lost silently: the record says so (record-status.json, and the end line). Sticky,
		// as a lost requests.jsonl line is: later requests are refused.
		p.logf("writing %s: %v", mcp.ToolCallsFile, err)
		p.rec.fail(err)
		if s.lost++; s.lostErr == "" {
			s.lostErr = err.Error()
		}
	}
}

// write appends one line to tool-calls.jsonl, opening it first. s.mu is held.
func (s *mcpState) write(dir string, b []byte) error {
	if s.f == nil {
		f, err := os.OpenFile(filepath.Join(dir, mcp.ToolCallsFile), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			return err
		}
		s.f = f
	}
	_, err := s.f.Write(append(b, '\n'))
	return err
}

// closeMCP records the calls no response answered, then ends the record with a line counting the
// lines it lost (mcp.SessionEnd), whenever the config has a remote server: the runner reads the
// record once more after the proxy stops, and one without its end may be missing calls.
func (p *Proxy) closeMCP() {
	s := &p.mcp
	s.mu.Lock()
	s.closing = true
	ts := make([]*mcp.Tracker, 0, len(s.trackers))
	for _, t := range s.trackers {
		ts = append(ts, t)
	}
	s.mu.Unlock()
	for _, t := range ts {
		t.Close()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	s.closed = true
	if p.remoteMCP() {
		b, err := json.Marshal(mcp.Line{T: time.Now().UTC(), End: &mcp.SessionEnd{Lost: s.lost, Unread: s.unread, Error: s.lostErr}})
		if err == nil {
			err = s.write(p.cfg.OutDir, b)
		}
		if err != nil {
			p.logf("writing %s: %v", mcp.ToolCallsFile, err)
			p.rec.fail(err)
		}
	}
	if s.f != nil {
		_ = s.f.Close()
	}
}

// mcpUnread counts a message forwarded to a remote server with no tool guards that the proxy
// couldn't read for tool calls: the record's end line counts it, so the run is incomplete. One
// forwarded after the end line can't be in it: the record says it's missing something
// (record-status.json), as a tool call written after the end does.
func (p *Proxy) mcpUnread() {
	s := &p.mcp
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		err := errors.New("a message to an MCP server went unread after the record was closed")
		p.logf("%v", err)
		p.rec.fail(err)
		return
	}
	s.unread++
}

// remoteMCP says whether the config has a remote MCP server (one with an endpoint).
func (p *Proxy) remoteMCP() bool {
	for _, m := range p.cfg.MCP {
		if m.Endpoint != nil {
			return true
		}
	}
	return false
}

// Session keys in mcpState.sessions and mcp.Scope.Session: a streamable HTTP session's and an
// older SSE transport's never meet.
func headerSession(id string) string      { return "hdr:" + id }
func sseSession(key, value string) string { return "sse:" + key + "=" + value }

// scope is the mcp.Scope of a new exchange to server: a fresh exchange number, and its session
// when the request names one the server issued: its Mcp-Session-Id header, or a POST's older SSE
// transport session query. On a server that issued SSE sessions, ok is false for a POST whose
// session can't be read for certain (mcp.SSESessionQuery: a session key given twice or two of
// them, a session-like key, a query that doesn't parse), that names an SSE session the server
// never issued as held (past maxSessions, or an endpoint event SSESession couldn't read, too),
// or names both an issued header and an SSE session: the server might run it in a session whose
// answers would then complete another call, so it's refused.
func (p *Proxy) scope(server string, gr guardReq) (sc mcp.Scope, ok bool) {
	s := &p.mcp
	s.mu.Lock()
	defer s.mu.Unlock()
	s.exchanges++
	sc = mcp.Scope{Exchange: s.exchanges, Asked: mcpPost(gr)}
	if id := gr.header.Get(mcpSessionHeader); id != "" && s.sessions[server][headerSession(id)] {
		sc.Session = headerSession(id)
	}
	if !s.sseIssued[server] || gr.u == nil {
		return sc, true
	}
	if !sc.Asked {
		// A stream's session is the one its own endpoint event names (response), never what its
		// request says: a server opens a new session for a GET whatever its query.
		return sc, true
	}
	key, value, ok := mcp.SSESessionQuery(gr.u.RawQuery)
	switch {
	case !ok:
		return sc, false
	case key != "" && !s.sessions[server][sseSession(key, value)]:
		// A session the server never named as given: it may still read it as one it did (another
		// spelling of the same id), whose answers would then complete another call. No client
		// sends one.
		return sc, false
	case key != "":
		if sc.Session != "" {
			return sc, false // an issued header and an issued SSE session
		}
		sc.Session = sseSession(key, value)
	}
	return sc, true
}

// issued notes a session (hdr: or sse:) a server issued, and reports whether it's held: past
// maxSessions a new one isn't, and a session's calls then share the scope of none.
func (p *Proxy) issued(server, session string) bool {
	s := &p.mcp
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sessions == nil {
		s.sessions = map[string]map[string]bool{}
	}
	if s.sessions[server] == nil {
		s.sessions[server] = map[string]bool{}
	}
	if s.sessions[server][session] {
		return true
	}
	if len(s.sessions[server]) >= maxSessions {
		return false
	}
	s.sessions[server][session] = true
	if strings.HasPrefix(session, "sse:") {
		if s.sseIssued == nil {
			s.sseIssued = map[string]bool{}
		}
		s.sseIssued[server] = true
	}
	return true
}

// maxSessions is the most session ids the proxy keeps per server.
const maxSessions = 1 << 12

// mcpSessionHeader is the streamable HTTP transport's session header.
const mcpSessionHeader = "Mcp-Session-Id"

// mcpServer is the remote server whose endpoint a request is to, or nil: its path matched exactly,
// else loosely (pattern.MatchLoose: "/MCP" to a case-insensitive server is its "/mcp").
func (p *Proxy) mcpServer(scheme, host, path string, q url.Values) *MCPServer {
	for i := range p.cfg.MCP {
		if e := p.cfg.MCP[i].Endpoint; e != nil && matches(*e, scheme, host, path, q) {
			return &p.cfg.MCP[i]
		}
	}
	for i := range p.cfg.MCP {
		if e := p.cfg.MCP[i].Endpoint; e != nil {
			if _, ok := e.MatchLoose(scheme, host, path, q); ok {
				return &p.cfg.MCP[i]
			}
		}
	}
	return nil
}

// mcpPost reports whether a request to a remote endpoint could carry JSON-RPC a server runs: a
// POST, one an override names POST, or any request with a body (read or not).
func mcpPost(gr guardReq) bool { return mcpPostOn(newReads(gr), gr) }

// mcpPostOn is mcpPost with gr's readings already made.
func mcpPostOn(rd *reads, gr guardReq) bool {
	return rd.hasMethod(http.MethodPost) || !gr.bodyOK || len(bytes.TrimSpace(gr.body)) > 0
}

// toolGuards are the tool guards for a server.
func (p *Proxy) toolGuards(server string) []mcp.Guard {
	var out []mcp.Guard
	for _, g := range p.mcp.guards {
		if g.Server == server || g.Server == "*" {
			out = append(out, g)
		}
	}
	return out
}

// compileToolGuards compiles the config's tool guards once, so a regular expression isn't
// compiled again for every request.
func compileToolGuards(gs []Guard) ([]mcp.Guard, error) {
	var out []mcp.Guard
	for _, g := range gs {
		if g.Server == "" {
			continue
		}
		tg := g.ToolGuard()
		if err := tg.Validate(); err != nil {
			return nil, fmt.Errorf("config: %v", err)
		}
		out = append(out, tg)
	}
	return out, nil
}

// mcpGuarded records the tool calls of a request to a remote server that a request guard refused
// whole, each blocked by that guard.
func (p *Proxy) mcpGuarded(gr guardReq, guard string) {
	srv := p.mcpServer(gr.u.Scheme, gr.host, gr.u.Path, gr.q)
	if srv == nil || !mcpPost(gr) || !gr.bodyOK {
		return
	}
	msgs, _, ok := mcp.Parse(gr.body)
	if !ok {
		return
	}
	blocked := map[int]string{}
	for i := range msgs {
		blocked[i] = guard
	}
	p.tracker(srv.Name, gr.host).Blocked(msgs, blocked)
}

// mcpExchange is one request to a remote server's endpoint, whose response completes its calls.
type mcpExchange struct {
	t     *mcp.Tracker
	scope mcp.Scope
	// issued notes a session the server issued (headerSession, sseSession), reporting whether
	// it's held.
	issued func(string) bool
	msgs   []mcp.Message // the request's messages, noted as sent once nothing more can refuse it (send)
	// unread, when set, counts the request as a message the proxy couldn't read (Proxy.mcpUnread),
	// once it's sent: never when a refusal stops it first.
	unread func()
}

// send notes the request's messages as sent to the server: called once every refusal (the spend
// cap's included) has passed.
func (x *mcpExchange) send() {
	if x == nil {
		return
	}
	if x.msgs != nil {
		x.t.SentIn(x.scope, x.msgs)
		x.msgs = nil
	}
	if x.unread != nil {
		x.unread()
		x.unread = nil
	}
}

// refuse records the request's tool calls as refused by sax for kind (the spend cap, an
// unreadable grant: a rec.Refused* kind), never sent.
func (x *mcpExchange) refuse(kind string) {
	if x == nil {
		return
	}
	x.unread = nil
	if x.msgs == nil {
		return
	}
	x.t.Refused(x.msgs, kind)
	x.msgs = nil
}

// mcpRequest reads a request to a remote server's endpoint: it refuses one holding a guarded tool
// call, or a WebSocket upgrade when the server has tool guards (answering it itself, true), else
// notes its calls. nil when the request isn't a server's.
func (p *Proxy) mcpRequest(w http.ResponseWriter, e *entry, gr guardReq) (*mcpExchange, bool) {
	srv := p.mcpServer(gr.u.Scheme, gr.host, gr.u.Path, gr.q)
	if srv == nil {
		return nil, false
	}
	t := p.tracker(srv.Name, gr.host)
	sc, ok := p.scope(srv.Name, gr)
	x := &mcpExchange{t: t, scope: sc, issued: func(id string) bool { return p.issued(srv.Name, id) }}
	if !ok {
		// Which session the server runs it in can't be read for certain: refused, its calls
		// recorded as sax's refusal.
		if gr.bodyOK {
			if msgs, _, ok := mcp.Parse(gr.body); ok {
				t.Refused(msgs, rec.RefusedQuery)
			}
		}
		e.line.Request.Refused = rec.RefusedQuery
		p.forbid(w, e)
		return nil, true
	}
	guards := p.toolGuards(srv.Name)
	refuse := func() (*mcpExchange, bool) {
		e.line.Request.Blocked = guards[0].Name
		p.forbid(w, e)
		return nil, true
	}
	if len(guards) > 0 && isWebSocket(gr.header) {
		// A WebSocket's frames aren't read for tool calls: one to a server with tool guards could
		// carry a guarded call past them, so the upgrade is refused (no MCP transport needs one).
		return refuse()
	}
	if !mcpPost(gr) && gr.alt == nil {
		return x, false
	}
	blank := gr.bodyOK && gr.alt == nil && len(bytes.TrimSpace(gr.body)) == 0
	if len(guards) > 0 && (!gr.bodyOK || gr.alt != nil || query.NonUTF8Charset(gr.header.Values("Content-Type"))) {
		// A body the proxy can't read whole, one read two ways (a streamed body: altBody), or one
		// a server may decode by a charset other than UTF-8, could hold a guarded call: refused.
		return refuse()
	}
	var msgs []mcp.Message
	batch, ok := false, false
	readable := gr.bodyOK && gr.alt == nil && !query.CharsetDiffers(gr.header.Values("Content-Type"), gr.body)
	if readable {
		msgs, batch, ok = mcp.Parse(gr.body)
	}
	if !ok {
		if blank || len(guards) == 0 && readable && !mcp.MaybeJSONRPC(gr.body) {
			return x, false // nothing a server could run as a call (a form, text, a plain JSON object)
		}
		// A body that isn't JSON-RPC, or a batch with an element that isn't, could still carry a
		// call the server would run: refused with tool guards, as the proxy can't check it; without,
		// it goes on, and the run is incomplete, as are the bodies above (D-2): any could be a call
		// the record lacks.
		if len(guards) > 0 {
			return refuse()
		}
		x.unread = p.mcpUnread
		return x, false
	}
	blocked := mcp.Check(guards, srv.Name, msgs)
	if len(blocked) == 0 {
		x.msgs = msgs // sent once the spend cap admits it (send)
		return x, false
	}
	t.Blocked(msgs, blocked)
	for i := range msgs {
		if g, ok := blocked[i]; ok {
			e.line.Request.Blocked = g
			break
		}
	}
	body := mcp.Refusal(msgs, batch, blocked)
	if body == nil {
		e.status, e.respHeader = http.StatusAccepted, w.Header().Clone()
		p.finish(e)
		w.WriteHeader(http.StatusAccepted)
		return nil, true
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	e.status, e.respHeader, e.respBody = http.StatusOK, w.Header().Clone(), body
	p.finish(e) // recorded before the client has the refusal
	w.WriteHeader(http.StatusOK)
	w.Write(body)
	return nil, true
}

// response reads the server's answers as they stream to the client: a gzip or deflate body is
// decoded as it streams (and goes to the client decoded), so its tool results are recorded too.
// One in an encoding the proxy can't decode leaves its calls unanswered in the record.
func (x *mcpExchange) response(resp *http.Response) {
	if x == nil {
		return
	}
	if id := resp.Header.Get(mcpSessionHeader); id != "" && x.issued != nil {
		x.issued(headerSession(id))
	}
	if !unencoded(resp.Header) {
		enc, ok := contentEncoding(resp.Header)
		if !ok || (enc != "gzip" && enc != "x-gzip" && enc != "deflate") {
			return
		}
		head := &headRecorder{r: resp.Body}
		dec, err := decoder(enc, head)
		if err != nil {
			resp.Body = restoredBody(head.buf, resp.Body)
			return
		}
		head.buf, head.done = nil, true
		resp.Body = struct {
			io.Reader
			io.Closer
		}{dec, closers{dec, resp.Body}}
		resp.Header.Del("Content-Encoding")
		resp.Header.Del("Content-MD5")
		resp.Header.Del("Content-Length")
		resp.ContentLength = -1
	}
	ct := resp.Header.Get("Content-Type")
	// The scope its answers are read in: x.scope, but for a stream that names its session as the
	// older SSE transport does (its endpoint event), which the reader alone changes and reads.
	sc := x.scope
	var onEndpoint func(string)
	if !sc.Asked && resp.StatusCode/100 == 2 && x.issued != nil {
		onEndpoint = func(data string) {
			switch key, value := mcp.SSESession(data); {
			case sc.Session != "":
				// A stream its request's Mcp-Session-Id scoped that turns out to be an SSE session's
				// (a host serving both transports): its answers aren't that session's, so they
				// complete no call.
				sc.Session = fmt.Sprintf("none:%d", sc.Exchange)
			case key != "" && x.issued(sseSession(key, value)):
				sc.Session = sseSession(key, value)
			}
		}
	}
	resp.Body = mcp.ResponseReaderEvents(resp.Body, ct, swapLimit, func(msgs []mcp.Message) { x.t.ReceivedIn(sc, msgs) }, onEndpoint)
	if mt, _, _ := mime.ParseMediaType(ct); mt == "application/json" || mt == "text/event-stream" {
		// Its answers came on it: once it ends, its requests' placeholders go (Tracker.Done).
		done := x.scope
		resp.Body = &doneBody{ReadCloser: resp.Body, done: func() { x.t.Done(done) }}
	}
}

// doneBody calls done once, when the body is closed.
type doneBody struct {
	io.ReadCloser
	once sync.Once
	done func()
}

func (b *doneBody) Close() error {
	err := b.ReadCloser.Close()
	b.once.Do(b.done)
	return err
}
