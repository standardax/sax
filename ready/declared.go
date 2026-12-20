package ready

import (
	"bytes"
	"cmp"
	"encoding/base64"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"
)

// Matching a refusal the credential declares (Refusal), and where a request carried the key.

// declaredRefusal reports an answer that one of s's Refusals declares: its methods, scheme, host and
// port, one of its paths whole (trailing slashes aside), its status, a body that is empty or (not
// empty) matches its pattern in its first answerMax bytes, and the request carrying one of s's
// placeholders in its placement.
func declaredRefusal(method string, u *url.URL, q *Request, reqH http.Header, s Scope) bool {
	for _, r := range s.Refusals {
		scheme := cmp.Or(strings.ToLower(r.Scheme), "https")
		port := strconv.Itoa(r.Port)
		if r.Port == 0 {
			port = map[string]string{"https": "443", "http": "80"}[scheme]
		}
		path := trimSlash(u.EscapedPath())
		if !slices.ContainsFunc(r.Methods, func(m string) bool { return strings.EqualFold(m, method) }) || u.Scheme != scheme ||
			!strings.EqualFold(strings.TrimSuffix(u.Hostname(), "."), r.Host) || portOf(u) != port || q.Status != r.Status ||
			!slices.ContainsFunc(r.Paths, func(p string) bool { return trimSlash(p) == path }) {
			continue
		}
		body := bytes.TrimSpace(q.RespBody)
		if r.BodyEmpty && len(body) != 0 {
			continue
		}
		if r.BodyPattern != "" {
			re, err := compiled(r.BodyPattern)
			if err != nil || len(body) == 0 || !re.Match(head(body, answerMax)) {
				continue
			}
		}
		if carries(q, u, reqH, r.Placement, s.Placeholders) {
			return true
		}
	}
	return false
}

// patterns are the declared refusals' body patterns, compiled once each.
var patterns sync.Map // string → *regexp.Regexp

// compiled is pattern compiled, from patterns when it was before.
func compiled(pattern string) (*regexp.Regexp, error) {
	if re, ok := patterns.Load(pattern); ok {
		return re.(*regexp.Regexp), nil
	}
	re, err := regexp.Compile(pattern)
	if err != nil {
		return nil, err
	}
	patterns.Store(pattern, re)
	return re, nil
}

// head is b's first n bytes, cut at a character.
func head(b []byte, n int) []byte {
	if len(b) <= n {
		return b
	}
	b = b[:n]
	for i := 0; i < utf8.UTFMax && len(b) > 0 && !utf8.Valid(b); i++ {
		b = b[:len(b)-1]
	}
	return b
}

// minPlaceholder is the shortest placeholder carries looks for: a shorter one would match by chance.
const minPlaceholder = 8

// carries reports whether q carried one of placeholders in placement (a Refusal's Placement): in a
// header's value (as "Bearer <placeholder>" carries it), as a query parameter's whole value, or as a
// Basic credential's whole user or password.
func carries(q *Request, u *url.URL, reqH http.Header, placement string, placeholders []string) bool {
	kind, name, err := placementParts(placement)
	if err != nil {
		return false
	}
	var phs []string
	for _, p := range placeholders {
		if len(p) >= minPlaceholder {
			phs = append(phs, p)
		}
	}
	in := func(v string) bool {
		return slices.ContainsFunc(phs, func(p string) bool { return strings.Contains(v, p) })
	}
	is := func(v string) bool { return slices.Contains(phs, v) }
	switch kind {
	case "header":
		return slices.ContainsFunc(reqH.Values(name), in)
	case "query":
		return slices.ContainsFunc(u.Query()[name], is)
	case "basic":
		user, pass, ok := basicAuth(reqH.Get("Authorization"))
		if !ok {
			return false
		}
		if name == "user" {
			return is(user)
		}
		return is(pass)
	}
	return false
}

// basicAuth splits an Authorization: Basic value into its user and password, base64 padded or not.
func basicAuth(v string) (user, pass string, ok bool) {
	scheme, enc, found := strings.Cut(strings.TrimSpace(v), " ")
	if !found || !strings.EqualFold(scheme, "basic") {
		return "", "", false
	}
	enc = strings.TrimSpace(enc)
	raw, err := base64.StdEncoding.DecodeString(enc)
	if err != nil {
		if raw, err = base64.RawStdEncoding.DecodeString(enc); err != nil {
			return "", "", false
		}
	}
	user, pass, ok = strings.Cut(string(raw), ":")
	if u, err := url.QueryUnescape(user); err == nil {
		user = u
	}
	if p, err := url.QueryUnescape(pass); err == nil {
		pass = p
	}
	return user, pass, ok
}
