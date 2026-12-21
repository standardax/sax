package probe

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/standardax/sax/internal/checkcatalog"
	"github.com/standardax/sax/internal/mcptool"
)

// The protocol versions the handshake offers. MCPNew is stateless: a client asks server/discover
// first, then falls back to initialize on the newest handshake-era version, MCPFallback, as the
// official SDKs do. MCPOld is the handshake-era version every server should still answer.
const (
	MCPNew      = "2026-07-28"
	MCPFallback = "2025-11-25"
	MCPOld      = "2025-06-18"
)

// knownVersions are the protocol versions an initialize answer may settle on; the version then
// goes back to the server as the MCP-Protocol-Version header, so no other value is taken.
var knownVersions = []string{MCPNew, MCPFallback, MCPOld, "2025-03-26", "2024-11-05"}

// versionList is a server's supported versions as a report prints them: each cleaned, at most 5.
func versionList(vs []string) string {
	var out []string
	for i, v := range vs {
		if i == 5 {
			out = append(out, fmt.Sprintf("and %d more", len(vs)-5))
			break
		}
		out = append(out, mcptool.Clean(v))
	}
	return "[" + strings.Join(out, " ") + "]"
}

// clientInfo is how the probe names itself in an MCP request.
var clientInfo = map[string]string{"name": "sax-check", "version": "1"}

// mcpAnswer is one handshake request's outcome.
type mcpAnswer struct {
	method  string // server/discover or initialize
	offered string // the protocol version offered
	kind    string // ok, auth, rpc_error, not_mcp, redirect, post_redirect, http_error, no_response
	resp    *Response
	// url is where the answer came from: the configured URL, or its www. pair after a 307 or
	// 308. The session's later messages go there, so its session ID never crosses a redirect.
	url     string
	result  map[string]any
	session string
	// proto is the version the answer settles on; stateless is true only for a server/discover
	// whose supportedVersions include MCPNew.
	proto     string
	stateless bool
	// resultType is the result's resultType ("" when absent or not a string).
	resultType string
}

// newMeta is the _meta a 2026-07-28 request carries.
func newMeta() map[string]any {
	return map[string]any{"io.modelcontextprotocol/protocolVersion": MCPNew,
		"io.modelcontextprotocol/clientInfo": clientInfo, "io.modelcontextprotocol/clientCapabilities": map[string]any{}}
}

// rpcBody is a JSON-RPC message, built by json.Marshal so no value the server sent (a cursor)
// is ever spliced into the request's text. An id of 0 is a notification.
func rpcBody(id int, method string, params any) []byte {
	m := map[string]any{"jsonrpc": "2.0", "method": method}
	if id != 0 {
		m["id"] = id
	}
	if params != nil {
		m["params"] = params
	}
	b, _ := json.Marshal(m)
	return b
}

// post sends one MCP message to to, counted against the run's MCP request cap.
func (r *run) post(to string, body []byte, proto, session string, maxBody int64) *Response {
	if r.mcpPosts >= MCPMaxRequests {
		return &Response{Exchange: Exchange{Check: "mcp-connect", Method: "POST", URL: to,
			Refused: fmt.Sprintf("the probe's MCP request cap (%d) was reached", MCPMaxRequests)}}
	}
	r.mcpPosts++
	return r.c.Do(r.ctx, Request{Method: "POST", URL: to, Body: body, MCPProtocol: proto, MCPSession: session,
		Check: "mcp-connect", NoRobots: true, MaxBody: maxBody})
}

// classify reads an answer's kind and, for a result, the result.
func classify(resp *Response, id int) (k string, msg *rpcMsg) {
	msg = rpcResponse(resp.Body, strconv.Itoa(id))
	switch {
	case !resp.OK():
		return "no_response", msg
	case (resp.Status == 301 || resp.Status == 302 || resp.Status == 303) && redirectTarget(resp) != "" &&
		!toSignIn(cmp.Or(resp.FinalURL, resp.URL), redirectTarget(resp)):
		// Never followed for a POST: fetch- and httpx-based clients turn it into a GET.
		return "post_redirect", msg
	case redirectStatus(resp.Status) && redirectTarget(resp) != "":
		// A 307 or 308 the probe didn't follow (to another origin than the URL's www. pair, or
		// past its hops), or any redirect to a sign-in page (an access gateway): where the server is isn't settled, and the answer says nothing of MCP.
		return "redirect", msg
	case (resp.Status == 401 || resp.Status == 403) && kind(resp) == "challenge",
		resp.Status == 403 && resp.Header["www-authenticate"] == "" && msg == nil && looksHTML(resp.Body, resp.Header["content-type"]):
		// A bot wall's page, or a 403 web page that names no way to sign in (an edge's "Access
		// denied"): the request was stopped before the MCP server, which says nothing of how it
		// signs in. A bare or plain-text 403 stays a sign-in (an API-key server's answer).
		return "blocked", msg
	case resp.Status == 401 || resp.Status == 403 ||
		resp.Status == 400 && strings.Contains(strings.ToLower(resp.Header["www-authenticate"]), "bearer"):
		return "auth", msg
	case resp.Status == 429 || resp.Status == 502 || resp.Status == 503 || resp.Status == 504 || resp.Status >= 500 && msg == nil:
		// A rate limit or a gateway's error, whatever its body (a gateway can answer in JSON-RPC
		// too), or a server error with no JSON-RPC answer (a maintenance page): the server is
		// unavailable now, which says nothing of whether it's MCP or which versions it speaks.
		return "unavailable", msg
	case looksHTML(resp.Body, resp.Header["content-type"]) || resp.Status == 404 || resp.Status == 405 || resp.Status == 410:
		return "not_mcp", msg
	case msg != nil && msg.Error != nil:
		return "rpc_error", msg
	case msg != nil && msg.Result != nil && resp.Status >= 200 && resp.Status <= 299:
		// Only a 2xx: the MCP clients refuse any other status before reading its body.
		return "result", msg
	}
	return "http_error", msg
}

// redirectTarget is a redirect answer's Location, resolved against the URL that answered it and
// cleaned for a report; "" without one.
func redirectTarget(resp *Response) string {
	loc := strings.TrimSpace(resp.Header["location"])
	if loc == "" {
		return ""
	}
	if base, err := url.Parse(cmp.Or(resp.FinalURL, resp.URL)); err == nil {
		if u, err := base.Parse(loc); err == nil {
			loc = u.String()
		}
	}
	return mcptool.Clean(loc)
}

// answeredAt is the URL that answered a POST: its final URL after a followed redirect (the
// configured URL's www. pair), else configured.
func answeredAt(resp *Response, configured string) string {
	if len(resp.Hops) > 0 && resp.FinalURL != "" {
		return resp.FinalURL
	}
	return configured
}

// serverDiscover asks server/discover on MCPNew.
func (r *run) serverDiscover() mcpAnswer {
	resp := r.post(r.t.MCP, rpcBody(1, "server/discover", discoverParams{Meta: newMeta()}), MCPNew, "", 0)
	a := mcpAnswer{method: "server/discover", offered: MCPNew, resp: resp, url: answeredAt(resp, r.t.MCP)}
	kind, msg := classify(resp, 1)
	a.kind = kind
	if kind == "result" {
		a.kind = "rpc_error"
		if slices.Contains(strs(msg.Result["supportedVersions"]), MCPNew) {
			a.kind, a.result, a.proto, a.stateless = "ok", msg.Result, MCPNew, true
			a.resultType, _ = msg.Result["resultType"].(string)
		}
	}
	return a
}

// initialize sends the handshake-era initialize offering version.
func (r *run) initialize(version string) mcpAnswer {
	resp := r.post(r.t.MCP, rpcBody(1, "initialize", initializeParams{ProtocolVersion: version, Capabilities: map[string]any{},
		ClientInfo: clientInfo}), "", "", 0)
	a := mcpAnswer{method: "initialize", offered: version, resp: resp, session: resp.Header["mcp-session-id"], url: answeredAt(resp, r.t.MCP)}
	kind, msg := classify(resp, 1)
	a.kind = kind
	if kind == "result" {
		a.kind = "rpc_error"
		if v, ok := msg.Result["protocolVersion"].(string); ok && slices.Contains(knownVersions, v) {
			a.kind, a.result, a.proto = "ok", msg.Result, v
		}
	}
	return a
}

var resourceMetaRE = regexp.MustCompile(`resource_metadata\s*=\s*"([^"]+)"`)

// mcpConnect: the hosted MCP server completes the handshake, on 2026-07-28 or the handshake-era
// versions; an OAuth server tells a client how to sign in; and a tool list read without sign-in
// is checked (mcpTools).
func (r *run) mcpConnect() {
	if r.t.MCP == "" {
		return
	}
	hs := Result{ID: checkcatalog.MCPHandshake, Stage: "Connect", Hard: true}
	disc := r.serverDiscover()
	newA, newDesc := disc, describe(disc)
	hs.Evidence = appendN(hs.Evidence, disc.resp.N)
	if disc.kind != "ok" && disc.kind != "auth" && disc.kind != "no_response" {
		// Any other answer to server/discover: a 2026-07-28 client falls back to initialize on the
		// newest handshake-era version.
		newA = r.initialize(MCPFallback)
		hs.Evidence = appendN(hs.Evidence, newA.resp.N)
		newDesc += "; " + describe(newA)
	}
	oldA := r.initialize(MCPOld)
	hs.Evidence = appendN(hs.Evidence, oldA.resp.N)
	desc := fmt.Sprintf("%s: %s; %s", r.t.MCP, newDesc, describe(oldA))
	refused := func(a mcpAnswer) bool {
		return a.kind != "ok" && a.kind != "auth" && a.kind != "no_response" && a.kind != "redirect" && a.kind != "unavailable" && a.kind != "blocked"
	}
	switch {
	case newA.kind == "ok" && oldA.kind == "ok", newA.kind == "auth" && oldA.kind == "auth", newA.kind == "ok" && oldA.kind == "auth":
		hs.Status, hs.Summary = Pass, desc
	case newA.kind == "post_redirect" || oldA.kind == "post_redirect":
		a := newA
		if a.kind != "post_redirect" {
			a = oldA
		}
		hs.Status, hs.Details = Fail, []string{desc}
		hs.Summary = fmt.Sprintf("the MCP endpoint %s redirects a POST with %d to %s; clients turn it into a GET. "+
			"Serve the endpoint directly, or use 307/308", mcptool.Clean(cmp.Or(a.resp.FinalURL, r.t.MCP)), a.resp.Status, redirectTarget(a.resp))
	case newA.kind == "redirect" || oldA.kind == "redirect":
		// The configured URL sends MCP clients elsewhere, a 307 or 308 the probe doesn't follow
		// (it carries a POST to no other origin than the URL's www. pair): never a failure,
		// and never "not MCP".
		a := newA
		if a.kind != "redirect" {
			a = oldA
		}
		to := redirectTarget(a.resp)
		hs.Status, hs.Details = NotSettled, []string{desc}
		hs.Summary = fmt.Sprintf("%s redirects (%d) to %s: configure that URL", mcptool.Clean(r.t.MCP), a.resp.Status, to)
		if to == mcptool.Clean(r.t.MCP) {
			hs.Summary = fmt.Sprintf("%s redirects (%d) to itself", mcptool.Clean(r.t.MCP), a.resp.Status)
		}
	case oldA.kind == "ok" && refused(newA) && newA.method == "initialize":
		// It completes the older handshake and refuses the newer one: a handshake-era server must
		// answer a version it doesn't support with one it does.
		hs.Status, hs.Summary = Fail, desc+fmt.Sprintf(": a server must answer a version it doesn't support (%s) with one it does", MCPFallback)
	case newA.kind == "blocked" || oldA.kind == "blocked":
		// Stopped before the MCP server (a bot wall, an edge's refusal): neither a sign-in nor a
		// handshake can be read.
		hs.Status, hs.Summary = NotSettled, desc+": the requests were blocked before the MCP server (a bot wall or an edge's refusal), so the handshake can't be read from here"
	case newA.kind == "not_mcp" && oldA.kind == "not_mcp":
		hs.Status, hs.Summary = Fail, desc+": the configured URL isn't an MCP endpoint"
	case refused(newA) && oldA.kind == "auth":
		hs.Status, hs.Summary = NotSettled, desc+fmt.Sprintf(": the newer versions are refused before sign-in, %s asks for sign-in. "+
			"A client that falls back to %s reaches sign-in; whether the server speaks the newer versions behind it can't be read without an account", MCPOld, MCPOld)
	case newA.kind == "auth" && refused(oldA):
		hs.Status, hs.Summary = NotSettled, desc+fmt.Sprintf(": the newer versions ask for sign-in, %s is refused before it. "+
			"Clients on %s or later reach sign-in; whether a %s-only client does can't be read without an account", MCPOld, MCPFallback, MCPOld)
	case newA.kind == "ok" && refused(oldA):
		hs.Status, hs.Summary = NotSettled, desc+fmt.Sprintf(": the server speaks %s and refuses %s; clients on the newer version connect, "+
			"and whether refusing the older one leaves any client out can't be read from here", mcptool.Clean(newA.proto), MCPOld)
	default:
		// Other mixes (no answer to one) can't tell a broken handshake from a request the probe
		// couldn't complete.
		hs.Status, hs.Summary = NotSettled, desc
	}
	r.add(hs)

	listing := Result{ID: checkcatalog.ListingKeyless, Stage: "Connect", Status: Fact}
	switch {
	case newA.kind == "ok":
		// The newer handshake completed without sign-in: its client lists the tools, whatever the
		// older version asks.
		listing.Summary, listing.Evidence = r.mcpTools(newA, disc)
		if oldA.kind == "auth" && !r.oauthRead {
			r.oauth(oldA)
		}
	case newA.kind == "auth" || oldA.kind == "auth":
		listing.Summary = listingSignInHandshake
		r.oauth(firstAuth(newA, oldA))
	case oldA.kind == "ok":
		listing.Summary, listing.Evidence = r.mcpTools(oldA, disc)
	default:
		listing.Status, listing.Summary = NotChecked, "the handshake didn't complete"
	}
	r.add(listing)
}

func firstAuth(as ...mcpAnswer) mcpAnswer {
	for _, a := range as {
		if a.kind == "auth" {
			return a
		}
	}
	return as[0]
}

func describe(a mcpAnswer) string {
	what := fmt.Sprintf("%s offering %s → ", a.method, a.offered)
	if hops := a.resp.Hops; len(hops) > 0 {
		what += fmt.Sprintf("(after a %d to %s) ", hops[len(hops)-1].Status, mcptool.Clean(a.resp.FinalURL))
	}
	switch a.kind {
	case "ok":
		if a.stateless {
			return what + "supports " + versionList(strs(a.result["supportedVersions"]))
		}
		return what + "answers " + mcptool.Clean(a.proto)
	case "auth":
		return what + fmt.Sprintf("asks for sign-in (%d)", a.resp.Status)
	case "no_response":
		return what + "no answer (" + cmp.Or(a.resp.Error, a.resp.Refused) + ")"
	case "rpc_error":
		return what + fmt.Sprintf("an error (%d): %s", a.resp.Status, mcptool.Clean(excerpt(a.resp.Body, 160)))
	case "not_mcp":
		return what + fmt.Sprintf("not MCP (%d %s)", a.resp.Status, mcptool.Clean(a.resp.Header["content-type"]))
	case "unavailable", "blocked":
		ct := ""
		if t := mcptool.Clean(a.resp.Header["content-type"]); t != "" {
			ct = " " + t
		}
		if a.kind == "unavailable" && bytes.Contains(a.resp.Body, []byte(`"jsonrpc"`)) {
			ct += ": " + mcptool.Clean(excerpt(a.resp.Body, 160)) // a gateway's JSON-RPC error, for the reader
		}
		return what + fmt.Sprintf("%s (%d%s)", a.kind, a.resp.Status, ct)
	case "redirect", "post_redirect":
		return what + fmt.Sprintf("redirects (%d) to %s", a.resp.Status, redirectTarget(a.resp))
	}
	return what + fmt.Sprintf("HTTP %d", a.resp.Status)
}

// oauth reads the protected-resource and authorization-server metadata behind an auth answer.
func (r *run) oauth(a mcpAnswer) {
	r.oauthRead = true
	cm := Result{ID: checkcatalog.MCPOAuthMetadata, Stage: "Connect", Hard: true}
	pk := Result{ID: checkcatalog.MCPOAuthPKCE, Stage: "Connect", Hard: true}
	off := Result{ID: checkcatalog.OfflineAccess, Stage: "Connect", Status: Fact}
	www := a.resp.Header["www-authenticate"]
	lw := strings.ToLower(www)
	cm.Evidence = appendN(cm.Evidence, a.resp.N)
	var hinted string
	if m := resourceMetaRE.FindStringSubmatch(www); m != nil {
		hinted = m[1]
	}
	prm, ev, unread := r.protectedResource(cmp.Or(a.url, r.t.MCP), hinted)
	cm.Evidence = append(cm.Evidence, ev...)
	if prm == nil && unread == "" && !strings.Contains(lw, "bearer") && (strings.Contains(lw, "api") || www == "") && !strings.Contains(lw, "resource_metadata") {
		// An API-key server (or one naming nothing) with no metadata isn't an OAuth server; with
		// metadata that couldn't be read, which it is isn't settled (below).
		cm.Status, cm.Summary = NotChecked, "the server asks for a credential but names no OAuth sign-in (an API-key server)"
		r.add(cm)
		return
	}
	switch {
	case prm == nil && unread != "":
		// A read that settled nothing (no answer, refused, rate-limited, a server error, a bot
		// wall): the metadata may be there. Not a failure, and nothing below can be read.
		cm.Status, cm.Summary = NotSettled, "the protected-resource metadata couldn't be read ("+unread+"), so whether an MCP client can find where to sign in isn't settled"
		r.add(cm)
		return
	case prm == nil && hinted == "":
		cm.Status, cm.Summary = Fail, "the 401 names no resource_metadata and no protected-resource metadata answers at /.well-known/oauth-protected-resource: an MCP client can't find where to sign in"
	case prm == nil:
		cm.Status, cm.Summary = Fail, fmt.Sprintf("the 401 names resource_metadata %s, which doesn't answer with protected-resource metadata", hinted)
	case hinted == "":
		cm.Status, cm.Summary = Pass, "protected-resource metadata answers at the well-known path (the 401 doesn't name it in resource_metadata)"
	default:
		cm.Status, cm.Summary = Pass, "the 401 names its protected-resource metadata, which answers"
	}
	r.add(cm)
	if prm == nil {
		return
	}
	scopes := strs(prm["scopes_supported"])
	servers := strs(prm["authorization_servers"])
	if len(servers) == 0 {
		pk.Status, pk.Summary = NotSettled, "the protected-resource metadata names no authorization server"
		r.add(pk)
		return
	}
	as, ev2 := r.authServer(servers[0])
	pk.Evidence = ev2
	if as == nil {
		pk.Status, pk.Summary = NotSettled, fmt.Sprintf("the authorization server %s publishes no metadata the probe could read", servers[0])
		r.add(pk)
		return
	}
	methods := strs(as["code_challenge_methods_supported"])
	if slices.Contains(methods, "S256") {
		pk.Status, pk.Summary = Pass, "the authorization server lists PKCE S256"
	} else {
		pk.Status, pk.Summary = Fail, fmt.Sprintf("the authorization server's metadata (%s) doesn't list S256 in code_challenge_methods_supported (%v): MCP clients must refuse to sign in", servers[0], methods)
	}
	r.add(pk)
	scopes = append(scopes, strs(as["scopes_supported"])...)
	grants := strs(as["grant_types_supported"])
	off.Evidence = append(append([]int(nil), cm.Evidence...), ev2...)
	reg := "no dynamic client registration endpoint"
	if as["registration_endpoint"] != nil {
		reg = "dynamic client registration"
	}
	if v, _ := as["client_id_metadata_document_supported"].(bool); v {
		reg += ", client ID metadata documents"
	}
	switch {
	case slices.Contains(scopes, "offline_access") || slices.Contains(grants, "refresh_token") || strings.Contains(lw, "offline_access"):
		off.Summary = "refresh tokens are offered (offline_access or the refresh_token grant); " + reg
	case len(scopes)+len(grants) == 0:
		off.Status, off.Summary = NotChecked, "no scopes or grant types published; "+reg
	default:
		off.Summary = "no offline_access scope or refresh_token grant is published, so a client signs in again when its token expires; " + reg
	}
	r.add(off)
}

// protectedResource reads RFC 9728 metadata for the MCP server at endpoint (the URL that asked
// for sign-in): hinted first, then the well-known paths. With none found, unread says why a
// candidate's read settled nothing ("" when each answered: a 404, a page, a document that isn't
// metadata): no answer, a refusal (robots, the request cap), a rate limit, a server error or a bot
// wall (unanswered, kind "challenge").
func (r *run) protectedResource(endpoint, hinted string) (m map[string]any, ev []int, unread string) {
	u, err := url.Parse(endpoint)
	if err != nil {
		return nil, nil, ""
	}
	cands := []string{hinted, u.Scheme + "://" + u.Host + "/.well-known/oauth-protected-resource" + strings.TrimSuffix(u.Path, "/"),
		u.Scheme + "://" + u.Host + "/.well-known/oauth-protected-resource"}
	hintAnswered := false // the 401's resource_metadata answered for certain: a client reads it alone
	for _, c := range uniq(cands...) {
		// OAuth metadata on the MCP server's own origin is read past robots.txt (an MCP client
		// reads it so); a resource_metadata hint naming another origin obeys that origin's.
		cu, err := url.Parse(c)
		own := err == nil && sameOrigin(u, cu)
		resp := r.c.Do(r.ctx, Request{URL: c, Check: "mcp-connect", Accept: "application/json", NoRobots: own})
		ev = appendN(ev, resp.N)
		var doc map[string]any
		if resp.OK() && resp.Status == 200 && json.Unmarshal(resp.Body, &doc) == nil && (doc["authorization_servers"] != nil || doc["resource"] != nil) {
			return doc, ev, ""
		}
		readable := err == nil && cu.Host != "" && (cu.Scheme == "https" || cu.Scheme == "http") // else the hint is the server's own fault
		settledNothing := unanswered(resp) || kind(resp) == "challenge"
		if c == hinted && hinted != "" && (!readable || !settledNothing) {
			hintAnswered = true
		}
		if unread == "" && readable && settledNothing {
			unread = mcptool.Clean(c) + ": " + unreadWhy(resp)
		}
	}
	if hintAnswered {
		unread = "" // what the well-known paths said doesn't change a hint that answered
	}
	return nil, ev, unread
}

// unreadWhy says why a read settled nothing: its error or refusal, else its status.
func unreadWhy(resp *Response) string {
	switch {
	case resp.Refused != "":
		return "refused: " + mcptool.Clean(resp.Refused)
	case resp.Error != "" || resp.Status == 0:
		return "no answer: " + mcptool.Clean(cmp.Or(resp.Error, "none"))
	case kind(resp) == "challenge":
		return fmt.Sprintf("a bot wall's %d", resp.Status)
	}
	return fmt.Sprintf("HTTP %d", resp.Status)
}

// authServer reads RFC 8414 (or OpenID) metadata for issuer.
func (r *run) authServer(issuer string) (map[string]any, []int) {
	u, err := url.Parse(issuer)
	if err != nil || u.Host == "" {
		return nil, nil
	}
	p := strings.TrimSuffix(u.Path, "/")
	base := u.Scheme + "://" + u.Host
	cands := []string{base + "/.well-known/oauth-authorization-server" + p, base + "/.well-known/openid-configuration" + p,
		base + p + "/.well-known/openid-configuration"}
	var ev []int
	for _, c := range uniq(cands...) {
		resp := r.c.Do(r.ctx, Request{URL: c, Check: "mcp-connect", Accept: "application/json", NoRobots: true})
		ev = appendN(ev, resp.N)
		var m map[string]any
		if resp.OK() && resp.Status == 200 && json.Unmarshal(resp.Body, &m) == nil && m["issuer"] != nil {
			return m, ev
		}
	}
	return nil, ev
}

func strs(v any) []string {
	var out []string
	if a, ok := v.([]any); ok {
		for _, x := range a {
			if s, ok := x.(string); ok {
				out = append(out, s)
			}
		}
	}
	return out
}
