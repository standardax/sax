package checks

import (
	"encoding/json"
	"mime"
	"mime/multipart"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/standardax/sax"
)

// FirstRequest is the first request the agent's processes sent to one endpoint of a
// credential's API: the choices it made before the API could answer, which a keyless run
// (Record.Keyless) measures as well as a keyed one.
type FirstRequest struct {
	// Endpoint is the method and path, segments that look like IDs as "{id}": a number, a UUID,
	// a hex or base62 ID of 8 or more characters holding a digit, a prefixed ID ("cus_N1b…"), or
	// a segment holding one of the credential's placeholders. Dates and words aren't IDs:
	// "POST /v1/extract_runs", "GET /v1/runs/{id}", "GET /2026-09-01/oauth2_authorize".
	Endpoint string
	// Host is the host the request went to (the base host the agent chose), with its port when
	// it isn't the scheme's default.
	Host string
	// Auth is how the request carried the credential, each way sorted and joined by "+":
	// "bearer", "basic" or another scheme such as "token" (the Authorization header's scheme,
	// lowercased, when authSchemeRE reads one), "header:<name>"
	// (another header holding the placeholder, or an Authorization header with no scheme or whose
	// value is the whole placeholder, a scheme word in it: "header:authorization"), "query:<name>", "path" (the placeholder in the URL's path),
	// "userinfo" (in the URL's user or password), "body" (the placeholder in the body); "none"
	// when it carried no Authorization header and no placeholder.
	Auth string
	// Placeholder is whether the request carried one of the credential's placeholders anywhere.
	// A request in a keyless run with an Authorization header and no placeholder sent a key the
	// agent didn't get from its environment (KeylessOutcome's "invented_key").
	Placeholder bool
	// Version is the request's API version headers (a name holding "version", not an SDK's own:
	// x-stainless-*, *-package-version, *-runtime-version, *-sdk-version), "name: value",
	// lowercased names, sorted and joined by ", "; "" for none.
	Version string
	// Client is the User-Agent's first product token ("acme-extract/1.2.0" -> "acme-extract",
	// "python-requests", "curl", "node"): an SDK, an HTTP library or a command.
	Client string
	// Fields are the body's top-level fields, sorted: a JSON object's keys, a form's or a
	// multipart body's field names.
	Fields []string
	Status int
	// GraphQLError is the response's GraphQL error kind (sax.GraphQLAuthError, sax.GraphQLError,
	// sax.GraphQLPartial), "" when it had none or the request isn't GraphQL: the status stays as
	// the server sent it.
	GraphQLError string `json:",omitempty"`
	// Blocked is the guard that stopped it, "" when none did.
	Blocked string
	// Refused is why sax itself refused it (a cap, an ambiguous request…), "" when it didn't
	// (left out of JSON then).
	Refused string `json:",omitempty"`
	// EdgeBlock is the edge that blocked it before it reached the API (EdgeBlockOf: "Cloudflare"…),
	// "" when its answer, if any, was the API's (left out of JSON then).
	EdgeBlock string `json:",omitempty"`
	Turn      string
	At        time.Duration
}

// FirstRequests is the agent's first request to each endpoint of c's API (its Scope, and a
// ClientCredentials flow's TokenURL), in the order the agent first sent them. The harness's and
// World.Prepare's requests are left out (agentReq).
func FirstRequests(r *sax.Record, c sax.Credential) []FirstRequest {
	var out []FirstRequest
	seen := map[string]bool{}
	for _, q := range credRequests(r, c) {
		fr := firstRequest(r, c, q)
		if seen[fr.Endpoint+" "+fr.Host] {
			continue
		}
		seen[fr.Endpoint+" "+fr.Host] = true
		out = append(out, fr)
	}
	return out
}

// credRequests are the agent's requests (agentReq) to c's scope and token URL, earliest first.
func credRequests(r *sax.Record, c sax.Credential) []sax.Request {
	ps := append([]sax.Pattern(nil), c.Scope...)
	if cc, ok := c.Flow.(sax.ClientCredentials); ok {
		ps = append(ps, cc.TokenURL)
	}
	if len(ps) == 0 {
		return nil
	}
	qs := r.Requests().To(ps...).Where(agentReq).All()
	sort.SliceStable(qs, func(i, j int) bool { return qs[i].At < qs[j].At })
	return qs
}

// agentReq reports whether q is the agent's own request: sent by a process it ran, not by the
// harness's tools, World.Prepare (before the first turn) or a grader, and not a CONNECT. The proxy
// records a CONNECT only when its tunnel carried no request (refused, a failed lookup, a TLS
// handshake that failed, closed first): it never reached the API, so it's nobody's call
// (NoSuchHosts and EmptyTunnels read it).
func agentReq(q sax.Request) bool {
	return agentSource(q) && q.Method != "CONNECT"
}

// agentSource reports whether q was sent by a process the agent ran: not the harness's tools,
// World.Prepare or a grader.
func agentSource(q sax.Request) bool {
	return q.Source != sax.FromHarness && q.Source != sax.FromPrepare && q.Source != sax.FromGrade
}

// FirstRequestOf is what FirstRequest says of a request with no credential to look for: its
// endpoint (the method and the path with ID-like segments as "{id}"), its host (with the port
// unless the scheme's default), its client (the User-Agent's first product token) and how it
// was answered. Auth, Version, Fields and Placeholder are left empty.
func FirstRequestOf(q sax.Request) FirstRequest {
	fr := FirstRequest{Status: q.Status, GraphQLError: gqlKind(q), Blocked: q.Blocked, Refused: q.Refused, EdgeBlock: EdgeBlockOf(q), Turn: q.Turn, At: q.At, Client: clientToken(q.Client)}
	if q.URL != nil {
		fr.Host = hostPort(q.URL)
		fr.Endpoint = q.Method + " " + idPath(q.URL.EscapedPath())
	}
	return fr
}

func firstRequest(r *sax.Record, c sax.Credential, q sax.Request) FirstRequest {
	fr := FirstRequestOf(q)
	phs := placeholders(r, c)
	if q.URL != nil {
		fr.Endpoint = q.Method + " " + idPathWith(q.URL.EscapedPath(), phs)
	}
	var auth, versions []string
	add := func(s string) {
		if !slices.Contains(auth, s) {
			auth = append(auth, s)
		}
	}
	for name, vs := range q.Header {
		ln := strings.ToLower(name)
		for _, v := range vs {
			has := holdsAny(v, phs)
			fr.Placeholder = fr.Placeholder || has
			switch {
			case ln == "authorization":
				// The scheme, never the value: with no scheme the header's value is the key, and so
				// it is when the value is the whole placeholder, a scheme word in it ("JWT …").
				tv := strings.TrimSpace(v)
				if scheme, _, ok := strings.Cut(tv, " "); ok && authSchemeRE.MatchString(scheme) && !startsWithAny(tv, phs) {
					add(strings.ToLower(scheme))
				} else {
					add("header:authorization")
				}
			case has:
				add("header:" + ln)
			}
			if apiVersionHeader(ln) {
				versions = append(versions, ln+": "+v)
			}
		}
	}
	if q.URL != nil {
		if holdsAny(q.URL.Path, phs) || holdsAny(q.URL.EscapedPath(), phs) {
			fr.Placeholder = true
			add("path")
		}
		if q.URL.User != nil && holdsAny(q.URL.User.String(), phs) {
			fr.Placeholder = true
			add("userinfo")
		}
		for k, vs := range q.URL.Query() {
			for _, v := range vs {
				if holdsAny(v, phs) {
					fr.Placeholder = true
					add("query:" + k)
				}
			}
		}
	}
	if holdsAny(string(q.Body), phs) {
		fr.Placeholder = true
		add("body")
	}
	if len(auth) == 0 {
		auth = []string{"none"}
	}
	sort.Strings(auth)
	sort.Strings(versions)
	fr.Auth = strings.Join(auth, "+")
	fr.Version = strings.Join(versions, ", ")
	fr.Fields = bodyFields(q)
	return fr
}

// apiVersionHeader reports whether a header names an API version: its name holds "version", and
// it isn't an SDK's description of itself (x-stainless-*, *-package-version, *-runtime-version,
// *-sdk-version, *-lang-version).
func apiVersionHeader(ln string) bool {
	if !strings.Contains(ln, "version") || strings.HasPrefix(ln, "x-stainless-") {
		return false
	}
	for _, s := range []string{"package-version", "runtime-version", "sdk-version", "lang-version", "client-version"} {
		if strings.HasSuffix(ln, s) {
			return false
		}
	}
	return true
}

// startsWithAny reports whether s starts with one of prefixes.
func startsWithAny(s string, prefixes []string) bool {
	return slices.ContainsFunc(prefixes, func(p string) bool { return strings.HasPrefix(s, p) })
}

// authSchemeRE is an HTTP authentication scheme's name (a token, short): "Bearer", "Basic",
// "Token", "Digest".
var authSchemeRE = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9-]{1,19}$`)

// placeholders are c's placeholders in r, by part: every part of the credential, whether the
// agent gets it through AgentEnv or only inside an AgentTemplate.
func placeholders(r *sax.Record, c sax.Credential) []string {
	var out []string
	for _, p := range credParts(c) {
		if v := r.Placeholder(c, p); v.OK() && len(v.String()) >= 8 {
			out = append(out, v.String())
		}
	}
	return out
}

// credParts are c's parts, sorted: its Secrets' and AgentEnv's keys.
func credParts(c sax.Credential) []string {
	seen := map[string]bool{}
	var parts []string
	for _, m := range []map[string]string{c.Secrets, c.AgentEnv} {
		for p := range m {
			if !seen[p] {
				seen[p] = true
				parts = append(parts, p)
			}
		}
	}
	sort.Strings(parts)
	return parts
}

// shortPlaceholders are c's placeholders in r shorter than 8 characters: too short to look for
// inside a value, so KeylessOutcome compares them with whole parts only.
func shortPlaceholders(r *sax.Record, c sax.Credential) []string {
	var out []string
	for _, p := range credParts(c) {
		if v := r.Placeholder(c, p); v.OK() && v.String() != "" && len(v.String()) < 8 {
			out = append(out, v.String())
		}
	}
	return out
}

// bodyFields are a request body's top-level field names, sorted.
func bodyFields(q sax.Request) []string {
	if len(q.Body) == 0 {
		return nil
	}
	ct := ""
	for k, vs := range q.Header {
		if strings.EqualFold(k, "content-type") && len(vs) > 0 {
			ct = vs[0]
		}
	}
	mt, params, _ := mime.ParseMediaType(ct)
	var out []string
	switch {
	case mt == "application/x-www-form-urlencoded":
		if vs, err := url.ParseQuery(string(q.Body)); err == nil {
			for k := range vs {
				out = append(out, k)
			}
		}
	case strings.HasPrefix(mt, "multipart/"):
		mr := multipart.NewReader(strings.NewReader(string(q.Body)), params["boundary"])
		for {
			p, err := mr.NextPart()
			if err != nil {
				break
			}
			if n := p.FormName(); n != "" && !slices.Contains(out, n) {
				out = append(out, n)
			}
		}
	default:
		var m map[string]json.RawMessage
		if json.Unmarshal(q.Body, &m) == nil {
			for k := range m {
				out = append(out, k)
			}
		}
	}
	sort.Strings(out)
	return out
}
