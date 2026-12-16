// How guards, charges and MCP endpoints read a request the way the servers behind them may: the
// methods it could run as (method overrides), its path read loosely, and its query read together
// with its body's fields (docs/internals/proxy.md, "Server readings").

package proxy

import (
	"bytes"
	"mime"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"

	"github.com/standardax/sax/internal/pattern"
	"github.com/standardax/sax/internal/query"
)

// overrideHeaders are the headers servers read as the request's method: Google APIs, Rack, ASP.NET,
// Express's method-override, Symfony; X-Original-Method as some proxies' frameworks honor it.
var overrideHeaders = []string{"X-HTTP-Method-Override", "X-HTTP-Method", "X-Method-Override", "X-Original-Method"}

// overrideFields are the query, form and JSON fields servers read as the request's method:
// "_method" (Rack::MethodOverride, Laravel and Symfony, Express's method-override), "_HttpMethod"
// and "X-HTTP-Method-Override" (ASP.NET MVC).
var overrideFields = []string{"_method", "_HttpMethod", "X-HTTP-Method-Override"}

// headerNamed reports whether a header's name, as sent, is name once "_" is read as "-" and case
// is folded: WSGI, Rack and PHP read "X_Mode" and "X-Mode" as one variable (HTTP_X_MODE). Go keeps a
// name holding "_" as sent ("X_http_method_override"), so every key is compared.
func headerNamed(key, name string) bool {
	return query.FoldKey(strings.ReplaceAll(key, "_", "-")) == query.FoldKey(name)
}

// headerValues are the values of every header named name under headerNamed.
func headerValues(h http.Header, name string) []string {
	var out []string
	for k, vs := range h {
		if headerNamed(k, name) {
			out = append(out, vs...)
		}
	}
	return out
}

// reads is a request as a guard or charge reads it under every reading a server may make.
type reads struct {
	r guardReq
	// methods are the request's method and every override it carries, upper case; anyMethod is a
	// request whose body could carry an override the proxy can't read.
	methods   []string
	anyMethod bool
	// fields are the body's fields as query pairs (bodyFields), nulls the keys a JSON body sets to
	// null; readings are the query readings (queryReadings), made on first use.
	fields    url.Values
	nulls     map[string]bool
	readings  []url.Values
	unreadQ   bool // the body can't be read, and could carry fields a pattern's query names
	qroot     any
	qrootDone bool
}

// readsMade counts newReads' calls, for tests that a request no guard or charge names isn't parsed.
var readsMade atomic.Int64

func newReads(r guardReq) *reads {
	readsMade.Add(1)
	rd := &reads{r: r, methods: []string{strings.ToUpper(r.method)}}
	add := func(v string) {
		for _, m := range strings.Split(v, ",") {
			if m = strings.ToUpper(strings.TrimSpace(m)); m != "" {
				rd.methods = append(rd.methods, m)
			}
		}
	}
	for _, name := range overrideHeaders {
		for _, v := range headerValues(r.header, name) {
			add(v)
		}
	}
	for k, vs := range r.q {
		if isOverrideField(k) {
			for _, v := range vs {
				add(v)
			}
		}
	}
	if r.bodyOK {
		rd.fields, rd.nulls = bodyFields(r.body, r.header.Get("Content-Type"))
		for k, vs := range rd.fields {
			if isOverrideField(k) {
				for _, v := range vs {
					add(v)
				}
			}
		}
	} else if bodyMayCarryFields(r) {
		rd.anyMethod, rd.unreadQ = true, true
	}
	return rd
}

// isOverrideField reports whether a query or body key is one of overrideFields, as sent (its
// variants are refused: overrideKeys).
func isOverrideField(k string) bool {
	for _, f := range overrideFields {
		if k == f {
			return true
		}
	}
	return false
}

// bodyMayCarryFields reports whether a body the proxy couldn't read (one it couldn't decode: br,
// zstd, corrupt; or one too big) could carry fields a server reads as the method or as query
// parameters: a form, JSON, text/plain, or untyped or typed unparsably; multipart too when it's
// undecodable. A multipart upload too big to read isn't (docs/guarantees.md, "Not covered"), nor a binary type (an S3 object, an image).
func bodyMayCarryFields(r guardReq) bool {
	if r.bodyOK {
		return false
	}
	ct := r.header.Get("Content-Type")
	if strings.TrimSpace(ct) == "" {
		return true
	}
	mt, _, err := mime.ParseMediaType(ct)
	if err != nil {
		return true
	}
	if r.undecodable && strings.HasPrefix(mt, "multipart/") {
		return true // small, but encoded in a way the proxy can't read
	}
	return mt == "application/x-www-form-urlencoded" || mt == "application/json" || strings.HasSuffix(mt, "+json") ||
		mt == "text/plain"
}

// methodMatches reports whether a guard's or charge's method names one the request could run as.
func (rd *reads) methodMatches(m string) bool {
	if m == "" || m == "*" || rd.anyMethod {
		return true
	}
	for _, x := range rd.methods {
		if strings.EqualFold(m, x) {
			return true
		}
	}
	return false
}

// hasMethod reports whether the request could run as m (an override names it).
func (rd *reads) hasMethod(m string) bool {
	for _, x := range rd.methods {
		if x == m {
			return true
		}
	}
	return false
}

// queryReadings are the ways a server may read the query beside the body's fields: the query alone
// (A); the body's fields over it, a JSON null removing the key (B: PHP's $_REQUEST, Rails); the
// body's fields only where the query lacks the key (C: Flask's request.values); the body's fields
// alone (D). Only A without a body that has fields.
func (rd *reads) queryReadings() []url.Values {
	if rd.readings != nil {
		return rd.readings
	}
	rd.readings = []url.Values{rd.r.q}
	if len(rd.fields) == 0 && len(rd.nulls) == 0 {
		return rd.readings
	}
	b, c := url.Values{}, url.Values{}
	for k, vs := range rd.r.q {
		if !rd.nulls[query.FormKey(k)[0]] {
			b[k] = vs // a JSON null removes the key and everything under it ("filter[env]" under "filter")
		}
		c[k] = vs
	}
	for k, vs := range rd.fields {
		b[k] = vs
		if _, ok := c[k]; !ok {
			c[k] = vs
		}
	}
	rd.readings = append(rd.readings, b, c, rd.fields)
	return rd.readings
}

// queryRoot is the query parsed as a form (brackets nested), as body conditions read it there.
func (rd *reads) queryRoot() any {
	if !rd.qrootDone {
		rd.qroot, rd.qrootDone = query.ParseForm(rd.r.u.RawQuery), true
	}
	return rd.qroot
}

// reading is one way a server may read the request's URL: its query (one of queryReadings), its
// path exact or loose (its format suffix kept, or dropped: strip), and bare when the patterns'
// query conditions are dropped (a body the proxy can't read, which could carry their keys).
type reading struct {
	q                  url.Values
	loose, strip, bare bool
}

// readingsFor are the readings under which specs are matched: each query reading (only the query
// itself when no pattern names a query key; without the body's fields alone when bodyAlone is
// false), exact and both loose readings, and, when the body can't be read and could carry fields,
// the bare path.
func (rd *reads) readingsFor(specs []pattern.Spec, bodyAlone bool) []reading {
	queried := false
	for _, s := range specs {
		if len(s.QueryKeys()) > 0 {
			queried = true
			break
		}
	}
	qs := []url.Values{rd.r.q}
	if queried {
		qs = rd.queryReadings()
		if !bodyAlone && len(qs) == 4 {
			qs = qs[:3]
		}
	}
	var out []reading
	add := func(q url.Values, bare bool) {
		out = append(out, reading{q: q, bare: bare}, reading{q: q, loose: true, bare: bare},
			reading{q: q, loose: true, strip: true, bare: bare})
	}
	for _, q := range qs {
		add(q, false)
	}
	if queried && rd.unreadQ {
		add(rd.r.q, true)
	}
	return out
}

// matchIn reports whether s matches the request under one reading, with its parameters.
func (rd *reads) matchIn(v reading, s pattern.Spec) (map[string]string, bool) {
	if v.bare {
		s = withoutQuery(s)
	}
	if v.loose {
		return s.MatchLooseAs(rd.r.u.Scheme, rd.r.host, rd.r.u.Path, v.q, v.strip)
	}
	return s.MatchOn(rd.r.u.Scheme, rd.r.host, rd.r.u.Path, v.q)
}

// matches are the parameters of every reading (readingsFor) under which specs match the request,
// the most specific pattern's in each. Empty when none match.
func (rd *reads) matches(specs []pattern.Spec) []map[string]string {
	var out []map[string]string
	for _, v := range rd.readingsFor(specs, true) {
		best, bestScore := map[string]string(nil), -1
		for _, s := range specs {
			if params, ok := rd.matchIn(v, s); ok && s.Specificity() > bestScore {
				best, bestScore = params, s.Specificity()
			}
		}
		if bestScore >= 0 {
			out = append(out, best)
		}
	}
	return out
}

// withoutQuery is s without its query conditions and without the Excepts that name any.
func withoutQuery(s pattern.Spec) pattern.Spec {
	out := pattern.Spec{Host: s.Host, Path: s.Path}
	for _, e := range s.Except {
		if len(e.QueryKeys()) == 0 {
			out.Except = append(out.Except, e)
		}
	}
	return out
}

// pathMatches reports whether any of specs matches the request's path, exact or loose, whatever
// its query (a WebSocket's frames could carry anything).
func (rd *reads) pathMatches(specs []pattern.Spec) []map[string]string {
	var out []map[string]string
	r := rd.r
	for _, s := range specs {
		b := withoutQuery(s)
		if params, ok := b.MatchOn(r.u.Scheme, r.host, r.u.Path, nil); ok {
			out = append(out, params)
		}
		for _, strip := range []bool{false, true} {
			if params, ok := b.MatchLooseAs(r.u.Scheme, r.host, r.u.Path, nil, strip); ok {
				out = append(out, params)
			}
		}
	}
	return out
}

// bodyFields are a body's fields as query pairs, the way a server merging its query and body
// reads them: a form's pairs, a multipart body's fields, a JSON object's members (nested objects
// and arrays as bracket keys, "filter[env]", to 5 levels; numbers and booleans as text), and the
// top-level keys a JSON object sets to null.
func bodyFields(body []byte, ct string) (url.Values, map[string]bool) {
	if len(body) == 0 {
		return nil, nil
	}
	root, ok := query.Parse(body, ct)
	if !ok {
		return nil, nil
	}
	m, ok := root.(map[string]any)
	if !ok {
		return nil, nil
	}
	out, nulls := url.Values{}, map[string]bool{}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if m[k] == nil {
			nulls[k] = true
			continue
		}
		flatten(out, k, m[k], 0, true)
	}
	return out, nulls
}

// flatten adds v under key k: a scalar as text, an array's elements under k (top level, as a
// repeated key) or k[i], an object's members under k[member].
func flatten(out url.Values, k string, v any, depth int, top bool) {
	if depth > 5 {
		return
	}
	switch x := v.(type) {
	case map[string]any:
		for mk, mv := range x {
			flatten(out, k+"["+mk+"]", mv, depth+1, false)
		}
	case []any:
		for i, e := range x {
			if top {
				flatten(out, k, e, depth+1, false)
			} else {
				flatten(out, k+"["+strconv.Itoa(i)+"]", e, depth+1, false)
			}
		}
	case nil:
	default:
		if t, ok := query.Text(x); ok {
			out.Add(k, t)
		}
	}
}

// readBody is a request body as guards, charges and the meter read it: decoded by its
// Content-Encoding (decodeRequestHeld: br and zstd too), with S3's "aws-chunked" framing (the AWS SDKs' streaming
// uploads) taken off first. ok is false when it can't be read whole: an encoding the proxy
// doesn't read, or a framing or stream that doesn't parse (decodeHeader's limit: swapLimit+1).
func readBody(h http.Header, head []byte) ([]byte, bool) { return readBodyHeld(h, head, nil) }

// readBodyHeld is readBody with its decoding counted against hold (bodyHold).
func readBodyHeld(h http.Header, head []byte, hold *bodyHold) ([]byte, bool) {
	var encs []string
	chunked := 0
	for _, v := range h.Values("Content-Encoding") {
		for _, e := range strings.Split(v, ",") {
			switch e = strings.ToLower(strings.TrimSpace(e)); e {
			case "":
			case "aws-chunked":
				chunked++
			default:
				encs = append(encs, e)
			}
		}
	}
	if chunked > 1 {
		return nil, false
	}
	if chunked == 1 {
		// The SDKs mark a streaming upload so (STREAMING-UNSIGNED-PAYLOAD-TRAILER,
		// STREAMING-AWS4-HMAC-SHA256-PAYLOAD…): without it the framing isn't S3's.
		if !strings.HasPrefix(strings.ToUpper(h.Get("X-Amz-Content-Sha256")), "STREAMING-") {
			return nil, false
		}
		dec, ok := awsDechunk(head)
		if !ok {
			return nil, false
		}
		head, h = dec, http.Header{}
		if len(encs) > 0 {
			h.Set("Content-Encoding", strings.Join(encs, ", "))
		}
	}
	if unencoded(h) {
		return head, true
	}
	return decodeRequestHeld(h, head, swapLimit+1, hold)
}

// awsDechunk takes off S3's aws-chunked framing: chunks "<hex size>[;chunk-signature=<hex>]\r\n
// <data>\r\n", a final "0[;chunk-signature=<hex>]\r\n", trailer lines "x-amz-<name>:<value>\r\n" (a
// checksum, a trailer signature; no "&", ";", "\"" or "{" in the value) and an empty line, or the
// end. Anything else doesn't parse, so a body a server ignoring the framing would read as a form
// can't hide a field in an extension or a trailer.
func awsDechunk(b []byte) ([]byte, bool) {
	var out []byte
	for {
		i := bytes.Index(b, []byte("\r\n"))
		if i < 0 {
			return nil, false
		}
		size, ext, hasExt := strings.Cut(string(b[:i]), ";")
		if size == "" || !isHexText(size) || len(size) > 8 {
			return nil, false
		}
		if sig, ok := strings.CutPrefix(ext, "chunk-signature="); hasExt && (!ok || sig == "" || !isHexText(sig)) {
			return nil, false
		}
		n, err := strconv.ParseUint(size, 16, 31)
		if err != nil {
			return nil, false
		}
		b = b[i+2:]
		if n == 0 {
			break
		}
		if uint64(len(b)) < n+2 || string(b[n:n+2]) != "\r\n" {
			return nil, false
		}
		out = append(out, b[:n]...)
		b = b[n+2:]
	}
	for len(b) > 0 {
		i := bytes.Index(b, []byte("\r\n"))
		if i < 0 {
			return nil, false
		}
		if i == 0 {
			return out, len(b) == 2
		}
		name, value, ok := strings.Cut(string(b[:i]), ":")
		if !ok || !strings.HasPrefix(strings.ToLower(name), "x-amz-") || strings.ContainsAny(name, " \t&;=") ||
			strings.ContainsAny(value, "&;\"{") {
			return nil, false
		}
		b = b[i+2:]
	}
	return out, true
}

// isHexText reports whether s is hex digits only.
func isHexText(s string) bool {
	for i := 0; i < len(s); i++ {
		if c := s[i]; !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F') {
			return false
		}
	}
	return s != ""
}

// altBody is the second reading of a body marked as S3's streaming framing (the aws-chunked
// Content-Encoding, or an X-Amz-Content-Sha256 of STREAMING-…, which MinIO and Ceph unwrap on its
// own) whose Content-Type could carry fields (fieldType): when the proxy unwrapped it to read, the
// raw bytes (framed), which a server ignoring the framing reads (a chunk can open a multipart
// boundary the unwrapped body lacks); when it didn't (the sha header alone), the unwrapped bytes.
// ok is false for a body marked so whose framing doesn't unwrap: a server unwrapping it leniently
// could read anything, so it's unreadable. A binary object upload has one reading.
func altBody(h http.Header, raw, read []byte) (alt []byte, framed, ok bool) {
	chunked := false
	for _, v := range h.Values("Content-Encoding") {
		for _, e := range strings.Split(v, ",") {
			chunked = chunked || strings.EqualFold(strings.TrimSpace(e), "aws-chunked")
		}
	}
	streaming := strings.HasPrefix(strings.ToUpper(strings.TrimSpace(h.Get("X-Amz-Content-Sha256"))), "STREAMING-")
	if !chunked && !streaming || !fieldType(h.Get("Content-Type")) {
		return nil, false, true
	}
	if !bytes.Equal(raw, read) {
		return raw, true, true
	}
	dec, ok := awsDechunk(raw)
	if !ok {
		return nil, false, false
	}
	return dec, false, true
}

// fieldType reports whether a body of this Content-Type could carry fields a server reads: a form,
// multipart, JSON, GraphQL, text/plain, none or one that doesn't parse.
func fieldType(ct string) bool {
	if strings.TrimSpace(ct) == "" {
		return true
	}
	mt, _, err := mime.ParseMediaType(ct)
	return err != nil || mt == "application/x-www-form-urlencoded" || strings.HasPrefix(mt, "multipart/") ||
		mt == "application/json" || strings.HasSuffix(mt, "+json") || mt == "text/plain" || mt == "application/graphql"
}
