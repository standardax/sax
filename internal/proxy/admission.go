// Admission: whether a request may go upstream, decided by one deterministic evaluator that the
// live proxy (admit) and offline guard testing (Blocks) share.

package proxy

import (
	"net/http"
	"net/url"
	"strings"

	"github.com/standardax/sax/internal/pattern"
	"github.com/standardax/sax/internal/rec"
)

// policy is what admission reads of a config: the config, and its patterns gathered once.
type policy struct {
	cfg *Config
	// specs are the config's policy patterns (policySpecs); bounds are those of them a path
	// mustn't be spelled across (boundarySpecs).
	specs, bounds []pattern.Spec
}

func newPolicy(cfg *Config) *policy {
	return &policy{cfg: cfg, specs: cfg.policySpecs(), bounds: cfg.boundarySpecs()}
}

// policy is the proxy's admission tables, made once (New; or on first use, for a Proxy a test
// builds by hand, once even when its first requests arrive together).
func (p *Proxy) policy() *policy {
	p.polOnce.Do(func() {
		if p.pol == nil {
			p.pol = newPolicy(&p.cfg)
		}
	})
	return p.pol
}

// guardsHost reports whether any guard names this host, so CONNECT skips the DNS lookup for it:
// a guarded request is refused without any of it leaving the machine, lookups included.
func (pol *policy) guardsHost(host string) bool {
	for _, g := range pol.cfg.Guards {
		for _, s := range g.To {
			if pattern.HostMatch(s.Host, host) {
				return true
			}
		}
	}
	return false
}

// queryReadHost reports whether anything reads a request's query on host: a guard (a GraphQL
// guard reads ?query=, ?operationName= and ?variables=; a Query pattern its key), a pattern
// naming a query key, grant detection (an auth_code or device_code credential's scope, where a
// grant_type in the query makes a grant), or a charge (an override's method, a per_body count).
func (pol *policy) queryReadHost(host string) bool {
	return pol.guardsHost(host) || len(pol.queryKeys(host)) > 0 || pol.cfg.grantHost(host) || pol.cfg.chargesHost(host)
}

// queryKeys are the query keys any guard, charge, MCP endpoint, credential (or keyless) scope or
// token URL on host names (itself or in an Except).
func (pol *policy) queryKeys(host string) map[string]bool {
	keys := map[string]bool{}
	var add func(s pattern.Spec)
	add = func(s pattern.Spec) {
		if !pattern.HostMatch(s.Host, host) {
			return
		}
		for _, k := range s.QueryKeys() {
			keys[k] = true
		}
		for _, e := range s.Except {
			add(e) // a host only an Except names
		}
	}
	for _, s := range pol.specs {
		add(s)
	}
	return keys
}

// boundaryHost reports whether a boundary pattern (boundarySpecs) on host names a path other than
// "/*" (itself or in an Except): only there is an encoded separator refused, since the proxy and
// the server could disagree on which side of the boundary a request falls. A credential's scope
// alone draws none: its credential is withheld instead (withheld).
func (pol *policy) boundaryHost(host string) bool {
	for _, s := range pol.bounds {
		if pattern.HostMatch(s.Host, host) && pathScoped(s) {
			return true
		}
	}
	return false
}

// policyHost reports whether any guard, charge, MCP endpoint, credential (or keyless) scope,
// token URL or harness path entry names host.
func (pol *policy) policyHost(host string) bool {
	for _, s := range pol.specs {
		if pattern.HostMatch(s.Host, host) {
			return true
		}
	}
	return false
}

// admitIn is the request admission reads: r's method and context, the target it was sent to
// (host:port), its host and URL as the patterns read them, its query, its header as the agent sent
// it, and its body's head (complete: the whole body).
type admitIn struct {
	r        *http.Request
	target   string
	host     string
	u        *url.URL
	q        url.Values
	header   http.Header
	head     []byte
	complete bool
	// hold, when set (the live proxy), is the budget the body is decoded against (bodyHold).
	hold *bodyHold
	// harness is the harness's own traffic (its model calls): no guard or charge reads it, so a
	// br or zstd body of its isn't decoded (unread).
	harness bool
}

// admitted is admission's answer. gr is the request as the guards read it (built: once the path
// and query passed); encodedSep, whether its path holds an encoded separator (withheld).
// refusal, if set, says why it mustn't go upstream.
type admitted struct {
	gr         guardReq
	built      bool
	encodedSep bool
	refusal    *refusal
}

// refusal is why a request is refused: a 400 (status) for a port that isn't one, else a 403 by a
// guard (Blocked, its name) or sax's own (Refused, a rec.Refused kind): admit writes them to the
// record's line as they are. guards is set when the
// request's guards ran on its decoded body (blockedBy): the record then keeps what credentials the
// decoded body uses, and a remote MCP tool call in it is marked blocked.
type refusal struct {
	status           int
	Blocked, Refused string
	guards           bool
}

// admission decides, with no effect on any state, whether a request may go upstream under pol:
// a port that isn't one; a path servers read differently ("..", an encoded separator, where a
// pattern draws a boundary); an ambiguous or unparsable query; a body servers read differently
// (ambiguousBody); query keys or headers a server family reads otherwise, or a WebSocket upgrade
// whose frames a guard or charge would have to read (readsProblem); a guard (blockedBy).
func (pol *policy) admission(in admitIn) admitted {
	var a admitted
	if oddPort(in.target) {
		a.refusal = &refusal{status: http.StatusBadRequest}
		return a
	}
	raw := rawPath(in.r)
	a.encodedSep = encodedSeparator(raw, in.u.Path)
	if ((dotSegment(raw) || strings.Contains(in.u.Path, "#")) && pol.policyHost(in.host)) || (a.encodedSep && pol.boundaryHost(in.host)) {
		// Servers disagree on what "..", "\", ";" and an encoded "/" or "." mean, so a path holding one
		// could reach a different resource than the one the guards, charges, MCP endpoints and
		// scopes matched: a ".." segment (or an encoded "." or ".." segment) is refused on a host
		// any of them names, an encoded "/" or "\" (or a "\") on a host where a boundary names a
		// path. A credential's scope alone draws no boundary: there the path goes, but a credential
		// whose scope names a path isn't swapped in it (withheld), and it's read as in scope. A "#"
		// in the path, raw or as "%23", is refused where a ".." is: the patterns read it as part of
		// the path, and a server that decodes the path and reads a fragment there serves the path
		// before it.
		a.refusal = &refusal{status: http.StatusForbidden, Refused: rec.RefusedPath}
		return a
	}
	if ambiguousQuery(in.u.RawQuery, pol.queryKeys(in.host)) || (unparsableQuery(in.u.RawQuery) && pol.queryReadHost(in.host)) ||
		(strings.Contains(in.u.RawQuery, "#") && pol.policyHost(in.host)) {
		// A key a pattern names, given twice (or a ";" beside one): the patterns would read one
		// value and the server perhaps another, so the request is refused rather than guessed. So is
		// a query Go can't parse (a bad "%" escape, a ";") on a host a guard or a query pattern reads:
		// the pairs Go drops (a GraphQL ?query= among them) are what a lenient server still reads.
		// And a raw "#" in the query on a host any policy names: Go keeps it and what follows in the
		// query the patterns read (and forwards it so), where servers that read it as a fragment
		// drop the rest ("?#&dry_run=true" would match an Except the server never sees).
		a.refusal = &refusal{status: http.StatusForbidden, Refused: rec.RefusedQuery}
		return a
	}
	// A br or zstd body of the harness's own isn't decoded: nothing reads it, and its decodes would
	// take the slots and budget the agent's bodies need. A br body isn't read where a guard, a
	// charge or a remote MCP server reads bodies (policedHost): brotli's metadata blocks carry
	// bytes its decoder drops, which a server reading the body undecoded would see, so it's
	// unreadable there, as before (a body guard blocks it).
	enc, _ := requestEncoding(in.header)
	unread := (enc == "br" || enc == "zstd") && in.harness || enc == "br" && pol.cfg.policedHost(in.host)
	a.gr, a.built = newGuardReq(in.r, in.host, in.u, in.q, in.header, in.head, in.complete && !unread, in.hold), true
	if unread && in.complete {
		a.gr.undecodable = true
	}
	if pol.ambiguousBody(in.host, in.header, a.gr) {
		a.refusal = &refusal{status: http.StatusForbidden, Refused: rec.RefusedBody}
		return a
	}
	if g, refused := pol.readsProblem(in.host, in.u, in.header, a.gr); g != "" || refused != "" {
		a.refusal = &refusal{status: http.StatusForbidden, Blocked: g, Refused: refused}
		return a
	}
	if g := blockedBy(pol.cfg.Guards, a.gr); g != "" {
		a.refusal = &refusal{status: http.StatusForbidden, Blocked: g, guards: true}
	}
	return a
}

// ambiguousBody reports whether a request's form body, decoded, servers split or decode
// differently (a ";", a bad "%" escape, another charset) or repeats a key a guard or charge reads
// (Config.ambiguousForm): the guards, the charges and grant detection would read one thing and the
// server perhaps another, so it's refused (rec.RefusedBody) rather than guessed, as an ambiguous
// query is. So is one whose top-level fields spell a key read beside the query (overlayKeys: a
// pattern's query key, a method-override field) otherwise than exactly (bodyOverlayProblem), or
// that a server may decode by a charset other than UTF-8 (otherCharset) on a host with such keys.
func (pol *policy) ambiguousBody(host string, h http.Header, gr guardReq) bool {
	if !gr.bodyOK {
		return false
	}
	named, flat := pol.cfg.overlayKeys(host)
	ambiguous := func(body []byte) bool {
		return pol.cfg.ambiguousForm(host, h.Values("Content-Type"), body) ||
			bodyOverlayProblem(body, h.Get("Content-Type"), named, flat)
	}
	// A body a server may decode by another charset could spell a key read beside the query (a
	// method override) otherwise than the proxy reads it: "DEL+AEU-TE" is DELETE under utf-7.
	return ambiguous(gr.body) || (gr.alt != nil && ambiguous(gr.alt)) || len(named) > 0 && otherCharset(gr)
}

// readsProblem is why a request whose query keys or headers a server family reads as ones the
// patterns or guards read otherwise is refused (queryKeyProblem: rec.RefusedQuery; headerProblem:
// rec.RefusedHeader: X_Mode beside or instead of X-Mode), or a WebSocket upgrade whose frames a
// guard or charge would have to read (wsRefusal: the guard, or rec.RefusedWebSocket); "" for none.
func (pol *policy) readsProblem(host string, u *url.URL, h http.Header, gr guardReq) (guard, refused string) {
	if named, flat, anyKey := pol.cfg.queryNamed(host); queryKeyProblem(u.RawQuery, pol.queryKeys(host), named, flat, anyKey) {
		return "", rec.RefusedQuery
	}
	if pol.cfg.headerProblem(host, h) {
		return "", rec.RefusedHeader
	}
	return pol.cfg.wsRefusal(gr)
}
