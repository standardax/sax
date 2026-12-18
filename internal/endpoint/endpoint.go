// Package endpoint matches HTTP request paths against endpoint patterns ("METHOD /path", {param}
// for one segment, a trailing /* for the rest) and checks the exercise fields both package sax
// and its config loader validate: local URLs, header names and values, expected errors.
package endpoint

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Matches reports whether a request path, as sent (escaped: url.URL.EscapedPath), matches a
// pattern's path: segments equal, a {param} segment matching any one non-empty segment, and a
// trailing /* the rest (none included). Each segment is unescaped on its own, so an escaped "/"
// (%2F) stays inside its segment. A trailing slash is ignored on both.
func Matches(pattern, path string) bool {
	path = strings.TrimSuffix(path, "/")
	rest := strings.HasSuffix(pattern, "/*")
	pattern = strings.TrimSuffix(strings.TrimSuffix(pattern, "/*"), "/")
	ps, gs := strings.Split(pattern, "/"), strings.Split(path, "/")
	if len(gs) < len(ps) || !rest && len(gs) != len(ps) {
		return false
	}
	for i, g := range gs {
		if u, err := url.PathUnescape(g); err == nil {
			gs[i] = u
		}
	}
	for i, p := range ps {
		if isParam(p) && gs[i] != "" {
			continue
		}
		if p != gs[i] {
			return false
		}
	}
	return true
}

// Methods are the methods an expected error's endpoint may name (or *).
var Methods = []string{"GET", "HEAD", "POST", "PUT", "PATCH", "DELETE", "OPTIONS"}

// isParam reports whether a pattern's path segment is a {param}: braces around a name holding
// no brace or *.
func isParam(seg string) bool {
	return len(seg) > 2 && seg[0] == '{' && seg[len(seg)-1] == '}' && !strings.ContainsAny(seg[1:len(seg)-1], "{}*")
}

// CheckExpected checks an expected error's endpoint ("METHOD /path", METHOD one of Methods or *,
// no query; each path segment literal text or a whole {param}, and * only as a trailing /*, as
// Matches reads them) and statuses (at least one, each 400 to 599, none twice).
func CheckExpected(ep string, statuses []int) error {
	m, p, ok := strings.Cut(ep, " ")
	if ep != strings.TrimSpace(ep) || !ok || !(m == "*" || slices.Contains(Methods, m)) || !strings.HasPrefix(p, "/") ||
		strings.ContainsAny(p, "? \t") || !patternPath(p) {
		return fmt.Errorf(`%q: want "METHOD /path" (METHOD or *; {id} for one segment, a trailing /* for the rest)`, ep)
	}
	if len(statuses) == 0 {
		return fmt.Errorf("%q: give at least one error status", ep)
	}
	seen := map[int]bool{}
	for _, s := range statuses {
		if s < 400 || s > 599 {
			return fmt.Errorf("%q: %d isn't an error status (400 to 599)", ep, s)
		}
		if seen[s] {
			return fmt.Errorf("%q: status %d is given twice", ep, s)
		}
		seen[s] = true
	}
	return nil
}

// patternPath reports whether every segment of a pattern's path is one Matches reads as written:
// literal text without braces or *, or a whole {param}; * only in one trailing /*. A segment that
// is neither would be compared as literal text and never match a request.
func patternPath(p string) bool {
	for _, seg := range strings.Split(strings.TrimSuffix(p, "/*"), "/") {
		if isParam(seg) {
			continue
		}
		if strings.ContainsAny(seg, "{}*") {
			return false
		}
	}
	return true
}

// RunTokenRE is the run token's template: {{run.token}}, spaces inside the braces allowed.
var RunTokenRE = regexp.MustCompile(`\{\{\s*run\.token\s*\}\}`)

// ErrLocalURL is LocalURL's error for a URL that isn't one the exercise may reach.
var ErrLocalURL = errors.New("want an http URL on localhost or 127.0.0.1 with a port (http://localhost:3000/...): the exercise reaches only the app in the sandbox")

// LocalURL checks u is an http URL on localhost or 127.0.0.1, with a port from 1 to 65535 and no
// user, where the exercise reaches the app; {{run.token}} may sit in its path and query when tmpl
// is set, and no other template anywhere.
func LocalURL(u string, tmpl bool) error {
	plain := u
	if tmpl {
		plain = RunTokenRE.ReplaceAllString(u, "token")
	}
	if strings.Contains(plain, "{{") {
		return errors.New("the only template here is {{run.token}}")
	}
	p, err := url.Parse(plain)
	if err != nil {
		return ErrLocalURL
	}
	port, perr := strconv.Atoi(p.Port())
	if p.Scheme != "http" || (p.Hostname() != "localhost" && p.Hostname() != "127.0.0.1") || perr != nil || port < 1 || port > 65535 || p.User != nil {
		return ErrLocalURL
	}
	return nil
}

// ownHeaders are the headers sax sets itself on a request it sends.
var ownHeaders = []string{"host", "content-length", "transfer-encoding", "connection", "proxy-authorization"}

// tokenRE is an HTTP header name (RFC 9110's token).
var tokenRE = regexp.MustCompile("^[!#$%&'*+.^_`|~0-9A-Za-z-]+$")

// Header checks a header a step or an exercise sets: its name a token and not one sax sets
// itself, its value without CR, LF or NUL.
func Header(name, value string) error {
	switch {
	case !tokenRE.MatchString(name):
		return fmt.Errorf("header %q: a header's name is letters, digits and !#$%%&'*+.^_`|~-", name)
	case slices.Contains(ownHeaders, strings.ToLower(name)):
		return fmt.Errorf("header %s is set by sax", name)
	case strings.ContainsAny(value, "\r\n\x00"):
		return fmt.Errorf("header %s: its value holds a line break or NUL", name)
	}
	return nil
}
