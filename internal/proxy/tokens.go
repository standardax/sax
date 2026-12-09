// Token responses: substituting, learning and discovering the tokens a credential's flow is issued.

package proxy

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/standardax/sax/internal/pattern"
	"github.com/standardax/sax/internal/query"
	"github.com/standardax/sax/internal/redact"
)

var errTokenSub = errors.New("token response not substituted")

// tokenFields are the token response fields the proxy substitutes.
var tokenFields = []string{"access_token", "refresh_token", "id_token"}

// nameEnds are the last letters of every name tokenField reads, "_" and "-" aside.
var nameEnds = [256]bool{'e': true, 'E': true, 'n': true, 'N': true, 't': true, 'T': true}

// namedFields are the names tokenField reads as they are: token_type and tokenFields.
var namedFields = append([]string{"token_type"}, tokenFields...)

// substituteTokens replaces the tokens in a token URL's response with substitutes (or, with
// pass_tokens, only learns them for redaction). It fails closed: on error the agent gets a 502,
// never a real token; so does a body it can't read whole (readTokens), or that starts as JSON
// but isn't one document and names a token (tokenBody.unreadableNamingToken), or whose text
// outside the fields it substitutes uses a token's name as a key (tokenBody.leftoverNamesToken).
func (p *Proxy) substituteTokens(resp *http.Response, c *cred) error {
	raw, tb, err := readTokens(resp, true)
	if err != nil {
		return err
	}
	return p.substituteRead(resp, c, raw, tb)
}

// substituteRead is substituteTokens once the response is read (raw, as it came) and inspected.
func (p *Proxy) substituteRead(resp *http.Response, c *cred, raw []byte, tb *tokenBody) error {
	if len(resp.Header.Values("Content-Type")) > 1 {
		return fmt.Errorf("%w: several Content-Types: a client may read the body as either", errTokenSub)
	}
	if tb.unreadableNamingToken(namesTokenKey) {
		return fmt.Errorf("%w: %s", errTokenSub, unreadableWhy)
	}
	ct := resp.Header.Get("Content-Type")
	tokens, form, conflict := tb.tokens(ct)
	if conflict {
		return fmt.Errorf("%w: the response reads as JSON and as a form with tokens in each", errTokenSub)
	}
	if tb.ambiguous(ct) {
		return fmt.Errorf("%w: %s", errTokenSub, ambiguousWhy)
	}
	if tb.nonString() {
		return fmt.Errorf("%w: %s", errTokenSub, nonStringWhy)
	}
	if tb.leftoverNamesToken(tokens, form) {
		return fmt.Errorf("%w: %s", errTokenSub, leftoverWhy)
	}
	return p.substituteBody(resp, c, raw, tb, tokens, form)
}

// substituteErrorTokens is substituteTokens for a token URL's unsuccessful response: one that
// names a token (a token field with a non-empty value, or one that isn't a string), or that a
// client could read two ways (ambiguous, several Content-Types), is substituted as a success is,
// or fails closed; any other (an OAuth error, error and error_description) passes byte for byte.
// One it can't read whole (readTokens: over tokenLimit, an encoding it can't decode) fails closed,
// as a success does.
func (p *Proxy) substituteErrorTokens(resp *http.Response, c *cred) error {
	raw, tb, err := readTokens(resp, true)
	if err != nil {
		return err
	}
	if tb.unreadableNamingToken(namesTokenKey) {
		return fmt.Errorf("%w: an error response the gateway can't read that names a token", errTokenSub)
	}
	ct := resp.Header.Get("Content-Type")
	tokens, form, conflict := tb.tokens(ct)
	delete(tokens, "token_type")
	// Before deciding it names no token, as substituteTokens does: a body a client could read two
	// ways (a repeated key keeping the real token from the decoded map, text after the document) or
	// typed twice is substituted, which fails closed on it.
	if !conflict && len(tokens) == 0 && !tb.nonString() && len(resp.Header.Values("Content-Type")) <= 1 && !tb.ambiguous(ct) && !tb.leftoverNamesToken(tokens, form) {
		return nil
	}
	return p.substituteRead(resp, c, raw, tb)
}

// unreadableWhy is why a response tokenBody.unreadableNamingToken finds is refused: the readings
// would find no token in it (or only one a form reader sees in a string) and pass it, real token
// and all.
const unreadableWhy = "a response the gateway can't read whole that names a token"

// nonStringWhy is why a token response with a token field holding an array, an object, a number
// or a bool fails closed.
const nonStringWhy = "a token field whose value isn't a string: a client may read a token inside it"

// leftoverWhy is why a careful path refuses a response tokenBody.leftoverNamesToken finds: text
// outside the fields the gateway substitutes still names a token, which would reach the agent raw.
const leftoverWhy = "a response naming a token outside the fields the gateway substitutes"

// anyTokenName is tokenField's reading of a token field's name, token_type aside.
func anyTokenName(k string) bool { f := tokenField(k); return f != "" && f != "token_type" }

// oauthTokenName reports whether k is one of OAuth's own token fields (tokenFields: access_token,
// refresh_token, id_token), spelled in any case, with or without "_" and "-" (accessToken).
func oauthTokenName(k string) bool {
	n := foldName(k)
	for _, f := range tokenFields {
		if n == query.FoldKey(strings.ReplaceAll(f, "_", "")) {
			return true
		}
	}
	return false
}

// sniffMode is how sniffTokens reads a response: grant, a likely grant's (fails closed when it
// finds no token); unread, a POST whose body couldn't be read (any token is substituted, no shape
// needed); secret, a request that carried a credential's secret part (secrets.secretBearing: any
// token is substituted, the response read whatever its type, and one that names a token_type
// without a token fails closed). In each, a response it can't read whole fails closed, as at a
// token URL.
type sniffMode struct{ grant, unread, secret bool }

// sniffTokens substitutes the tokens in a successful response in an auth_code or device_code
// credential's scope that wasn't a grant the proxy recognized, or in reply to a request carrying an
// OAuth-flow credential's secret part (m.secret). For a likely grant (grant: a POST
// to a token endpoint, or carrying grant_type) it reads a JSON, form or plain-text response and
// fails closed when it can't (another type).
// Any other response (JSON, a form, text/plain, untyped or typed with a Content-Type that doesn't
// parse) is substituted only when it's shaped as a token response (token_type beside access_token
// in some object), and passes as it came when the proxy can't read it, or when its only token is an
// access_token too short to be a real one (a masked "****"). A response with no tokens passes as it
// came. unread is a POST whose body the proxy couldn't read (it could have been a grant): its
// response is substituted whenever it has an access_token, refresh_token or id_token, token_type
// or not, and passes when there's none. In the grant, unread and secret modes a response it can't
// read whole fails closed, as substituteTokens' does (readTokens, tokenBody.unreadableNamingToken).
func (p *Proxy) sniffTokens(resp *http.Response, c *cred, m sniffMode) error {
	careful := m.grant || m.unread || m.secret // can't read it: fail closed
	ct := resp.Header.Get("Content-Type")
	if len(resp.Header.Values("Content-Type")) > 1 {
		return p.severalTypes(resp, careful)
	}
	if !jsonType(ct) && !formType(ct) && !textType(ct) && !unparsableType(ct) && !m.secret && !(m.unread && !m.grant && linesType(ct)) {
		if m.grant {
			// A likely grant's success in a type the proxy doesn't read tokens from could still
			// carry one: fail closed.
			resp.Body.Close()
			return fmt.Errorf("%w: a grant's response of type %q", errTokenSub, ct)
		}
		return nil
	}
	raw, tb, err := readTokens(resp, careful)
	if err != nil || tb == nil {
		return err
	}
	if careful && tb.unreadableNamingToken(namesTokenKey) {
		return fmt.Errorf("%w: %s", errTokenSub, unreadableWhy)
	}
	tokens, form, conflict := tb.tokens(ct)
	if conflict {
		return fmt.Errorf("%w: the response reads as JSON and as a form with tokens in each", errTokenSub)
	}
	// Before any decision to pass it as it came: a decoded map keeps one of two values (a masked
	// "****" after the real token, an empty parent after one holding it), so a response a client
	// could read two ways fails closed whatever its shape.
	if tb.ambiguous(ct) {
		return fmt.Errorf("%w: %s", errTokenSub, ambiguousWhy)
	}
	// A token field that isn't a string: a likely grant's fails closed whatever it holds. A reply to
	// a request carrying a secret (a token endpoint, in effect) or one that gives a token_type
	// fails closed when the value holds what could be a token (tokenBody.held: not a bool, not a page
	// number), under any token name; a reply to an unread POST, which may be any API's, only under
	// one of OAuth's own names in any spelling (accessToken, refresh-token).
	if m.grant && tb.nonString() ||
		(m.secret || tb.givesTokenType()) && tb.held(anyTokenName) ||
		m.unread && tb.held(oauthTokenName) {
		return fmt.Errorf("%w: %s", errTokenSub, nonStringWhy)
	}
	if careful && tb.leftoverNamesToken(tokens, form) {
		return fmt.Errorf("%w: %s", errTokenSub, leftoverWhy)
	}
	if !m.grant {
		// Shaped as a token response: token_type beside access_token in some object, at any depth
		// (Slack's user token is under authed_user). In reply to an unread POST or a request
		// carrying a secret: any token field.
		// Or a token_type anywhere beside any token field (camelCase accessToken, a token_type above
		// the object holding the token).
		shaped := tokens["token_type"] != "" || (len(tokenPaths(tokens)) > 0 && tb.givesTokenType())
		if m.unread || m.secret {
			shaped = len(tokenPaths(tokens)) > 0
		}
		if !shaped {
			if m.secret && tb.namesTokenType() {
				// It says it's a token response, but holds no token the proxy reads: one under a
				// name it doesn't know could be real.
				return fmt.Errorf("%w: a token response (token_type) with no token the gateway reads", errTokenSub)
			}
			return nil
		}
		if path, t, only := onlyToken(tokens); only && !m.unread && !m.secret && fieldOf(path) == "access_token" && len(t) < redact.MinLen {
			// A masked "****" alone; beside another token, substituteBody fails closed on it.
			p.logf("a response in %s's scope that isn't a grant carries an access_token shorter than %d characters: passed as it came", c.Name, redact.MinLen)
			return nil
		}
	}
	delete(tokens, "token_type")
	if len(tokens) == 0 {
		if m.grant {
			// A likely grant's success with no token the proxy can read could still carry one
			// (nested, or under a spelling it doesn't parse): fail closed, as substituteBody does.
			return fmt.Errorf("%w: a grant's successful response with no access_token, refresh_token or id_token", errTokenSub)
		}
		return nil
	}
	return p.substituteBody(resp, c, raw, tb, tokens, form)
}

// tokenField is the token field (or "token_type") a key names: one of tokenFields or token_type
// under case folding, as Go's encoding/json reads a struct's fields (the field's own name); or,
// lowercased, any other name ending in "token", "jwt" or "token_secret" once case (Unicode's
// folding, so "ſ" is "s" and the Kelvin sign "k"), "_" and "-" are dropped (session_token,
// bot_access_token, accessToken, oauth_token_secret). "" for any other key.
func tokenField(k string) string {
	// Every name it reads, folded, has a "K" (TOKEN; the Kelvin sign folds to one) or a "W" (JWT),
	// and ends, "_" and "-" aside, in an "E" (TOKENTYPE), an "N" (TOKEN) or a "T" (JWT, TOKENSECRET),
	// which only ASCII letters fold to.
	i := len(k) - 1
	for i >= 0 && (k[i] == '_' || k[i] == '-') {
		i--
	}
	if i < 0 || !nameEnds[k[i]] || !strings.ContainsAny(k, "kKwW") && !strings.Contains(k, "\u212A") {
		return ""
	}
	for _, f := range namedFields {
		if strings.EqualFold(k, f) {
			return f
		}
	}
	n := foldName(k)
	if n == foldedTokenType {
		return "token_type" // tokenType, token-type
	}
	for _, suffix := range foldedTokenSuffixes {
		if strings.HasSuffix(n, suffix) {
			return strings.ToLower(k)
		}
	}
	return ""
}

// foldedTokenType is token_type's name with "_" and "-" dropped, case-folded; foldedTokenSuffixes
// are the endings tokenField reads as a token's name, case-folded.
var foldedTokenType = query.FoldKey("tokentype")

var foldedTokenSuffixes = []string{query.FoldKey("token"), query.FoldKey("jwt"), query.FoldKey("tokensecret")}

// foldName is a name as tokenField compares it: "_" and "-" dropped, case-folded (query.FoldKey).
func foldName(k string) string { return query.FoldKey(nameDashes.Replace(k)) }

var nameDashes = strings.NewReplacer("_", "", "-", "")

// ambiguousWhy is why a response tokenBody.ambiguous finds is refused.
const ambiguousWhy = "a token response a client could read two ways (a key given twice)"

// standardToken reports whether a token field is one of tokenFields (OAuth's own names), whose
// values are always substituted, however short.
func standardToken(f string) bool { return slices.Contains(tokenFields, f) }

// tokenPath joins path segments, each escaped as the path language escapes a key ("\" and "."
// backslashed), so two different paths never join alike.
func tokenPath(segs []string) string {
	esc := make([]string, len(segs))
	for i, s := range segs {
		esc[i] = strings.ReplaceAll(strings.ReplaceAll(s, `\`, `\\`), ".", `\.`)
	}
	return strings.Join(esc, ".")
}

// tokenText is a response body as the token readers take it: surrounding whitespace and a leading
// byte order mark dropped (a JSON reader that skips the mark would read what follows).
func tokenText(b []byte) []byte {
	return bytes.TrimSpace(bytes.TrimPrefix(bytes.TrimSpace(b), utf8BOM))
}

// utf8BOM is UTF-8's byte order mark.
var utf8BOM = []byte("\xEF\xBB\xBF")

// linesType reports whether a Content-Type is one of JSON lines' (application/x-ndjson,
// application/ndjson, application/jsonl, application/json-seq): an unread POST's reply in one is
// read as text.
func linesType(ct string) bool {
	mt, _, err := mime.ParseMediaType(ct)
	return err == nil && slices.Contains([]string{"application/x-ndjson", "application/ndjson", "application/jsonl", "application/json-seq"}, mt)
}

// unparsableType reports whether a Content-Type is given but doesn't parse.
func unparsableType(ct string) bool {
	if strings.TrimSpace(ct) == "" {
		return false
	}
	_, _, err := mime.ParseMediaType(ct)
	return err != nil
}

// fieldOf is a token path's field name: its last segment.
func fieldOf(path string) string {
	if i := strings.LastIndexByte(path, '.'); i >= 0 {
		return path[i+1:]
	}
	return path
}

// tokenPaths are fields' token paths (token_type aside), sorted.
func tokenPaths(fields map[string]string) []string {
	var out []string
	for k := range fields {
		if k != "token_type" {
			out = append(out, k)
		}
	}
	slices.Sort(out)
	return out
}

// onlyToken is fields' one token path and value, when it has exactly one.
func onlyToken(fields map[string]string) (path, value string, only bool) {
	ps := tokenPaths(fields)
	if len(ps) != 1 {
		return "", "", false
	}
	return ps[0], fields[ps[0]], true
}

// severalTypes handles a successful response in a grant credential's scope with several
// Content-Type values, which a client could read as either: a likely or unread grant's fails
// closed; any other fails closed when its body, read as JSON (escaped keys decoded) and as a form,
// or as it came, names a token field, and passes as it came otherwise.
func (p *Proxy) severalTypes(resp *http.Response, grant bool) error {
	if grant {
		resp.Body.Close()
		return fmt.Errorf("%w: a grant's response with several Content-Types", errTokenSub)
	}
	raw, over, err := readTokenBody(resp)
	if err != nil || over {
		if over {
			resp.Body.Close()
		}
		return fmt.Errorf("%w: several Content-Types on a response the proxy can't read whole", errTokenSub)
	}
	body, ok := decodeHeader(resp.Header, raw, tokenLimit)
	if !ok {
		body = raw
	}
	tb := inspectTokenBody(body)
	body = tb.text
	if tb.ambiguous("") {
		return fmt.Errorf("%w: several Content-Types on %s", errTokenSub, ambiguousWhy)
	}
	asJSON, _, _ := tb.tokens("application/json")
	asForm, _, _ := tb.tokens("application/x-www-form-urlencoded")
	named := len(tokenPaths(asJSON)) > 0 || len(tokenPaths(asForm)) > 0
	for _, k := range []string{"ACCESS_TOKEN", "REFRESH_TOKEN", "ID_TOKEN"} {
		named = named || bytes.Contains(bytes.ToUpper(body), []byte(k))
	}
	for _, f := range tokenFields {
		named = named || bytes.Contains(body, []byte(f)) || bytes.Contains(raw, []byte(f))
	}
	// A token field holding what could be a token (held), as the response with one Content-Type is
	// read: under OAuth's own names in any spelling, and under any token name beside a token_type.
	named = named || tb.held(oauthTokenName) || tb.givesTokenType() && tb.held(anyTokenName)
	// And one that starts as JSON the proxy can't read whole (cut short) naming a token.
	named = named || tb.unreadableNamingToken(namesToken)
	if named {
		return fmt.Errorf("%w: several Content-Types on a response with a token field", errTokenSub)
	}
	return nil
}

// discoveryPath reports whether a path is an OAuth or OpenID discovery document's
// (/.well-known/oauth-authorization-server[/issuer], [/issuer]/.well-known/openid-configuration).
func discoveryPath(p string) bool {
	return strings.Contains(p, "/.well-known/oauth-authorization-server") || strings.HasSuffix(p, "/.well-known/openid-configuration")
}

// discoveryLimit is the largest discovery document the proxy reads for its token endpoint.
const discoveryLimit = 1 << 20

// learnTokenEndpoint notes the token_endpoint a discovery document in a grant credential's scope
// names (tokenEndpoint), leaving the response as it came.
func (p *Proxy) learnTokenEndpoint(resp *http.Response) {
	raw, err := io.ReadAll(io.LimitReader(resp.Body, discoveryLimit+1))
	rest := resp.Body
	resp.Body = struct {
		io.Reader
		io.Closer
	}{io.MultiReader(bytes.NewReader(raw), rest), rest}
	if err != nil || len(raw) > discoveryLimit {
		return
	}
	body, ok := decodeHeader(resp.Header, raw, discoveryLimit)
	if !ok {
		return
	}
	var d struct {
		TokenEndpoint string `json:"token_endpoint"`
	}
	if json.Unmarshal(body, &d) != nil {
		return
	}
	tu, err := url.Parse(d.TokenEndpoint)
	if err != nil || tu.Host == "" || (tu.Scheme != "https" && tu.Scheme != "http") {
		return
	}
	p.tokenMu.Lock()
	defer p.tokenMu.Unlock()
	if p.tokenEndpoints == nil {
		p.tokenEndpoints = map[string]bool{}
	}
	p.tokenEndpoints[normHost(tu.Scheme, tu.Host)+pattern.Clean(tu.Path)] = true
}

// tokenEndpoint reports whether discovery named host and path as a token endpoint.
func (p *Proxy) tokenEndpoint(host, path string) bool {
	p.tokenMu.Lock()
	defer p.tokenMu.Unlock()
	return p.tokenEndpoints[host+pattern.Clean(path)]
}

// substituteBody is substituteTokens once the response is read: raw as it came, tb inspected,
// tokens and form as tb.tokens read them.
func (p *Proxy) substituteBody(resp *http.Response, c *cred, raw []byte, tb *tokenBody, tokens map[string]string, form bool) error {
	delete(tokens, "token_type")
	if len(tokens) == 0 {
		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			// A successful token response whose tokens we can't find could still carry one under
			// an unexpected name or shape: fail closed rather than pass it to the agent.
			return fmt.Errorf("%w: a successful token response with no access_token, refresh_token or id_token", errTokenSub)
		}
		resp.Body = io.NopCloser(bytes.NewReader(raw))
		return nil
	}
	if tb.repeated(form) {
		// A client may read either value, and pass_tokens lists only one.
		return fmt.Errorf("%w: a token field given twice", errTokenSub)
	}
	paths := tokenPaths(tokens)
	for _, f := range paths {
		if len(tokens[f]) < redact.MinLen {
			// The record couldn't redact it reliably: fail closed.
			return fmt.Errorf("%w: the %s is shorter than %d characters", errTokenSub, f, redact.MinLen)
		}
	}
	var pairs [][2]string
	for _, f := range paths {
		real := tokens[f]
		if c.PassTokens {
			// Listed before anything else learns it, and before the agent gets it, so the runner can
			// always redact it: a failed write is a 502, and a retry writes it again.
			if err := p.rec.pass(Passed{Credential: c.Name, Field: f, Real: real}); err != nil {
				return fmt.Errorf("%w: recording a passed token: %v", errTokenSub, err)
			}
		}
		sub, fresh, err := p.sec.issue(c, real)
		if err != nil {
			return fmt.Errorf("%w: %v", errTokenSub, err)
		}
		if resp.Request != nil && resp.Request.URL != nil {
			ru := resp.Request.URL
			p.sec.noteIssued(c, sub, f, normHost(ru.Scheme, ru.Host)+pattern.Clean(ru.Path))
		}
		if fresh {
			if err := p.rec.issue(Issued{T: time.Now().UTC(), Credential: c.Name, Field: f, Substitute: p.sec.recordSpelling(sub), PassedReal: c.PassTokens}); err != nil {
				p.logf("writing issued.json: %v", err)
			}
		}
		pairs = append(pairs, [2]string{real, sub})
	}
	if c.PassTokens {
		resp.Body = io.NopCloser(bytes.NewReader(raw))
		return nil
	}
	nb, ok := rewriteTokens(tb, form, pairs)
	if !ok {
		return fmt.Errorf("%w: a real token is still readable in the rewritten response", errTokenSub)
	}
	resp.Body = io.NopCloser(strings.NewReader(nb))
	resp.ContentLength = int64(len(nb))
	resp.Header.Set("Content-Length", strconv.Itoa(len(nb)))
	resp.Header.Del("Content-Encoding")
	resp.Header.Del("Content-MD5")
	if !form {
		utf8Charset(resp.Header)
	}
	return nil
}

// utf8Charset makes a rewritten JSON body's Content-Type say what it is: the encoder writes UTF-8
// (invalid UTF-8 and lone surrogates read as U+FFFD), so a charset parameter naming anything else
// becomes utf-8. A Content-Type with no charset, or one that doesn't parse, is left as it came.
func utf8Charset(h http.Header) {
	ct := h.Get("Content-Type")
	mt, params, err := mime.ParseMediaType(ct)
	if err != nil || params["charset"] == "" || strings.EqualFold(params["charset"], "utf-8") {
		return
	}
	params["charset"] = "utf-8"
	h.Set("Content-Type", mime.FormatMediaType(mt, params))
}

// rewriteTokens replaces the real tokens in a token response (pairs: real → substitute). A form's
// token fields are rewritten as parsed, so a token is replaced however the server escaped it
// (lowercase "%2f"), and every other textual spelling of a real token in it is replaced too. A
// JSON document is decoded, substituted and encoded again (canonicalJSONTokens): every escape
// ("\/", "\u0061") is read as a client reads it. ok is false when a real token can still be read
// from the result, decoded as the agent's client would decode it: the caller fails closed.
func rewriteTokens(tb *tokenBody, form bool, pairs [][2]string) (string, bool) {
	subs := map[string]string{}
	for _, p := range pairs {
		subs[p[0]] = p[1]
	}
	var out string
	if form {
		// Pairs split at "&" and ";", each escape decoded that can be, as query.LenientForm reads
		// them (tokenBody.tokens): a token field any client could read is rewritten.
		text := string(tb.text)
		starts, pieces := query.LenientPieces(text)
		var b strings.Builder
		last := 0
		seen := map[string]bool{}
		for i, part := range pieces {
			k, v, _ := strings.Cut(part, "=")
			field := tokenField(query.LenientUnescape(k))
			if field == "" || field == "token_type" {
				continue
			}
			if seen[field] {
				return "", false // a token field given twice: a client may read either
			}
			seen[field] = true
			if sub, ok := subs[query.LenientUnescape(v)]; ok {
				b.WriteString(text[last:starts[i]])
				b.WriteString(k + "=" + url.QueryEscape(sub))
				last = starts[i] + len(part)
			}
		}
		b.WriteString(text[last:])
		out = queryReplacer(pairs).Replace(b.String())
	} else {
		rewritten, ok := canonicalJSONTokens(tb, subs, rawReplacer(pairs))
		if !ok {
			return "", false
		}
		out = rewritten
	}
	return out, !tokensReadable(out, form, pairs)
}

// canonicalJSONTokens is a JSON token response decoded (numbers kept as written, json.Number),
// its tokens substituted and encoded again, compactly, members in the order they came: a token
// field (tokenField, token_type aside) whose value is a real token gets its substitute (subs), and
// every other string, keys included, has any real token in it replaced (rr, one pass, longest
// first). false when tb isn't one JSON object or array, has text after it, nests deeper than
// maxJSONDepth, or an object gives a key twice (exactly, or as one token field under case
// folding): a client may read either.
func canonicalJSONTokens(tb *tokenBody, subs map[string]string, rr *strings.Replacer) (string, bool) {
	if tb.doc == nil || tb.deep || tb.keys.exactRepeat || tb.keys.fieldRepeat {
		return "", false
	}
	var b bytes.Buffer
	encodeJSON(&b, tb.doc, subs, rr)
	return b.String(), true
}

// maxJSONDepth is how deeply canonicalJSONTokens reads a token response's arrays and objects.
const maxJSONDepth = 1000

// jsonObject is a JSON object's members in the order they came.
type jsonObject []jsonMember

type jsonMember struct {
	key string
	val any
}

// encodeJSON writes v (decodeOrdered's) compactly, substituting as canonicalJSONTokens says.
func encodeJSON(b *bytes.Buffer, v any, subs map[string]string, rr *strings.Replacer) {
	switch x := v.(type) {
	case jsonObject:
		b.WriteByte('{')
		for i, m := range x {
			if i > 0 {
				b.WriteByte(',')
			}
			jsonString(b, rr.Replace(m.key))
			b.WriteByte(':')
			if f := tokenField(m.key); f != "" && f != "token_type" {
				if s, ok := m.val.(string); ok {
					if sub, ok := subs[s]; ok {
						jsonString(b, sub)
						continue
					}
				}
			}
			encodeJSON(b, m.val, subs, rr)
		}
		b.WriteByte('}')
	case []any:
		b.WriteByte('[')
		for i, e := range x {
			if i > 0 {
				b.WriteByte(',')
			}
			encodeJSON(b, e, subs, rr)
		}
		b.WriteByte(']')
	case string:
		jsonString(b, rr.Replace(x))
	case json.Number:
		b.WriteString(string(x)) // as the server wrote it: no number is rounded or reformatted
	case bool:
		b.WriteString(strconv.FormatBool(x))
	case nil:
		b.WriteString("null")
	}
}

// jsonString writes s as a JSON string, "<", ">" and "&" as they are.
func jsonString(b *bytes.Buffer, s string) {
	var sb bytes.Buffer
	enc := json.NewEncoder(&sb)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s) // a string always encodes
	b.Write(bytes.TrimSuffix(sb.Bytes(), []byte("\n")))
}

// tokensReadable reports whether a real token (pairs' first halves) can be read from a token
// response as a client decodes it: in its text, in any JSON string (a key or a value, at any
// depth) or in any form key or value.
func tokensReadable(body string, form bool, pairs [][2]string) bool {
	has := func(s string) bool {
		for _, p := range pairs {
			if strings.Contains(s, p[0]) {
				return true
			}
		}
		return false
	}
	if has(body) {
		return true
	}
	if form {
		// Every piece a lenient client reads (split at "&" and ";"), decoded with "+" as a space
		// and as a plus, each valid escape decoded even beside a bad one.
		_, pieces := query.LenientPieces(body)
		for _, part := range pieces {
			for _, x := range strings.SplitN(part, "=", 2) {
				if has(query.LenientUnescape(x)) || has(query.LenientUnescape(strings.ReplaceAll(x, "+", "%2B"))) {
					return true
				}
			}
		}
		return false
	}
	if !json.Valid([]byte(body)) {
		return true
	}
	// Every string token, keys and values, repeated keys included (a map would keep one).
	dec := json.NewDecoder(strings.NewReader(body))
	dec.UseNumber() // a number too large for a float64 (1e400) is read on past, not an end
	for {
		t, err := dec.Token()
		if err == io.EOF {
			return false
		}
		if err != nil {
			return true // the rest couldn't be read: a token could be in it
		}
		if s, ok := t.(string); ok && has(s) {
			return true
		}
	}
}

// secretCreds are the OAuth-flow credentials whose secret part the proxy swaps into e's request
// (secrets.secretBearing): only where the swap applies, never the person's traffic.
func (p *Proxy) secretCreds(e *entry) []*cred {
	if e.source == PersonSource || (e.scheme != "https" && !p.localHost(e.host)) {
		return nil
	}
	return p.sec.secretBearing(e.scoped, e.requestHay())
}

// sniffEntry substitutes the tokens in a success in a grant scope or in reply to a secret-bearing
// request (sniffTokens): a likely grant the proxy didn't recognize, a request carrying a
// credential's secret part (any path, any grant type), or any other success in the scope shaped as
// a token response, its tokens issued for the credential whose secret the request carried.
func (p *Proxy) sniffEntry(resp *http.Response, e *entry) error {
	c, secret := (*cred)(nil), len(e.secretCreds) > 0
	if secret {
		c = e.secretCreds[0]
	} else {
		c = e.grants[0]
	}
	return p.sniffTokens(resp, c, sniffMode{grant: e.likelyGrant, unread: e.unreadGrant, secret: secret})
}
