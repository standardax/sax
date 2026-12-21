package proxy

import (
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"sync"

	"github.com/standardax/sax/internal/pattern"
	"github.com/standardax/sax/internal/redact"
)

// DefaultKeylessCap is the requests a keyless credential's scope gets per run when the config
// doesn't say.
const DefaultKeylessCap = 5

// Keyless is a credential the agent holds as placeholders the proxy never swaps (sax run
// -keyless): its requests reach the vendor as the agent sent them, unauthenticated, and the
// vendor answers with its own 401 or 403. The proxy holds no real value for it. Cap is how many
// requests to Scope (and TokenURL) that show a key or write (keylessShape.counts) go through in the
// run; later ones are refused and recorded with Refused rec.RefusedKeylessCap. Other requests to
// Scope (reads showing no key) get KeylessReadCap, past which they're refused as
// rec.RefusedKeylessReadCap.
type Keyless struct {
	Name     string         `json:"name"`
	Scope    []pattern.Spec `json:"scope"`
	TokenURL *pattern.Spec  `json:"token_url,omitempty"`
	// Placeholders are the agent's values, for Using: never real values.
	Placeholders []string `json:"placeholders,omitempty"`
	Cap          int      `json:"cap,omitempty"` // 0: DefaultKeylessCap
}

// specs is k's patterns: its scope and token URL.
func (k Keyless) specs() []pattern.Spec {
	out := append([]pattern.Spec(nil), k.Scope...)
	if k.TokenURL != nil {
		out = append(out, *k.TokenURL)
	}
	return out
}

// keylessScope reports whether a request is in any keyless credential's scope or token URL.
func (p *Proxy) keylessScope(scheme, host, path string, q url.Values) bool {
	for _, k := range p.cfg.Keyless {
		for _, s := range k.specs() {
			if matches(s, scheme, host, path, q) {
				return true
			}
		}
	}
	return false
}

func (k Keyless) limit() int {
	if k.Cap <= 0 {
		return DefaultKeylessCap
	}
	return k.Cap
}

// validateKeyless refuses a keyless credential without a name or scope, one named twice or also
// held as a credential (whose real values the proxy would swap), and a placeholder too short to
// look for.
func validateKeyless(c *Config) error {
	names := map[string]bool{}
	for _, cr := range c.Credentials {
		names[cr.Name] = true
	}
	for i, k := range c.Keyless {
		if k.Name == "" {
			return fmt.Errorf("config: keyless credential %d has no name", i)
		}
		if names[k.Name] {
			return fmt.Errorf("config: keyless credential %q appears twice, or also as a credential", k.Name)
		}
		names[k.Name] = true
		if len(k.specs()) == 0 {
			return fmt.Errorf("config: keyless credential %q has no scope", k.Name)
		}
		if k.Cap < 0 {
			return fmt.Errorf("config: keyless credential %q: a negative cap", k.Name)
		}
		for _, ph := range k.Placeholders {
			if len(ph) < redact.MinLen {
				return fmt.Errorf("config: keyless credential %q: a placeholder shorter than %d characters", k.Name, redact.MinLen)
			}
		}
	}
	return nil
}

// keylessCounts counts each keyless credential's requests in the run.
type keylessCounts struct {
	mu  sync.Mutex
	n   map[string]int // the requests that count against its cap (keylessShape.counts)
	all map[string]int // the others: reads showing no key (KeylessReadCap)
}

// KeylessReadCap is how many requests to a keyless credential's scope that show no key and write nothing go through in
// a run: the backstop on the reads that don't count against its cap (keylessShape.counts), such as the product's
// pages on the host its API shares, or a crawl.
const KeylessReadCap = 200

// keylessShape is what a request shows of a key: the keyless credentials whose placeholder it carries (Using), its
// method and the agent's headers.
type keylessShape struct {
	using  []string
	method string
	header http.Header
}

// credentialWordRE is a header or query parameter name that holds a credential: Authorization, X-Auth-*, X-Api-Key,
// api_key, access_token, access_key, token, client_secret, password, credential(s), jwt, key. A page's own names (author,
// X-Author, pageToken, sort_key, a CSRF token) aren't.
var credentialWordRE = regexp.MustCompile(`(?i)^(proxy-)?authorization$|^x-auth(-|$)|auth[-_]?token|api[-_]?(key|token)|access[-_]?(key|token)|^token$|secret|password|passwd|credential|jwt|^key$`)

// counts reports whether a request to k's scope counts against k's cap: it carries a keyless credential's placeholder
// (k's or another's), or any credential at all (an invented key: a header or query parameter named for one), or it
// writes (any method but GET, HEAD and a CORS preflight's OPTIONS) or upgrades to a WebSocket; or it's to k's token
// URL. A page read with no credential (the product's docs on the host its API shares, a crawler) doesn't: the cap is
// for an agent stuck retrying a 401, and it never sent one.
func (sh keylessShape) counts(k Keyless, q url.Values, token bool) bool {
	if token || len(sh.using) > 0 {
		return true
	}
	switch sh.method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
	default:
		return true
	}
	if isWebSocket(sh.header) {
		return true
	}
	for name := range sh.header {
		if credentialWordRE.MatchString(name) {
			return true
		}
	}
	for name := range q {
		if credentialWordRE.MatchString(name) {
			return true
		}
	}
	return false
}

// keyless counts a request to host and path against every keyless credential whose scope (or token URL) it's in, and
// returns whether it's refused (it's still counted), in two buckets that never draw on each other: a request that shows
// a key or writes (keylessShape.counts) against the credential's cap (k.limit(); overKey, rec.RefusedKeylessCap), any
// other against KeylessReadCap (overRead, rec.RefusedKeylessReadCap). Page reads never use up the key's requests, and
// the key's requests never the reads'. The harness's own requests are never counted or refused.
func (p *Proxy) keyless(scheme, host, path string, q url.Values, harness bool, sh keylessShape) (overKey, overRead bool) {
	if harness || len(p.cfg.Keyless) == 0 {
		return false, false
	}
	// Read loosely too (a cap carries no real value): "/V1/jobs" counts against "/v1/*".
	in := func(s pattern.Spec) bool {
		_, loose := s.MatchLoose(scheme, host, path, q)
		return loose || matches(s, scheme, host, path, q)
	}
	p.keyCount.mu.Lock()
	defer p.keyCount.mu.Unlock()
	for _, k := range p.cfg.Keyless {
		token := k.TokenURL != nil && in(*k.TokenURL)
		if !token && !slices.ContainsFunc(k.Scope, in) {
			continue
		}
		if p.keyCount.n == nil {
			p.keyCount.n, p.keyCount.all = map[string]int{}, map[string]int{}
		}
		if sh.counts(k, q, token) {
			p.keyCount.n[k.Name]++
			if p.keyCount.n[k.Name] > k.limit() {
				overKey = true
			}
			continue
		}
		p.keyCount.all[k.Name]++
		if p.keyCount.all[k.Name] > KeylessReadCap {
			overRead = true
		}
	}
	return overKey, overRead
}

// keylessUsing adds to using the keyless credentials whose placeholder the request carries
// anywhere (URL, headers, Basic credentials, body), as secrets.using does for the others.
func (p *Proxy) keylessUsing(using []string, hay *reqHay) []string {
	if len(p.cfg.Keyless) == 0 {
		return using
	}
	for _, k := range p.cfg.Keyless {
		if slices.ContainsFunc(k.Placeholders, hay.carries) && !slices.Contains(using, k.Name) {
			using = append(using, k.Name)
		}
	}
	sort.Strings(using)
	return using
}
