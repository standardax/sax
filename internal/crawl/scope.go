package crawl

import (
	"fmt"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/standardax/sax/internal/redact"
)

// deniedLabels are the first labels (after a leading www.) of hosts never crawled: sign-in, app and
// user-content hosts.
var deniedLabels = map[string]bool{"app": true, "dashboard": true, "console": true, "login": true, "log-in": true,
	"auth": true, "account": true, "accounts": true, "signin": true, "sign-in": true, "sso": true, "admin": true,
	"portal": true, "my": true, "id": true, "community": true, "forum": true, "forums": true, "discuss": true,
	"ideas": true, "feedback": true}

// signInSegments are path segments of a sign-in page, anywhere in a path (/en/login): never in
// scope. (auth and sso aren't: docs have /auth and /sso guides.)
var signInSegments = map[string]bool{"login": true, "log-in": true, "log_in": true, "signin": true, "sign-in": true,
	"sign_in": true}

// deniedPrefixes are path prefixes never in scope: accounts and dashboards, and user content.
var deniedPrefixes = []string{"/account", "/dashboard", "/community", "/forum", "/discuss", "/t", "/u", "/users",
	"/members", "/profile", "/questions"}

// AssetExtensions are the file extensions of assets, not pages: never in scope, and a crawl
// service is asked to skip them.
var AssetExtensions = []string{"pdf", "png", "jpg", "jpeg", "gif", "webp", "avif", "ico", "bmp", "tif", "tiff", "svg",
	"zip", "gz", "tgz", "tar", "rar", "7z", "js", "mjs", "css", "map", "json", "xml", "mp4", "webm", "mov", "avi", "mkv",
	"mp3", "wav", "ogg", "woff", "woff2", "ttf", "otf", "eot", "dmg", "exe", "msi", "pkg", "deb", "rpm", "apk"}

// assetRE is a path to an asset, not a page.
var assetRE = regexp.MustCompile(`(?i)\.(` + strings.Join(AssetExtensions, "|") + `)$`)

// pageSuffixRE is a page's file suffix, ignored when a segment is compared (login.html).
var pageSuffixRE = regexp.MustCompile(`(?i)\.(html?|php|aspx?|jsp)$`)

// MaxURLBytes is the longest URL a kept page may have.
const MaxURLBytes = 2048

// Scope is the crawl's allowlist: the hosts and paths a kept page may have.
type Scope struct {
	hosts   map[string]bool
	domains []string
	exclude []string
	// key is the hosted crawler's key (withKey): a URL holding it isn't in scope, and what the
	// filter writes of a dropped page is scrubbed of it. nil: no key.
	key *redact.Redactor
}

// withKey is s refusing URLs that hold key's forms, and scrubbing them from what the filter writes.
func (s *Scope) withKey(key *redact.Redactor) *Scope {
	c := *s
	c.key = key
	return &c
}

// NewScope is the scope of a crawl from vendor.json: the seeds' hosts and each one's www. pair,
// and include, each kept only on one of domains. A seed host off domains is dropped with a
// warning (docs on a hosting platform's own domain); an include host off domains, an IP literal
// anywhere, or a host whose first label is denied, is an error, and so is a scope with no host.
// exclude are path prefixes the operator never wants.
func NewScope(domains, seeds, include, exclude []string) (*Scope, []string, error) {
	for _, d := range domains {
		if isIP(d) {
			return nil, nil, fmt.Errorf("domains: %q is an IP address: the crawl needs host names", d)
		}
	}
	s := &Scope{hosts: map[string]bool{}}
	for _, d := range domains {
		if d = strings.TrimPrefix(canonHost(d), "www."); d != "" {
			s.domains = append(s.domains, d)
		}
	}
	var warns []string
	// add puts h in scope; a seed's host with its www. pair, warned about when it's off domains.
	add := func(field, h string, seed bool) error {
		switch {
		case isIP(h):
			return fmt.Errorf("%s: %q is an IP address: the crawl needs host names", field, h)
		case !isHost(h):
			return fmt.Errorf("%s: %q is not a host name", field, h)
		case s.denied(h):
			return fmt.Errorf("%s: %s is a sign-in, app or user-content host, never crawled", field, h)
		case !s.OnDomains(h) && seed:
			warns = append(warns, fmt.Sprintf("%s's host %s isn't on domains: not crawled (add its domain to domains to crawl it)", field, h))
			return nil
		case !s.OnDomains(h):
			return fmt.Errorf("%s: %s isn't on domains", field, h)
		}
		s.hosts[h] = true
		if seed {
			bare := strings.TrimPrefix(h, "www.")
			s.hosts[bare], s.hosts["www."+bare] = true, true
		}
		return nil
	}
	for _, raw := range seeds {
		u, err := url.Parse(raw)
		if err != nil || u.Hostname() == "" {
			return nil, nil, fmt.Errorf("seed %q isn't a URL", raw)
		}
		if err := add("seed "+u.Scheme+"://"+u.Host, canonHost(u.Hostname()), true); err != nil {
			return nil, nil, err
		}
	}
	for _, h := range include {
		if err := add("crawl.include_hosts", canonHost(h), false); err != nil {
			return nil, nil, err
		}
	}
	if len(s.hosts) == 0 {
		return nil, warns, fmt.Errorf("no seed is on domains: nothing to crawl")
	}
	for _, p := range exclude {
		s.exclude = append(s.exclude, "/"+strings.Trim(p, "/"))
	}
	return s, warns, nil
}

// URL is raw's canonical form and whether it's in scope: https on port 443, no user, a host in
// scope, no query string, at most MaxURLBytes, and a path that is plain (no empty, "." or ".."
// segment, backslash or encoded slash) and isn't excluded, robots.txt, a sign-in, account or
// user-content path, or an asset. Canonical: the host lowercased without a trailing dot, no :443 or
// fragment, an empty path "/".
func (s *Scope) URL(raw string) (string, bool) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Opaque != "" {
		return "", false
	}
	if p := u.Port(); p != "" && p != "443" {
		return "", false
	}
	h := canonHost(u.Hostname())
	if !s.hosts[h] {
		return "", false
	}
	low := strings.ToLower(u.EscapedPath())
	if strings.Contains(low, "%2f") || strings.Contains(low, "%5c") {
		return "", false // an encoded slash: a server may read another path
	}
	// The path decoded, then escaped only where it must be: /%6Cogin is /login.
	p := (&url.URL{Path: u.Path}).EscapedPath()
	if p == "" {
		p = "/"
	}
	out := "https://" + h + p
	if len(out) > MaxURLBytes || !s.pathOK(u.Path) || s.holdsKey(out) {
		return "", false
	}
	return out, true
}

// holdsKey reports whether a canonical URL holds the crawler's key, decoded as the URL is, or the
// marker a redaction of it left.
func (s *Scope) holdsKey(canon string) bool {
	if s.key == nil {
		return false
	}
	plain, _ := url.PathUnescape(canon)
	return s.key.String(canon) != canon || s.key.String(plain) != plain || strings.Contains(plain, redact.Redacted)
}

// pathOK reports whether a decoded path may be crawled: plain (no empty, "." or ".." segment, no
// backslash), not robots.txt, an asset, a sign-in segment (a ";" parameter or a page suffix aside),
// a denied prefix or an excluded one.
func (s *Scope) pathOK(decoded string) bool {
	low := strings.ToLower(decoded)
	if low == "" {
		low = "/"
	}
	if strings.Contains(low, `\`) || low == "/robots.txt" || assetRE.MatchString(low) {
		return false
	}
	segs := strings.Split(low, "/")[1:]
	for i, seg := range segs {
		seg, _, _ = strings.Cut(seg, ";")
		if seg == "." || seg == ".." || seg == "" && i < len(segs)-1 || signInSegments[pageSuffixRE.ReplaceAllString(seg, "")] {
			return false
		}
		segs[i] = seg
	}
	plain := "/" + strings.Join(segs, "/")
	for _, pre := range append(slices.Clone(deniedPrefixes), s.exclude...) {
		if underPrefix(plain, strings.ToLower(pre)) {
			return false
		}
	}
	return true
}

// underPrefix reports whether path p is prefix or under it, on a segment boundary (/blog holds
// /blog and /blog/x, not /blogging).
func underPrefix(p, prefix string) bool {
	p = strings.TrimSuffix(p, "/")
	return p == prefix || strings.HasPrefix(p, prefix+"/")
}

// Hosts are the hosts in scope, sorted.
func (s *Scope) Hosts() []string {
	var out []string
	for h := range s.hosts {
		out = append(out, h)
	}
	slices.Sort(out)
	return out
}

// Exclude are the path prefixes never in scope: the operator's, the sign-in segments' and the
// denied prefixes, for a crawl service's own path rules (which save it work; the filter is what
// keeps a page out).
func (s *Scope) Exclude() []string {
	out := slices.Clone(s.exclude)
	for seg := range signInSegments {
		out = append(out, "/"+seg)
	}
	out = append(out, deniedPrefixes...)
	slices.Sort(out)
	return slices.Compact(out)
}

// OnDomains reports whether a host is one of the domains or under one.
func (s *Scope) OnDomains(h string) bool {
	h = canonHost(h)
	return slices.ContainsFunc(s.domains, func(d string) bool {
		return strings.TrimPrefix(h, "www.") == d || strings.HasSuffix(h, "."+d)
	})
}

// hostRE is a DNS host name: dot-separated labels of letters, digits and hyphens, each at most 63
// characters (and the whole at most 253: isHost).
var hostRE = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?(?:\.[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?)*$`)

// isHost reports whether h is a DNS host name.
func isHost(h string) bool { return len(h) <= 253 && hostRE.MatchString(h) }

func canonHost(h string) string {
	return strings.TrimSuffix(strings.ToLower(strings.TrimSpace(h)), ".")
}

func isIP(h string) bool {
	_, err := netip.ParseAddr(strings.Trim(h, "[]"))
	return err == nil
}

// denied reports whether a host is a subdomain of the domains whose first label, after a leading
// www., is on deniedLabels: a domain itself (auth.example as the vendor's own) never is.
func (s *Scope) denied(h string) bool {
	bare := strings.TrimPrefix(h, "www.")
	if slices.Contains(s.domains, bare) {
		return false
	}
	label, _, _ := strings.Cut(bare, ".")
	return deniedLabels[label]
}
