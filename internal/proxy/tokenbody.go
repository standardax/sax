// A token response read once: the decodes every token policy decides on, and the facts it reads from them.

package proxy

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/standardax/sax/internal/query"
	"github.com/standardax/sax/internal/redact"
)

// tokenBody is a token response's text (tokenText) read once: as one JSON document, as every JSON
// document in it, by its objects' keys and as a lenient form, each reading kept, so each policy
// (substituteTokens, substituteErrorTokens, sniffTokens, severalTypes) decides on the same facts.
type tokenBody struct {
	text []byte
	// valid is json.Valid(text); doc is text as one JSON object or array (members in order, every
	// repeated key kept), nil when it isn't one; docs are the complete JSON documents in text, read
	// until one can't be (JSON lines; text after one); deep says doc nests maxJSONDepth deep or more.
	valid bool
	doc   any
	docs  []any
	deep  bool
	// container says some document in docs is an object or an array; tail is the text from where
	// the reading of every document stopped, surrounding whitespace dropped.
	container bool
	tail      []byte
	keys      jsonKeys
	// lenient is text read as a form, once form has read it.
	lenient *formFacts
}

// formFacts are a token response read as a form (query.LenientForm): its token fields (as tokens
// reads them), whether it gives a token field or token_type twice, and whether it names a
// token_type, and gives one a non-empty value.
type formFacts struct {
	fields                       map[string]string
	repeat, namesType, givesType bool
}

// jsonKeys are what one query.ObjectKeys pass reads of a text: whether it read every key (one
// document, whole), some key names a token field or token_type (tokenField) or token_type itself,
// and some object repeats a key exactly, under query.FoldKey, or as one token field.
type jsonKeys struct {
	read                                   bool
	namesToken, namesType                  bool
	exactRepeat, foldedRepeat, fieldRepeat bool
}

func readKeys(t []byte) (k jsonKeys) {
	k.read = query.ObjectKeys(t, func(_ int, keys []string) bool {
		exact, folded, fields := map[string]bool{}, map[string]bool{}, map[string]bool{}
		for _, key := range keys {
			f, fk := tokenField(key), query.FoldKey(key)
			k.namesToken = k.namesToken || f != ""
			k.namesType = k.namesType || f == "token_type"
			k.exactRepeat = k.exactRepeat || exact[key]
			k.foldedRepeat = k.foldedRepeat || folded[fk]
			k.fieldRepeat = k.fieldRepeat || f != "" && fields[f]
			exact[key], folded[fk], fields[f] = true, true, true
		}
		return true
	})
	return k
}

// inspectTokenBody reads a decoded token response, once tokenText drops what surrounds it.
func inspectTokenBody(body []byte) *tokenBody {
	t := tokenText(body)
	tb := &tokenBody{text: t, valid: json.Valid(t)}
	dec := json.NewDecoder(bytes.NewReader(t))
	dec.UseNumber()
	for {
		off, depth := dec.InputOffset(), 0
		v, ok := decodeOrdered(dec, 0, &depth)
		if !ok {
			tb.tail = bytes.TrimSpace(t[off:])
			break
		}
		tb.docs = append(tb.docs, v)
		switch v.(type) {
		case jsonObject, []any:
			tb.container = true
			if tb.valid {
				tb.doc, tb.deep = v, depth >= maxJSONDepth
			}
		}
	}
	tb.keys = readKeys(t)
	return tb
}

// decodeOrdered reads one JSON value from dec (UseNumber set): a jsonObject (every member, in order,
// a repeated key too), a []any, a string, a json.Number, a bool or nil. *deepest is the deepest
// array or object's depth (the top's is 0).
func decodeOrdered(dec *json.Decoder, depth int, deepest *int) (any, bool) {
	tok, err := dec.Token()
	if err != nil {
		return nil, false
	}
	d, ok := tok.(json.Delim)
	if !ok {
		return tok, true
	}
	if depth >= 10000 {
		return nil, false // the decoder refuses deeper itself (encoding/json's limit); this keeps the recursion bounded whatever it does
	}
	*deepest = max(*deepest, depth)
	var obj jsonObject
	arr := []any{}
	for dec.More() {
		var k string
		if d == '{' {
			kt, err := dec.Token()
			if k, ok = kt.(string); err != nil || !ok {
				return nil, false
			}
		}
		v, ok := decodeOrdered(dec, depth+1, deepest)
		if !ok {
			return nil, false
		}
		if d == '{' {
			obj = append(obj, jsonMember{k, v})
		} else {
			arr = append(arr, v)
		}
	}
	if _, err := dec.Token(); err != nil { // the closing delimiter: the decoder checks it matches
		return nil, false
	}
	if d == '{' {
		return append(jsonObject{}, obj...), true
	}
	return arr, true
}

// kept are an object's members as a decoded map keeps them: a key given twice only at its last.
func (o jsonObject) kept() []jsonMember {
	last := make(map[string]int, len(o))
	for i, m := range o {
		last[m.key] = i
	}
	var out []jsonMember
	for i, m := range o {
		if last[m.key] == i {
			out = append(out, m)
		}
	}
	return out
}

// eachObject calls f with every object in v at any depth, its members as kept, under segs, its
// path's segments (an array element's its index), shared down the walk: f copies what it keeps (a
// copy per level would make a deep document's walk quadratic). f returns true to stop. It reports
// whether f did.
func eachObject(v any, segs []string, f func(segs []string, members []jsonMember) bool) bool {
	switch x := v.(type) {
	case jsonObject:
		ms := x.kept()
		if f(segs, ms) {
			return true
		}
		for _, m := range ms {
			if eachObject(m.val, append(segs, m.key), f) {
				return true
			}
		}
	case []any:
		for i, e := range x {
			if eachObject(e, append(segs, strconv.Itoa(i)), f) {
				return true
			}
		}
	}
	return false
}

// anyMember reports whether some member of some object in v, as kept, satisfies f.
func anyMember(v any, f func(k string, e any) bool) bool {
	return eachObject(v, nil, func(_ []string, ms []jsonMember) bool {
		for _, m := range ms {
			if f(m.key, m.val) {
				return true
			}
		}
		return false
	})
}

// tokens reads a token response's token fields (tokenFields, matched under case folding as Go's
// encoding/json matches them; non-empty strings), keyed by their path, each key escaped
// ("access_token", "authed_user.access_token", "tokens.0.id_token", `a\.b.access_token` for a key
// "a.b"; the leaf always the field's own name). The text is read as JSON when it's a document, as a
// form otherwise; one that isn't JSON-typed is read both ways (a client may follow its Content-Type
// or its look), and conflict is true when each reading finds tokens. form says which reading the
// fields came from. "token_type" is set when some object (or the form) has a token_type beside an
// access_token: the response is shaped as a token response.
func (tb *tokenBody) tokens(ct string) (fields map[string]string, form, conflict bool) {
	fromJSON := map[string]string{}
	eachObject(tb.doc, nil, func(segs []string, ms []jsonMember) bool {
		var at, tt string
		for _, m := range ms {
			field := tokenField(m.key)
			s, isString := m.val.(string)
			switch {
			case isString && s != "" && field != "" && field != "token_type" && (standardToken(field) || len(s) >= redact.MinLen):
				fromJSON[tokenPath(append(segs[:len(segs):len(segs)], field))] = s
				if field == "access_token" {
					at = s
				}
			case isString && field == "token_type":
				tt = s
			}
		}
		if at != "" && tt != "" && fromJSON["token_type"] == "" {
			fromJSON["token_type"] = tt
		}
		return false
	})
	if jsonType(ct) && tb.doc != nil {
		return fromJSON, false, false
	}
	// A JSON-typed body that isn't a JSON document (a form typed as JSON) is read as a form too: a
	// client may follow its look.
	fromForm := maps.Clone(tb.form().fields) // the caller may change it
	switch j, f := len(tokenPaths(fromJSON)) > 0, len(tokenPaths(fromForm)) > 0; {
	case j && f:
		return nil, false, true
	case j:
		return fromJSON, false, false
	}
	return fromForm, true, false
}

// unreadableNamingToken reports whether the text starts as JSON but isn't exactly one document
// (json.Valid), and names a token (names, given the text). It starts as JSON when some document in it
// is an object or an array (JSON lines, whatever the first is: `123` then an object), or the reading
// of every document stops at a "{", a "[" or a byte order mark (cut short, a second mark, a document
// past the decoder's depth after a scalar). Text that only starts with scalars ("401 Unauthorized:
// invalid token", a form whose first key is a number) isn't JSON. The careful paths name a token as
// a key does (namesTokenKey), unless the text's first byte (byte order marks and spaces aside) is
// "{" or "[": that text names one anywhere (namesToken), as several Content-Types' does.
func (tb *tokenBody) unreadableNamingToken(names func(string) bool) bool {
	t := tb.tail
	startsJSON := len(t) > 0 && (t[0] == '{' || t[0] == '[') || bytes.HasPrefix(t, utf8BOM)
	if tb.valid || !tb.container && !startsJSON {
		return false
	}
	if first := bytes.TrimLeft(tb.text, " \t\r\n\v\f\xEF\xBB\xBF"); len(first) > 0 && (first[0] == '{' || first[0] == '[') {
		names = namesToken
	}
	return names(string(tb.text))
}

// namesToken reports whether s names a token anywhere, values included: one of the names tokenField
// reads (a token field or token_type), once case is folded and "_" and "-" are dropped, or a "\u"
// escape, which could spell one.
func namesToken(s string) bool {
	if strings.Contains(s, `\u`) {
		return true
	}
	n := foldName(s)
	return slices.ContainsFunc(foldedTokenSuffixes, func(f string) bool { return strings.Contains(n, f) })
}

// mayNameToken is namesTokenKey's cheap first test, which reads s once and allocates nothing: s,
// raw or with its escapes decoded (as namesTokenKey reads it), could hold a letter every token's
// name has once folded ("k" or "w" in either case, or the Kelvin sign) or a "\" (a "\u" escape).
// It's true on such a byte, an escape decoding to one, or the Kelvin sign's first byte before its
// second or an escape. Without one, nothing in s names a token, and the costlier test is skipped.
func mayNameToken(s string) bool {
	if !strings.ContainsAny(s, `kKwW\%`) && strings.IndexByte(s, 0xE2) < 0 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '%' && i+2 < len(s) && isHexDigit(s[i+1]) && isHexDigit(s[i+2]) {
			c = hexValue(s[i+1])<<4 | hexValue(s[i+2])
			i += 2
		}
		switch c {
		case 'k', 'K', 'w', 'W', '\\':
			return true
		case 0xE2: // the Kelvin sign is E2 84 AA
			if i+1 < len(s) && (s[i+1] == 0x84 || s[i+1] == '%') {
				return true
			}
		}
	}
	return false
}

func isHexDigit(c byte) bool {
	return '0' <= c && c <= '9' || 'a' <= c && c <= 'f' || 'A' <= c && c <= 'F'
}

func hexValue(c byte) byte {
	switch {
	case c <= '9':
		return c - '0'
	case c >= 'a':
		return c - 'a' + 10
	}
	return c - 'A' + 10
}

// leftoverNamesToken reports whether text the careful paths would hand the agent, outside the token
// fields they substitute (tokens, as tb.tokens read them; form, which reading), still names a token
// as a key (namesTokenKey): a second token there would reach the agent raw. A JSON document read as
// JSON has none: every key in it is read. Any other text is read in pieces as query.LenientPieces
// splits a form (at "&" and ";"): a piece whose key is a token field (or token_type) leaves its value, unless it's a value
// about to be substituted that holds nothing a single token doesn't (no line break, space, quote,
// brace or comma), or a blank one (an empty field) unless a bare value follows its "&" or ";" (no
// "key=" pair: startsPair), which fails closed; any other piece is left whole.
func (tb *tokenBody) leftoverNamesToken(tokens map[string]string, form bool) bool {
	paths := tokenPaths(tokens)
	text := string(tb.text)
	if tb.doc != nil && !(form && len(paths) > 0) || !mayNameToken(text) {
		return false
	}
	substituted := map[string]bool{}
	for _, p := range paths {
		substituted[tokens[p]] = true
	}
	for text != "" {
		part := text
		if n := strings.IndexAny(text, "&;"); n >= 0 {
			part, text = text[:n], text[n+1:]
		} else {
			text = ""
		}
		if !mayNameToken(part) {
			continue // no token field's name, nor one used as a key
		}
		left := part
		if k, v, ok := strings.Cut(part, "="); ok && tokenField(query.LenientUnescape(k)) != "" {
			if namesTokenKey(k) {
				return true // a key ending in a token's name holding another before it: `{"refresh_token":"…"} x_token=`
			}
			if strings.Trim(query.LenientUnescape(v), " \t\r\n\v\f") == "" {
				if text != "" && !startsPair(text) {
					return true // a blank value before a bare one, which a reader could take as its value: `x_token= &…`
				}
				continue // an empty field: `refresh_token=&token_type=bearer`
			}
			left = v
			if d := query.LenientUnescape(v); substituted[d] && !strings.ContainsAny(d, "\r\n\v\f\"'{[ \t,") {
				continue
			}
		}
		if namesTokenKey(left) {
			return true
		}
	}
	return false
}

// startsPair reports whether text starts a "key=" pair: a key without spacing or a separator before
// the first "=" of its piece (the text before an "&" or ";").
func startsPair(text string) bool {
	for i := 0; i < len(text); i++ {
		switch c := text[i]; {
		case c == '=':
			return i > 0
		case c == '&' || c == ';' || keyBytes[c] == keySpaceByte:
			return false
		}
	}
	return false
}

// namesTokenKey reports whether s, raw or with its escapes decoded once (query.LenientUnescape), uses
// a token's name as a key: before "=" or a quoted ":" (the name read back to a separator, spacing
// ("+" included, which decodes to a space) and a closing quote, and any "\" before it, skipped:
// `refresh_token = `, `"refresh_token" :`, `\"refresh_token\":`), as keyNamesToken reads it. Prose
// that only mentions a token ("invalid token") doesn't.
func namesTokenKey(s string) bool {
	if !mayNameToken(s) {
		return false
	}
	return keyedToken(s) || strings.Contains(s, "%") && keyedToken(query.LenientUnescape(s))
}

func keyedToken(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] != '=' && s[i] != ':' {
			continue
		}
		j := i
		for j > 0 && keyBytes[s[j-1]] == keySpaceByte {
			j--
		}
		quoted := j > 0 && (s[j-1] == '"' || s[j-1] == '\'')
		if quoted {
			for j--; j > 0 && s[j-1] == '\\'; j-- {
			}
		} else if s[i] == ':' {
			continue
		}
		end, may := j, false
		for ; j > 0 && keyBytes[s[j-1]] != keySpaceByte && keyBytes[s[j-1]] != keySeparatorByte; j-- {
			may = may || keyBytes[s[j-1]] == keyRootByte
		}
		if may && keyNamesToken(s[j:end]) {
			return true
		}
	}
	return false
}

// keyNamesToken reports whether a key keyedToken read names a token: it holds a "\u" escape, or one
// of its segments between "[" and "]" (`data[refresh_token]`, `refresh_token[]`) is a name
// anyTokenName reads.
func keyNamesToken(key string) bool {
	if strings.Contains(key, `\u`) {
		return true
	}
	for key != "" {
		seg := key
		if n := strings.IndexAny(key, "[]"); n >= 0 {
			seg, key = key[:n], key[n+1:]
		} else {
			key = ""
		}
		if seg != "" && anyTokenName(seg) {
			return true
		}
	}
	return false
}

// keyBytes sorts the bytes keyedToken reads back from "=" or ":": the spacing it skips ("+" too,
// which a form decodes to a space), the separators that end the key it reads ("\" isn't one, so a
// "\u" escape stays in the key, nor are "[" and "]", which keyNamesToken reads), and those without
// which keyNamesToken finds no token's name in a key.
var keyBytes = func() (b [256]byte) {
	for _, c := range []byte(" \t\r\n\v\f+") {
		b[c] = keySpaceByte
	}
	for _, c := range []byte("\"'{}(),&;=:<>?/") {
		b[c] = keySeparatorByte
	}
	for _, c := range []byte("kKwW\\\xE2") {
		b[c] = keyRootByte
	}
	return b
}()

const (
	keySpaceByte = 1 + iota
	keySeparatorByte
	keyRootByte
)

// ambiguous reports whether a token response could be read two ways by a client, which the decoded
// readings (tokens) can't see: a JSON document (one that starts as an object or an array, or is
// JSON-typed) naming a token field or token_type at any
// depth whose keys repeat in some object under case folding (an exact repeat, two keys a
// case-insensitive binder takes for one, a parent given twice hiding a token, its case-folded twin
// too), or whose keys can't all be read (text after the document, which a streaming reader stops
// before); or, for a body that isn't JSON-typed or isn't a document, a token field or token_type a
// lenient form reader sees twice. A document naming no token field passes whatever its keys.
func (tb *tokenBody) ambiguous(ct string) bool {
	t, k := tb.text, tb.keys
	if again := tokenText(t); len(again) != len(t) {
		for len(again) != len(t) { // a second byte order mark, and any after it, dropped too
			t, again = again, tokenText(again)
		}
		k = readKeys(t)
	}
	if (jsonType(ct) || len(t) > 0 && (t[0] == '{' || t[0] == '[')) && k.namesToken && (k.foldedRepeat || !k.read) {
		return true
	}
	return (!jsonType(ct) || tb.doc == nil) && tb.form().repeat
}

// repeated reports whether a token response gives a field twice: read as a form, a token field (as
// query.LenientForm reads it); as JSON, any key of an object at any depth (a client may read either
// value, and a parent given twice hides one of its children's tokens), two keys a case-insensitive
// reader (Go's encoding/json) takes for one token field or token_type, or keys it can't all read.
func (tb *tokenBody) repeated(form bool) bool {
	if form {
		return tb.form().repeat
	}
	return tb.keys.exactRepeat || tb.keys.fieldRepeat || !tb.keys.read
}

// form reads the text as a form, on first use (a JSON document typed as JSON is never read as one).
func (tb *tokenBody) form() *formFacts {
	if tb.lenient != nil {
		return tb.lenient
	}
	ff := &formFacts{fields: map[string]string{}}
	seen, tt := map[string]int{}, ""
	for k, vs := range query.LenientForm(string(tb.text)) {
		f := tokenField(k)
		if f == "" {
			continue
		}
		seen[f] += len(vs)
		ff.repeat = ff.repeat || seen[f] > 1
		ff.namesType = ff.namesType || f == "token_type"
		switch {
		case len(vs) == 0 || vs[0] == "":
		case f == "token_type":
			tt, ff.givesType = vs[0], true
		case standardToken(f) || len(vs[0]) >= redact.MinLen: // a short value under another name: not a secret (a cursor, a flag)
			ff.fields[tokenPath([]string{f})] = vs[0]
		}
	}
	if ff.fields["access_token"] != "" && tt != "" {
		ff.fields["token_type"] = tt
	}
	tb.lenient = ff
	return ff
}

// nonString reports whether the JSON document has a token field (tokenField, token_type aside), at
// any depth, whose value is neither a string nor null: the proxy substitutes strings, and a real
// token inside the value would reach the agent.
func (tb *tokenBody) nonString() bool {
	return anyMember(tb.doc, func(k string, e any) bool {
		switch e.(type) {
		case string, nil:
			return false
		}
		return anyTokenName(k)
	})
}

// held reports whether some JSON document in the text (JSON lines and text after one read through)
// has a token field (named, by its name) whose value isn't a string or null and holds what could be
// a token: a string or a number at least redact.MinLen characters long, at any depth inside it. A
// bool, a short number or an object of short values ({"has_refresh_token": true},
// {"next_page_token": 2}) holds none.
func (tb *tokenBody) held(named func(k string) bool) bool {
	var holds func(v any) bool
	holds = func(v any) bool {
		switch x := v.(type) {
		case string:
			return len(x) >= redact.MinLen
		case json.Number:
			return len(x) >= redact.MinLen
		case jsonObject:
			for _, m := range x.kept() {
				if holds(m.val) {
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
	for _, d := range tb.docs {
		if anyMember(d, func(k string, e any) bool {
			_, isString := e.(string)
			return !isString && e != nil && named(k) && holds(e)
		}) {
			return true
		}
	}
	return false
}

// namesTokenType reports whether the response names a token_type (any case, any depth of JSON, or a
// form's key): it says it's a token response.
func (tb *tokenBody) namesTokenType() bool {
	if tb.valid {
		return tb.keys.namesType
	}
	return tb.form().namesType
}

// givesTokenType reports whether the response gives a token_type a non-empty string value,
// anywhere (any case, any depth of JSON, or a form's key): with a token field anywhere, it's shaped
// as a token response.
func (tb *tokenBody) givesTokenType() bool {
	if tb.doc != nil {
		return anyMember(tb.doc, func(k string, e any) bool {
			s, ok := e.(string)
			return ok && s != "" && tokenField(k) == "token_type"
		})
	}
	return tb.form().givesType
}

// readTokenBody reads up to tokenLimit+1 bytes of a response's body. Within tokenLimit (over
// false) the body is closed and replaced by what was read; past it, by what was read followed by
// the rest, unread and still open. A read error closes the body.
func readTokenBody(resp *http.Response) (raw []byte, over bool, err error) {
	raw, err = io.ReadAll(io.LimitReader(resp.Body, tokenLimit+1))
	if err != nil {
		resp.Body.Close()
		return nil, false, err
	}
	if len(raw) > tokenLimit {
		resp.Body = struct {
			io.Reader
			io.Closer
		}{io.MultiReader(bytes.NewReader(raw), resp.Body), resp.Body}
		return raw, true, nil
	}
	resp.Body.Close()
	resp.Body = io.NopCloser(bytes.NewReader(raw))
	return raw, false, nil
}

// readTokens reads and decodes a response for the token readers (readTokenBody, decodeHeader) and
// inspects it. Strictly, a body it can't read whole (over tokenLimit, closed; an encoding it can't
// decode, or that decodes cut short or past tokenLimit) is refused; otherwise (plain sniffing) it
// returns a nil inspection and the body is left as it came. A read error is always refused.
func readTokens(resp *http.Response, strict bool) (raw []byte, tb *tokenBody, err error) {
	raw, over, err := readTokenBody(resp)
	if err != nil {
		return nil, nil, readErr(err)
	}
	if over {
		if !strict {
			return raw, nil, nil
		}
		resp.Body.Close()
		return nil, nil, fmt.Errorf("%w: response over %d bytes", errTokenSub, tokenLimit)
	}
	body, ok := decodeHeader(resp.Header, raw, tokenLimit)
	if !ok {
		if !strict {
			return raw, nil, nil
		}
		return nil, nil, fmt.Errorf("%w: an encoding the gateway can't read", errTokenSub)
	}
	return raw, inspectTokenBody(body), nil
}

// readErr is a token reader's error for a body it couldn't read.
func readErr(err error) error {
	return fmt.Errorf("%w: reading: %w: %v", errTokenSub, errUpstreamBody, err)
}
