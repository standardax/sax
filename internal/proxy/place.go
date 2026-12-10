package proxy

// Declared placement: a credential part's placeholder is swapped for its real value only where the
// part says it goes (Part.Placement), never anywhere else in the request. A placeholder in any
// other place (another header, the path, another field, a note the vendor stores) goes out as it
// is, and the record says so (rec.Request.Unswapped). A declared place is swapped only when it can
// be read one way: a query key or body field given once, under no look-alike key
// (query.TopKeyProblem), in a body with one explicit Content-Type; and only when it holds exactly
// the placeholder (a header may hold it inside its value: "Bearer <placeholder>"). Request bytes
// outside the swapped values are kept as sent (a multipart body is re-framed, as before).

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"mime"
	"mime/multipart"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/standardax/sax/internal/pattern"
	"github.com/standardax/sax/internal/query"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/redact"
)

// The kinds of place (place.kind).
const (
	placeHeader = "header"
	placeBasic  = "basic"
	placeQuery  = "query"
	placeBody   = "body"
)

// tokenPart is the part an obtained token's substitute is recorded under (rec.Unswapped.Part).
const tokenPart = "token"

// maxWhere caps a recorded place's length (a body field's name is the agent's to choose).
const maxWhere = 128

// place is one place a part's value may go: a header (its canonical name), a Basic component
// ("user" or "password"), a query key or a top-level body field.
type place struct{ kind, name string }

func (p place) String() string { return p.kind + ":" + p.name }

// tokenPlaces are where an obtained token's substitute is swapped: the Authorization header; a
// refresh token's also in a refresh_token body field on a request to an endpoint that issued the
// credential's tokens (refreshPlace).
var (
	tokenPlaces  = []place{{placeHeader, "Authorization"}}
	refreshPlace = place{placeBody, "refresh_token"}
)

// errPlace is what a malformed placement says.
var errPlace = errors.New(`want "header:<Name>", "basic:user", "basic:password", "query:<key>" or "body:<field>"`)

// parsePlace reads one placement.
func parsePlace(s string) (place, error) {
	kind, name, ok := strings.Cut(s, ":")
	if !ok || name == "" || strings.IndexFunc(name, func(r rune) bool { return r < 0x20 || r == 0x7f }) >= 0 {
		return place{}, fmt.Errorf("placement %q: %w", s, errPlace)
	}
	switch kind {
	case placeHeader:
		if !headerToken(name) {
			return place{}, fmt.Errorf("placement %q: %q isn't a header name", s, name)
		}
		name = http.CanonicalHeaderKey(name)
		if name == "Proxy-Authorization" || name == "Host" {
			return place{}, fmt.Errorf("placement %q: the proxy never sends %s upstream as the agent's", s, name)
		}
	case placeBasic:
		if name != "user" && name != "password" {
			return place{}, fmt.Errorf("placement %q: %w", s, errPlace)
		}
	case placeQuery, placeBody:
	default:
		return place{}, fmt.Errorf("placement %q: %w", s, errPlace)
	}
	return place{kind, name}, nil
}

// headerToken reports whether s is a header name (an RFC 9110 token).
func headerToken(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte("!#$%&'*+-.^_`|~", c) >= 0) {
			return false
		}
	}
	return s != ""
}

// parsePlaces reads a part's placements, skipping malformed ones (Config.Validate refuses them).
func parsePlaces(ss []string) []place {
	var out []place
	for _, s := range ss {
		if p, err := parsePlace(s); err == nil {
			out = append(out, p)
		}
	}
	return out
}

// checkPlacement is Config.Validate's check of one part's placement.
func checkPlacement(cr Credential, part string, p Part) error {
	switch {
	case cr.Flow == FlowSigning && len(p.Placement) > 0:
		return fmt.Errorf("config: credential %q part %q: a signing part is never swapped, so it has no placement", cr.Name, part)
	case cr.Flow == FlowMCPOAuth && len(p.Placement) > 0:
		return fmt.Errorf("config: credential %q part %q: an mcp_oauth token goes in its headers alone (headers), not a placement", cr.Name, part)
	case cr.ShieldOnly && len(p.Placement) > 0:
		return fmt.Errorf("config: credential %q part %q: a shield_only credential is never swapped, so it has no placement", cr.Name, part)
	case cr.Flow == FlowSigning || cr.Flow == FlowMCPOAuth || cr.ShieldOnly:
		return nil
	case len(p.Placement) == 0:
		return fmt.Errorf("config: credential %q part %q has no placement: say where its value goes (%q, %q, %q, %q); placeholders are swapped only there",
			cr.Name, part, "header:Authorization", "basic:user", "query:api_key", "body:api_key")
	}
	for _, s := range p.Placement {
		if _, err := parsePlace(s); err != nil {
			return fmt.Errorf("config: credential %q part %q: %w", cr.Name, part, err)
		}
	}
	return nil
}

// swapItem is one value to swap on a request: a part's placeholder, or an obtained token's
// substitute, and the places it may go.
type swapItem struct {
	cred, part string
	ph, real   string
	places     []place
}

// placedIn reports whether the item may go in p.
func (it swapItem) placedIn(p place) bool { return slices.Contains(it.places, p) }

// swapItems are what to swap on a request of scheme to host and path (query q) in scope of cs, each
// with its places. Signing, mcp_oauth (swapOAuth) and shield_only credentials swap nothing. A
// refresh token's substitute may also go in a refresh_token body field on a request to an endpoint
// that issued c's tokens (noteIssued) or to c's TokenURL. It calls nothing that takes s.mu, and no
// caller's code, while it holds the read lock: a writer queued behind it (issue) would
// block a second read lock, and the proxy with it.
func (s *secrets) swapItems(cs []*cred, scheme, host, path string, q url.Values) []swapItem {
	endpoint := host + pattern.Clean(path)
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []swapItem
	for _, c := range cs {
		if c.Flow == FlowSigning || c.Flow == FlowMCPOAuth || c.ShieldOnly {
			continue
		}
		for _, name := range slices.Sorted(maps.Keys(c.Parts)) {
			p := c.Parts[name]
			if p.Placeholder != "" {
				out = append(out, swapItem{cred: c.Name, part: name, ph: p.Placeholder, real: p.Real, places: c.places[name]})
			}
		}
		refresh, checked := false, false
		for _, sub := range slices.Sorted(maps.Keys(c.sub2real)) {
			places := tokenPlaces
			if c.subField[sub] == "refresh_token" {
				if !checked {
					checked = true
					refresh = host != "" && (c.issuers[endpoint] || c.TokenURL != nil && matches(*c.TokenURL, scheme, host, path, q))
				}
				if refresh {
					places = append(slices.Clip(places), refreshPlace)
				}
			}
			out = append(out, swapItem{cred: c.Name, part: tokenPart, ph: sub, real: c.sub2real[sub], places: places})
		}
	}
	return out
}

// issuance is where a token came from: the token field it was issued in, and the endpoint (host and
// clean path) that issued it. Either may be "" (unknown); the zero value records nothing.
type issuance struct{ field, endpoint string }

// noteIssued remembers, for c, the token field a substitute was issued for (its leaf name) and the
// endpoint that issued it: a refresh token's substitute goes back there. Callers hold mu (issue,
// which records it with the substitute, so a remint never misses it).
func (s *secrets) noteIssued(c *cred, sub string, at issuance) {
	if at.field != "" {
		if c.subField == nil {
			c.subField = map[string]string{}
		}
		c.subField[sub] = fieldOf(at.field)
	}
	if at.endpoint != "" {
		if c.issuers == nil {
			c.issuers = map[string]bool{}
		}
		c.issuers[at.endpoint] = true
	}
}

// leftKey is a value left unswapped in a declared place: by credential, part and where.
type leftKey struct{ cred, part, where string }

// placedSwap swaps a request's declared places and notes, for the scan (unswappedIn), why a
// declared place holding a value wasn't swapped.
type placedSwap struct {
	items []swapItem
	left  map[leftKey]string
}

func newPlacedSwap(items []swapItem) *placedSwap {
	return &placedSwap{items: items, left: map[leftKey]string{}}
}

// leave notes that it's value in where wasn't swapped, and why (the first reason holds).
func (ps *placedSwap) leave(it swapItem, where, why string) {
	k := leftKey{it.cred, it.part, where}
	if _, ok := ps.left[k]; !ok {
		ps.left[k] = why
	}
}

// holds reports whether s holds v in one of its text forms.
func holds(s, v string) bool {
	for _, f := range redact.TextForms(v) {
		if f != "" && strings.Contains(s, f) {
			return true
		}
	}
	return false
}

// headers swaps the declared headers (the placeholder anywhere in the value, every declared item
// in one pass) and the declared Basic components of Authorization.
func (ps *placedSwap) headers(h http.Header) {
	byName := map[string][][2]string{}
	var basic []swapItem
	for _, it := range ps.items {
		for _, p := range it.places {
			switch p.kind {
			case placeHeader:
				byName[p.name] = append(byName[p.name], [2]string{it.ph, it.real})
			case placeBasic:
				if !slices.ContainsFunc(basic, func(b swapItem) bool { return b.ph == it.ph }) {
					basic = append(basic, it)
				}
			}
		}
	}
	for k, vs := range h {
		pairs := byName[http.CanonicalHeaderKey(k)]
		if len(pairs) == 0 {
			continue
		}
		r := rawReplacer(pairs)
		nv := make([]string, len(vs))
		for i, v := range vs {
			nv[i] = r.Replace(v)
		}
		h[k] = nv
	}
	if len(basic) == 0 {
		return
	}
	for k, vs := range h {
		if http.CanonicalHeaderKey(k) != "Authorization" {
			continue
		}
		nv := make([]string, len(vs))
		for i, v := range vs {
			nv[i] = ps.basicValue(v, basic)
		}
		h[k] = nv
	}
}

// basicValue swaps the declared components of a "Basic <base64>" value: a component that is the
// placeholder, raw or form-escaped (RFC 6749 2.3.1's client_secret_basic), becomes the real value
// escaped the same way.
func (ps *placedSwap) basicValue(v string, items []swapItem) string {
	user, pass, ok := basicParts(v)
	if !ok {
		return v
	}
	nu, np := user, pass
	for _, it := range items {
		if it.placedIn(place{placeBasic, "user"}) {
			nu = ps.component(it, "user", nu)
		}
		if it.placedIn(place{placeBasic, "password"}) {
			np = ps.component(it, "password", np)
		}
	}
	if nu == user && np == pass {
		return v
	}
	return "Basic " + base64.StdEncoding.EncodeToString([]byte(nu+":"+np))
}

// component swaps one Basic component that is exactly it's placeholder.
func (ps *placedSwap) component(it swapItem, name, c string) string {
	switch {
	case c == it.ph:
		return it.real
	case c == url.QueryEscape(it.ph):
		return url.QueryEscape(it.real)
	case holds(c, it.ph):
		ps.leave(it, "basic:"+name, rec.UnswappedPartial)
	}
	return c
}

// userinfo swaps a URL's userinfo component (name "user" or "password") as the Basic component
// of that name: the items placed there whose placeholder it is exactly.
func (ps *placedSwap) userinfo(name, c string) string {
	for _, it := range ps.items {
		if it.placedIn(place{placeBasic, name}) {
			if n := ps.component(it, name, c); n != c {
				return n
			}
		}
	}
	return c
}

// basicParts are a "Basic <base64>" value's user and password.
func basicParts(v string) (user, pass string, ok bool) {
	scheme, enc, found := strings.Cut(strings.TrimSpace(v), " ")
	if !found || !strings.EqualFold(scheme, "Basic") {
		return "", "", false
	}
	b, err := base64.StdEncoding.DecodeString(strings.TrimSpace(enc))
	if err != nil {
		return "", "", false
	}
	user, pass, ok = strings.Cut(string(b), ":")
	return user, pass, ok
}

// named are the declared names of kind among the items.
func (ps *placedSwap) named(kind string) map[string]bool {
	out := map[string]bool{}
	for _, it := range ps.items {
		for _, p := range it.places {
			if p.kind == kind {
				out[p.name] = true
			}
		}
	}
	return out
}

// ambiguous notes every item placed in a declared name of kind as left for why, where it carries
// its value in text.
func (ps *placedSwap) ambiguous(kind string, text []byte, why string) {
	for _, it := range ps.items {
		if !bytes.Contains(text, []byte(it.ph)) && !holdsBytes(text, it.ph) {
			continue
		}
		for _, p := range it.places {
			if p.kind == kind {
				ps.leave(it, p.String(), why)
			}
		}
	}
}

func holdsBytes(b []byte, v string) bool {
	for _, f := range redact.TextForms(v) {
		if f != "" && bytes.Contains(b, []byte(f)) {
			return true
		}
	}
	return false
}

// query swaps the declared query keys: a key given once, under no look-alike, whose value is
// exactly the placeholder. A query holding ";" or a bad escape is read differently by servers: not
// swapped.
func (ps *placedSwap) query(u *url.URL) {
	named := ps.named(placeQuery)
	if len(named) == 0 || u.RawQuery == "" {
		return
	}
	if _, err := url.ParseQuery(u.RawQuery); err != nil || strings.Contains(u.RawQuery, ";") || query.TopKeyProblem(query.PairKeys(u.RawQuery), named, named) {
		ps.ambiguous(placeQuery, []byte(u.RawQuery), rec.UnswappedAmbiguous)
		return
	}
	u.RawQuery = ps.pairs(u.RawQuery, placeQuery, named)
}

// pairs swaps the values of the named keys in a query or form (split at "&" only; each other
// byte kept), a value that is exactly a placed item's placeholder becoming its real value escaped.
func (ps *placedSwap) pairs(raw, kind string, named map[string]bool) string {
	parts := strings.Split(raw, "&")
	for i, pair := range parts {
		k, v, hasEq := strings.Cut(pair, "=")
		dk, err := url.QueryUnescape(k)
		if err != nil || !hasEq || !named[dk] {
			continue
		}
		dv, err := url.QueryUnescape(v)
		if err != nil {
			continue
		}
		p := place{kind, dk}
		for _, it := range ps.items {
			if !it.placedIn(p) {
				continue
			}
			if dv == it.ph {
				parts[i] = k + "=" + url.QueryEscape(it.real)
				break
			}
			if holds(dv, it.ph) {
				ps.leave(it, p.String(), rec.UnswappedPartial)
			}
		}
	}
	return strings.Join(parts, "&")
}

// body swaps the declared top-level fields of a form, JSON object or multipart body read whole
// and unencoded, under one explicit Content-Type; another body is left as it is.
func (ps *placedSwap) body(h http.Header, body []byte) []byte {
	named := ps.named(placeBody)
	if len(named) == 0 || len(body) == 0 {
		return body
	}
	cts := h.Values("Content-Type")
	if len(cts) != 1 {
		if len(cts) > 1 {
			ps.ambiguous(placeBody, body, rec.UnswappedAmbiguous)
		}
		return body
	}
	mt, params, err := mime.ParseMediaType(cts[0])
	if err != nil {
		ps.ambiguous(placeBody, body, rec.UnswappedAmbiguous)
		return body
	}
	switch {
	case mt == "application/x-www-form-urlencoded":
		if !utf8.Valid(body) || query.FormProblem(body, cts[0]) || query.TopKeyProblem(query.PairKeys(string(body)), named, named) {
			ps.ambiguous(placeBody, body, rec.UnswappedAmbiguous)
			return body
		}
		return []byte(ps.pairs(string(body), placeBody, named))
	case mt == "application/json" || strings.HasSuffix(mt, "+json"):
		return ps.jsonBody(body, named)
	case mt == "multipart/form-data":
		boundary, ok := plainBoundary(cts[0])
		if !ok || boundary != params["boundary"] {
			ps.ambiguous(placeBody, body, rec.UnswappedAmbiguous)
			return body
		}
		return ps.multipartBody(h, body, boundary, named)
	}
	return body
}

// jsonBody swaps the declared top-level fields of a JSON object whose value is exactly a placed
// item's placeholder, as a JSON string, leaving every other byte as sent.
func (ps *placedSwap) jsonBody(body []byte, named map[string]bool) []byte {
	if !utf8.Valid(body) || !json.Valid(body) || query.DuplicateKeys(body) {
		ps.ambiguous(placeBody, body, rec.UnswappedAmbiguous)
		return body
	}
	fields, ok := topFields(body)
	if !ok {
		return body // not an object: no field to swap in
	}
	keys := make([]string, len(fields))
	for i, f := range fields {
		keys[i] = f.key
	}
	if query.TopKeyProblem(keys, named, named) {
		ps.ambiguous(placeBody, body, rec.UnswappedAmbiguous)
		return body
	}
	out := body
	for i := len(fields) - 1; i >= 0; i-- { // from the end, so earlier offsets hold
		f := fields[i]
		if !named[f.key] {
			continue
		}
		p := place{placeBody, f.key}
		raw := body[f.start:f.end]
		var s string
		isString := json.Unmarshal(raw, &s) == nil
		for _, it := range ps.items {
			if !it.placedIn(p) {
				continue
			}
			if isString && s == it.ph {
				nv := `"` + jsonEscape(it.real, false) + `"`
				out = append(append(append([]byte(nil), out[:f.start]...), nv...), out[f.end:]...)
				break
			}
			if holdsBytes(raw, it.ph) {
				ps.leave(it, p.String(), rec.UnswappedPartial)
			}
		}
	}
	return out
}

// jsonField is a top-level field of a JSON object: its key and its value's byte span.
type jsonField struct {
	key        string
	start, end int
}

// topFields are a valid JSON document's top-level fields; ok is false when it isn't an object.
func topFields(body []byte) ([]jsonField, bool) {
	dec := json.NewDecoder(bytes.NewReader(body))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return nil, false
	}
	var out []jsonField
	for dec.More() {
		t, err := dec.Token()
		if err != nil {
			return nil, false
		}
		k, _ := t.(string)
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return nil, false
		}
		end := int(dec.InputOffset())
		out = append(out, jsonField{key: k, start: end - len(raw), end: end})
	}
	return out, true
}

// multipartBody swaps the declared fields of a multipart body: text parts (no filename, untyped
// or text/plain), each named once, whose content is exactly a placed item's placeholder. A body
// that doesn't parse, a part with any header but one plain Content-Disposition and at most one
// Content-Type, or a declared name given twice or under a look-alike, isn't swapped. A swapped
// body is re-framed under a fresh boundary, h's Content-Type set to name it alone.
func (ps *placedSwap) multipartBody(h http.Header, body []byte, boundary string, named map[string]bool) []byte {
	type mpart struct {
		header map[string][]string
		data   []byte
		name   string
		text   bool
	}
	var parts []mpart
	mr := multipart.NewReader(bytes.NewReader(body), boundary)
	bad := false
	for {
		p, err := mr.NextRawPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			bad = true
			break
		}
		data, err := io.ReadAll(p)
		if err != nil {
			bad = true
			break
		}
		cds := p.Header.Values("Content-Disposition")
		if len(cds) != 1 || len(p.Header.Values("Content-Type")) > 1 || !onlyFormHeaders(p.Header) {
			bad = true
			break
		}
		name, file, ok := plainFormData(cds[0])
		if !ok {
			bad = true
			break
		}
		// Only the headers Go read, in canonical form, are sent on (a name another server reads
		// differently never reaches it).
		hdr := map[string][]string{"Content-Disposition": cds}
		text := !file
		if ct := p.Header.Values("Content-Type"); len(ct) == 1 {
			hdr["Content-Type"] = ct
			// A text field is untyped or text/plain (a multipart/mixed one, which some servers
			// read as nested files, isn't).
			mt, _, err := mime.ParseMediaType(ct[0])
			text = text && err == nil && mt == "text/plain"
		}
		parts = append(parts, mpart{header: hdr, data: data, name: name, text: text})
	}
	names := make([]string, len(parts))
	for i, p := range parts {
		names[i] = p.name
	}
	if bad || query.TopKeyProblem(names, named, named) {
		ps.ambiguous(placeBody, body, rec.UnswappedAmbiguous)
		return body
	}
	changed := false
	for i, mp := range parts {
		if !named[mp.name] {
			continue
		}
		p := place{placeBody, mp.name}
		for _, it := range ps.items {
			if !it.placedIn(p) {
				continue
			}
			if mp.text && string(mp.data) == it.ph {
				parts[i].data, changed = []byte(it.real), true
				break
			}
			if holdsBytes(mp.data, it.ph) {
				why := rec.UnswappedPartial
				if !mp.text {
					why = rec.UnswappedAmbiguous
				}
				ps.leave(it, p.String(), why)
			}
		}
	}
	if !changed {
		return body
	}
	// Re-framed under a fresh boundary no part holds, and a Content-Type naming only it: a server
	// reading the agent's boundary another way (a boundary* Go honors, PHP's strstr finding an
	// xboundary) then can't find the agent's delimiters hidden in a part's data.
	var out bytes.Buffer
	mw := multipart.NewWriter(&out)
	for i := 0; ; i++ {
		if i == 8 {
			return body
		}
		if !slices.ContainsFunc(parts, func(p mpart) bool { return bytes.Contains(p.data, []byte(mw.Boundary())) }) {
			break
		}
		mw = multipart.NewWriter(&out)
	}
	for _, mp := range parts {
		w, err := mw.CreatePart(mp.header)
		if err != nil {
			return body
		}
		if _, err := w.Write(mp.data); err != nil {
			return body
		}
	}
	if err := mw.Close(); err != nil {
		return body
	}
	h.Set("Content-Type", "multipart/form-data; boundary="+mw.Boundary())
	return out.Bytes()
}

// plainBoundary is a multipart Content-Type's boundary when every server reads it the same way:
// exactly multipart/form-data and one boundary parameter, a token or a quoted string holding no
// '\\', '"', ';' or ','; no boundary* or other parameter (PHP's strstr finds "boundary" inside
// "xboundary"; Go honors boundary*, most servers don't).
func plainBoundary(ct string) (string, bool) {
	segs := strings.Split(ct, ";")
	if len(segs) != 2 || !strings.EqualFold(strings.Trim(segs[0], " \t"), "multipart/form-data") {
		return "", false
	}
	k, v, found := strings.Cut(strings.Trim(segs[1], " \t"), "=")
	if !found || !strings.EqualFold(k, "boundary") {
		return "", false
	}
	return plainValue(v)
}

// plainValue is a parameter's value, a token or a quoted string holding no '\\', '"', ';' or ','.
func plainValue(v string) (string, bool) {
	if len(v) >= 2 && v[0] == '"' && v[len(v)-1] == '"' {
		v = v[1 : len(v)-1]
		return v, v != "" && !strings.ContainsAny(v, "\";,\\")
	}
	return v, v != "" && strings.IndexFunc(v, func(r rune) bool { return !isTokenRune(r) }) < 0
}

// onlyFormHeaders reports whether a part's headers are Content-Disposition and Content-Type alone,
// each under its canonical name: a name with a space before the colon (a separate key to Go, the
// same one to a server that trims it) or any other header (Content-Transfer-Encoding) isn't.
func onlyFormHeaders(h map[string][]string) bool {
	for k := range h {
		if k != "Content-Disposition" && k != "Content-Type" {
			return false
		}
	}
	return true
}

// plainFormData reads a part's Content-Disposition only when every server reads it the same way:
// exactly form-data, a name given once, at most a filename given once, and nothing else (no
// RFC 2231 "name*" or "filename*", no other parameter), each value a token or a quoted string
// holding no ';', '\' or '"'. The proxy re-sends the header as it came, so a header Go reads
// as one name and another parser (PHP, commons-fileupload, Rack's regex) as another would put
// the real value in a field the agent chose: such a body is never swapped.
func plainFormData(cd string) (name string, file, ok bool) {
	segs := strings.Split(cd, ";")
	if !strings.EqualFold(strings.Trim(segs[0], " \t"), "form-data") {
		return "", false, false
	}
	seen := map[string]bool{}
	for _, seg := range segs[1:] {
		k, v, found := strings.Cut(strings.Trim(seg, " \t"), "=")
		k = strings.ToLower(k)
		if !found || (k != "name" && k != "filename") || seen[k] {
			return "", false, false
		}
		seen[k] = true
		v, ok := plainValue(v)
		if !ok && !(k == "filename" && v == "") {
			return "", false, false
		}
		if k == "name" {
			name = v
		}
	}
	if name == "" {
		return "", false, false
	}
	// Go must read it the same way too.
	if disp, params, err := mime.ParseMediaType(cd); err != nil || disp != "form-data" || params["name"] != name {
		return "", false, false
	}
	return name, seen["filename"], true
}

// isTokenRune reports whether r may be in an RFC 7230 token.
func isTokenRune(r rune) bool {
	return r < 0x7f && r > 0x20 && !strings.ContainsRune(`()<>@,;:\"/[]?={}`, r)
}

// unread notes the declared body fields of a body the proxy didn't read whole (decoded: what the
// guards read) as left unread, where it carries their values.
func (ps *placedSwap) unread(decoded []byte) {
	ps.ambiguous(placeBody, decoded, rec.UnswappedUnread)
}

// scanCred is a credential the scan looks for: its values (placeholder or substitute, by part)
// and whether it was withheld from the request.
type scanCred struct {
	name     string
	values   [][2]string // part, value
	withheld bool
}

// scanCreds are the values of cs the agent may hold: every part's placeholder (an mcp_oauth
// token's included) and every substitute.
func (s *secrets) scanCreds(cs []*cred, withheld map[*cred]bool) []scanCred {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []scanCred
	for _, c := range cs {
		sc := scanCred{name: c.Name, withheld: withheld[c]}
		for _, name := range slices.Sorted(maps.Keys(c.Parts)) {
			if ph := c.Parts[name].Placeholder; ph != "" {
				sc.values = append(sc.values, [2]string{name, ph})
			}
		}
		for _, sub := range slices.Sorted(maps.Keys(c.sub2real)) {
			sc.values = append(sc.values, [2]string{tokenPart, sub})
		}
		if len(sc.values) > 0 {
			out = append(out, sc)
		}
	}
	return out
}

// spot is a place in a request and its text there.
type spot struct {
	where string
	text  string
}

// requestSpots are the places of a request the scan reads: each header (Basic components
// decoded), the path, each query pair and the body (its fields by path when it parses as JSON, a
// form or multipart; else whole).
func requestSpots(h http.Header, u *url.URL, body []byte, contentType string) []spot {
	var out []spot
	for _, k := range slices.Sorted(maps.Keys(h)) {
		name := http.CanonicalHeaderKey(k)
		for _, v := range h[k] {
			out = append(out, spot{"header:" + name, v})
			if name == "Authorization" {
				if user, pass, ok := basicParts(v); ok {
					out = append(out, spot{"basic:user", user}, spot{"basic:password", pass})
				}
			}
		}
	}
	out = append(out, spot{"path", u.EscapedPath()}, spot{"path", u.Path})
	for _, pair := range strings.Split(u.RawQuery, "&") {
		if pair == "" {
			continue
		}
		k, v, _ := strings.Cut(pair, "=")
		dk := query.LenientUnescape(k)
		out = append(out, spot{"query:" + dk, pair}, spot{"query:" + dk, query.LenientUnescape(v)})
	}
	if len(body) > 0 {
		if root, ok := query.Parse(body, contentType); ok {
			if _, plain := root.(string); !plain {
				bodySpots(root, "", &out)
			}
		}
		out = append(out, spot{"body", string(body)})
	}
	return out
}

// bodySpots are a parsed body's string leaves by dotted path.
func bodySpots(v any, path string, out *[]spot) {
	switch t := v.(type) {
	case map[string]any:
		for _, k := range slices.Sorted(maps.Keys(t)) {
			bodySpots(t[k], joinPath(path, k), out)
		}
	case []any:
		for i, e := range t {
			bodySpots(e, joinPath(path, fmt.Sprint(i)), out)
		}
	case string:
		if path != "" {
			*out = append(*out, spot{"body:" + path, t})
		}
	}
}

func joinPath(path, k string) string {
	if path == "" {
		return k
	}
	return path + "." + k
}

// unswappedIn are the values of creds a request still carries once swapped: where each is and why
// it wasn't swapped (withheld; a reason ps noted for a declared place; else undeclared). A value
// found in a body field isn't reported again for the body as a whole.
func unswappedIn(creds []scanCred, ps *placedSwap, h http.Header, u *url.URL, body []byte, contentType string) []rec.Unswapped {
	spots := requestSpots(h, u, body, contentType)
	seen := map[rec.Unswapped]bool{}
	var out []rec.Unswapped
	for _, c := range creds {
		for _, pv := range c.values {
			part, v := pv[0], pv[1]
			inField := false
			for _, sp := range spots {
				if !holds(sp.text, v) || (sp.where == "body" && inField) {
					continue
				}
				inField = inField || strings.HasPrefix(sp.where, "body:")
				where := capWhere(sp.where)
				why := rec.UnswappedUndeclared
				if c.withheld {
					why = rec.UnswappedWithheld
				} else if r, ok := ps.leftAt(c.name, part, sp.where); ok {
					why = r
				}
				u := rec.Unswapped{Credential: c.name, Part: part, Where: where, Why: why}
				if !seen[u] {
					seen[u] = true
					out = append(out, u)
				}
			}
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Credential != b.Credential {
			return a.Credential < b.Credential
		}
		if a.Part != b.Part {
			return a.Part < b.Part
		}
		return a.Where < b.Where
	})
	return out
}

// leftAt is why a value in where was left in a declared place: where itself, the top-level field a
// body path is under (a repeated field reads as an array, "key.0"), or, for any place in a body
// the proxy found ambiguous or didn't read whole, that reason.
func (ps *placedSwap) leftAt(cred, part, where string) (string, bool) {
	if r, ok := ps.left[leftKey{cred, part, where}]; ok {
		return r, true
	}
	if top, _, nested := strings.Cut(where, "."); nested && strings.HasPrefix(where, "body:") {
		if r, ok := ps.left[leftKey{cred, part, top}]; ok {
			return r, true
		}
	}
	// A body the proxy couldn't read one way (or didn't read whole) holds no field it can name for
	// sure: the scan's reading of it (or the whole body) is reported with that reason.
	if where == "body" || strings.HasPrefix(where, "body:") {
		why := ""
		for k, r := range ps.left {
			if k.cred == cred && k.part == part && strings.HasPrefix(k.where, "body:") && (r == rec.UnswappedAmbiguous || r == rec.UnswappedUnread) && (why == "" || r < why) {
				why = r
			}
		}
		return why, why != ""
	}
	return "", false
}

// capWhere is a place's name as recorded: its control bytes, invalid UTF-8, bidi controls and
// backslashes escaped (\x00, ‮, \; a query key or body field is the agent's to choose), cut
// to maxWhere bytes between whole characters or escapes.
func capWhere(w string) string {
	var b strings.Builder
	for i := 0; i < len(w); {
		r, n := utf8.DecodeRuneInString(w[i:])
		var unit string
		switch {
		case r == utf8.RuneError && n == 1:
			unit = fmt.Sprintf(`\x%02x`, w[i])
		case r < 0x20, r == 0x7f:
			unit = fmt.Sprintf(`\x%02x`, r)
		case r >= 0x80 && r < 0xa0, bidiControl(r):
			unit = fmt.Sprintf(`\u%04x`, r)
		case r == '\\':
			unit = `\\`
		default:
			unit = w[i : i+n]
		}
		if b.Len()+len(unit) > maxWhere {
			break
		}
		b.WriteString(unit)
		i += n
	}
	return b.String()
}

// bidiControl reports whether r reorders the text around it (the embeddings, overrides and
// isolates, and the marks).
func bidiControl(r rune) bool {
	return (r >= 0x202a && r <= 0x202e) || (r >= 0x2066 && r <= 0x2069) || r == 0x200e || r == 0x200f || r == 0x061c
}

// CheckPlacement reports what's wrong with one placement ("header:Authorization", "basic:user",
// "query:api_key", "body:api_key"), nil when nothing is.
func CheckPlacement(s string) error {
	_, err := parsePlace(s)
	return err
}
