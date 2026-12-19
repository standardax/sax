package probe

import (
	"html"
	"net/url"
	"regexp"
	"strings"
)

// looksHTML reports whether a body is an HTML page, by its content type or its start.
func looksHTML(b []byte, contentType string) bool {
	if strings.Contains(strings.ToLower(contentType), "html") {
		return true
	}
	head := strings.ToLower(strings.TrimSpace(excerpt(b, 512)))
	return strings.HasPrefix(head, "<!doctype html") || strings.HasPrefix(head, "<html") || strings.Contains(head, "<head")
}

var (
	commentRE = regexp.MustCompile(`(?s)<!--.*?-->`)
	tagRE     = regexp.MustCompile(`(?s)<[^>]*>`)
	spaceRE   = regexp.MustCompile(`\s+`)
	// emptyRootRE is a client-rendered app's empty mount point.
	emptyRootRE = regexp.MustCompile(`(?i)<div[^>]+id=["'](root|app|__next|__nuxt|svelte)["'][^>]*>\s*</div>`)
	linkRE      = regexp.MustCompile(`(?i)\b(?:href|src|url|spec-url|data-url)\s*=\s*["']([^"']+)["']`)
	mdLinkRE    = regexp.MustCompile(`\]\((https?://[^)\s]+|/[^)\s]*)\)|(https?://[^\s<>()"'\]]+)`)
)

// VisibleText is visibleText, for the crawl's excerpts.
func VisibleText(page string) string { return visibleText(page) }

// visibleText is a page's text as a reader without JavaScript sees it: scripts, styles, SVG and
// templates removed, tags stripped, entities decoded, whitespace collapsed.
func visibleText(page string) string {
	// Comments first: a "<script>" inside one opens no element, so it hides nothing after it.
	s := commentRE.ReplaceAllString(page, " ")
	s = dropHidden(s)
	s = tagRE.ReplaceAllString(s, " ")
	s = html.UnescapeString(s)
	return strings.TrimSpace(spaceRE.ReplaceAllString(s, " "))
}

// elementTags are each named element's opening tag and its own closing tag (RE2 has no
// backreferences, so one pattern per tag).
type elementTag struct{ open, close *regexp.Regexp }

func elementTags(names ...string) []elementTag {
	var out []elementTag
	for _, t := range names {
		out = append(out, elementTag{regexp.MustCompile(`(?is)<` + t + `\b[^>]*>`), regexp.MustCompile(`(?is)</` + t + `\s*>`)})
	}
	return out
}

var (
	// hiddenTags are the elements a reader without JavaScript doesn't see as text.
	hiddenTags = elementTags("script", "style", "noscript", "svg", "template")
	// codeTags are the elements whose content isn't the page's markup: a link inside one (an
	// app's state as JSON, a template) is no link a reader follows.
	codeTags = elementTags("script", "style", "template")
)

// dropHidden replaces each hidden element (hiddenTags) with a space.
func dropHidden(page string) string { return dropElements(page, hiddenTags) }

// DropHidden is a page without its comments and the elements a reader without JavaScript doesn't
// see as text (scripts, styles, noscript, SVG, templates), in time linear in the page; DropCode
// without its comments, scripts, styles and templates only. For the crawl's reading of pages.
func DropHidden(page string) string {
	return dropElements(commentRE.ReplaceAllString(page, " "), hiddenTags)
}

// DropCode is DropHidden for scripts, styles and templates only.
func DropCode(page string) string {
	return dropElements(commentRE.ReplaceAllString(page, " "), codeTags)
}

// dropElements replaces each of tags' elements with a space: from its opening tag to the next
// closing tag of the same name. A self-closing tag (<svg .../>) has no content to drop, and an
// element never closed runs to the end of the page.
func dropElements(page string, tags []elementTag) string {
	for _, t := range tags {
		var b strings.Builder
		rest := page
		for {
			loc := t.open.FindStringIndex(rest)
			if loc == nil {
				break
			}
			if strings.HasSuffix(rest[loc[0]:loc[1]], "/>") {
				b.WriteString(rest[:loc[1]])
				rest = rest[loc[1]:]
				continue
			}
			b.WriteString(rest[:loc[0]])
			b.WriteString(" ")
			end := t.close.FindStringIndex(rest[loc[1]:])
			if end == nil {
				rest = ""
				break
			}
			rest = rest[loc[1]+end[1]:]
		}
		b.WriteString(rest)
		page = b.String()
	}
	return page
}

// anyLinks are every URL-looking attribute value (href, src, spec-url…) of a page, resolved.
func anyLinks(page string, base *url.URL) []string {
	return resolveAll(linkRE.FindAllStringSubmatch(page, -1), base)
}

// textLinks are the URLs in a Markdown or plain-text document (llms.txt), resolved.
func textLinks(doc string, base *url.URL) []string {
	var ms [][]string
	for _, m := range mdLinkRE.FindAllStringSubmatch(doc, -1) {
		v := m[1]
		if v == "" {
			v = m[2]
		}
		ms = append(ms, []string{"", strings.TrimRight(v, ".,;:")})
	}
	return resolveAll(ms, base)
}

func resolveAll(ms [][]string, base *url.URL) []string {
	var out []string
	seen := map[string]bool{}
	for _, m := range ms {
		raw := html.UnescapeString(strings.TrimSpace(m[1]))
		var u *url.URL
		var err error
		if base != nil {
			u, err = base.Parse(raw)
		} else {
			u, err = url.Parse(raw) // no base: only absolute links resolve
		}
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") {
			continue
		}
		u.Fragment = ""
		if s := u.String(); !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

// sameSite reports whether two hosts are the same but for a leading "www.".
func sameSite(a, b string) bool {
	norm := func(h string) string { return strings.TrimPrefix(strings.ToLower(h), "www.") }
	return norm(a) == norm(b)
}

// onDomain reports whether host is domain or one of its subdomains.
func onDomain(host, domain string) bool {
	host, domain = strings.ToLower(host), strings.ToLower(strings.TrimPrefix(domain, "www."))
	host = strings.TrimPrefix(host, "www.")
	return host == domain || strings.HasSuffix(host, "."+domain)
}

// LooksHTML is looksHTML, for the brief's Markdown twins: a body that is an HTML page by its content type or start.
func LooksHTML(b []byte, contentType string) bool { return looksHTML(b, contentType) }
