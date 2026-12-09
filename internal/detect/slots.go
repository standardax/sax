package detect

import (
	"encoding/base64"
	"encoding/json"
	"io"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// slotList is formats.json's slots: the names whose value is a secret's position.
type slotList struct {
	Header  nameRule `json:"header"`
	Env     nameRule `json:"env"`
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

// IsSlot reports whether a name at a position is a secret slot by formats.json's list: a header, a variable, a
// JSON or form field, or a query parameter (as a field), its name normalized (Normalize), no exclusion matching.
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
	case Env:
		return slotNames.Env.match(n)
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
// kind "slot/<name>"). At a structured position (Header, Field, Query, Env) the whole value is the slot's; in a whole
// body (Body) a JSON document's members, SSE data lines' JSON and a form's pairs are read the same way; in free text
// (Text, and a body's text) six fixed syntaxes find slots, each value cut at whitespace, a quote, a control byte or
// one of ; | & $ ` ( ) < > \ #, so a slot never takes a command, and a value that is a path or a URL is none.
type Slots struct {
	// Extra are further slots, "header:x_key", "field:x", "query:x" or "env:x" (normalized): a credential's
	// placements (PlacementSlot) and the names a registered format's In lists. An exclusion never removes one.
	Extra []string
	// Not are not_secrets' slot entries: names (on one host, with Host) that aren't slots.
	Not []NotSecret
	// Scoped are the suite's slot-, host- and path-scoped formats (Config.Scoped), run on the values the detector
	// reads at their positions: a JSON member, a form or query pair, a path segment, a slot found in text.
	Scoped Detector
	// Keep are placeholders and substitutes: a Basic credential whose password is one isn't a slot value.
	Keep []string
}

// Detect finds the slots' values in text at a position.
func (s *Slots) Detect(text string, at Position) []Span {
	if s == nil || text == "" {
		return nil
	}
	switch at.Where {
	case Header, Field, Query, Env:
		return s.structured(text, at, true)
	case Body:
		return s.body(text, at)
	case Form:
		// A form body: each pair's value whole, whatever it holds; its text by the free-text syntaxes too.
		end := len(strings.TrimRight(text, " \t\r\n"))
		return append(s.free(text, at.Host), s.pairs(text, 0, end, Field, at.Host, false)...)
	case Text:
		return s.free(text, at.Host)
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
// word, the scoped formats on it, then the slot. A value whose name isn't a slot is read as free text with free.
func (s *Slots) structured(v string, at Position, free bool) []Span {
	a, scheme := 0, ""
	if authName(at.Name) {
		if m := schemeRE.FindStringSubmatchIndex(v); m != nil {
			a, scheme = m[1], v[m[2]:m[3]]
		}
	}
	out := shift(s.eval(v[a:], scheme, at), a)
	if free && !s.slot(at) {
		out = append(out, s.free(v, at.Host)...)
	}
	return out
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
		if check, ok := s.credCheck(v, true); ok {
			out = append(out, Span{Start: 0, End: len(v), Kind: kind, Check: check})
		}
		return out
	}
	if s.slotValue(v) {
		out = append(out, Span{Start: 0, End: len(v), Kind: kind})
	}
	return out
}

// credCheck is what the randomness test reads of a user:password credential (Basic's base64 when b64, curl's -u
// as it is): the password, or the user when the password is empty or under MinLen and the user isn't; false when
// the credential is a placeholder's (its password, or its user with no password, a Keep value) or can't be a
// secret.
func (s *Slots) credCheck(v string, b64 bool) (string, bool) {
	cred := v
	if b64 {
		dec, ok := decodeB64(v)
		if !ok {
			return "", s.slotValue(v)
		}
		cred = dec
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

// stopByte reports whether c ends a free-text value: whitespace, a control byte, a quote or a shell
// metacharacter.
func stopByte(c byte) bool {
	return c <= ' ' || c == 0x7f || strings.IndexByte("\"';|&$`()<>\\#", c) >= 0
}

// cutEnd is where a free-text value starting at i ends.
func cutEnd(text string, i int) int {
	for i < len(text) && !stopByte(text[i]) {
		i++
	}
	return i
}

// freeValue reads a free-text value at i: unquoted from an opening " or ', cut (cutEnd), and none when it starts
// with "/", "~" or "." or holds "://" (a path or a URL). It returns the value's bounds, or ok false.
func freeValue(text string, i int) (int, int, bool) {
	if i < len(text) && (text[i] == '"' || text[i] == '\'') {
		i++
	}
	j := cutEnd(text, i)
	if j == i || !plainValue(text[i:j]) {
		return 0, 0, false
	}
	return i, j, true
}

func plainValue(v string) bool {
	return v != "" && v[0] != '/' && v[0] != '~' && v[0] != '.' && !strings.Contains(v, "://")
}

var (
	// hdrRE is a header line's name and colon: at a line's start, after a quote or after an escaped newline.
	hdrRE = regexp.MustCompile(`(?m)(?:^|["']|\\n)[ \t]*([A-Za-z][A-Za-z0-9_-]{0,63})[ \t]*:[ \t]*`)
	// envRE is an upper-case assignment's name.
	envRE = regexp.MustCompile(`(?:^|[^A-Za-z0-9_$])([A-Z][A-Z0-9_]{0,63})=`)
	// jsonRE is a JSON member's name, colon and opening quote, the quotes escaped (JSON held in a JSON string) or not.
	jsonRE = regexp.MustCompile(`(\\?)"([A-Za-z_$][A-Za-z0-9_.$-]{0,63})\\?"[ \t]*:[ \t]*(\\?)"`)
	// flagRE is a flag given with "=".
	flagRE = regexp.MustCompile(`(?:^|[\s"'])--?([A-Za-z][A-Za-z0-9_-]{0,63})=`)
	// userRE is curl's -u or --user and what separates it from its value.
	userRE = regexp.MustCompile(`(?:^|\s)(?:-u|--user)(?:[ \t]+|=)`)
	curlRE = regexp.MustCompile(`\bcurl\b`)
	// urlRE is a URL in text.
	urlRE = regexp.MustCompile("[A-Za-z][A-Za-z0-9+.-]*://[^\\s\"'<>\\\\`\\x00-\\x1f\\x7f]+")
)

// free finds the slots in free text by the six syntaxes: a header line, an upper-case assignment, a JSON member, a
// URL's query and fragment pairs, userinfo and path segments, a flag given with "=", and curl's -u.
func (s *Slots) free(text, host string) []Span {
	var out []Span
	// 1. Header lines.
	for _, m := range hdrRE.FindAllStringSubmatchIndex(text, -1) {
		name := text[m[2]:m[3]]
		at := Position{Where: Header, Name: name, Host: host}
		i, scheme := m[1], ""
		if authName(name) {
			if i < len(text) && (text[i] == '"' || text[i] == '\'') {
				i++ // a quoted value: its scheme word is inside the quotes
			}
			if sm := schemeRE.FindStringSubmatchIndex(text[i:]); sm != nil {
				scheme = text[i+sm[2] : i+sm[3]]
				i += sm[1]
			}
		}
		if a, b, ok := freeValue(text, i); ok {
			out = append(out, shift(s.eval(text[a:b], scheme, at), a)...)
		}
	}
	// 2. Upper-case assignments.
	for _, m := range envRE.FindAllStringSubmatchIndex(text, -1) {
		at := Position{Where: Env, Name: text[m[2]:m[3]], Host: host}
		if a, b, ok := freeValue(text, m[1]); ok {
			out = append(out, shift(s.eval(text[a:b], "", at), a)...)
		}
	}
	// 3. JSON members.
	for _, m := range jsonRE.FindAllStringSubmatchIndex(text, -1) {
		at := Position{Where: Field, Name: text[m[4]:m[5]], Host: host}
		out = append(out, s.jsonMember(text, m[1], m[7] > m[6], at)...)
	}
	// 4. URLs.
	for _, m := range urlRE.FindAllStringIndex(text, -1) {
		out = append(out, s.url(text, m[0], m[1])...)
	}
	// 5. Flags given with "=".
	for _, m := range flagRE.FindAllStringSubmatchIndex(text, -1) {
		at := Position{Where: Field, Name: text[m[2]:m[3]], Host: host}
		if a, b, ok := freeValue(text, m[1]); ok {
			out = append(out, shift(s.eval(text[a:b], "", at), a)...)
		}
	}
	// 6. curl's -u.
	for _, m := range userRE.FindAllStringIndex(text, -1) {
		if !curlRE.MatchString(text[logicalLineStart(text, m[0]):m[0]]) {
			continue
		}
		a, b, ok := freeValue(text, m[1])
		if !ok || !strings.Contains(text[a:b], ":") {
			continue
		}
		if check, ok := s.credCheck(text[a:b], false); ok {
			out = append(out, Span{Start: a, End: b, Kind: "slot/user", Check: check})
		}
	}
	return out
}

// logicalLineStart is where the line holding i starts, following backslash line continuations back, at most
// lineBack bytes (so a text of many continued lines is read in linear time).
const lineBack = 4096

func logicalLineStart(text string, i int) int {
	floor := max(0, i-lineBack)
	for {
		nl := strings.LastIndexByte(text[floor:i], '\n')
		if nl < 0 {
			return floor
		}
		nl += floor
		j := nl
		if j > 0 && text[j-1] == '\r' {
			j--
		}
		if j > 0 && text[j-1] == '\\' {
			if i = j - 1; i <= floor {
				return floor
			}
			continue
		}
		return nl + 1
	}
}

// jsonMember reads the string value starting at i (after its opening quote) of a JSON member found in free text:
// with escaped quotes (JSON in a JSON string), up to the first stop byte; otherwise decoded escape by escape, up to
// a decoded stop byte, its span the raw bytes read.
func (s *Slots) jsonMember(text string, i int, escaped bool, at Position) []Span {
	if escaped {
		j := cutEnd(text, i)
		if j == i || !plainValue(text[i:j]) {
			return nil
		}
		return shift(s.eval(text[i:j], "", at), i)
	}
	var dec strings.Builder
	j, direct := i, true
loop:
	for j < len(text) {
		c := text[j]
		if c == '\\' {
			if j+1 >= len(text) {
				break
			}
			switch text[j+1] {
			case '/':
				dec.WriteByte('/')
				j += 2
				direct = false
				continue
			case 'u':
				if j+6 > len(text) {
					break loop
				}
				n, err := strconv.ParseUint(text[j+2:j+6], 16, 32)
				r := rune(n)
				if err != nil || unicode.IsSpace(r) || r < utf8.RuneSelf && stopByte(byte(r)) {
					break loop
				}
				dec.WriteRune(r)
				j += 6
				direct = false
				continue
			}
			break
		}
		if stopByte(c) {
			break
		}
		dec.WriteByte(c)
		j++
	}
	v := dec.String()
	if j == i || !plainValue(v) {
		return nil
	}
	return mapSpans(s.eval(v, "", at), i, j, direct)
}

// mapSpans puts spans found in a decoded value into the raw text's [a, b): as they are when the raw is the value
// (direct), and otherwise as the whole raw value, never cut inside an escape.
func mapSpans(spans []Span, a, b int, direct bool) []Span {
	for k := range spans {
		if direct {
			spans[k].Start += a
			spans[k].End += a
		} else {
			spans[k].Start, spans[k].End = a, b
		}
	}
	return spans
}

// url reads the URL text[a:b]: its userinfo's user (a slot when it looks random), each path segment at its host
// (for path-scoped formats), and its query's and fragment's pairs as query parameters at its host.
func (s *Slots) url(text string, a, b int) []Span {
	var out []Span
	u := text[a:b]
	p := strings.Index(u, "://") + 3
	ae := len(u)
	if k := strings.IndexAny(u[p:], "/?#"); k >= 0 {
		ae = p + k
	}
	auth := u[p:ae]
	hostport := auth
	if at := strings.LastIndexByte(auth, '@'); at >= 0 {
		user, _, _ := strings.Cut(auth[:at], ":")
		hostport = auth[at+1:]
		if Random(user) && !StandIn(user) && !s.kept(user) && cutEnd(user, 0) == len(user) {
			out = append(out, Span{Start: a + p, End: a + p + len(user), Kind: "slot/userinfo"})
		}
	}
	host := strings.ToLower(hostOnly(hostport))
	rest := u[ae:]
	path, query, frag := rest, "", ""
	if k := strings.IndexByte(path, '#'); k >= 0 {
		path, frag = path[:k], path[k+1:]
	}
	if k := strings.IndexByte(path, '?'); k >= 0 {
		path, query = path[:k], path[k+1:]
	}
	if s.Scoped != nil {
		off := a + ae
		for _, seg := range strings.Split(path, "/") {
			if seg != "" {
				out = append(out, shift(s.Scoped.Detect(seg, Position{Where: Path, Host: host}), off)...)
			}
			off += len(seg) + 1
		}
	}
	qoff := a + ae + len(path) + 1
	out = append(out, s.pairs(text, qoff, qoff+len(query), Query, host, true)...)
	if strings.Contains(frag, "=") {
		foff := b - len(frag)
		out = append(out, s.pairs(text, foff, b, Query, host, true)...)
	}
	return out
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

// pairs reads text[a:b] as name=value pairs joined by "&", each value at Position{w, name, host}: cut at a stop
// byte in free text (cut), whole in a form body.
func (s *Slots) pairs(text string, a, b int, w Where, host string, cut bool) []Span {
	var out []Span
	for i := a; i < b; {
		e := strings.IndexByte(text[i:b], '&')
		if e < 0 {
			e = b
		} else {
			e += i
		}
		if eq := strings.IndexByte(text[i:e], '='); eq > 0 {
			name, vs := text[i:i+eq], i+eq+1
			ve := e
			if cut {
				ve = min(cutEnd(text, vs), e)
			}
			if ve > vs && (!cut || plainValue(text[vs:ve])) {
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

// body reads a whole body: a JSON document's members, or SSE data lines' JSON, structured (the whole value), and
// its text by the free-text syntaxes as well. A form is read only as one (Form): a body that merely looks like a
// form (a terminal's WebSocket message) is free text.
func (s *Slots) body(text string, at Position) []Span {
	out := s.free(text, at.Host)
	trim := strings.TrimSpace(text)
	switch {
	case trim != "" && (trim[0] == '{' || trim[0] == '[') && json.Valid([]byte(text)):
		return append(out, s.jsonDoc(text, 0, at.Host)...)
	}
	off := 0
	for _, line := range strings.SplitAfter(text, "\n") {
		l := strings.TrimRight(line, "\r\n")
		if rest, ok := strings.CutPrefix(l, "data:"); ok {
			start := off + len("data:")
			lead := len(rest) - len(strings.TrimLeft(rest, " \t"))
			doc := rest[lead:]
			if doc != "" && (doc[0] == '{' || doc[0] == '[') && json.Valid([]byte(doc)) {
				out = append(out, s.jsonDoc(doc, start+lead, at.Host)...)
			}
		}
		off += len(line)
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
			spans := s.structured(v, Position{Where: Field, Name: name, Host: host}, false)
			out = append(out, mapSpans(spans, off+start+1, off+end-1, direct)...)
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
