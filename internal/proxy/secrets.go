package proxy

import (
	"bytes"
	"encoding/base64"
	"errors"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/standardax/sax/internal/detect"
	"github.com/standardax/sax/internal/redact"
	"github.com/standardax/sax/internal/standin"
)

// secrets holds every real value the proxy knows (configured parts and tokens it saw issued),
// what each is swapped from and what it's redacted to.
type secrets struct {
	mu    sync.RWMutex
	creds []*cred
	red   *redact.Redactor // real → placeholder or substitute, in every encoding
	agent *redact.Redactor // what the agent must never get: real → placeholder or substitute (agentRedactor)
	extra []Redaction      // further values to redact (Config.Redact)
	// formats are Config.Formats (the registered secret formats, whose matches the record redacts
	// with the built-in formats', and which learning learns), and obtained the secrets the agent
	// obtained itself that the proxy learned (obtained.go): both kept out of the record and logs,
	// never out of what the agent gets.
	formats  detect.Config
	reg      detect.Detector
	obtained []redact.Secret
	// placeholders are keyless credentials' (Config.Keyless): the record keeps them, as it keeps
	// the others', and they're never taken for a secret the agent obtained.
	placeholders []string
	// fallbacks counts the opaque markers issue minted, so each is unique across credentials.
	fallbacks int
	// stale is set when learn added obtained secrets the redactors don't have yet: they're
	// rebuilt once, when next asked for, not once for every value a body yields. rebuilds counts
	// the rebuilds (tests).
	stale    bool
	rebuilds int
	// recSub is each substitute's record spelling (rebuild).
	recSub map[string]string
}

type cred struct {
	Credential
	sub2real map[string]string // substitutes this credential's tokens were given
	real2sub map[string]string
	oauth    *oauthState        // an mcp_oauth credential's bundle and refreshes (mcpoauth.go)
	places   map[string][]place // each part's placements (place.go)
	// subField is the token field each substitute was issued for (its leaf name), and issuers the
	// endpoints (host and clean path) that issued the credential's tokens (noteIssued).
	subField map[string]string
	issuers  map[string]bool
}

func newSecrets(cs []Credential, extra ...Redaction) *secrets {
	s := &secrets{extra: extra}
	for _, c := range cs {
		cr := &cred{Credential: c, sub2real: map[string]string{}, real2sub: map[string]string{}, places: map[string][]place{}}
		for name, p := range c.Parts {
			cr.places[name] = parsePlaces(p.Placement)
		}
		if c.OAuth != nil {
			cr.oauth = &oauthState{b: *c.OAuth, ph: c.Parts["token"].Placeholder}
		}
		s.creds = append(s.creds, cr)
	}
	s.rebuild()
	return s
}

// redactedLabel is what a signing credential's real value becomes in the record when it has
// no placeholder.
func redactedLabel(c, part string) string { return "sax-redacted." + c + "." + part }

// rebuild recomputes the redactor; callers hold mu for writing (or own s exclusively). Each
// credential's parts are one set (base64 of "a:b" for two of them is redacted too); each token is
// its own.
func (s *secrets) rebuild() {
	s.stale = false
	s.rebuilds++
	var sets, agent []redact.Set
	for _, c := range s.creds {
		if c.Flow != FlowSigning {
			// The agent holds a signing credential's real value, so it isn't swapped back.
			var set redact.Set
			for _, name := range slices.Sorted(maps.Keys(c.Parts)) {
				if p := c.Parts[name]; p.Placeholder != "" {
					set = append(set, redact.Secret{Value: p.Real, To: p.Placeholder})
				}
			}
			agent = append(agent, set)
			agent = append(agent, oauthSets(c)...)
		}
		if !c.PassTokens {
			// A pass_tokens credential's real tokens are the agent's.
			for _, real := range slices.Sorted(maps.Keys(c.real2sub)) {
				agent = append(agent, redact.Set{{Value: real, To: c.real2sub[real]}})
			}
		}
		var set redact.Set
		for _, name := range slices.Sorted(maps.Keys(c.Parts)) {
			p := c.Parts[name]
			to := p.Placeholder
			if to == "" {
				to = redactedLabel(c.Name, name)
			}
			set = append(set, redact.Secret{Value: p.Real, To: to})
		}
		sets = append(sets, set)
		sets = append(sets, oauthSets(c)...)
	}
	for _, r := range s.extra {
		sets = append(sets, redact.Set{{Value: r.Value, To: r.To}})
	}
	// A substitute can hold a part's value where the shield leaves it (a JWT's claims keep the
	// client id, base64 at an offset the shield doesn't match: redact.Options.OwnBase64). The record
	// writes each substitute in its record spelling, those values redacted at every alignment:
	// for a real token, in issued.json, and kept (Keep) as a placeholder is.
	values := redact.New(sets, redact.Options{Encoded: true})
	s.recSub = map[string]string{}
	for _, c := range s.creds {
		for _, real := range slices.Sorted(maps.Keys(c.real2sub)) {
			sub := c.real2sub[real]
			s.recSub[sub] = values.String(sub)
			sets = append(sets, redact.Set{{Value: real, To: s.recSub[sub]}})
		}
	}
	for _, o := range s.obtained {
		sets = append(sets, redact.Set{o})
	}
	s.red = redact.New(sets, redact.Options{Encoded: true, Formats: true, Registered: s.reg,
		NotSecrets: s.formats.NotSecretPatterns(), Slots: s.formats.Slots(s.placementsLocked()), Keep: s.fakesLocked()})
	s.agent = redact.New(agent, redact.Options{Encoded: true, OwnBase64: true})
}

// placementsLocked are every credential's placements ("header:X-Key", "query:key", "body:key", "basic:user"),
// which are secret slots whatever their names; callers hold mu.
func (s *secrets) placementsLocked() []string {
	var out []string
	for _, c := range s.creds {
		for _, name := range slices.Sorted(maps.Keys(c.Parts)) {
			out = append(out, c.Parts[name].Placement...)
		}
	}
	return out
}

// fakesLocked are the placeholders, substitutes and redactedLabel values, which the record keeps;
// callers hold mu.
func (s *secrets) fakesLocked() []string {
	out := append([]string(nil), s.placeholders...)
	for _, c := range s.creds {
		for _, name := range slices.Sorted(maps.Keys(c.Parts)) {
			if ph := c.Parts[name].Placeholder; ph != "" {
				out = append(out, ph)
			} else {
				out = append(out, redactedLabel(c.Name, name))
			}
		}
		for _, sub := range slices.Sorted(maps.Keys(c.sub2real)) {
			out = append(out, sub)
			if rs := s.recSub[sub]; rs != "" && rs != sub {
				out = append(out, rs)
			}
		}
	}
	return out
}

// recordSpelling is sub as the record writes it (rebuild); sub itself for one it doesn't know.
func (s *secrets) recordSpelling(sub string) string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if rs, ok := s.recSub[sub]; ok {
		return rs
	}
	return sub
}

// knownLocked reports whether v is, or lies within, a value the proxy already knows: a real
// value, a placeholder, a substitute or one learned. A value that holds one and more besides (a
// password with a placeholder inside it) isn't known, so it's learned. Callers hold mu.
func (s *secrets) knownLocked(v string) bool {
	in := func(k string) bool {
		return len(k) >= redact.MinLen && strings.Contains(k, v)
	}
	for _, c := range s.creds {
		for _, p := range c.Parts {
			if in(p.Real) || in(p.Placeholder) {
				return true
			}
		}
		for sub, real := range c.sub2real {
			if in(sub) || in(real) {
				return true
			}
		}
		for _, ov := range oauthValues(c) {
			if in(ov) {
				return true
			}
		}
	}
	for _, r := range s.extra {
		if in(r.Value) {
			return true
		}
	}
	for _, ph := range s.placeholders {
		if in(ph) {
			return true
		}
	}
	for _, o := range s.obtained {
		if o.Value == v {
			return true
		}
	}
	return false
}

// learn adds a secret the agent obtained itself to what the record redacts, as the marker
// "[redacted obtained/<field>]". obtained is whether v is one (learned now or before): false for a
// value a credential, placeholder or substitute already covers. fresh is whether it was learned
// now.
func (s *secrets) learn(field, v string) (obtained, fresh bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, o := range s.obtained {
		if o.Value == v {
			return true, false
		}
	}
	if s.knownLocked(v) {
		return false, false
	}
	s.obtained = append(s.obtained, redact.Secret{Value: v, To: redact.Marker(ObtainedCredential, field), Learned: true})
	s.stale = true // only the record's redactor holds them: rebuilt when next asked for
	return true, true
}

// agentRedactor replaces, in what goes back to the agent, every real value it must never get with
// what it holds instead, in every encoding: a credential's part with its placeholder, a token with
// its substitute. A signing credential's value and a pass_tokens credential's tokens are the
// agent's, and the person's accounts' secrets (Config.Redact) aren't credentials, so they stay.
func (s *secrets) agentRedactor() *redact.Redactor {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.agent
}

// withPlaceholders adds keyless credentials' placeholders to what the record keeps.
func (s *secrets) withPlaceholders(ks []Keyless) *secrets {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, k := range ks {
		s.placeholders = append(s.placeholders, k.Placeholders...)
	}
	s.rebuild()
	return s
}

// withFormats adds Config.Formats (validated already) to the record's redaction.
func (s *secrets) withFormats(f detect.Config) *secrets {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.formats, s.reg = f, f.Detector()
	s.rebuild()
	return s
}

func (s *secrets) redactor() *redact.Redactor {
	s.mu.RLock()
	r, stale := s.red, s.stale
	s.mu.RUnlock()
	if !stale {
		return r
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stale {
		s.rebuild()
	}
	return s.red
}

// redact replaces every real value in v, decoding "Basic <base64>" credentials wherever they are.
func (s *secrets) redact(v string) string { return s.redactor().String(v) }

func (s *secrets) redactBytes(b []byte) []byte { return s.redactor().Bytes(b) }

// redactURL is redact for a URL the record keeps (redact.Redactor.URL): a secret the agent
// obtained never rewrites its scheme, host or path, so it can't hide a request from a check.
func (s *secrets) redactURL(v string) string { return s.redactor().URL(v) }

// redactHeader returns a copy of h with real values replaced, Basic credentials decoded first, each header's value
// read at its name and the exchange's host (a secret slot's, a scoped format's).
func (s *secrets) redactHeader(h http.Header, host string) http.Header {
	return redactHeaderWith(s.redactor(), h, host)
}

// valuesOnly is the record's redactor without its rules (formats, URIs' passwords): for what the
// agent is served again (a sax fix cassette), which formats must never touch.
func (s *secrets) valuesOnly() *redact.Redactor { return s.redactor().ValuesOnly() }

// redactHeaderWith is redactHeader with red.
func redactHeaderWith(red *redact.Redactor, h http.Header, host string) http.Header {
	if h == nil {
		return nil
	}
	out := make(http.Header, len(h))
	for k, vs := range h {
		nv := make([]string, len(vs))
		for i, v := range vs {
			nv[i] = red.At(v, detect.Position{Where: detect.Header, Name: k, Host: host})
		}
		out[k] = nv
	}
	return out
}

// trimPartial drops a tail of b that is the start (redact.PartialMin bytes or more) of a real
// value: what's left when a body was cut in the middle of one.
func (s *secrets) trimPartial(b []byte) []byte { return s.redactor().TrimPartial(b) }

// mapBasic applies f to v, decoding and re-encoding Basic credentials.
func mapBasic(v string, f func(string) string) string { return redact.MapBasic(v, f) }

// indicators are the strings whose presence means a request used c.
func (s *secrets) indicators(c *cred) []string {
	var out []string
	for _, p := range c.Parts {
		out = append(out, p.Placeholder, p.Real)
	}
	for sub, real := range c.sub2real {
		out = append(out, sub, real)
	}
	return out
}

// using lists the credentials whose placeholders, substitutes or real values a request carries.
func (s *secrets) using(hay *reqHay) []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var names []string
	for _, c := range s.creds {
		if slices.ContainsFunc(s.indicators(c), hay.carries) {
			names = append(names, c.Name)
		}
	}
	sort.Strings(names)
	return names
}

// secretBearing lists, of scoped, the OAuth-flow credentials (client_credentials, auth_code,
// device_code) one of whose secret parts the request carries (its placeholder or real value, in
// any text form, in the URL, a header or the body): a client secret, a password, any part but an
// identifier (named client_id or ending in _id). A request carrying only a token the proxy issued
// (an API call's bearer) isn't secret-bearing.
func (s *secrets) secretBearing(scoped []*cred, hay *reqHay) []*cred {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []*cred
	for _, c := range scoped {
		if c.Flow != FlowClientCredentials && !personFlow(c.Flow) {
			continue
		}
		for name, p := range c.Parts {
			if identifierPart(name) {
				continue
			}
			if hay.carries(p.Placeholder) || hay.carries(p.Real) {
				out = append(out, c)
				break
			}
		}
	}
	return out
}

// identifierPart reports whether a part names an identifier rather than a secret: client_id, or
// any name ending in _id (any case).
func identifierPart(name string) bool {
	n := strings.ToLower(name)
	return n == "client_id" || n == "clientid" || strings.HasSuffix(n, "_id")
}

// reqHay is a request's text as the placeholder scans (using, keylessUsing, secretBearing) read
// it, gathered once: its URL, its path, its query unescaped, every header value with any Basic
// credentials in it decoded, and its body (the head, or the decoded body the guards read).
type reqHay struct {
	strs []string
	body []byte
}

func newReqHay(u *url.URL, h http.Header, body []byte) *reqHay {
	hay := &reqHay{strs: []string{u.String(), u.Path}, body: body}
	if q, err := url.QueryUnescape(u.RawQuery); err == nil {
		hay.strs = append(hay.strs, q)
	}
	for _, vs := range h {
		for _, v := range vs {
			hay.strs = append(hay.strs, v)
			mapBasic(v, func(d string) string { hay.strs = append(hay.strs, d); return d })
		}
	}
	return hay
}

// carries reports whether the request holds v in any of its text forms (redact.TextForms); never
// an empty v.
func (hay *reqHay) carries(v string) bool {
	if v == "" {
		return false
	}
	for _, f := range redact.TextForms(v) {
		if bytes.Contains(hay.body, []byte(f)) {
			return true
		}
		for _, x := range hay.strs {
			if strings.Contains(x, f) {
				return true
			}
		}
	}
	return false
}

// issue returns the substitute for a token c's token URL issued, minting one the first time; an
// error when it can't make one that doesn't hold the token.
func (s *secrets) issue(c *cred, real string) (sub string, fresh bool, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if sub, ok := c.real2sub[real]; ok {
		return sub, false, nil
	}
	for try := 0; ; try++ {
		var ok bool
		// The shield must deliver it as issued, or the agent holds a value the proxy can't swap
		// back; and a JWT substitute keeps the real header and claims, which mustn't hand the
		// agent a value it never holds (Keycloak's claims carry the client id). Either way: the
		// opaque fallback.
		if sub, ok = standin.Token(real); ok && !s.knownSub(sub) && s.agent.String(sub) == sub && !s.jwtHoldsValue(sub) {
			break
		}
		if !ok || try >= 16 {
			// A token standin.Token can't change (only separators, say): an opaque marker of the
			// same length, its padding random, so the real value still never reaches the agent.
			s.fallbacks++
			var ok bool
			if sub, ok = fallbackSub(real, s.fallbacks, func(sub string) bool { return s.agent.String(sub) == sub }); !ok {
				return "", false, errors.New("no substitute could be made that doesn't hold the token")
			}
			break
		}
	}
	c.real2sub[real] = sub
	c.sub2real[sub] = real
	s.rebuild()
	return sub, true, nil
}

// jwtHoldsValue reports whether a JWT-shaped sub's header or claims, decoded, hold a value the
// agent never gets (a credential's part, another token: anything the agent redactor replaces);
// callers hold mu.
func (s *secrets) jwtHoldsValue(sub string) bool {
	parts := strings.Split(sub, ".")
	if len(parts) != 3 {
		return false
	}
	for _, seg := range parts[:2] {
		b, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(seg, "="))
		if err != nil {
			continue
		}
		if d := string(b); s.agent.String(d) != d {
			return true
		}
	}
	return false
}

// fallbackSub is an opaque marker of real's length, its padding random, numbered n so it's unique
// across credentials, that accept takes; false when 64 tries all held real or were refused.
func fallbackSub(real string, n int, accept func(string) bool) (string, bool) {
	for range 64 {
		sub := standin.RandomLetters(len(real))
		if len(real) >= len(SubMarker) {
			sub = SubMarker + sub[len(SubMarker):]
		}
		sub += "-" + strconv.Itoa(n)
		if !strings.Contains(sub, real) && accept(sub) {
			return sub, true
		}
	}
	return "", false
}

func (s *secrets) knownSub(sub string) bool {
	for _, c := range s.creds {
		if _, ok := c.sub2real[sub]; ok {
			return true
		}
	}
	return false
}

// SubMarker marks opaque substitutes (and JWT substitutes' signatures). The agent sees it, so it
// doesn't name sax. Substitutes are made by internal/standin (standin.Token).
const SubMarker = standin.SubMarker
