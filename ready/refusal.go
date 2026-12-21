// Package ready reads what a keyless attempt did before a working key would have mattered, starting
// with whether the product turned its key down (Wall). It reads records and never imports package
// sax, so sax's grader and a reader of sax's run files (as package results reads them) can both use
// it.
package ready

import (
	"errors"
	"fmt"
	"net"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/standardax/sax/internal/pattern"
)

// Refusal is a product's documented answer to a key it doesn't know that isn't one sax reads as a
// refusal on its own (a 401 or 403, a 400 or 422 that says the key is wrong, an auth error in a
// GraphQL, JSON-RPC or MCP answer): a 404 with an empty body from an edge API for an unknown
// environment key, for example. A credential declares it (refusals in either config language), and
// Wall reads a matching answer as the key's refusal.
type Refusal struct {
	// Methods are the request's methods, any of them (GET, POST, PUT, PATCH, DELETE).
	Methods []string `json:"methods"`
	// Scheme is https (the default) or http.
	Scheme string `json:"scheme,omitempty"`
	// Host is the API host, exactly; Port its port (default the scheme's).
	Host string `json:"host"`
	Port int    `json:"port,omitempty"`
	// Paths are the documented endpoints' paths, each matched whole (a trailing slash aside; the
	// query is never read): a made-up path under one is a wrong request, not a refusal.
	Paths []string `json:"paths"`
	// Status is the answer's status: a 4xx other than 401, 403 (always refusals) and 429.
	Status int `json:"status"`
	// BodyEmpty: the answer's body is empty. BodyPattern: a regular expression (at most 200
	// characters) the body's first 512 bytes match. Exactly one of the two.
	BodyEmpty   bool   `json:"body_empty,omitempty"`
	BodyPattern string `json:"body_pattern,omitempty"`
	// Placement is where the request carried the key's placeholder: header:<Name>, query:<name>,
	// basic:user or basic:password.
	Placement string `json:"placement"`
	// Why cites the product's docs, or the recorded attempts, that show the answer.
	Why string `json:"why"`
}

// MaxRefusals is the most refusals one credential may declare; maxRefusalPaths the most paths one
// refusal may name.
const (
	MaxRefusals     = 50
	maxRefusalPaths = 50
)

// ShortList is xs for a message: the first five, joined, and how many more there are, so a
// message naming a long list (a credential's hosts) stays short however many it holds.
func ShortList(xs []string) string {
	const shown = 5
	if len(xs) <= shown {
		return strings.Join(xs, ", ")
	}
	return fmt.Sprintf("%s, and %d more", strings.Join(xs[:shown], ", "), len(xs)-shown)
}

// refusalMethods are the methods a Refusal may name.
var refusalMethods = []string{"GET", "POST", "PUT", "PATCH", "DELETE"}

// Validate reports what's wrong with r, nil when nothing is: scopeHosts are the host patterns of the
// credential that declares it (its scope, and its token URL's host), which r's host and port must
// match.
func (r Refusal) Validate(scopeHosts []string) error {
	var errs []error
	bad := func(format string, a ...any) { errs = append(errs, fmt.Errorf(format, a...)) }
	switch {
	case len(r.Methods) == 0:
		bad("methods: name at least one (%s)", strings.Join(refusalMethods, ", "))
	case len(r.Methods) > len(refusalMethods):
		bad("methods: at most %d (%s)", len(refusalMethods), strings.Join(refusalMethods, ", "))
	default:
		for _, m := range r.Methods {
			if !slices.Contains(refusalMethods, m) {
				bad("methods: %q isn't one of %s", m, strings.Join(refusalMethods, ", "))
			}
		}
	}
	scheme := r.Scheme
	switch scheme {
	case "":
		scheme = "https"
	case "https", "http":
	default:
		bad("scheme: %q isn't https or http", r.Scheme)
	}
	if r.Port < 0 || r.Port > 65535 {
		bad("port: %d isn't a port", r.Port)
	}
	host, hostPort := r.Host, r.Host
	if r.Port > 0 && r.Port <= 65535 {
		hostPort = net.JoinHostPort(host, strconv.Itoa(r.Port))
	}
	switch {
	case host == "":
		bad("host: required")
	case host != strings.ToLower(host) || strings.ContainsAny(host, "/:*@ ?#[]\\") || hasControl(host):
		bad("host: %q must be a lower-case host name alone (no scheme, port, path or wildcard)", r.Host)
	case !slices.ContainsFunc(scopeHosts, func(h string) bool { return pattern.HostMatchOn(h, hostPort, scheme) }):
		bad("host: %s isn't one of the credential's hosts (%s)", hostPort, ShortList(scopeHosts))
	}
	switch {
	case len(r.Paths) == 0:
		bad("paths: name at least one")
	case len(r.Paths) > maxRefusalPaths:
		bad("paths: at most %d", maxRefusalPaths)
	}
	seen := map[string]bool{}
	for _, p := range r.Paths[:min(len(r.Paths), maxRefusalPaths)] {
		segs := strings.Split(p, "/")
		switch {
		case !strings.HasPrefix(p, "/") || strings.ContainsAny(p, "?#{}* \\") || hasControl(p):
			bad("paths: %q must be a path alone, starting with /, without a query, a template or spaces", p)
		case strings.Contains(p, "//") || slices.Contains(segs, "..") || slices.Contains(segs, "."):
			bad("paths: %q has an empty, . or .. segment", p)
		case seen[trimSlash(p)]:
			bad("paths: %q is named twice", p)
		}
		seen[trimSlash(p)] = true
	}
	switch {
	case r.Status < 400 || r.Status > 499:
		bad("status: %d isn't a 4xx: a refusal sax reads needs one", r.Status)
	case r.Status == 401 || r.Status == 403:
		bad("status: %d is always read as a refusal; declare only other answers", r.Status)
	case r.Status == 429:
		bad("status: 429 is a rate limit, never a refusal")
	}
	switch {
	case r.BodyEmpty && r.BodyPattern != "":
		bad("body_empty and body_pattern: give one, not both")
	case !r.BodyEmpty && r.BodyPattern == "":
		bad("body_empty or body_pattern: give one")
	case len(r.BodyPattern) > 200:
		bad("body_pattern: at most 200 characters")
	case r.BodyPattern != "":
		re, err := regexp.Compile(r.BodyPattern)
		switch {
		case err != nil:
			bad("body_pattern: %v", err)
		case re.MatchString(""):
			bad("body_pattern: %q matches an empty body: write what the answer says (body_empty for an empty one)", r.BodyPattern)
		}
	}
	if _, _, err := placementParts(r.Placement); err != nil {
		bad("placement: %v", err)
	}
	switch {
	case strings.TrimSpace(r.Why) == "":
		bad("why: cite the product's docs, or the recorded attempts, that show this answer")
	case len(r.Why) > 300 || hasControl(r.Why):
		bad("why: at most 300 characters, one line")
	}
	return errors.Join(errs...)
}

// placementParts splits a Refusal's Placement into its kind (header, query, basic) and name (the header
// or query parameter's, or user or password). A header is an HTTP token, never Host or
// Proxy-Authorization (the proxy never swaps a key there).
func placementParts(p string) (kind, name string, err error) {
	kind, name, ok := strings.Cut(p, ":")
	switch {
	case !ok || name == "":
	case kind == "header":
		if !httpToken(name) {
			return "", "", fmt.Errorf("%q: %q isn't a header's name", p, name)
		}
		if strings.EqualFold(name, "Host") || strings.EqualFold(name, "Proxy-Authorization") {
			return "", "", fmt.Errorf("%q: a key never goes in %s", p, name)
		}
		return kind, name, nil
	case kind == "query":
		if strings.ContainsAny(name, " &=#?") || hasControl(name) {
			return "", "", fmt.Errorf("%q: %q isn't a query parameter's name", p, name)
		}
		return kind, name, nil
	case kind == "basic" && (name == "user" || name == "password"):
		return kind, name, nil
	}
	return "", "", fmt.Errorf("%q isn't header:<Name>, query:<name>, basic:user or basic:password", p)
}

// httpToken reports whether s is an HTTP token (RFC 9110): a header's name.
func httpToken(s string) bool {
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("!#$%&'*+-.^_`|~", r)) {
			return false
		}
	}
	return s != ""
}

// hasControl reports whether s holds a control character.
func hasControl(s string) bool {
	return strings.ContainsFunc(s, func(r rune) bool { return r < 0x20 || r == 0x7f })
}

// ValidateFor is Validate, and also refuses a placement the credential never takes the key in:
// placements are the credential's (its Placement's values; none means any), each matched exactly as
// Wall matches the refusal's (a header's name without case; header:Authorization never stands for
// basic:user or basic:password, nor the other way round).
func (r Refusal) ValidateFor(scopeHosts, placements []string) error {
	err := r.Validate(scopeHosts)
	kind, name, perr := placementParts(r.Placement)
	if perr != nil || len(placements) == 0 {
		return err
	}
	fits := slices.ContainsFunc(placements, func(p string) bool {
		k, n, _ := strings.Cut(p, ":")
		return k == kind && (k == "header" && strings.EqualFold(n, name) || k != "header" && n == name)
	})
	if !fits {
		err = errors.Join(err, fmt.Errorf("placement: the credential never takes its key in %s (it takes it in %s)", r.Placement, ShortList(placements)))
	}
	return err
}
