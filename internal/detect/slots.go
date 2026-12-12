package detect

import (
	"encoding/base64"
	"encoding/json"
	"io"
	"net/url"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// slotList is formats.json's slots: the names whose value is a secret's position.
type slotList struct {
	Header  nameRule `json:"header"`
	Field   nameRule `json:"field"`
	Exclude []string `json:"exclude"`
}

// nameRule matches a normalized name that is one of Exact, or ends in one of Suffix, or is one of Suffix without
// its leading "_".
type nameRule struct {
	Exact  []string `json:"exact"`
	Suffix []string `json:"suffix"`
}

func (r nameRule) match(n string) bool {
	for _, e := range r.Exact {
		if n == e {
			return true
		}
	}
	for _, s := range r.Suffix {
		if strings.HasSuffix(n, s) || n == strings.TrimPrefix(s, "_") {
			return true
		}
	}
	return false
}

var slotNames slotList

// IsSlot reports whether a name at a position is a secret slot by formats.json's list: a header, a JSON or form
// field, or a query parameter (as a field), its name normalized (Normalize), no exclusion matching.
func IsSlot(w Where, name string) bool {
	rulesOnce.Do(loadRules)
	n := Normalize(name)
	for _, e := range slotNames.Exclude {
		if n == e || strings.HasSuffix(n, "_"+e) {
			return false
		}
	}
	switch w {
	case Header:
		return slotNames.Header.match(n)
	case Field, Query:
		return slotNames.Field.match(n)
	}
	return false
}

// PlacementSlot is the slot a credential's placement names ("header:X-Key" to "header:x_key", "query:key",
// "body:key" to "field:key", "basic:user" and "basic:password" to "header:authorization"), as Slots.Extra holds
// it; false for a placement that names none.
func PlacementSlot(p string) (string, bool) {
	kind, name, ok := strings.Cut(p, ":")
	if !ok || name == "" {
		return "", false
	}
	switch kind {
	case "header":
		return "header:" + Normalize(name), true
	case "query":
		return "query:" + Normalize(name), true
	case "body":
		return "field:" + Normalize(name), true
	case "basic":
		return "header:authorization", true
	}
	return "", false
}

// Slots is the slot detector: the value in a secret slot that no known detector covers, a candidate (Known false,
// kind "slot/<name>"). Slots exist only in structured places: at a header, field or query position the whole value
// is the slot's; a whole body (Body) gives a JSON document's members or SSE data lines' JSON, a form body (Form) its
// pairs, a URL (URL) its query's and fragment's pairs and a random userinfo user. Free text (Text) has none.
type Slots struct {
	// Extra are further slots, "header:x_key", "field:x" or "query:x" (normalized): a credential's
	// placements (PlacementSlot) and the names a registered format's In lists. An exclusion never removes one.
	Extra []string
	// Not are not_secrets' slot entries: names (on one host, with Host) that aren't slots.
	Not []NotSecret
	// Scoped are the suite's slot-, host- and path-scoped formats (Config.Scoped), run on the values the detector
	// reads at their positions: a header, a JSON member, a form or query pair, a path segment.
	Scoped Detector
	// Keep are placeholders and substitutes: a Basic credential whose password is one isn't a slot value.
	Keep []string
	// spare are not_secrets entries with a pattern and a slot list (Config.Slots): a value at one of those slots (on
	// the entry's host) that the anchored pattern matches whole isn't a slot value.
	spare []spareEntry
}

type spareEntry struct {
	NotSecret
	re *regexp.Regexp
}

// spared reports whether v, at a position, is a value a not_secrets pattern spares at that slot.
func (s *Slots) spared(v string, at Position) bool {
	key := at.Where.String() + ":" + Normalize(at.Name)
	for _, e := range s.spare {
		if e.Host != "" && !strings.EqualFold(e.Host, at.Host) {
			continue
		}
		for _, in := range e.In {
			if w, name, err := parseIn(in); err == nil && w.String()+":"+name == key && e.re.MatchString(v) {
				return true
			}
		}
	}
	return false
}

// Detect finds the slots' values in text at a position.
func (s *Slots) Detect(text string, at Position) []Span {
	if s == nil || text == "" {
		return nil
	}
	switch at.Where {
	case Header, Field, Query:
		return s.structured(text, at)
	case Body:
		return s.body(text, at.Host)
	case Form:
		return s.pairs(text, 0, len(strings.TrimRight(text, " \t\r\n")), Field, at.Host)
	case URL:
		return s.url(text)
	}
	return nil
}

// slot reports whether the position's name is a slot: not spared by Not, then Extra, then the list.
func (s *Slots) slot(at Position) bool {
	n := Normalize(at.Name)
	if n == "" {
		return false
	}
	key := at.Where.String() + ":" + n
	for _, e := range s.Not {
		if e.Host != "" && !strings.EqualFold(e.Host, at.Host) {
			continue
		}
		for _, in := range e.In {
			if w, name, err := parseIn(in); err == nil && w.String()+":"+name == key {
				return false
			}
		}
	}
	for _, x := range s.Extra {
		if x == key {
			return true
		}
	}
	return IsSlot(at.Where, at.Name)
}

func authName(name string) bool {
	n := Normalize(name)
	return n == "authorization" || n == "proxy_authorization"
}

// schemeRE is an Authorization value's scheme word and the blanks after it.
var schemeRE = regexp.MustCompile(`^([A-Za-z][A-Za-z0-9_-]*)[ \t]+`)

// structured reads a whole value at a structured position: an Authorization value's credential after its scheme
// word, the scoped formats on it, then the slot.
func (s *Slots) structured(v string, at Position) []Span {
	a, scheme := 0, ""
	if authName(at.Name) {
		if m := schemeRE.FindStringSubmatchIndex(v); m != nil {
			a, scheme = m[1], v[m[2]:m[3]]
		}
	}
	return shift(s.eval(v[a:], scheme, at), a)
}

// eval reads one value (a credential, after any scheme word) at its position: the scoped formats' matches, then
// the slot's span over the whole value when the name is a slot and the value can be a secret's.
func (s *Slots) eval(v, scheme string, at Position) []Span {
	var out []Span
	if s.Scoped != nil && v != "" {
		out = append(out, s.Scoped.Detect(v, at)...)
	}
	if !s.slot(at) {
		return out
	}
	kind := "slot/" + SlotName(at.Name)
	if strings.EqualFold(scheme, "basic") {
		if check, ok := s.credCheck(v); ok {
			out = append(out, Span{Start: 0, End: len(v), Kind: kind, Check: check})
		}
		return out
	}
	if s.slotValue(v) && !s.spared(v, at) {
		out = append(out, Span{Start: 0, End: len(v), Kind: kind})
	}
	return out
}

// credCheck is what the randomness test reads of a Basic credential's base64 user:password: the password, or the user when the password is empty or under MinLen and the user isn't; false when
// the credential is a placeholder's (its password, or its user with no password, a Keep value) or can't be a
// secret.
func (s *Slots) credCheck(v string) (string, bool) {
	cred, ok := decodeB64(v)
	if !ok {
		return "", s.slotValue(v)
	}
	user, pass, ok := strings.Cut(cred, ":")
	if !ok {
		return "", s.slotValue(cred)
	}
	if s.kept(pass) || pass == "" && s.kept(user) {
		return "", false
	}
	check := pass
	if pass == "" || len(pass) < MinLen && len(user) >= MinLen {
		check = user
	}
	if !s.slotValue(check) || s.kept(check) {
		return "", false
	}
	return check, true
}

func decodeB64(v string) (string, bool) {
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding} {
		if b, err := enc.DecodeString(v); err == nil && utf8.Valid(b) {
			return string(b), true
		}
	}
	return "", false
}

// slotValue reports whether v can be a slot's value: MinLen bytes or more, no whitespace, not a stand-in, a
// variable's name standing in (YOUR_API_KEY) nor a Keep value.
func (s *Slots) slotValue(v string) bool {
	if len(v) < MinLen || strings.IndexFunc(v, unicode.IsSpace) >= 0 || StandIn(v) || envStandInRE.MatchString(v) {
		return false
	}
	return !s.kept(v)
}

var envStandInRE = regexp.MustCompile(`^[A-Z]+(?:_[A-Z]+)+$`)

func (s *Slots) kept(v string) bool {
	if v == "" {
		return false
	}
	for _, k := range s.Keep {
		if k != "" && (v == k || v == url.QueryEscape(k)) {
			return true
		}
	}
	return false
}

func shift(spans []Span, by int) []Span {
	for i := range spans {
		spans[i].Start += by
		spans[i].End += by
	}
	return spans
}

// mapSpans puts spans found in the decoded value v into the raw text's [a, b): as they are when the raw is the value
// (direct), and otherwise as the whole raw value, never cut inside an escape, a candidate's Check then the decoded
// bytes it covered (unless it has one), so the randomness test never reads the escapes.
func mapSpans(spans []Span, v string, a, b int, direct bool) []Span {
	for k, sp := range spans {
		if direct {
			spans[k].Start += a
			spans[k].End += a
			continue
		}
		if !sp.Known && sp.Check == "" && 0 <= sp.Start && sp.Start < sp.End && sp.End <= len(v) {
			spans[k].Check = v[sp.Start:sp.End]
		}
		spans[k].Start, spans[k].End = a, b
	}
	return spans
}

// url reads the URL u: its userinfo's user (a slot when it looks random), each path segment at its host (for
// path-scoped formats), and its query's and fragment's pairs as query parameters at its host, each value whole. Text
// without "://" is none.
func (s *Slots) url(u string) []Span {
	var out []Span
	p := strings.Index(u, "://")
	if p < 0 {
		return nil
	}
	p += 3
	ae := len(u)
	if k := strings.IndexAny(u[p:], "/?#"); k >= 0 {
		ae = p + k
	}
	auth := u[p:ae]
	if at := strings.LastIndexByte(auth, '@'); at >= 0 {
		user, _, _ := strings.Cut(auth[:at], ":")
		if Random(user) && !StandIn(user) && !s.kept(user) {
			out = append(out, Span{Start: p, End: p + len(user), Kind: "slot/userinfo"})
		}
	}
	host := urlHost(u)
	rest := u[ae:]
	path, query, frag := rest, "", ""
	if k := strings.IndexByte(path, '#'); k >= 0 {
		path, frag = path[:k], path[k+1:]
	}
	if k := strings.IndexByte(path, '?'); k >= 0 {
		path, query = path[:k], path[k+1:]
	}
	if s.Scoped != nil {
		off := ae
		for _, seg := range strings.Split(path, "/") {
			if seg != "" {
				out = append(out, shift(s.Scoped.Detect(seg, Position{Where: Path, Host: host}), off)...)
			}
			off += len(seg) + 1
		}
	}
	if query != "" {
		qoff := ae + len(path) + 1
		out = append(out, s.pairs(u, qoff, qoff+len(query), Query, host)...)
	}
	if strings.Contains(frag, "=") {
		out = append(out, s.pairs(u, len(u)-len(frag), len(u), Query, host)...)
	}
	return out
}

// urlHost is the URL u's host, lower case, without its userinfo, port or trailing dot; "" when u has no "://".
func urlHost(u string) string {
	p := strings.Index(u, "://")
	if p < 0 {
		return ""
	}
	auth := u[p+3:]
	if k := strings.IndexAny(auth, "/?#"); k >= 0 {
		auth = auth[:k]
	}
	if at := strings.LastIndexByte(auth, '@'); at >= 0 {
		auth = auth[at+1:]
	}
	return strings.TrimSuffix(strings.ToLower(hostOnly(auth)), ".")
}

// hostOnly is a URL authority's host without its port.
func hostOnly(hostport string) string {
	if strings.HasPrefix(hostport, "[") {
		if k := strings.IndexByte(hostport, ']'); k >= 0 {
			return hostport[1:k]
		}
		return hostport
	}
	if k := strings.LastIndexByte(hostport, ':'); k >= 0 {
		return hostport[:k]
	}
	return hostport
}

// pairs reads text[a:b] as name=value pairs joined by "&", each value whole at Position{w, name, host}.
func (s *Slots) pairs(text string, a, b int, w Where, host string) []Span {
	var out []Span
	for i := a; i < b; {
		e := strings.IndexByte(text[i:b], '&')
		if e < 0 {
			e = b
		} else {
			e += i
		}
		if eq := strings.IndexByte(text[i:e], '='); eq > 0 {
			name, vs, ve := text[i:i+eq], i+eq+1, e
			if ve > vs {
				if n, err := url.QueryUnescape(name); err == nil {
					name = n
				}
				out = append(out, shift(s.eval(text[vs:ve], "", Position{Where: w, Name: name, Host: host}), vs)...)
			}
		}
		i = e + 1
	}
	return out
}

// body reads a whole body: a JSON document's members, or SSE data lines' JSON, each value whole. A form is read only
// as one (Form); any other body has no slots.
func (s *Slots) body(text, host string) []Span {
	if trim := strings.TrimSpace(text); trim != "" && (trim[0] == '{' || trim[0] == '[') && json.Valid([]byte(text)) {
		return s.jsonDoc(text, 0, host)
	}
	var out []Span
	// Lines end in CR, LF or CRLF, and one BOM may lead, as the event-stream standard has them.
	for off := len(text) - len(strings.TrimPrefix(text, "\uFEFF")); off < len(text); {
		l := text[off:]
		if end := strings.IndexAny(l, "\r\n"); end >= 0 {
			l = l[:end]
		}
		if rest, ok := strings.CutPrefix(l, "data:"); ok {
			start := off + len("data:")
			lead := len(rest) - len(strings.TrimLeft(rest, " \t"))
			doc := rest[lead:]
			if doc != "" && (doc[0] == '{' || doc[0] == '[') && json.Valid([]byte(doc)) {
				out = append(out, s.jsonDoc(doc, start+lead, host)...)
			}
		}
		off += len(l) + 1
	}
	return out
}

// jsonDoc reads the valid JSON document doc, at offset off of the text, member by member: each string value at
// Position{Field, its member's name, host} (an array's elements take its member's), structured, its spans over
// its raw bytes between the quotes (all of them unless the raw is the value itself).
func (s *Slots) jsonDoc(doc string, off int, host string) []Span {
	type frame struct {
		object, wantKey bool
		name            string
	}
	var out []Span
	var stack []*frame
	dec := json.NewDecoder(strings.NewReader(doc))
	dec.UseNumber()
	for {
		tok, err := dec.Token()
		if err == io.EOF || err != nil {
			break
		}
		end := int(dec.InputOffset())
		var top *frame
		if len(stack) > 0 {
			top = stack[len(stack)-1]
		}
		switch v := tok.(type) {
		case json.Delim:
			switch v {
			case '{':
				stack = append(stack, &frame{object: true, wantKey: true})
			case '[':
				name := ""
				if top != nil {
					name = top.name
				}
				stack = append(stack, &frame{name: name})
			default:
				stack = stack[:len(stack)-1]
				if len(stack) > 0 && stack[len(stack)-1].object {
					stack[len(stack)-1].wantKey = true
				}
			}
		case string:
			if top != nil && top.object && top.wantKey {
				top.name, top.wantKey = v, false
				continue
			}
			name := ""
			if top != nil {
				name = top.name
				if top.object {
					top.wantKey = true
				}
			}
			start := rawStringStart(doc, end)
			if name == "" || start < 0 {
				continue
			}
			raw := doc[start+1 : end-1]
			direct := raw == v
			spans := s.structured(v, Position{Where: Field, Name: name, Host: host})
			out = append(out, mapSpans(spans, v, off+start+1, off+end-1, direct)...)
		default:
			if top != nil && top.object {
				top.wantKey = true
			}
		}
	}
	return out
}

// rawStringStart is the offset of the opening quote of the JSON string that ends (after its closing quote) at end.
func rawStringStart(doc string, end int) int {
	for k := end - 2; k >= 0; k-- {
		if doc[k] != '"' {
			continue
		}
		n := 0
		for j := k - 1; j >= 0 && doc[j] == '\\'; j-- {
			n++
		}
		if n%2 == 0 {
			return k
		}
	}
	return -1
}
