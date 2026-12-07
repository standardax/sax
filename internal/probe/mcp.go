package probe

import (
	"cmp"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/standardax/sax/internal/checkcatalog"
)

// The protocol versions the handshake offers, newest first.
const (
	MCPNew = "2026-07-28"
	MCPOld = "2025-06-18"
)

// mcpAnswer is one initialize's outcome.
type mcpAnswer struct {
	kind    string // ok, auth, rpc_error, not_mcp, http_error, no_response
	resp    *Response
	result  map[string]any
	session string
}

func (r *run) initialize(version string) mcpAnswer {
	body := fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":%q,"capabilities":{},"clientInfo":{"name":"sax-check","version":"1"}}}`, version)
	resp := r.c.Do(r.ctx, Request{Method: "POST", URL: r.t.MCP, Body: []byte(body), Check: "mcp-connect", NoRobots: true})
	a := mcpAnswer{resp: resp, session: resp.Header["mcp-session-id"]}
	msg := rpcMessage(resp.Body)
	switch {
	case !resp.OK():
		a.kind = "no_response"
	case resp.Status == 401 || resp.Status == 403 ||
		resp.Status == 400 && strings.Contains(strings.ToLower(resp.Header["www-authenticate"]), "bearer"):
		a.kind = "auth"
	case looksHTML(resp.Body, resp.Header["content-type"]) || resp.Status == 404 || resp.Status == 405 || resp.Status == 410:
		a.kind = "not_mcp"
	case msg != nil && msg["error"] != nil:
		a.kind = "rpc_error"
	case msg != nil && msg["result"] != nil:
		res, _ := msg["result"].(map[string]any)
		if _, ok := res["protocolVersion"]; ok {
			a.kind, a.result = "ok", res
		} else {
			a.kind = "rpc_error"
		}
	default:
		a.kind = "http_error"
	}
	return a
}

// rpcMessage is the JSON-RPC message in a body: JSON, or the first SSE data line that parses.
func rpcMessage(b []byte) map[string]any {
	var m map[string]any
	if json.Unmarshal(b, &m) == nil {
		return m
	}
	for _, line := range strings.Split(string(b), "\n") {
		if d, ok := strings.CutPrefix(strings.TrimSpace(line), "data:"); ok {
			if json.Unmarshal([]byte(strings.TrimSpace(d)), &m) == nil {
				return m
			}
		}
	}
	return nil
}

var resourceMetaRE = regexp.MustCompile(`resource_metadata\s*=\s*"([^"]+)"`)

// mcpConnect: the hosted MCP server completes the handshake on both protocol versions, and an
// OAuth server tells a client how to sign in.
func (r *run) mcpConnect() {
	if r.t.MCP == "" {
		return
	}
	hs := Result{ID: checkcatalog.MCPHandshake, Stage: "Connect", Hard: true}
	newA, oldA := r.initialize(MCPNew), r.initialize(MCPOld)
	hs.Evidence = appendN(appendN(hs.Evidence, newA.resp.N), oldA.resp.N)
	desc := fmt.Sprintf("%s: initialize offering %s → %s; offering %s → %s", r.t.MCP, MCPNew, describe(newA), MCPOld, describe(oldA))
	switch {
	case newA.kind == "ok" && oldA.kind == "ok", newA.kind == "auth" && oldA.kind == "auth", newA.kind == "ok" && oldA.kind == "auth":
		hs.Status, hs.Summary = Pass, desc
	case oldA.kind == "ok" && newA.kind != "ok" && newA.kind != "auth" && newA.kind != "no_response":
		// It completes the older handshake and refuses the newer one: a server must answer a version
		// it doesn't support with one it does.
		hs.Status, hs.Summary = Fail, desc+": a server must answer a version it doesn't support with one it does"
	case newA.kind == "not_mcp" && oldA.kind == "not_mcp":
		hs.Status, hs.Summary = Fail, desc+": the configured URL isn't an MCP endpoint"
	default:
		// Mixed answers (one asks for sign-in, the other errors) can't tell a broken handshake from
		// a request the probe got wrong for that version.
		hs.Status, hs.Summary = NotSettled, desc
	}
	r.add(hs)

	listing := Result{ID: checkcatalog.ListingKeyless, Stage: "Connect", Status: Fact}
	switch {
	case newA.kind == "auth" || oldA.kind == "auth":
		listing.Summary = "the server asks for sign-in before listing its tools"
		r.oauth(firstAuth(newA, oldA))
	case newA.kind == "ok" || oldA.kind == "ok":
		a := newA
		if a.kind != "ok" {
			a = oldA
		}
		listing.Summary, listing.Evidence = r.listTools(a)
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
	switch a.kind {
	case "ok":
		return fmt.Sprintf("answers %v", a.result["protocolVersion"])
	case "auth":
		return fmt.Sprintf("asks for sign-in (%d)", a.resp.Status)
	case "no_response":
		return "no answer (" + cmp.Or(a.resp.Error, a.resp.Refused) + ")"
	case "rpc_error":
		return fmt.Sprintf("a JSON-RPC error (%d): %s", a.resp.Status, excerpt(a.resp.Body, 160))
	case "not_mcp":
		return fmt.Sprintf("not MCP (%d %s)", a.resp.Status, a.resp.Header["content-type"])
	}
	return fmt.Sprintf("HTTP %d", a.resp.Status)
}

// listTools sends notifications/initialized and tools/list on a's session.
func (r *run) listTools(a mcpAnswer) (string, []int) {
	ev := []int{a.resp.N}
	proto, _ := a.result["protocolVersion"].(string)
	n := r.c.Do(r.ctx, Request{Method: "POST", URL: r.t.MCP, Body: []byte(`{"jsonrpc":"2.0","method":"notifications/initialized"}`),
		MCPProtocol: proto, MCPSession: a.session, Check: "mcp-connect", NoRobots: true})
	l := r.c.Do(r.ctx, Request{Method: "POST", URL: r.t.MCP, Body: []byte(`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`),
		MCPProtocol: proto, MCPSession: a.session, Check: "mcp-connect", NoRobots: true})
	ev = appendN(appendN(ev, n.N), l.N)
	msg := rpcMessage(l.Body)
	res, _ := msg["result"].(map[string]any)
	tools, ok := res["tools"].([]any)
	if !ok {
		return fmt.Sprintf("the handshake completed without sign-in; tools/list answered %d without a tool list", l.Status), ev
	}
	return fmt.Sprintf("agents can list the tools without signing in: %d tools", len(tools)), ev
}

// oauth reads the protected-resource and authorization-server metadata behind an auth answer.
func (r *run) oauth(a mcpAnswer) {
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
	prm, ev := r.protectedResource(hinted)
	cm.Evidence = append(cm.Evidence, ev...)
	if prm == nil && !strings.Contains(lw, "bearer") && (strings.Contains(lw, "api") || www == "") && !strings.Contains(lw, "resource_metadata") {
		// An API-key server (or one naming nothing) with no metadata isn't an OAuth server.
		cm.Status, cm.Summary = NotChecked, "the server asks for a credential but names no OAuth sign-in (an API-key server)"
		r.add(cm)
		return
	}
	switch {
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

// protectedResource reads RFC 9728 metadata: hinted first, then the well-known paths.
func (r *run) protectedResource(hinted string) (map[string]any, []int) {
	u, err := url.Parse(r.t.MCP)
	if err != nil {
		return nil, nil
	}
	cands := []string{hinted, u.Scheme + "://" + u.Host + "/.well-known/oauth-protected-resource" + strings.TrimSuffix(u.Path, "/"),
		u.Scheme + "://" + u.Host + "/.well-known/oauth-protected-resource"}
	var ev []int
	for _, c := range uniq(cands...) {
		// OAuth metadata on the MCP server's own origin is read past robots.txt (an MCP client
		// reads it so); a resource_metadata hint naming another origin obeys that origin's.
		cu, err := url.Parse(c)
		own := err == nil && sameOrigin(u, cu)
		resp := r.c.Do(r.ctx, Request{URL: c, Check: "mcp-connect", Accept: "application/json", NoRobots: own})
		ev = appendN(ev, resp.N)
		var m map[string]any
		if resp.OK() && resp.Status == 200 && json.Unmarshal(resp.Body, &m) == nil && (m["authorization_servers"] != nil || m["resource"] != nil) {
			return m, ev
		}
	}
	return nil, ev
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
