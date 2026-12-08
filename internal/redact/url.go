package redact

import (
	"regexp"
	"strings"
)

// urlTextRE finds a URL in text: a scheme, "://" (its slashes JSON-escaped or not), then what
// follows up to whitespace, a quote, '<', '>', '?', '#', or a backslash other than JSON's "\/"
// and "&" (json.Marshal's '&'). A raw "'" is part of it: a URL's path may hold one.
var urlTextRE = regexp.MustCompile(`(?i)\b[a-z][a-z0-9+.\-]*:(?:\\?/){2}(?:[^\s?#"<>\\]|\\/|\\u0026)*`)

// structuralSpans are where in s a URL's scheme, host and path lie (urlTextRE), as [start, end)
// byte offsets, left to right: each URL gives one span, or two when it has userinfo (before it,
// and after it), which is left out, so a URI's password is still redacted.
func structuralSpans(s string) [][2]int {
	if !strings.Contains(s, ":/") && !strings.Contains(s, `:\/`) {
		return nil
	}
	var out [][2]int
	for _, m := range urlTextRE.FindAllStringIndex(s, -1) {
		u := s[m[0]:m[1]]
		c := strings.IndexByte(u, ':')
		sep := c + 1 // past ":", then each slash as it's written ("/" or "\/")
		for range 2 {
			if strings.HasPrefix(u[sep:], `\/`) {
				sep += 2
			} else {
				sep++
			}
		}
		auth := u[sep:]
		if k := strings.IndexAny(auth, `/\`); k >= 0 {
			auth = auth[:k]
		}
		if at := strings.LastIndex(auth, "@"); at >= 0 {
			out = append(out, [2]int{m[0], m[0] + sep}, [2]int{m[0] + sep + at + 1, m[1]})
			continue
		}
		out = append(out, [2]int{m[0], m[1]})
	}
	return out
}

// replace is the values' replacement in s (String's, between Basic credentials and the rules): a
// learned value's form (Secret.Learned) is left where it overlaps a URL's scheme, host or path
// (structuralSpans), the next shorter form tried there, so a value the agent chose and sent as a
// secret never hides a URL from what reads the record.
func (r *Redactor) replace(s string) string {
	out := r.rep.Replace(s)
	if r.learned == nil || out == s {
		return out
	}
	spans := structuralSpans(s)
	if len(spans) == 0 {
		return out
	}
	inURL := func(i, j int) bool {
		for _, sp := range spans {
			if i < sp[1] && j > sp[0] {
				return true
			}
		}
		return false
	}
	var b strings.Builder
	lit := 0
	for i := 0; i < len(s); {
		var matched string
		for _, f := range r.first[s[i]] {
			fs := string(f)
			if !strings.HasPrefix(s[i:], fs) || r.to[fs] == fs {
				continue
			}
			if r.learned[fs] && inURL(i, i+len(fs)) {
				continue
			}
			matched = fs
			break
		}
		if matched == "" {
			i++
			continue
		}
		b.WriteString(s[lit:i])
		b.WriteString(r.to[matched])
		i += len(matched)
		lit = i
	}
	b.WriteString(s[lit:])
	return b.String()
}

// URL redacts a URL as String does, except that a learned value (Secret.Learned) never rewrites
// its scheme, host or path; its userinfo, query and fragment get every value. The configured values
// and the rules then apply to the whole URL, as String's would, so a key pattern or a configured
// value that is a whole URL (a webhook's) still matches it; the rules see the userinfo on its
// own, so a match that starts there never takes the host and path. A
// userinfo whose redaction would reach into the scheme becomes Redacted whole. For a field that
// holds a URL and nothing else (a request's), where text scanning could stop early.
func (r *Redactor) URL(s string) string {
	if r == nil {
		return s
	}
	head, tail := s, ""
	if i := strings.IndexAny(s, "?#"); i >= 0 {
		head, tail = s[:i], s[i:]
	}
	base := r.Structural() // r itself when nothing is learned
	vals := r.ValuesOnly()
	fixedVals := vals.Structural()
	scheme, rest := "", head
	if i := strings.Index(head, "://"); i >= 0 {
		scheme, rest = head[:i+3], head[i+3:]
	}
	userinfo := ""
	auth := rest
	if k := strings.IndexByte(auth, '/'); k >= 0 {
		auth = auth[:k]
	}
	if at := strings.LastIndex(auth, "@"); at >= 0 {
		userinfo, rest = rest[:at+1], rest[at+1:]
	}
	user := func(red *Redactor) string {
		if userinfo == "" {
			return ""
		}
		if u := red.String(scheme + userinfo); strings.HasPrefix(u, scheme) {
			return u[len(scheme):]
		}
		return Redacted + "@"
	}
	sv, rv, tv := fixedVals.String(scheme), fixedVals.String(rest), vals.String(tail)
	assembled := sv + user(vals) + rv + tv
	if cv := fixedVals.String(assembled); cv != assembled {
		// A configured value that spans the pieces (a whole URL's): redacted with all of it.
		return base.String(cv)
	}
	if userinfo == "" {
		return base.String(assembled)
	}
	// The rules run on the URL without its userinfo, which gets its own pass: a match that starts
	// in the userinfo never takes the host and path.
	res, ui := base.String(sv+rv+tv), user(r)
	if !strings.HasPrefix(res, sv) {
		return res // a rule took the URL from its scheme on, userinfo and all
	}
	// A rule that matches only the userinfo and what follows together (written for a whole URL
	// with its userinfo) still takes the whole.
	if whole := base.String(assembled); whole != assembled && res == sv+rv+tv && ui == user(vals) {
		return whole
	}
	return sv + ui + res[len(sv):]
}
