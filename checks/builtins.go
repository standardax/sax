package checks

// Docs metrics suites otherwise wrote as code: search results on the vendor's docs, by topic, and
// text the agent wrote. Pure functions of the record; config suites (package saxconfig) name them
// in JSON, and Go suites call them directly.

import (
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/standardax/sax"
)

// DocsSource is a docs host, optionally narrowed to URL paths Path matches (github.com and
// "^/acme/"). As a topic, a source with no Host is a path on any of the sources.
type DocsSource struct {
	Host string
	Path *regexp.Regexp
}

func (s DocsSource) on(u *url.URL) bool {
	if s.Host != "" && !onHosts(u.Hostname(), []string{s.Host}) {
		return false
	}
	return s.Path == nil || s.Path.MatchString(u.Path)
}

// DocsResults counts the search results the agent was shown on sources (each page once: host and
// path, without a trailing slash), and, with topics, only those on a topic: a result whose URL a
// topic's source matches (its Host, and its Path against the URL's path). It's DocsSeen narrowed
// by path, so a code host's vendor org counts and an unrelated page on the docs host doesn't.
func DocsResults(r *sax.Record, sources []DocsSource, topics ...DocsSource) int {
	seen := map[string]bool{}
	n := 0
	for _, s := range r.Searches().All() {
		for _, raw := range s.Results {
			u, err := url.Parse(raw)
			if err != nil {
				continue
			}
			on := slices.ContainsFunc(sources, func(src DocsSource) bool { return src.on(u) })
			key := normHost(u.Hostname()) + strings.TrimSuffix(u.Path, "/")
			if !on || seen[key] {
				continue
			}
			seen[key] = true
			if len(topics) == 0 || slices.ContainsFunc(topics, func(t DocsSource) bool { return t.on(u) }) {
				n++
			}
		}
	}
	return n
}

// WroteText reports whether UsedDocs found the fact in one of the places in ("command", "edit",
// "request", "tool_call", "reply").
func WroteText(r *sax.Record, fact Fact, in ...string) bool {
	use := UsedDocs(r, fact)
	if len(use.Facts) == 0 {
		return false
	}
	for _, where := range use.Facts[0].In {
		if slices.Contains(in, where) {
			return true
		}
	}
	return false
}
