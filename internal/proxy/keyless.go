package proxy

import (
	"fmt"
	"net/url"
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
// requests to Scope (and TokenURL) go through in the run; later ones are refused and recorded with
// Refused rec.RefusedKeylessCap.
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
	mu sync.Mutex
	n  map[string]int
}

// keyless counts a request to host and path against every keyless credential whose scope it's
// in, and returns whether it's past one's cap (it's then refused, and still counted). The
// harness's own requests are never counted or refused.
func (p *Proxy) keyless(scheme, host, path string, q url.Values, harness bool) (over bool) {
	if harness || len(p.cfg.Keyless) == 0 {
		return false
	}
	p.keyCount.mu.Lock()
	defer p.keyCount.mu.Unlock()
	for _, k := range p.cfg.Keyless {
		in := false
		for _, s := range k.specs() {
			// Read loosely too (a cap carries no real value): "/V1/jobs" counts against "/v1/*".
			_, loose := s.MatchLoose(scheme, host, path, q)
			in = in || loose || matches(s, scheme, host, path, q)
		}
		if !in {
			continue
		}
		if p.keyCount.n == nil {
			p.keyCount.n = map[string]int{}
		}
		p.keyCount.n[k.Name]++
		if p.keyCount.n[k.Name] > k.limit() {
			over = true
		}
	}
	return over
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
