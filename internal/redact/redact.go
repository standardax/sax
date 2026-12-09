// Package redact is the one place that knows the forms a secret takes in text, and replaces
// them. The proxy uses it for its record (each real value becomes its placeholder, encoded the
// same way), the runner for what a run folder keeps (each real value becomes a marker naming it),
// and the API callers for error messages (with Options.KeyShaped).
//
// A value's forms are: raw; query-escaped and path-escaped (with upper- and lowercase hex);
// JSON-escaped (with and without HTML escaping, with "/" or "\/"); standard, raw standard, URL
// and raw URL base64, and the value's base64 inside a longer base64 text at any byte alignment
// (standard or URL alphabet; left out with Options.OwnBase64, as the proxy's echo shield does). For two values of one Set (a credential's parts), base64 of "a:b" in each of those encodings, as HTTP Basic sends them. Any
// "Basic <base64>" in the text is also decoded, redacted and encoded again, which catches a value
// paired with one that isn't known.
//
// Values shorter than MinLen are never redacted: they'd turn up in unrelated text and mangle it.
// sax refuses credential values shorter than MinLen, so this only skips what can't be a secret.
package redact

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"net/url"
	"regexp"
	"sort"
	"strings"

	"github.com/standardax/sax/internal/detect"
)

// MinLen is the shortest value redacted, and the shortest credential value sax accepts.
const MinLen = 8

// PartialMin is the shortest tail TrimPartial drops: a cut body may keep fewer bytes of a value.
const PartialMin = 4

// Redacted is what Options.KeyShaped replaces a key-shaped string with, and what a Secret with
// no To becomes.
const Redacted = "[redacted]"

// Marker is the runner's stand-in for a real value: it names the credential and part, so a
// redacted file still shows which secret was there.
func Marker(credential, part string) string { return "[redacted " + credential + "/" + part + "]" }

// MarkerRE matches what Marker makes, its credential (or kind) as the first group.
var MarkerRE = regexp.MustCompile(`\[redacted ([^\]\s/]+)/[^\]\s]+\]`)

// KeyShapedRE matches anything shaped like an API key: APIs echo a key, or part of it, in errors,
// and sax.lock must never hold one. The shapes: sk-, pk- or rk- and a key-like run; sk_, pk_ or rk_
// then live_ or test_ and a run; xox and a letter, then a dash and a run; gh, a letter and an
// underscore, then a run; and AKIA and 16 capitals or digits. After an sk-/pk-/rk- dash come six
// characters or more holding a digit, an upper-case letter or a mask's "*", or a run of 16 letters,
// longer than words are, so names such as "sk-learn-docs" aren't taken for keys. Masked and
// truncated keys match too: this scrubs messages, not the record (internal/detect's formats do).
var KeyShapedRE = regexp.MustCompile(`\b(?:(?:sk|pk|rk)-(?:[a-z._\-]{5,}[A-Z0-9*][A-Za-z0-9_*.\-]*|[a-z._\-]{4}[A-Z0-9*][A-Za-z0-9_*.\-]+|[a-z._\-]{3}[A-Z0-9*][A-Za-z0-9_*.\-]{2,}|[a-z._\-]{2}[A-Z0-9*][A-Za-z0-9_*.\-]{3,}|[a-z._\-][A-Z0-9*][A-Za-z0-9_*.\-]{4,}|[A-Z0-9*][A-Za-z0-9_*.\-]{5,}|[A-Za-z0-9_*.\-]*[a-z]{16,}[A-Za-z0-9_*.\-]*)|(?:sk|pk|rk)_(?:live|test)_[A-Za-z0-9]{8,}|xox[abpr]-[A-Za-z0-9-]{4,}|gh[pousr]_[A-Za-z0-9]{20,}|AKIA[0-9A-Z]{16})`)

// Secret is a real value and what it becomes.
type Secret struct {
	Value string
	To    string // "" for Redacted
	// Learned is a value learned from what the agent sent or got (a secret it obtained itself),
	// which the agent can choose: it's never redacted from a URL's scheme, host or path, nor from a
	// name (Structural, URL).
	Learned bool
}

// Set is related values, such as one credential's parts: base64 of "a:b" for every two of them
// is redacted too.
type Set []Secret

// Options say how a Redactor replaces.
type Options struct {
	// Encoded encodes To the way each form encodes Value: the URL-escaped value becomes the
	// URL-escaped To, the base64 the base64. The proxy's placeholders and substitutes keep their
	// shape this way. Otherwise every form becomes To as it is.
	Encoded bool
	// KeyShaped also replaces anything matching KeyShapedRE with Redacted.
	KeyShaped bool

	// Patterns also replace, after the values, anything matching one of them (a suite's
	// Product.KeyPatterns: credentials the agent obtained itself) with PatternTo (Redacted when
	// ""), unless the match lies within one of Keep.
	Patterns  []*regexp.Regexp
	PatternTo string
	// URIPasswords also replaces the password of a URI's userinfo (scheme://user:password@host,
	// slashes JSON-escaped or not) with Redacted, keeping the scheme, user and host, unless it's one
	// of Keep, a marker, or a template's stand-in ("$PASSWORD", "{password}", "<password>", "****").
	URIPasswords bool
	// Formats also replace, after the values, every match of the built-in secret formats
	// (detect.Builtin: prefixed keys, access key IDs, JWTs, PEM private keys, URIs' passwords) with
	// "[redacted format/<id>]", and Registered (detect.Compile: a suite's SecretFormats) every
	// match of its formats with "[redacted format/<name>]", unless the match lies within one of Keep
	// or overlaps a marker; NotSecrets (detect.CompileNotSecrets) spare built-in matches they match
	// whole, never a registered one. They run at detect.Position{}: free text.
	Formats    bool
	Registered detect.Detector
	NotSecrets []*regexp.Regexp
	// Slots also replaces a secret slot's value (detect.Slots) with "[redacted slot/<name>]", where no value or
	// format covers it: in free text by its fixed syntaxes, and at the position At names. A copy is used, holding
	// Keep. The record's redactors set it, never what the agent gets.
	Slots *detect.Slots

	// Keep are values Formats, Registered, Patterns, URIPasswords and KeyShaped leave alone:
	// placeholders and substitutes.
	Keep []string
	// MinLen is the shortest value (and form of one, and Keep) redacted; 0 is the package's MinLen.
	MinLen int
	// OwnBase64 limits a value's base64 forms to its own four encodings (of the value, and of a
	// Set's "a:b"), leaving out its forms inside a longer base64 text at the three alignments. The
	// proxy's echo shield, which rewrites what the agent gets, uses it: rewriting legitimate
	// response data at every alignment (a JWT's claims holding a client id) distorts what a run
	// measures, and a vendor echoing a secret base64-encoded at an odd offset is rare. The record
	// and the runner keep every alignment.
	OwnBase64 bool
}

// Redactor replaces every form of a fixed list of values in one pass, longest first.
type Redactor struct {
	rep   *strings.Replacer
	forms []string          // every form of every value, longest first
	to    map[string]string // each form's replacement
	first [256][][]byte     // forms by their first byte, longest first (Reader)
	keys  bool
	pats  []*regexp.Regexp
	patTo string
	uris  bool
	keep  []string
	// set is the formats' pass (Options.Formats, Registered), nil without one.
	set *detect.Set
	// learned are the forms only learned values have (Secret.Learned), and fixed the same
	// Redactor without the learned values (Structural); both nil when there are none.
	learned map[string]bool
	fixed   *Redactor
}

// TextForms are a value's forms in a URL, a form body or a JSON string: raw, query-escaped and
// path-escaped (with upper- and lowercase hex), and JSON-escaped (with and without HTML escaping,
// with "/" as it is or as "\/"), without duplicates.
func TextForms(v string) []string {
	var out []string
	for _, enc := range textEnc {
		out = append(out, enc(v))
	}
	return uniq(out)
}

// Base64Forms are a value's standard, raw standard, URL and raw URL base64, and its forms inside a
// longer standard or URL base64 text at each of the three byte alignments, without duplicates.
func Base64Forms(v string) []string {
	var out []string
	for _, enc := range b64Enc {
		out = append(out, enc(v))
	}
	return uniq(out)
}

// Forms are all of a value's forms: TextForms, then Base64Forms.
func Forms(v string) []string { return uniq(append(TextForms(v), Base64Forms(v)...)) }

var textEnc = []func(string) string{
	func(v string) string { return v },
	url.QueryEscape,
	url.PathEscape,
	func(v string) string { return lowerHex(url.QueryEscape(v)) },
	func(v string) string { return lowerHex(url.PathEscape(v)) },
	func(v string) string { return jsonEscape(v, false) },
	func(v string) string { return jsonEscape(v, true) },
	func(v string) string { return strings.ReplaceAll(jsonEscape(v, false), "/", `\/`) },
	func(v string) string { return strings.ReplaceAll(jsonEscape(v, true), "/", `\/`) },
}

// lowerHex lowercases the hex digits of a percent-encoded string's escapes ("%2F" to "%2f"), the
// spelling some encoders use.
func lowerHex(s string) string {
	b := []byte(s)
	for i := 0; i+2 < len(b); i++ {
		if b[i] == '%' {
			for j := i + 1; j <= i+2; j++ {
				if b[j] >= 'A' && b[j] <= 'F' {
					b[j] += 'a' - 'A'
				}
			}
			i += 2
		}
	}
	return string(b)
}

// ownB64 is how many of b64Enc's encoders are a value's own encodings (the rest are its forms
// inside a longer base64 text: Options.OwnBase64).
const ownB64 = 4

var b64Enc = []func(string) string{
	func(v string) string { return base64.StdEncoding.EncodeToString([]byte(v)) },
	func(v string) string { return base64.RawStdEncoding.EncodeToString([]byte(v)) },
	func(v string) string { return base64.URLEncoding.EncodeToString([]byte(v)) },
	func(v string) string { return base64.RawURLEncoding.EncodeToString([]byte(v)) },
	inBase64(base64.RawStdEncoding, 0), inBase64(base64.RawStdEncoding, 1), inBase64(base64.RawStdEncoding, 2),
	inBase64(base64.RawURLEncoding, 0), inBase64(base64.RawURLEncoding, 1), inBase64(base64.RawURLEncoding, 2),
}

// inBase64 is the form a value takes inside a longer base64 text (a JSON blob, a token, ":" and
// the value in Basic) when it starts at byte offset off (0, 1 or 2) of a 3-byte group: the
// characters that encode the value's bytes alone, without the leading ones that also hold the
// bytes before it, nor a trailing one that also holds the bytes after it. Every offset in a
// longer text is one of these three.
func inBase64(enc *base64.Encoding, off int) func(string) string {
	lead := [3]int{0, 2, 3}[off]
	return func(v string) string {
		b := append(make([]byte, off), v...)
		s := enc.EncodeToString(b)
		if len(b)%3 != 0 {
			s = s[:len(s)-1]
		}
		if len(s) <= lead {
			return ""
		}
		return s[lead:]
	}
}

// JSONEscape is v as it appears inside a JSON string, with or without HTML's characters escaped
// (Go's default escapes them; most encoders don't). The proxy's swapping shares it.
func JSONEscape(v string, html bool) string { return jsonEscape(v, html) }

func jsonEscape(v string, html bool) string {
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(html)
	_ = e.Encode(v)
	out := strings.TrimSuffix(b.String(), "\n")
	return out[1 : len(out)-1]
}

// New builds a Redactor for sets. Values shorter than MinLen are left out.
func New(sets []Set, o Options) *Redactor {
	minLen := MinLen
	if o.MinLen > 0 {
		minLen = o.MinLen
	}
	var pairs [][2]string
	to := func(s Secret) string {
		if s.To == "" {
			return Redacted
		}
		return s.To
	}
	add := func(encs []func(string) string, v, t string) {
		for _, enc := range encs {
			if o.Encoded {
				pairs = append(pairs, [2]string{enc(v), enc(t)})
			} else {
				pairs = append(pairs, [2]string{enc(v), t})
			}
		}
	}
	b64 := b64Enc
	if o.OwnBase64 {
		b64 = b64Enc[:ownB64]
	}
	// Configured values' forms come first: a form a learned value shares with one isn't
	// learned-only, and keeps the configured replacement (pairs is sorted stably below).
	var fixedSets []Set
	learnedFrom := 0 // pairs from here on are learned values'
	for pass := 0; pass < 2; pass++ {
		if pass == 1 {
			learnedFrom = len(pairs)
		}
		for _, set := range sets {
			var part Set
			for _, s := range set {
				if s.Learned == (pass == 1) {
					part = append(part, s)
				}
			}
			if len(part) == 0 {
				continue
			}
			if pass == 0 {
				fixedSets = append(fixedSets, part)
			}
			for _, s := range part {
				if len(s.Value) < minLen {
					continue
				}
				add(textEnc, s.Value, to(s))
				add(b64, s.Value, to(s))
			}
			for _, a := range part {
				for _, b := range part {
					if a == b || len(a.Value) < minLen || len(b.Value) < minLen {
						continue
					}
					add(b64, a.Value+":"+b.Value, to(a)+":"+to(b))
				}
			}
		}
	}
	fromLearned := map[string]bool{}
	for _, p := range pairs[learnedFrom:] {
		fromLearned[p[0]] = true
	}
	for _, p := range pairs[:learnedFrom] {
		delete(fromLearned, p[0])
	}
	r := &Redactor{keys: o.KeyShaped, to: map[string]string{}, pats: o.Patterns, patTo: o.PatternTo, uris: o.URIPasswords}
	if r.patTo == "" {
		r.patTo = Redacted
	}
	for _, k := range o.Keep {
		if len(k) >= minLen {
			r.keep = append(r.keep, k)
		}
	}
	if o.Formats || o.Registered != nil || o.Slots != nil {
		r.set = &detect.Set{Keep: r.keep, NotSecrets: o.NotSecrets, Kinds: markerKinds(sets)}
		if o.Slots != nil {
			sl := *o.Slots
			sl.Keep = append(append([]string(nil), o.Slots.Keep...), r.keep...)
			r.set.Slots = []detect.Detector{&sl}
		}
		if o.Formats {
			r.set.Builtin = []detect.Detector{detect.Builtin()}
		}
		if o.Registered != nil {
			r.set.Registered = []detect.Detector{o.Registered}
		}
	}
	sort.SliceStable(pairs, func(i, j int) bool { return len(pairs[i][0]) > len(pairs[j][0]) })
	seen := map[string]bool{}
	var args []string
	for _, p := range pairs {
		if len(p[0]) < min(minLen, PartialMin) || seen[p[0]] {
			continue
		}
		seen[p[0]] = true
		r.forms = append(r.forms, p[0])
		r.to[p[0]] = p[1]
		r.first[p[0][0]] = append(r.first[p[0][0]], []byte(p[0]))
		if p[0] != p[1] {
			args = append(args, p[0], p[1])
		}
	}
	r.rep = strings.NewReplacer(args...)
	for f := range fromLearned {
		if seen[f] && r.to[f] != f {
			if r.learned == nil {
				r.learned = map[string]bool{}
			}
			r.learned[f] = true
		}
	}
	if r.learned != nil {
		r.fixed = New(fixedSets, o)
	}
	return r
}

// Structural is r without its learned values (Secret.Learned): what a name, and a URL's scheme,
// host and path, are redacted with, so a value the agent chose and sent as a secret can't hide
// one. r itself when it has none.
func (r *Redactor) Structural() *Redactor {
	if r == nil || r.fixed == nil {
		return r
	}
	return r.fixed
}

// Strings is a Redactor for plain values, each becoming to ("" for Redacted), each its own Set.
func Strings(values []string, to string, o Options) *Redactor {
	sets := make([]Set, 0, len(values))
	for _, v := range values {
		sets = append(sets, Set{{Value: v, To: to}})
	}
	return New(sets, o)
}

var basicRE = regexp.MustCompile(`(?i)basic[ \t]+[A-Za-z0-9+/]+=*`)

// String redacts s: every form of every value, the inside of every "Basic <base64>", and, with
// Options.Formats' and Registered's matches, Options.Slots' slots in free text, and with Options.KeyShaped anything
// shaped like a key.
func (r *Redactor) String(s string) string { return r.At(s, detect.Position{}) }

// At is String for text at a position: a header's value (its name and the exchange's host), a whole body
// (detect.Body), a JSON member's value. Formats and slots read the position; values are found anywhere.
func (r *Redactor) At(s string, at detect.Position) string {
	if r == nil {
		return s
	}
	s = basicRE.ReplaceAllStringFunc(s, func(m string) string { return MapBasic(m, r.rep.Replace) })
	s = r.replace(s)
	if r.set != nil {
		s, _ = r.set.Redact(s, at)
	}
	if r.keys {
		s = keyShaped(s, r.keptKey)
	}
	for _, re := range r.pats {
		s = re.ReplaceAllStringFunc(s, func(m string) string {
			if r.kept(m) {
				return m
			}
			return r.patTo
		})
	}
	if r.uris {
		s = URIPasswords(s, func(pw string) bool { return !r.keptExactly(pw) })
	}
	return s
}

// keyShaped replaces every KeyShapedRE match in s that isn't kept with Redacted. A marker sax emits
// never holds one (a registered format's name can't start like a key: detect.Format.Validate), so
// a key inside text shaped like a marker is redacted too.
func keyShaped(s string, kept func(string) bool) string {
	var b strings.Builder
	last := 0
	for _, m := range KeyShapedRE.FindAllStringIndex(s, -1) {
		if kept(s[m[0]:m[1]]) {
			continue // a placeholder or substitute shaped like a key
		}
		b.WriteString(s[last:m[0]])
		b.WriteString(Redacted)
		last = m[1]
	}
	if last == 0 {
		return s
	}
	b.WriteString(s[last:])
	return b.String()
}

// markerKinds are the credential names of the markers sets' values become, for the formats' pass
// to leave those markers alone.
func markerKinds(sets []Set) []string {
	var out []string
	for _, set := range sets {
		for _, sec := range set {
			if m := MarkerRE.FindStringSubmatch(sec.To); m != nil && m[0] == sec.To {
				out = append(out, m[1])
			}
		}
	}
	return out
}

// HasRules reports whether r also redacts by rule (Options.Formats, Registered, Patterns,
// URIPasswords, KeyShaped), so it may change text holding none of its values' forms.
func (r *Redactor) HasRules() bool {
	return r != nil && (len(r.pats) > 0 || r.uris || r.keys || r.set != nil)
}

// RuleMatch reports whether s holds a match String's rules would replace (Formats, Registered,
// KeyShaped, Patterns, a URI's password), Keep and stand-ins left out: for text that can't be
// rewritten (a binary file), whose holding one is all that's asked.
func (r *Redactor) RuleMatch(s string) bool {
	if !r.HasRules() {
		return false
	}
	if r.set != nil {
		spans, _ := r.set.Spans(s, detect.Position{})
		for _, sp := range spans {
			if sp.Known {
				return true // a slot's candidate alone doesn't count: a binary's help text names flags too
			}
		}
	}
	var res []*regexp.Regexp
	if r.keys {
		res = append(res, KeyShapedRE)
	}
	for _, re := range append(res, r.pats...) {
		for _, m := range re.FindAllString(s, -1) {
			if re == KeyShapedRE && !r.keptKey(m) || re != KeyShapedRE && !r.kept(m) {
				return true
			}
		}
	}
	if r.uris {
		for _, pw := range URIPasswordsIn(s) {
			if !r.keptExactly(pw) {
				return true
			}
		}
	}
	return false
}

// Kept are the values r keeps (Options.Keep), for a pass of its own that keeps the same.
func (r *Redactor) Kept() []string { return append([]string(nil), r.keep...) }

// kept reports whether m is one of Keep or lies within one. A match that holds one and more
// besides (a real password with a placeholder inside it) isn't kept.
func (r *Redactor) kept(m string) bool {
	for _, k := range r.keep {
		if strings.Contains(k, m) {
			return true
		}
	}
	return false
}

// benignTail is what may follow a kept value inside a key-shaped match: a sentence's period, or a
// short lowercase word joined by -, _ or . ("-backup"), never anything key-like.
var benignTail = regexp.MustCompile(`^(?:[.]+|[-_.][a-z]{1,12}[.]?)$`)

// keptKey reports whether a key-shaped match is a placeholder or substitute: within one of Keep,
// or one of Keep followed only by benignTail (KeyShapedRE's tail takes "." and "-"). Anything else
// around a kept value (a real key glued to it) leaves the match redacted whole.
func (r *Redactor) keptKey(m string) bool {
	if r.kept(m) {
		return true
	}
	for _, k := range r.keep {
		if k != "" && strings.HasPrefix(m, k) && benignTail.MatchString(m[len(k):]) {
			return true
		}
	}
	return false
}

// keptExactly reports whether m is one of Keep as it is: a URI's password is kept only then, never
// because a placeholder happens to contain it ("00001" inside a substitute).
func (r *Redactor) keptExactly(m string) bool {
	for _, k := range r.keep {
		if k == m {
			return true
		}
	}
	return false
}

// uriRE matches a URI's scheme, user and password up to the '@': the slashes may be
// JSON-escaped, and the password holds no whitespace, '@', '/', '\', quote, '<' or '>' (in a URI
// they're percent-encoded), so a match never runs across a JSON string's end. ',' and ';' are
// sub-delims RFC 3986 allows unescaped in a password, so they may be in one.
var uriRE = regexp.MustCompile(`(?i)\b([a-z][a-z0-9+.\-]*:(?:\\?/){2}[^\s:@/\\"'<>]*:)([^\s@/\\"'<>]+)@`)

// URIPasswords replaces the password of every URI's userinfo in s (scheme://user:password@host)
// with Redacted, where redact says to; one already redacted (a marker, Redacted) or a template's
// stand-in ("$PASSWORD", "${PASSWORD}", "{password}", "<password>", "%s", "****") stays.
func URIPasswords(s string, redact func(password string) bool) string {
	if !strings.Contains(s, "@") {
		return s
	}
	return uriRE.ReplaceAllStringFunc(s, func(m string) string {
		sm := uriRE.FindStringSubmatch(m)
		pw := sm[2]
		if standIn(pw) || (redact != nil && !redact(pw)) {
			return m
		}
		return sm[1] + Redacted + "@"
	})
}

// URIPasswordsIn lists the passwords of the URIs' userinfo in s, as URIPasswords would redact
// them (stand-ins and what's already redacted left out).
func URIPasswordsIn(s string) []string {
	if !strings.Contains(s, "@") {
		return nil
	}
	var out []string
	for _, sm := range uriRE.FindAllStringSubmatch(s, -1) {
		if !standIn(sm[2]) {
			out = append(out, sm[2])
		}
	}
	return out
}

// StandIn reports whether a value is a template's stand-in or one already redacted, by its whole
// shape, never by its first character (a real password may start with "%", "$", "[", "{" or "<"):
// "${NAME}", "$NAME" (upper case), "{name}" or "{{name}}", "<name>", "[redacted…]" or another
// bracketed marker, a printf verb ("%s", "%(name)s"), or masking ("****", "xxxx", "•••").
func StandIn(v string) bool {
	if v == "" || strings.Trim(v, "*xX•.") == "" {
		return true
	}
	return standInRE.MatchString(v)
}

var standInRE = regexp.MustCompile(`^(?:\$\{[^{}]*\}|\$[A-Z_][A-Z0-9_]*|\{\{[^{}]*\}\}|\{[^{}]*\}|<[^<>]*>|\[[^\[\]]*\]|%[a-zA-Z]|%\([^()]*\)[a-zA-Z])$`)

// standIn is StandIn for a URI's password.
func standIn(pw string) bool { return StandIn(pw) }

// Bytes is String for bytes.
func (r *Redactor) Bytes(b []byte) []byte {
	if r == nil || len(b) == 0 {
		return b
	}
	return []byte(r.String(string(b)))
}

// Spans are where in s the values' forms String would replace lie, as [start, end) byte offsets,
// left to right, none overlapping (at each offset the longest form there). Rules (patterns, key
// shapes, URI passwords) and Basic credentials aren't searched.
func (r *Redactor) Spans(s string) [][2]int {
	if r == nil {
		return nil
	}
	var out [][2]int
	for i := 0; i < len(s); i++ {
		for _, f := range r.first[s[i]] {
			if strings.HasPrefix(s[i:], string(f)) && r.to[string(f)] != string(f) {
				out = append(out, [2]int{i, i + len(f)})
				i += len(f) - 1
				break
			}
		}
	}
	return out
}

// Forms are every form of every value the Redactor replaces, longest first: what to search for.
func (r *Redactor) Forms() []string {
	if r == nil {
		return nil
	}
	return r.forms
}

// TrimPartial drops a tail of b that is the start (PartialMin bytes or more) of one of the
// forms: what's left when text was cut in the middle of a value after redaction. Fewer than
// PartialMin bytes of a value may remain.
func (r *Redactor) TrimPartial(b []byte) []byte {
	if r == nil {
		return b
	}
	cut := 0
	for _, f := range r.forms {
		for k := min(len(f)-1, len(b)); k > cut && k >= PartialMin; k-- {
			if bytes.HasSuffix(b, []byte(f[:k])) {
				cut = k
				break
			}
		}
	}
	return b[:len(b)-cut]
}

// MapBasic applies f to v, or, when v is "Basic <base64>" (any case, spaces or tabs after it,
// padded or not), to its decoded credentials, encoding them again the same way when f changed
// them; when it didn't, f applies to v as it is (a raw value after "Basic " that happens to be
// valid base64).
func MapBasic(v string, f func(string) string) string {
	const pfx = "basic"
	if len(v) > len(pfx) && strings.EqualFold(v[:len(pfx)], pfx) {
		rest := strings.TrimLeft(v[len(pfx):], " \t")
		if len(rest) < len(v)-len(pfx) {
			lead := v[:len(v)-len(rest)]
			raw := strings.TrimRight(rest, " \t\r\n")
			trail := rest[len(raw):]
			if dec, enc, ok := DecodeBasic(raw); ok {
				if nd := f(string(dec)); nd != string(dec) {
					return lead + enc.EncodeToString([]byte(nd)) + trail
				}
				// The decoding holds nothing f changes, but the credential may be a value itself
				// (hex or alphanumeric is often valid base64): f reads it raw too.
				return f(v)
			}
		}
	}
	return f(v)
}

// DecodeBasic decodes Basic credentials' base64, padded (standard) or not, and says which.
func DecodeBasic(raw string) ([]byte, *base64.Encoding, bool) {
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding} {
		if dec, err := enc.DecodeString(raw); err == nil {
			return dec, enc, true
		}
	}
	return nil, nil, false
}

func uniq(xs []string) []string {
	seen := map[string]bool{}
	out := xs[:0:0]
	for _, x := range xs {
		if x != "" && !seen[x] {
			seen[x] = true
			out = append(out, x)
		}
	}
	return out
}

// NoSlots is r without its slot detector (Options.Slots): for text whose slots were redacted already, with what
// only the writer knew (the exchange's host), which a later pass mustn't read again without it.
func (r *Redactor) NoSlots() *Redactor {
	if r == nil || r.set == nil || len(r.set.Slots) == 0 {
		return r
	}
	c := *r
	ns := *r.set
	ns.Slots = nil
	c.set = &ns
	if len(ns.Builtin) == 0 && len(ns.Registered) == 0 {
		c.set = nil
	}
	c.fixed = r.fixed.NoSlots()
	return &c
}

// ValuesOnly is r without its rules (Patterns, URIPasswords, KeyShaped): it replaces the values'
// forms alone, so it never touches text that only looks like a key (a hash, a field name).
func (r *Redactor) ValuesOnly() *Redactor {
	if r == nil {
		return nil
	}
	c := *r
	c.pats, c.uris, c.keys, c.set = nil, false, false, nil
	c.fixed = r.fixed.ValuesOnly()
	return &c
}
