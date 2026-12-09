package query

import (
	"bytes"
	"encoding/json"
	"io"
	"mime"
	"mime/multipart"
	"net/url"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Form bodies are read one way: ParseForm's, pairs split at "&" only. Readers of the body
// (guards, charges, grant detection) agree with each other and with any server only on a form
// every server splits and decodes the same way; FormProblem and KeyProblem find the ones
// they don't, which the proxy refuses where it reads form bodies (docs/internals/proxy.md).
// LenientForm is the reading that sees the most (pairs split at "&" and ";", every valid escape
// decoded): for finding grants and tokens, never for deciding a guard.

// FormText is the text of a body Parse reads as a form, in Parse's own order: a form Content-Type;
// else, unless the body is read as JSON, GraphQL or multipart, a body that sniffs as a form
// (LooksLikeForm). ok is false for any other body.
func FormText(b []byte, contentType string) (string, bool) {
	t := strings.TrimSpace(string(b))
	if t == "" {
		return "", false
	}
	mt, params, _ := mime.ParseMediaType(contentType)
	switch {
	case mt == "application/x-www-form-urlencoded":
		return string(b), true
	case strings.HasPrefix(mt, "multipart/"):
		if _, ok := parseMultipart(b, params["boundary"]); ok {
			return "", false
		}
	case mt == "application/graphql":
		return "", false
	}
	if json.Valid(b) {
		return "", false
	}
	if formRE.MatchString(t) {
		return t, true
	}
	return "", false
}

// FormProblem reports whether a body could be read as a form two ways (docs/internals/proxy.md,
// "Form bodies"):
//   - a non-empty Content-Type that doesn't parse ("application/x-www-form-urlencoded, text/plain",
//     "...; a=b=c"): servers split it differently (Rack at "," too), while the guards read no type;
//   - no Content-Type on a body holding "=" that isn't JSON or multipart and doesn't sniff as a
//     form here (a space in it): Rack reads a POST without one as a form;
//   - a form body (FormText) holding a literal ";" (some servers split pairs there, Go drops the
//     pair, most keep it in the value), a bad "%" escape (Go drops the pair, others keep it raw),
//     or bytes that aren't UTF-8 once decoded;
//   - a form Content-Type naming a charset that isn't UTF-8, or an ASCII-compatible single-byte one
//     with a body that's ASCII once decoded (where every server reads the same bytes).
func FormProblem(b []byte, contentType string) bool {
	body := strings.TrimSpace(string(b))
	if body == "" {
		return false
	}
	mt, params, err := mime.ParseMediaType(contentType)
	if err != nil {
		if strings.TrimSpace(contentType) != "" {
			return true
		}
		// No Content-Type.
		if !json.Valid(b) && strings.Contains(body, "=") && !formRE.MatchString(body) && !sniffsMultipart(b, body) {
			return true
		}
	}
	text, ok := FormText(b, contentType)
	if !ok {
		return false
	}
	decoded := LenientUnescape(text)
	if mt == "application/x-www-form-urlencoded" {
		switch cs := strings.ToLower(params["charset"]); {
		case cs == "" || utf8Names[cs]:
		case asciiCompatible[cs]:
			if !ascii(decoded) {
				return true // bytes a single-byte charset reads otherwise than UTF-8
			}
		default:
			return true
		}
	}
	return strings.Contains(text, ";") || badEscape(text) || !utf8.ValidString(decoded)
}

// NonUTF8Charset reports whether any of a request's Content-Type values names a charset other than
// UTF-8 (or doesn't parse and mentions one): a server may decode the body by it (Node's body-parser
// reads charset=utf-7, where "+AC8-" is "/"), while sax's readers read the bytes as UTF-8.
func NonUTF8Charset(contentTypes []string) bool {
	for _, ct := range contentTypes {
		_, params, err := mime.ParseMediaType(ct)
		if err != nil {
			if strings.Contains(strings.ToLower(ct), "charset") {
				return true
			}
			continue
		}
		cs := strings.ToLower(strings.TrimSpace(params["charset"]))
		if cs != "" && !utf8Names[cs] || cs == "" && strings.Contains(strings.ToLower(ct), "charset") {
			return true // another charset, or one spelled so it reads as none here (charset*=utf-7'')
		}
	}
	return false
}

// CharsetDiffers reports whether a server may read body otherwise than as UTF-8 by its
// Content-Type: one naming a charset other than UTF-8 (NonUTF8Charset), unless it's an
// ASCII-compatible single-byte one and the body is ASCII (Apache HttpClient sends ISO-8859-1), or
// a multipart body naming one for a field: a field part's Content-Type (busboy decodes a field by
// it) or a _charset_ field (RFC 7578 4.6, the default for parts without one). A multipart body that
// doesn't parse is left to Unstructured.
func CharsetDiffers(contentTypes []string, body []byte) bool {
	if headerCharsetDiffers(contentTypes, body) {
		return true
	}
	if len(contentTypes) == 0 {
		return false
	}
	mt, params, err := mime.ParseMediaType(contentTypes[0])
	if err != nil || !strings.HasPrefix(mt, "multipart/") || params["boundary"] == "" {
		return false
	}
	r := multipart.NewReader(bytes.NewReader(body), params["boundary"])
	for {
		p, err := r.NextPart()
		if err != nil {
			return false
		}
		if p.FileName() != "" {
			continue
		}
		data, err := io.ReadAll(p)
		if err != nil {
			return false
		}
		if headerCharsetDiffers(p.Header.Values("Content-Type"), data) {
			return true
		}
		if p.FormName() == "_charset_" {
			if cs := strings.ToLower(strings.TrimSpace(string(data))); !utf8Names[cs] && !(asciiCompatible[cs] && ascii(string(body))) {
				return true
			}
		}
	}
}

// headerCharsetDiffers reports whether Content-Type values name a charset other than UTF-8, unless
// an ASCII-compatible one on an ASCII body.
func headerCharsetDiffers(contentTypes []string, body []byte) bool {
	for _, ct := range contentTypes {
		if !NonUTF8Charset([]string{ct}) {
			continue
		}
		_, params, err := mime.ParseMediaType(ct)
		if err != nil || !asciiCompatible[strings.ToLower(strings.TrimSpace(params["charset"]))] || !ascii(string(body)) {
			return true
		}
	}
	return false
}

// utf8Names are the charset names servers read as UTF-8.
var utf8Names = map[string]bool{"utf-8": true, "utf8": true, "utf_8": true}

// asciiCompatible are single-byte charsets that read ASCII bytes as ASCII: a body that's ASCII once
// decoded reads the same under them as under UTF-8.
var asciiCompatible = map[string]bool{
	"us-ascii": true, "ascii": true, "ansi_x3.4-1968": true,
	"iso-8859-1": true, "iso_8859-1": true, "iso8859-1": true, "latin1": true, "l1": true,
	"iso-8859-15": true, "iso_8859-15": true, "latin9": true,
	"windows-1252": true, "cp1252": true,
}

// sniffsMultipart reports whether Parse reads an untyped body as multipart (it starts with a
// boundary line and parses).
func sniffsMultipart(b []byte, t string) bool {
	if !strings.HasPrefix(t, "--") {
		return false
	}
	line := t[2:]
	if i := strings.IndexAny(line, "\r\n"); i > 0 {
		_, ok := parseMultipart(b, strings.TrimSpace(line[:i]))
		return ok
	}
	return false
}

func ascii(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}

// badEscape reports whether s has a "%" not followed by two hex digits.
func badEscape(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] == '%' && (i+2 >= len(s) || !isHex(s[i+1]) || !isHex(s[i+2])) {
			return true
		}
	}
	return false
}

func isHex(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F'
}

// FormKeys are a body's field names as ParseForm and parseMultipart read them: a form's keys,
// decoded (kept as they came where they can't be), or a multipart body's part names. ok is false
// for any other body.
func FormKeys(b []byte, contentType string) (keys []string, ok bool) {
	if text, ok := FormText(b, contentType); ok {
		for _, pair := range strings.Split(text, "&") {
			if pair == "" {
				continue
			}
			k, _, _ := strings.Cut(pair, "=")
			if d, err := url.QueryUnescape(k); err == nil {
				k = d
			}
			keys = append(keys, k)
		}
		return keys, true
	}
	mt, params, _ := mime.ParseMediaType(contentType)
	if !strings.HasPrefix(mt, "multipart/") {
		return nil, false
	}
	names, ok := multipartNames(b, params["boundary"])
	return names, ok
}

// KeyProblem reports whether a body's field names (FormKeys) could name different fields to some
// server family than to ParseForm (docs/internals/proxy.md, "Form bodies"). named are the keys a
// reader on the host names (a body path's first key: PathKey; grant detection's grant_type);
// anyKey is a reader whose path could reach any key (a wildcard), for which every key is named.
//   - Bracket keys only some families read alike: a "[" or "]" that FormKey doesn't read as
//     brackets ("a[b", "a[b]x": PHP reads them otherwise), an index with a leading zero ("a[00]":
//     one index here, another key elsewhere), "[]" before another segment ("a[][k]": Rack merges
//     into the last element, PHP starts a new one), "[]" beside explicit indices under one parent
//     ("a[]=x&a[0]=y"), or more than 5 bracket segments (qs's depth).
//   - Two keys one family reads as one field, or as a field and its parent: the same field path
//     once each key's top name is normalized (case-folded, as ASP.NET reads keys: foldKey; leading
//     spaces dropped and ".", " " mapped to "_", as PHP does) and its brackets case-folded, from
//     different spellings, or one path a prefix of another ("a" and "a[]", "a[b]" and "a[b][c]").
//   - A name holding a control byte (PHP cuts a name at NUL).
//   - A named key given twice (not ending "[]"): servers take the first value, the last or all.
//   - A key that isn't a named key but that a family reads as one: case-folded (ASP.NET), PHP's
//     normalization, trimmed of spaces, or its part before the first "." (Spring, ASP.NET binding,
//     qs's allowDots).
func KeyProblem(keys []string, named map[string]bool, anyKey bool) bool {
	namedFold := map[string]string{}
	for n := range named {
		namedFold[foldKey(n)] = n
	}
	paths := map[string]string{} // normalized path → the raw key that gave it
	appends := map[string]bool{} // parents with a "[]" child
	indexed := map[string]bool{} // parents with an explicit index child
	for _, k := range keys {
		if controlByte(k) {
			return true // PHP cuts a name at NUL; a control byte reads differently somewhere
		}
		parts := FormKey(k)
		if len(parts) == 1 && strings.ContainsAny(k, "[]") {
			return true
		}
		if len(parts) > 6 {
			return true
		}
		top := parts[0]
		for _, cand := range []string{foldKey(top), foldKey(phpName(top)), foldKey(dotTop(top)), foldKey(strings.TrimSpace(top))} {
			if n, ok := namedFold[cand]; ok && n != top {
				return true
			}
		}
		norm := []string{foldKey(phpName(top))}
		for i, seg := range parts[1:] {
			if len(seg) > 1 && seg[0] == '0' && isDigits(seg) {
				return true
			}
			parent := strings.Join(norm, "\x00")
			if seg == "" {
				if i < len(parts)-2 {
					return true
				}
				appends[parent] = true
			} else if isDigits(seg) {
				indexed[parent] = true
			}
			if appends[parent] && indexed[parent] {
				return true
			}
			norm = append(norm, foldKey(seg))
		}
		path := strings.Join(norm, "\x00")
		if raw, ok := paths[path]; ok {
			if raw != k {
				return true
			}
			if !strings.HasSuffix(k, "[]") && (anyKey || named[top]) {
				return true
			}
		}
		paths[path] = k
	}
	for p := range paths {
		for i := 0; i < len(p); i++ {
			if p[i] == 0 {
				if _, ok := paths[p[:i]]; ok {
					return true
				}
			}
		}
	}
	return false
}

// FoldKey is foldKey, for readers outside this package (loose path matching, header names).
func FoldKey(s string) string { return foldKey(s) }

// foldKey is s under case folding, one form per class of names a case-insensitive reader takes for
// one: each rune its smallest case-folding equivalent (unicode.SimpleFold's orbit, so two names
// fold alike exactly when strings.EqualFold says so: "K" with the Kelvin sign, "s" with "ſ"), and
// the dotless "ı" and dotted "İ" as "i" too, as Java's equalsIgnoreCase reads them.
func foldKey(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r == 'ı' || r == 'İ' {
			r = 'i' // then folded as i is
		}
		min := r
		for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
			if f < min {
				min = f
			}
		}
		b.WriteRune(min)
	}
	return b.String()
}

// controlByte reports whether a name holds a byte below 0x20, or DEL.
func controlByte(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] == 0x7f {
			return true
		}
	}
	return false
}

// phpName is a top-level field name as PHP stores it: leading spaces dropped, ".", " " and an
// unmatched "[" mapped to "_".
func phpName(s string) string {
	s = strings.TrimLeft(s, " ")
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		switch c := s[i]; c {
		case '.', ' ', '[':
			b.WriteByte('_')
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}

// dotTop is a name's part before its first ".", as dotted-path binders read it.
func dotTop(s string) string {
	if i := strings.IndexByte(s, '.'); i > 0 {
		return s[:i]
	}
	return s
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// PathKey is the form key a body path starts at (its first segment's key), and ok false when the
// path starts at the root, a wildcard, a length or a selection: then it could reach any key.
func PathKey(path string) (key string, ok bool) {
	segs := ParsePath(path)
	if len(segs) == 0 || segs[0].Kind != SegKey {
		return "", false
	}
	return segs[0].Key, true
}

// LenientUnescape decodes s as form text the way the most lenient reader does: "+" is a space and
// every valid "%XX" escape is decoded, while a bad one stays as it came (url.QueryUnescape refuses
// the whole string for one).
func LenientUnescape(s string) string {
	if !strings.ContainsAny(s, "%+") {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c == '+':
			b.WriteByte(' ')
		case c == '%' && i+2 < len(s) && isHex(s[i+1]) && isHex(s[i+2]):
			b.WriteByte(unhex(s[i+1])<<4 | unhex(s[i+2]))
			i += 2
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}

func unhex(c byte) byte {
	switch {
	case c >= '0' && c <= '9':
		return c - '0'
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10
	}
	return c - 'A' + 10
}

// LenientPieces splits form text at "&" and ";", as the most lenient server does: each piece's
// start offset and text, empty pieces left out.
func LenientPieces(s string) (starts []int, pieces []string) {
	start := 0
	for i := 0; i <= len(s); i++ {
		if i == len(s) || s[i] == '&' || s[i] == ';' {
			if i > start {
				starts = append(starts, start)
				pieces = append(pieces, s[start:i])
			}
			start = i + 1
		}
	}
	return starts, pieces
}

// LenientForm reads a form as the most lenient server would: pairs split at "&" and ";"
// (LenientPieces), each key and value LenientUnescape'd. A grant_type or a token in any of them is
// seen.
func LenientForm(s string) url.Values {
	v := url.Values{}
	_, pieces := LenientPieces(s)
	for _, pair := range pieces {
		k, val, _ := strings.Cut(pair, "=")
		k = LenientUnescape(k)
		v[k] = append(v[k], LenientUnescape(val))
	}
	return v
}

// dispositionOK reports whether a part's Content-Disposition is absent, or parses and, as
// form-data, names its field.
func dispositionOK(cd string) bool {
	if cd == "" {
		return true
	}
	disp, params, err := mime.ParseMediaType(cd)
	if err != nil {
		return false
	}
	return disp != "form-data" || params["name"] != ""
}

// multipartNames are a multipart body's field names, in order, as parseMultipart reads them.
func multipartNames(b []byte, boundary string) ([]string, bool) {
	if _, ok := parseMultipart(b, boundary); !ok {
		return nil, false
	}
	r := multipart.NewReader(bytes.NewReader(b), boundary)
	var names []string
	for {
		p, err := r.NextPart()
		if err != nil {
			return names, true
		}
		if n := p.FormName(); n != "" {
			names = append(names, n)
		}
	}
}

// TopKeyProblem reports whether a request's top-level field names (a query's keys or a body's: a
// form's, a multipart body's part names, a JSON object's own keys) could name one of named to some
// server family other than by its exact spelling, where those fields are read beside the query (a
// pattern's query key, a method-override field): a key that isn't one of named but that a family
// reads as one (case-folded, PHP's normalization, trimmed of spaces, its part before the first
// "."), one of flat with brackets ("action[]": Rack, PHP and qs read it as action, where flat is
// read as one plain value), one given twice, or a name holding a control byte that reads as one
// without it. Other keys aren't looked at, so a body's own fields (brackets, repeats) pass.
func TopKeyProblem(keys []string, named, flat map[string]bool) bool {
	if len(named) == 0 {
		return false
	}
	namedFold := map[string]bool{}
	for n := range named {
		namedFold[foldKey(n)] = true
	}
	seen := map[string]bool{}
	for _, k := range keys {
		top := FormKey(k)[0]
		if named[k] {
			if seen[k] {
				return true
			}
			seen[k] = true
			continue
		}
		if flat[top] {
			return true // a flat key with brackets
		}
		if named[top] {
			continue // a bracket key under a named one, read as the form reads it
		}
		for _, cand := range []string{top, phpName(top), dotTop(top), strings.TrimSpace(top), k} {
			if namedFold[foldKey(cand)] {
				return true
			}
		}
		if controlByte(k) {
			for _, cand := range []string{strings.Map(dropControl, k), cutControl(k)} {
				if namedFold[foldKey(cand)] {
					return true
				}
			}
		}
	}
	return false
}

func dropControl(r rune) rune {
	if r < 0x20 || r == 0x7f {
		return -1
	}
	return r
}

// cutControl is s cut at its first control byte, as C-based readers cut a name at NUL.
func cutControl(s string) string {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] == 0x7f {
			return s[:i]
		}
	}
	return s
}
