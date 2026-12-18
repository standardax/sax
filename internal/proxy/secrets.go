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
	// mu is a leaf lock: a method holding it never calls one that takes it, nor a caller's code. A
	// second read lock would wait behind a queued writer, which waits on the first: a deadlock.
	mu    sync.RWMutex
	creds []*cred
	red   *redact.Redactor // real → placeholder or substitute, in every encoding
	agent *redact.Redactor // what the agent must never get: real → placeholder or substitute (agentRedactor)
	extra []Redaction      // further values to redact (Config.Redact)
	// formats are Config.Formats (the registered secret formats, whose matches the record redacts
	// with the built-in formats'), kept out of the record and logs, never out of what the agent gets.
	formats detect.Config
	reg     detect.Detector
	// placeholders are keyless credentials' (Config.Keyless): the record keeps them, as it keeps
	// the others'.
	placeholders []string
	// fallbacks counts the opaque markers issue minted, so each is unique across credentials.
	fallbacks int
	// recSub is each substitute's record spelling (rebuild).
	recSub map[string]string
	// spared are values sax made that are never secrets (the run's token): kept as they are in a
	// secret slot, never reported as unrecognized (keep).
	spared []string
}

// keep spares v, a value sax made (the run's token), from the record's slot redaction: a vendor's
// echo of it in a field named like a secret stays, and isn't reported as an unrecognized secret.
func (s *secrets) keep(v string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if v == "" || slices.Contains(s.spared, v) {
		return
	}
	s.spared = append(s.spared, v)
	s.rebuild()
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
// its own. A JWT substitute whose claims hold a value now known gets an opaque one (remintTainted).
func (s *secrets) rebuild() {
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
	s.red = redact.New(sets, redact.Options{Encoded: true, Formats: true, Registered: s.reg,
		NotSecrets: s.formats.NotSecretPatterns(), Slots: s.formats.Slots(s.placementsLocked()), Keep: s.fakesLocked()})
	s.agent = redact.New(agent, redact.Options{Encoded: true, OwnBase64: true})
	if s.remintTainted() {
		s.rebuild() // once: an opaque substitute (SubMarker, letters, "-n") is never JWT-shaped
	}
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
	out := append(append([]string(nil), s.placeholders...), s.spared...)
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
	defer s.mu.RUnlock()
	return s.red
}

// redact replaces every real value in v, decoding "Basic <base64>" credentials wherever they are.
func (s *secrets) redact(v string) string { return s.redactor().String(v) }

// redactURL is redact for a URL the record keeps, read as a URL (detect.URL): its query's secret slots too.
func (s *secrets) redactURL(v string) string {
	return s.redactor().At(v, detect.Position{Where: detect.URL})
}

// redactHeader returns a copy of h with real values replaced, Basic credentials decoded first, each header's value
// read at its name and the exchange's host (a secret slot's, a scoped format's).
func (s *secrets) redactHeader(h http.Header, host string) http.Header {
	return redactHeaderWith(s.redactor(), h, host, nil)
}

// valuesOnly is the record's redactor without its rules (formats, URIs' passwords): for what the
// agent is served again (a sax fix cassette), which formats must never touch.
func (s *secrets) valuesOnly() *redact.Redactor { return s.redactor().ValuesOnly() }

// redactHeaderWith is redactHeader with red.
// With found (a response from the vendor's API), each value is read at a Loud position, headers in name order, and
// the findings added there.
func redactHeaderWith(red *redact.Redactor, h http.Header, host string, found *[]detect.Finding) http.Header {
	if h == nil {
		return nil
	}
	out := make(http.Header, len(h))
	for _, k := range slices.Sorted(maps.Keys(h)) {
		nv := make([]string, len(h[k]))
		for i, v := range h[k] {
			var fs []detect.Finding
			nv[i], fs = red.AtFindings(v, detect.Position{Where: detect.Header, Name: k, Host: host, Loud: found != nil})
			if found != nil {
				*found = append(*found, fs...)
			}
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
// error when it can't make one that doesn't hold the token. siblings are the other tokens of the
// same response: a substitute must hold none of them either, though they aren't learned yet. A
// cached substitute that would hand one over is minted again (an opaque one). at (where the token
// came from) is recorded for the substitute under the same lock, before anything can remint it.
func (s *secrets) issue(c *cred, real string, at issuance, siblings ...string) (sub string, fresh bool, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	pending := redact.Strings(siblings, "", redact.Options{OwnBase64: true})
	held := func(v string) bool { return s.agent.String(v) != v || pending.String(v) != v }
	if sub, ok := c.real2sub[real]; ok && !s.jwtHoldsValue(sub, held) {
		s.noteIssued(c, sub, at)
		return sub, false, nil
	}
	if sub, err = s.mint(real, held); err != nil {
		return "", false, err
	}
	c.real2sub[real] = sub
	c.sub2real[sub] = real
	s.noteIssued(c, sub, at)
	s.rebuild()
	// rebuild may remint it (remintTainted carries the field over): hand out the current one.
	cur, ok := c.real2sub[real]
	if !ok {
		return "", false, errors.New("the token's substitute was lost while the redactor was rebuilt")
	}
	return cur, true, nil
}

// mint makes real's substitute, one held (holding a value the agent never gets) leaves alone; callers
// hold mu. The shield must deliver it as issued, or the agent holds a value the proxy can't swap
// back; and a JWT substitute keeps the real header and claims, which mustn't hand the agent a value
// it never holds (Keycloak's claims carry the client id, another token's can carry a sibling).
// Either way: the opaque fallback.
func (s *secrets) mint(real string, held func(string) bool) (string, error) {
	if !s.jwtHoldsValue(real, held) {
		for range 16 {
			sub, ok := standin.Token(real)
			if !ok {
				break
			}
			if !s.knownSub(sub) && !held(sub) && !s.jwtHoldsValue(sub, held) {
				return sub, nil
			}
		}
	}
	// A token standin.Token can't change (only separators, say), or none of its tries would do: an
	// opaque marker of the same length, its padding random, so the real value still never reaches
	// the agent.
	s.fallbacks++
	sub, ok := fallbackSub(real, s.fallbacks, func(sub string) bool { return !held(sub) })
	if !ok {
		return "", errors.New("no substitute could be made that doesn't hold the token")
	}
	return sub, nil
}

// remintTainted gives an opaque substitute to every token whose JWT substitute's header or claims
// hold a value learned since it was issued (a refresh token issued later, a rotated one), so an
// echo of the real token never hands that value over; the old substitute still swaps back, since
// the agent may hold it, and the new one keeps the field it was issued for (a refresh token's goes
// back to its issuer). It reports whether it changed any; callers hold mu.
func (s *secrets) remintTainted() bool {
	held := func(v string) bool { return s.agent.String(v) != v }
	changed := false
	for _, c := range s.creds {
		for _, real := range slices.Sorted(maps.Keys(c.real2sub)) {
			if !s.jwtHoldsValue(c.real2sub[real], held) {
				continue
			}
			s.fallbacks++
			if sub, ok := fallbackSub(real, s.fallbacks, func(sub string) bool { return !held(sub) }); ok {
				if f := c.subField[c.real2sub[real]]; f != "" {
					c.subField[sub] = f
				}
				c.real2sub[real] = sub
				c.sub2real[sub] = real
				changed = true
			}
		}
	}
	return changed
}

// jwtHoldsValue reports whether a JWT-shaped token's header or claims, decoded (escapes too), hold a
// value held reports; callers hold mu.
func (s *secrets) jwtHoldsValue(tok string, held func(string) bool) bool {
	parts := strings.Split(tok, ".")
	if len(parts) != 3 {
		return false
	}
	for _, seg := range parts[:2] {
		b, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(seg, "="))
		if err != nil {
			continue
		}
		if d := string(b); held(d) || redact.EachUnescaped(d, func(u string) bool { return !held(u) }) {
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
