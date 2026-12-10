package checks

// How the check pack (and sax-check, through FirstRequestOf and PlaceholderHosts) names a
// request's endpoint and finds a placeholder in it: a path with its ID-like segments as "{id}", a
// host with its port unless the scheme's default, a user agent's client token, and whether a
// value or a request carries one of a credential's placeholders.

import (
	"encoding/base64"
	"net/url"
	"regexp"
	"strings"
)

var (
	uuidSegRE   = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
	numSegRE    = regexp.MustCompile(`^[0-9]+$`)
	hexSegRE    = regexp.MustCompile(`^[0-9a-fA-F]{8,}$`)
	base62SegRE = regexp.MustCompile(`^[A-Za-z0-9]{8,}$`)
	// prefixedSegRE is a typed ID: a short lower-case prefix, "_" or "-", and a base62 body
	// ("cus_NffrFeUfNV2Hib", "run_7f3a9c21").
	prefixedSegRE = regexp.MustCompile(`^[a-z]{1,8}[_-]([A-Za-z0-9]{6,})$`)
)

// idPath is p with ID-like segments as "{id}".
func idPath(p string) string { return idPathWith(p, nil) }

// idPathWith is p with ID-like segments (idSeg), and any segment holding one of tokens (a token
// in the path), as "{id}".
func idPathWith(p string, tokens []string) string {
	segs := strings.Split(p, "/")
	for i, s := range segs {
		if idSeg(s) || holdsAny(s, tokens) {
			segs[i] = "{id}"
		}
	}
	return strings.Join(segs, "/")
}

// idSeg reports whether a path segment looks like an ID: a number, a UUID, a hex ID of 8 or more
// characters with a digit, a base62 one with at least two digits and a letter, or a prefixed ID
// whose body has a digit. Dates and words with a digit in them ("oauth2_authorize",
// "utf8strings", "2026-09-01") aren't.
func idSeg(s string) bool {
	digits := 0
	for i := 0; i < len(s); i++ {
		if s[i] >= '0' && s[i] <= '9' {
			digits++
		}
	}
	switch {
	case s == "":
		return false
	case numSegRE.MatchString(s), uuidSegRE.MatchString(s):
		return true
	case hexSegRE.MatchString(s) && digits > 0:
		return true
	case base62SegRE.MatchString(s) && digits >= 2 && digits < len(s):
		return true
	}
	if m := prefixedSegRE.FindStringSubmatch(s); m != nil {
		return strings.ContainsAny(m[1], "0123456789")
	}
	return false
}

// hostPort is u's host, lower-cased, without a trailing dot, with its port unless it's the
// scheme's default (443 for https and wss, 80 for http and ws). It is pattern.CanonHost's rule,
// the form every package compares hosts in, copied so a public package links no internal one
// (TestHostPortIsCanonHost holds them together).
func hostPort(u *url.URL) string {
	h := strings.ToLower(u.Host)
	h, port := splitHostPort(h)
	h = strings.TrimSuffix(h, ".")
	def := ""
	switch strings.ToLower(u.Scheme) {
	case "https", "wss":
		def = "443"
	case "http", "ws":
		def = "80"
	}
	if port == "" || port == def && def != "" {
		return h
	}
	return h + ":" + port
}

// splitHostPort splits a host at its last colon, unless that colon is inside an IPv6 literal's
// brackets.
func splitHostPort(h string) (string, string) {
	if i := strings.LastIndexByte(h, ':'); i >= 0 && !strings.Contains(h[i+1:], "]") {
		return h[:i], h[i+1:]
	}
	return h, ""
}

// clientToken is a User-Agent's first product token, lower-cased, without its version.
func clientToken(ua string) string {
	f := strings.Fields(ua)
	if len(f) == 0 {
		return ""
	}
	name, _, _ := strings.Cut(f[0], "/")
	return strings.ToLower(name)
}

// holdsAny reports whether s holds any of tokens, as sent or URL-encoded, or inside Basic
// credentials (base64 of "user:password"). An empty token holds nowhere.
func holdsAny(s string, tokens []string) bool {
	if s == "" || len(tokens) == 0 {
		return false
	}
	cands := []string{s}
	if u, err := url.QueryUnescape(s); err == nil {
		cands = append(cands, u)
	}
	if scheme, rest, ok := strings.Cut(strings.TrimSpace(s), " "); ok && strings.EqualFold(scheme, "basic") {
		if d, err := decodeB64(strings.TrimSpace(rest)); err == nil {
			cands = append(cands, d)
		}
	}
	for _, c := range cands {
		for _, t := range tokens {
			if t != "" && strings.Contains(c, t) {
				return true
			}
		}
	}
	return false
}

// decodeB64 decodes standard base64, padded or not.
func decodeB64(s string) (string, error) {
	b, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		b, err = base64.RawStdEncoding.DecodeString(s)
	}
	return string(b), err
}

// carries reports whether a request carries one of tokens anywhere it can be sent: its path (as
// sent or decoded), userinfo, query, headers or body (each as holdsAny reads it).
func carries(u *url.URL, header map[string][]string, body []byte, tokens []string) bool {
	if len(tokens) == 0 {
		return false
	}
	if u != nil {
		if holdsAny(u.Path, tokens) || holdsAny(u.EscapedPath(), tokens) || holdsAny(u.RawQuery, tokens) {
			return true
		}
		if u.User != nil && holdsAny(u.User.String(), tokens) {
			return true
		}
		for _, vs := range u.Query() {
			for _, v := range vs {
				if holdsAny(v, tokens) {
					return true
				}
			}
		}
	}
	for _, vs := range header {
		for _, v := range vs {
			if holdsAny(v, tokens) {
				return true
			}
		}
	}
	return holdsAny(string(body), tokens)
}
