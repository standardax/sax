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

// substituteTokens replaces the tokens in a token URL's response with substitutes (or, with
// pass_tokens, only learns them for redaction). It fails closed: on error the agent gets a 502,
// never a real token; so does a body that starts as JSON it can't read whole and names a token
// (unreadableNamingToken).
func (p *Proxy) substituteTokens(resp *http.Response, c *cred) error {
	raw, err := io.ReadAll(io.LimitReader(resp.Body, tokenLimit+1))
	resp.Body.Close()
	if err != nil {
		return fmt.Errorf("%w: reading: %w: %v", errTokenSub, errUpstreamBody, err)
	}
	if len(raw) > tokenLimit {
		return fmt.Errorf("%w: response over %d bytes", errTokenSub, tokenLimit)
	}
	body, ok := decodeHeader(resp.Header, raw, tokenLimit)
	if !ok {
		return fmt.Errorf("%w: an encoding the gateway can't read", errTokenSub)
	}
	if len(resp.Header.Values("Content-Type")) > 1 {
		return fmt.Errorf("%w: several Content-Types: a client may read the body as either", errTokenSub)
	}
	body = tokenText(body)
	if unreadableNamingToken(body) {
		return fmt.Errorf("%w: %s", errTokenSub, unreadableWhy)
	}
	tokens, form, conflict := responseTokens(resp.Header.Get("Content-Type"), body)
	if conflict {
		return fmt.Errorf("%w: the response reads as JSON and as a form with tokens in each", errTokenSub)
	}
	if ambiguousTokens(resp.Header.Get("Content-Type"), body) {
		return fmt.Errorf("%w: %s", errTokenSub, ambiguousWhy)
	}
	if nonStringToken(body) {
		return fmt.Errorf("%w: %s", errTokenSub, nonStringWhy)
	}
	return p.substituteBody(resp, c, raw, body, tokens, form)
}

// substituteErrorTokens is substituteTokens for a token URL's unsuccessful response: one that
// names a token (a token field with a non-empty value, or one that isn't a string), or that a
// client could read two ways (ambiguousTokens, several Content-Types), is substituted as a
// success is, or fails closed; any other (an OAuth error, error and error_description) passes
// byte for byte. One too large to be a token response, or in an encoding the proxy can't decode,
// passes as it came, as before.
func (p *Proxy) substituteErrorTokens(resp *http.Response, c *cred) error {
	raw, err := io.ReadAll(io.LimitReader(resp.Body, tokenLimit+1))
	if err != nil {
		resp.Body.Close()
		return fmt.Errorf("%w: reading: %w: %v", errTokenSub, errUpstreamBody, err)
	}
	if len(raw) > tokenLimit {
		resp.Body = struct {
			io.Reader
			io.Closer
		}{io.MultiReader(bytes.NewReader(raw), resp.Body), resp.Body}
		return nil
	}
	resp.Body.Close()
	resp.Body = io.NopCloser(bytes.NewReader(raw))
	body, ok := decodeHeader(resp.Header, raw, tokenLimit)
	if !ok {
		return nil
	}
	body = tokenText(body)
	ct := resp.Header.Get("Content-Type")
	if unreadableNamingToken(body) {
		return fmt.Errorf("%w: an error response the gateway can't read that names a token", errTokenSub)
	}
	tokens, _, conflict := responseTokens(ct, body)
	delete(tokens, "token_type")
	// Before deciding it names no token, as substituteTokens does: a body a client could read two
	// ways (a repeated key keeping the real token from the decoded map, text after the document) or
	// typed twice is substituted, which fails closed on it.
	if !conflict && len(tokens) == 0 && !nonStringToken(body) &&
		len(resp.Header.Values("Content-Type")) <= 1 && !ambiguousTokens(ct, body) {
		return nil
	}
	return p.substituteTokens(resp, c)
}

// unreadableWhy is why a response unreadableNamingToken finds is refused: the readings would find
// no token in it (or only one a form reader sees in a string) and pass it, real token and all.
const unreadableWhy = "a response the gateway can't read whole that names a token"

// unreadableNamingToken reports whether body starts as a JSON document (an object or an array) that
// jsonDoc can't read, and names a token in its text: one of the names tokenField reads (a token
// field or token_type), once case is folded and "_" and "-" are dropped, anywhere in it, values
// included; or holds a "\u" escape, which could spell one.
func unreadableNamingToken(body []byte) bool {
	body = tokenText(body) // as the callers read it: whitespace or a byte order mark before it doesn't hide it
	if len(body) == 0 || (body[0] != '{' && body[0] != '[') || jsonDoc(body) != nil {
		return false
	}
	if bytes.Contains(body, []byte(`\u`)) {
		return true
	}
	n := query.FoldKey(strings.NewReplacer("_", "", "-", "").Replace(string(body)))
	return slices.ContainsFunc(foldedTokenSuffixes, func(s string) bool { return strings.Contains(n, s) })
}

// nonStringWhy is why a token response with a token field holding an array, an object, a number
// or a bool fails closed.
const nonStringWhy = "a token field whose value isn't a string: a client may read a token inside it"

// nonStringToken reports whether a JSON response has a token field (tokenField, token_type aside),
// at any depth, whose value is neither a string nor null: the proxy substitutes strings, and a
// real token inside the value would reach the agent.
func nonStringToken(body []byte) bool {
	var walk func(v any) bool
	walk = func(v any) bool {
		switch x := v.(type) {
		case map[string]any:
			for k, e := range x {
				if f := tokenField(k); f != "" && f != "token_type" {
					switch e.(type) {
					case string, nil:
					default:
						return true
					}
				}
				if walk(e) {
					return true
				}
			}
		case []any:
			for _, e := range x {
				if walk(e) {
					return true
				}
			}
		}
		return false
	}
	return walk(jsonDoc(body))
}

// heldToken reports whether a JSON response has a token field (named, by its name) whose value
// isn't a string or null and holds what could be a token: a string or a number at least
// redact.MinLen characters long, at any depth inside it. A bool, a short number or an object of
// short values ({"has_refresh_token": true}, {"next_page_token": 2}) holds none.
func heldToken(body []byte, named func(k string) bool) bool {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	// Every document in the body, not only the first: text after one (ambiguousTokens refuses it
	// first when it names a token) or JSON lines is read through.
	var docs []any
	for {
		var doc any
		if dec.Decode(&doc) != nil {
			break
		}
		docs = append(docs, doc)
	}
	var holds func(v any) bool
	holds = func(v any) bool {
		switch x := v.(type) {
		case string:
			return len(x) >= redact.MinLen
		case json.Number:
			return len(x) >= redact.MinLen
		case map[string]any:
			for _, e := range x {
				if holds(e) {
					return true
				}
			}
		case []any:
			for _, e := range x {
				if holds(e) {
					return true
				}
			}
		}
		return false
	}
	var walk func(v any) bool
	walk = func(v any) bool {
		switch x := v.(type) {
		case map[string]any:
			for k, e := range x {
				if _, isString := e.(string); !isString && e != nil && named(k) && holds(e) {
					return true
				}
				if walk(e) {
					return true
				}
			}
		case []any:
			for _, e := range x {
				if walk(e) {
					return true
				}
			}
		}
		return false
	}
	return slices.ContainsFunc(docs, walk)
}

// anyTokenName is tokenField's reading of a token field's name, token_type aside.
func anyTokenName(k string) bool { f := tokenField(k); return f != "" && f != "token_type" }

// oauthTokenName reports whether k is one of OAuth's own token fields (tokenFields: access_token,
// refresh_token, id_token), spelled in any case, with or without "_" and "-" (accessToken).
func oauthTokenName(k string) bool {
	n := query.FoldKey(strings.NewReplacer("_", "", "-", "").Replace(k))
	for _, f := range tokenFields {
		if n == query.FoldKey(strings.ReplaceAll(f, "_", "")) {
			return true
		}
	}
	return false
}

// sniffMode is how sniffTokens reads a response: grant, a likely grant's (fails closed when it
// finds no token or can't read the response); unread, a POST whose body couldn't be read (any
// token is substituted, no shape needed, and one that starts as JSON it can't read whole naming a
// token fails closed); secret, a request that carried a credential's secret
// part (secrets.secretBearing: any token is substituted, the response read whatever its type, and
// one it can't read whole, or one that names a token_type without a token, fails closed).
type sniffMode struct{ grant, unread, secret bool }

// sniffTokens substitutes the tokens in a successful response in an auth_code or device_code
// credential's scope that wasn't a grant the proxy recognized, or in reply to a request carrying an
// OAuth-flow credential's secret part (m.secret). For a likely grant (grant: a POST
// to a token endpoint, or carrying grant_type) it reads a JSON, form or plain-text response and
// fails closed like substituteTokens when it can't (another type, over tokenLimit, an encoding it
// can't decode).
// Any other response (JSON, a form, text/plain, untyped or typed with a Content-Type that doesn't
// parse) is substituted only when it's shaped as a token response (token_type beside access_token
// in some object), and passes as it came when the proxy can't read it, or when its only token is an
// access_token too short to be a real one (a masked "****"). A response with no tokens passes as it
// came. unread is a POST whose body the proxy couldn't read (it could have been a grant): its
// response is substituted whenever it has an access_token, refresh_token or id_token, token_type
// or not, and passes when there's none or the proxy can't read it, unless it starts as JSON naming a
// token (unreadableNamingToken: so does a likely grant's, or a secret-bearing request's).
func (p *Proxy) sniffTokens(resp *http.Response, c *cred, m sniffMode) error {
	strict := m.grant || m.secret // can't read it: fail closed
	ct := resp.Header.Get("Content-Type")
	if len(resp.Header.Values("Content-Type")) > 1 {
		return p.severalTypes(resp, m.grant || m.unread || m.secret)
	}
	if !jsonType(ct) && !formType(ct) && !textType(ct) && !unparsableType(ct) && !m.secret {
		if m.grant {
			// A likely grant's success in a type the proxy doesn't read tokens from could still
			// carry one: fail closed.
			resp.Body.Close()
			return fmt.Errorf("%w: a grant's response of type %q", errTokenSub, ct)
		}
		return nil
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, tokenLimit+1))
	if err != nil {
		resp.Body.Close()
		return fmt.Errorf("%w: reading: %w: %v", errTokenSub, errUpstreamBody, err)
	}
	if len(raw) > tokenLimit {
		if strict {
			resp.Body.Close()
			return fmt.Errorf("%w: response over %d bytes", errTokenSub, tokenLimit)
		}
		resp.Body = struct {
			io.Reader
			io.Closer
		}{io.MultiReader(bytes.NewReader(raw), resp.Body), resp.Body}
		return nil
	}
	resp.Body.Close()
	resp.Body = io.NopCloser(bytes.NewReader(raw))
	body, ok := decodeHeader(resp.Header, raw, tokenLimit)
	if !ok {
		if strict {
			return fmt.Errorf("%w: an encoding the gateway can't read", errTokenSub)
		}
		return nil
	}
	body = tokenText(body)
	if (strict || m.unread) && unreadableNamingToken(body) {
		return fmt.Errorf("%w: %s", errTokenSub, unreadableWhy)
	}
	tokens, form, conflict := responseTokens(ct, body)
	if conflict {
		return fmt.Errorf("%w: the response reads as JSON and as a form with tokens in each", errTokenSub)
	}
	// Before any decision to pass it as it came: a decoded map keeps one of two values (a masked
	// "****" after the real token, an empty parent after one holding it), so a response a client
	// could read two ways fails closed whatever its shape.
	if ambiguousTokens(ct, body) {
		return fmt.Errorf("%w: %s", errTokenSub, ambiguousWhy)
	}
	// A token field that isn't a string: a likely grant's fails closed whatever it holds. A reply to
	// a request carrying a secret (a token endpoint, in effect) or one that gives a token_type
	// fails closed when the value holds what could be a token (heldToken: not a bool, not a page
	// number), under any token name; a reply to an unread POST, which may be any API's, only under
	// one of OAuth's own names in any spelling (accessToken, refresh-token).
	if m.grant && nonStringToken(body) ||
		(m.secret || givesTokenType(body)) && heldToken(body, anyTokenName) ||
		m.unread && heldToken(body, oauthTokenName) {
		return fmt.Errorf("%w: %s", errTokenSub, nonStringWhy)
	}
	if !m.grant {
		// Shaped as a token response: token_type beside access_token in some object, at any depth
		// (Slack's user token is under authed_user). In reply to an unread POST or a request
		// carrying a secret: any token field.
		// Or a token_type anywhere beside any token field (camelCase accessToken, a token_type above
		// the object holding the token).
		shaped := tokens["token_type"] != "" || (len(tokenPaths(tokens)) > 0 && givesTokenType(body))
		if m.unread || m.secret {
			shaped = len(tokenPaths(tokens)) > 0
		}
		if !shaped {
			if m.secret && namesTokenType(body) {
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
	return p.substituteBody(resp, c, raw, body, tokens, form)
}

// responseTokens reads a token response's token fields (tokenFields, matched under case folding as
// Go's encoding/json matches them; non-empty strings), keyed by their path, each key escaped
// ("access_token", "authed_user.access_token", "tokens.0.id_token", `a\.b.access_token` for a key "a.b"; the leaf
// always the field's own name). body is read as JSON when it decodes to an object or an array, as a
// form otherwise; a body that isn't JSON-typed is read both ways (a client may follow its
// Content-Type or its look), and conflict is true when each reading finds tokens. form says which
// reading the fields came from. "token_type" is set, to the first one found, when some object (or
// the form) has a token_type beside an access_token: the response is shaped as a token response.
func responseTokens(ct string, body []byte) (fields map[string]string, form, conflict bool) {
	fromJSON := map[string]string{}
	doc := jsonDoc(body)
	if doc != nil {
		walkTokens(doc, nil, fromJSON)
	}
	if jsonType(ct) && doc != nil {
		return fromJSON, false, false
	}
	// A JSON-typed body that isn't a JSON document (a form typed as JSON) is read as a form too: a
	// client may follow its look.
	fromForm := map[string]string{}
	vals := query.LenientForm(string(body))
	tt := ""
	for k, vs := range vals {
		f := tokenField(k)
		if f == "" || len(vs) == 0 || vs[0] == "" {
			continue
		}
		if f == "token_type" {
			tt = vs[0]
			continue
		}
		if !standardToken(f) && len(vs[0]) < redact.MinLen {
			continue // a short value under another name: not a secret (a cursor, a flag)
		}
		fromForm[tokenPath([]string{f})] = vs[0]
	}
	if fromForm["access_token"] != "" && tt != "" {
		fromForm["token_type"] = tt
	}
	switch j, f := len(tokenPaths(fromJSON)) > 0, len(tokenPaths(fromForm)) > 0; {
	case j && f:
		return nil, false, true
	case j:
		return fromJSON, false, false
	}
	return fromForm, true, false
}

// walkTokens adds v's token fields at any depth to fields, under the path segs.
func walkTokens(v any, segs []string, fields map[string]string) {
	switch x := v.(type) {
	case map[string]any:
		var at, tt string
		for k, e := range x {
			field := tokenField(k)
			if s, ok := e.(string); ok && s != "" && field != "" && field != "token_type" && (standardToken(field) || len(s) >= redact.MinLen) {
				fields[tokenPath(append(segs, field))] = s
				if field == "access_token" {
					at = s
				}
				continue
			}
			if s, ok := e.(string); ok && field == "token_type" {
				tt = s
			}
			walkTokens(e, append(append([]string(nil), segs...), k), fields)
		}
		if at != "" && tt != "" && fields["token_type"] == "" {
			fields["token_type"] = tt
		}
	case []any:
		for i, e := range x {
			walkTokens(e, append(append([]string(nil), segs...), strconv.Itoa(i)), fields)
		}
	}
}

// tokenField is the token field (or "token_type") a key names: one of tokenFields or token_type
// under case folding, as Go's encoding/json reads a struct's fields (the field's own name); or,
// lowercased, any other name ending in "token", "jwt" or "token_secret" once case (Unicode's
// folding, so "ſ" is "s" and the Kelvin sign "k"), "_" and "-" are dropped (session_token,
// bot_access_token, accessToken, oauth_token_secret). "" for any other key.
func tokenField(k string) string {
	for _, f := range append([]string{"token_type"}, tokenFields...) {
		if strings.EqualFold(k, f) {
			return f
		}
	}
	n := query.FoldKey(strings.NewReplacer("_", "", "-", "").Replace(k))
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

// ambiguousWhy is why a response ambiguousTokens finds is refused.
const ambiguousWhy = "a token response a client could read two ways (a key given twice)"

// ambiguousTokens reports whether a response read for tokens could be read two ways by a client,
// which the decoded readings (responseTokens) can't see: a JSON document (one that starts as an
// object or an array, or is JSON-typed) naming a token field or token_type at any depth whose
// keys repeat in some object under case folding (an exact repeat, two keys a case-insensitive
// binder takes for one, a parent given twice hiding a token, its case-folded twin too), or whose
// keys can't all be read (trailing text after the document, which a streaming reader stops
// before); or, for a body that isn't JSON-typed or isn't a document, a token field or token_type a
// lenient form reader sees twice. A document naming no token field passes whatever its keys.
func ambiguousTokens(ct string, body []byte) bool {
	t := tokenText(body)
	if jsonType(ct) || (len(t) > 0 && (t[0] == '{' || t[0] == '[')) {
		named, repeated := false, false
		readable := query.ObjectKeys(t, func(_ int, keys []string) bool {
			seen := make(map[string]bool, len(keys))
			for _, k := range keys {
				if tokenField(k) != "" {
					named = true
				}
				f := query.FoldKey(k)
				repeated = repeated || seen[f]
				seen[f] = true
			}
			return true
		})
		if named && (repeated || !readable) {
			return true
		}
	}
	// A form reader reads a body that isn't JSON-typed, and one typed as JSON that isn't a document
	// (responseTokens' readings).
	return (!jsonType(ct) || jsonDoc(body) == nil) && repeatedTokenField(body, true)
}

// jsonDoc is body decoded when it's a JSON object or array, else nil. Numbers are json.Numbers:
// one too large for a float64 (1e400), which every client reads, doesn't make the document
// unreadable.
func jsonDoc(body []byte) any {
	if !json.Valid(body) {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var v any
	if dec.Decode(&v) != nil {
		return nil
	}
	switch v.(type) {
	case map[string]any, []any:
		return v
	}
	return nil
}

// standardToken reports whether a token field is one of tokenFields (OAuth's own names), whose
// values are always substituted, however short.
func standardToken(f string) bool { return slices.Contains(tokenFields, f) }

// namesTokenType reports whether a response names a token_type (any case, any depth of JSON, or
// a form's key): it says it's a token response.
func namesTokenType(body []byte) bool {
	found := false
	if json.Valid(body) {
		query.ObjectKeys(body, func(_ int, keys []string) bool {
			for _, k := range keys {
				if tokenField(k) == "token_type" {
					found = true
					return false
				}
			}
			return true
		})
		return found
	}
	for k := range query.LenientForm(string(body)) {
		if tokenField(k) == "token_type" {
			return true
		}
	}
	return false
}

// givesTokenType reports whether a response gives a token_type a non-empty string value, anywhere
// (any case, any depth of JSON, or a form's key): with a token field anywhere, it's shaped as a
// token response.
func givesTokenType(body []byte) bool {
	if doc := jsonDoc(body); doc != nil {
		var walk func(any) bool
		walk = func(v any) bool {
			switch x := v.(type) {
			case map[string]any:
				for k, e := range x {
					if s, ok := e.(string); ok && s != "" && tokenField(k) == "token_type" {
						return true
					}
					if walk(e) {
						return true
					}
				}
			case []any:
				for _, e := range x {
					if walk(e) {
						return true
					}
				}
			}
			return false
		}
		return walk(doc)
	}
	for k, vs := range query.LenientForm(string(body)) {
		if tokenField(k) == "token_type" && len(vs) > 0 && vs[0] != "" {
			return true
		}
	}
	return false
}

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
	return bytes.TrimSpace(bytes.TrimPrefix(bytes.TrimSpace(b), []byte("\xEF\xBB\xBF")))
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
	raw, err := io.ReadAll(io.LimitReader(resp.Body, tokenLimit+1))
	rest := resp.Body
	resp.Body = struct {
		io.Reader
		io.Closer
	}{io.MultiReader(bytes.NewReader(raw), rest), rest}
	if err != nil || len(raw) > tokenLimit {
		rest.Close()
		return fmt.Errorf("%w: several Content-Types on a response the proxy can't read whole", errTokenSub)
	}
	body, ok := decodeHeader(resp.Header, raw, tokenLimit)
	if !ok {
		body = raw
	}
	body = tokenText(body)
	if ambiguousTokens("", body) {
		rest.Close()
		return fmt.Errorf("%w: several Content-Types on %s", errTokenSub, ambiguousWhy)
	}
	asJSON, _, _ := responseTokens("application/json", body)
	asForm, _, _ := responseTokens("application/x-www-form-urlencoded", body)
	named := len(tokenPaths(asJSON)) > 0 || len(tokenPaths(asForm)) > 0
	for _, k := range []string{"ACCESS_TOKEN", "REFRESH_TOKEN", "ID_TOKEN"} {
		named = named || bytes.Contains(bytes.ToUpper(body), []byte(k))
	}
	for _, f := range tokenFields {
		named = named || bytes.Contains(body, []byte(f)) || bytes.Contains(raw, []byte(f))
	}
	// A token field holding what could be a token (heldToken), as the response with one
	// Content-Type is read: under OAuth's own names in any spelling, and under any token name
	// beside a token_type.
	named = named || heldToken(body, oauthTokenName) || givesTokenType(body) && heldToken(body, anyTokenName)
	// And one that starts as JSON the proxy can't read whole (cut short) naming a token.
	named = named || unreadableNamingToken(body)
	if named {
		rest.Close()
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

// substituteBody is substituteTokens once the response is read: raw as it came, body decoded,
// tokens and form as responseTokens read them.
func (p *Proxy) substituteBody(resp *http.Response, c *cred, raw, body []byte, tokens map[string]string, form bool) error {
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
	if repeatedTokenField(body, form) {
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
	nb, ok := rewriteTokens(body, form, pairs)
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

// repeatedTokenField reports whether a token response gives a field twice: any key of a JSON
// object at any depth, or a form's token field (read as query.LenientForm does).
func repeatedTokenField(body []byte, form bool) bool {
	if form {
		seen := map[string]int{}
		for k, vs := range query.LenientForm(string(body)) {
			if f := tokenField(k); f != "" {
				seen[f] += len(vs)
				if seen[f] > 1 {
					return true
				}
			}
		}
		return false
	}
	// A JSON object repeating any key, at any depth: a client may read either value, and a parent
	// given twice hides one of its children's tokens from responseTokens. So does one with two keys
	// a case-insensitive reader (Go's encoding/json) takes for one token field or token_type, and a
	// document the key reader can't read.
	if query.DuplicateKeys(body) {
		return true
	}
	folded := false
	readable := query.ObjectKeys(body, func(_ int, keys []string) bool {
		seen := map[string]bool{}
		for _, k := range keys {
			if f := tokenField(k); f != "" {
				if seen[f] {
					folded = true
					return false
				}
				seen[f] = true
			}
		}
		return true
	})
	return folded || !readable
}

// rewriteTokens replaces the real tokens in a token response (pairs: real → substitute). A form's
// token fields are rewritten as parsed, so a token is replaced however the server escaped it
// (lowercase "%2f"), and every other textual spelling of a real token in it is replaced too. A
// JSON document is decoded, substituted and encoded again (canonicalJSONTokens): every escape
// ("\/", "\u0061") is read as a client reads it. ok is false when a real token can still be read
// from the result, decoded as the agent's client would decode it: the caller fails closed.
func rewriteTokens(body []byte, form bool, pairs [][2]string) (string, bool) {
	subs := map[string]string{}
	for _, p := range pairs {
		subs[p[0]] = p[1]
	}
	var out string
	if form {
		// Pairs split at "&" and ";", each escape decoded that can be, as query.LenientForm reads
		// them (responseTokens): a token field any client could read is rewritten.
		text := string(body)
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
		rewritten, ok := canonicalJSONTokens(body, subs, rawReplacer(pairs))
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
// first). false when body isn't one JSON object or array, has text after it, nests deeper than
// maxJSONDepth, or an object gives a key twice (exactly, or as one token field under case
// folding): a client may read either.
func canonicalJSONTokens(body []byte, subs map[string]string, rr *strings.Replacer) (string, bool) {
	t := bytes.TrimSpace(body)
	if len(t) == 0 || (t[0] != '{' && t[0] != '[') {
		return "", false
	}
	dec := json.NewDecoder(bytes.NewReader(t))
	dec.UseNumber()
	v, ok := decodeJSON(dec, 0)
	if !ok {
		return "", false
	}
	if _, err := dec.Token(); err != io.EOF {
		return "", false
	}
	var b bytes.Buffer
	encodeJSON(&b, v, subs, rr)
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

// decodeJSON reads one JSON value from dec (UseNumber set): a jsonObject, a []any, a string, a
// json.Number, a bool or nil.
func decodeJSON(dec *json.Decoder, depth int) (any, bool) {
	tok, err := dec.Token()
	if err != nil {
		return nil, false
	}
	d, ok := tok.(json.Delim)
	if !ok {
		return tok, true
	}
	if depth >= maxJSONDepth {
		return nil, false
	}
	switch d {
	case '[':
		arr := []any{}
		for dec.More() {
			v, ok := decodeJSON(dec, depth+1)
			if !ok {
				return nil, false
			}
			arr = append(arr, v)
		}
		if end, err := dec.Token(); err != nil || end != json.Delim(']') {
			return nil, false
		}
		return arr, true
	case '{':
		obj := jsonObject{}
		keys, fields := map[string]bool{}, map[string]bool{}
		for dec.More() {
			kt, err := dec.Token()
			k, isKey := kt.(string)
			if err != nil || !isKey || keys[k] {
				return nil, false
			}
			keys[k] = true
			if f := tokenField(k); f != "" {
				if fields[f] {
					return nil, false // two keys a case-insensitive reader takes for one token field
				}
				fields[f] = true
			}
			v, ok := decodeJSON(dec, depth+1)
			if !ok {
				return nil, false
			}
			obj = append(obj, jsonMember{k, v})
		}
		if end, err := dec.Token(); err != nil || end != json.Delim('}') {
			return nil, false
		}
		return obj, true
	}
	return nil, false
}

// encodeJSON writes v (decodeJSON's) compactly, substituting as canonicalJSONTokens says.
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
