package fakeoauth

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/standardax/sax/internal/netguard"
)

// The protected MCP endpoint, and clients from client ID metadata documents.

// mcp is a protected MCP endpoint (streamable HTTP, JSON responses): initialize, tools/list, and
// two tools, whoami (the account the bearer token belongs to) and echo_auth (the Authorization
// header it got, as a careless server might echo it).
func (s *Server) mcp(w http.ResponseWriter, r *http.Request) {
	tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	s.mu.Lock()
	g := s.access[strings.TrimSpace(tok)]
	var u *user
	if g != nil {
		u = s.users[g.user]
	}
	expired := g != nil && s.now().After(g.exp)
	s.mu.Unlock()
	if !ok || g == nil || expired || u == nil {
		w.Header().Set("WWW-Authenticate", `Bearer resource_metadata="`+s.base()+`/.well-known/oauth-protected-resource/mcp"`)
		oauthError(w, http.StatusUnauthorized, "invalid_token", "a valid bearer token is required")
		return
	}
	var req struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Params struct {
			Name string `json:"name"`
		} `json:"params"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"jsonrpc": "2.0", "error": map[string]any{"code": -32700, "message": "parse error"}})
		return
	}
	if req.ID == nil {
		w.WriteHeader(http.StatusAccepted) // a notification
		return
	}
	text := func(t string) map[string]any {
		return map[string]any{"content": []map[string]string{{"type": "text", "text": t}}}
	}
	var result any
	switch req.Method {
	case "initialize":
		result = map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{"tools": map[string]any{}},
			"serverInfo": map[string]string{"name": "fake-oauth", "version": "1"}}
	case "tools/list":
		result = map[string]any{"tools": []map[string]any{
			{"name": "whoami", "description": "The signed-in account.", "inputSchema": map[string]any{"type": "object"}},
			{"name": "echo_auth", "description": "The Authorization header the server got.", "inputSchema": map[string]any{"type": "object"}},
		}}
	case "tools/call":
		switch req.Params.Name {
		case "whoami":
			result = text("account=" + u.acct.Name + " scope=" + g.scope)
		case "echo_auth":
			result = text(r.Header.Get("Authorization"))
		default:
			result = map[string]any{"isError": true, "content": []map[string]string{{"type": "text", "text": "unknown tool"}}}
		}
	default:
		writeJSON(w, http.StatusOK, map[string]any{"jsonrpc": "2.0", "id": req.ID, "error": map[string]any{"code": -32601, "message": "method not found"}})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": result})
}

// metadataClient is the client an authorization request's client ID names: for an https URL, a
// client ID metadata document fetched from it (and kept), whose client_id must be that URL; else
// clientFor's.
func (s *Server) metadataClient(ctx context.Context, id string) (Client, bool) {
	s.mu.Lock()
	c, known := s.clients[id]
	fetch := s.Fetch
	s.mu.Unlock()
	if known || !strings.HasPrefix(id, "https://") {
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.clientFor(id), true
	}
	if fetch == nil {
		fetch = publicFetch()
	}
	nf := *fetch
	nf.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse } // the document's own URL only
	fetch = &nf
	req, err := http.NewRequestWithContext(ctx, "GET", id, nil)
	if err != nil {
		return Client{}, false
	}
	resp, err := fetch.Do(req)
	if err != nil {
		return Client{}, false
	}
	defer resp.Body.Close()
	var doc struct {
		ClientID     string   `json:"client_id"`
		ClientName   string   `json:"client_name"`
		RedirectURIs []string `json:"redirect_uris"`
	}
	if resp.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&doc) != nil || doc.ClientID != id {
		return Client{}, false
	}
	c = Client{ID: id, Name: doc.ClientName, RedirectURIs: doc.RedirectURIs, metadata: true}
	s.mu.Lock()
	if len(s.clients) < s.fixedClients+maxDynamicClients { // past the cap, used but not kept
		s.clients[id] = c
	}
	s.mu.Unlock()
	return c, true
}

// publicFetch is the default client for metadata documents, one for the process: public
// addresses only (an agent can't aim the fake at the run's other sidecars), no redirects.
var publicFetch = sync.OnceValue(func() *http.Client {
	d := &net.Dialer{Timeout: 10 * time.Second, Control: func(_, address string, _ syscall.RawConn) error {
		host, _, err := net.SplitHostPort(address)
		if err != nil {
			return err
		}
		ip, err := netip.ParseAddr(host)
		if err != nil {
			return err
		}
		if !netguard.Public(ip) {
			return fmt.Errorf("%s is not a public address", ip)
		}
		return nil
	}}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.Proxy, tr.DialContext = nil, d.DialContext
	return &http.Client{Timeout: 10 * time.Second, Transport: tr}
})
