package probe

import (
	"encoding/json"
	"html"
	"mime"
	"net/url"
	"regexp"
	"strings"
)

// The markup the published-standards checks read from pages already fetched: <link> tags, <a>
// links, JSON-LD blocks and Link headers.

// relLink is one link a page advertises: its relations (lower case), its media type (lower
// case, without parameters) and its target, resolved.
type relLink struct {
	rels []string
	typ  string
	href string
}

// has reports whether l carries the relation rel.
func (l relLink) has(rel string) bool {
	for _, r := range l.rels {
		if r == rel {
			return true
		}
	}
	return false
}

var (
	linkTagRE   = regexp.MustCompile(`(?is)<link\b[^>]*>`)
	anchorTagRE = regexp.MustCompile(`(?is)<a\b[^>]*>`)
	attrRE      = regexp.MustCompile(`(?s)([a-zA-Z_:][-a-zA-Z0-9_:.]*)\s*=\s*("[^"]*"|'[^']*'|[^\s"'>]+)`)
	scriptRE    = regexp.MustCompile(`(?is)<script\b([^>]*)>(.*?)</script\s*>`)
)

// markupOf is a page's markup with its comments and the content of its script, style and
// template elements dropped: what a reader of its links sees.
func markupOf(page string) string {
	return dropElements(commentRE.ReplaceAllString(page, " "), codeTags)
}

// attrs are a tag's attributes, names in lower case, values unquoted and entity-decoded; the
// first of a repeated name wins.
func attrs(tag string) map[string]string {
	out := map[string]string{}
	// Skip the tag's name: "<link rel=…" has its attributes after the first space.
	if i := strings.IndexAny(tag, " \t\r\n/"); i >= 0 {
		tag = tag[i:]
	}
	for _, m := range attrRE.FindAllStringSubmatch(tag, -1) {
		k := strings.ToLower(m[1])
		if _, ok := out[k]; ok {
			continue
		}
		v := m[2]
		if len(v) >= 2 && (v[0] == '"' || v[0] == '\'') {
			v = v[1 : len(v)-1]
		}
		out[k] = html.UnescapeString(v)
	}
	return out
}

// mediaType is a type attribute's media type, lower case without parameters ("" when it doesn't
// parse).
func mediaType(v string) string {
	if strings.TrimSpace(v) == "" {
		return ""
	}
	t, _, err := mime.ParseMediaType(v)
	if err != nil {
		return ""
	}
	return strings.ToLower(t)
}

// resolve is raw resolved against base, without its fragment: "" unless http or https.
func resolve(raw string, base *url.URL) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	var u *url.URL
	var err error
	if base != nil {
		u, err = base.Parse(raw)
	} else {
		u, err = url.Parse(raw)
	}
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return ""
	}
	u.Fragment = ""
	return u.String()
}

// linkTags are a page's <link> tags with an href.
func linkTags(page string, base *url.URL) []relLink {
	var out []relLink
	for _, tag := range linkTagRE.FindAllString(markupOf(page), -1) {
		a := attrs(tag)
		href := resolve(a["href"], base)
		if href == "" {
			continue
		}
		out = append(out, relLink{rels: strings.Fields(strings.ToLower(a["rel"])), typ: mediaType(a["type"]), href: href})
	}
	return out
}

// anchors are the targets of a page's <a href> links, resolved, each once.
func anchors(page string, base *url.URL) []string {
	var out []string
	seen := map[string]bool{}
	for _, tag := range anchorTagRE.FindAllString(markupOf(page), -1) {
		if href := resolve(attrs(tag)["href"], base); href != "" && !seen[href] {
			seen[href] = true
			out = append(out, href)
		}
	}
	return out
}

// linkHeader parses an HTTP Link header (RFC 8288; several headers joined by ", "): each
// <target>; param=value… link, with quoted strings and the target's brackets respected, so a
// comma inside either doesn't split a link.
func linkHeader(v string, base *url.URL) []relLink {
	var out []relLink
	for i := 0; i < len(v); {
		lt := strings.IndexByte(v[i:], '<')
		if lt < 0 {
			break
		}
		i += lt + 1
		gt := strings.IndexByte(v[i:], '>')
		if gt < 0 {
			break
		}
		target := v[i : i+gt]
		i += gt + 1
		// The params, up to the next comma outside a quoted string.
		params := map[string]string{}
		for i < len(v) {
			for i < len(v) && (v[i] == ' ' || v[i] == '\t') {
				i++
			}
			if i >= len(v) || v[i] == ',' {
				i++
				break
			}
			if v[i] != ';' {
				i++ // stray text: skip it
				continue
			}
			i++
			for i < len(v) && (v[i] == ' ' || v[i] == '\t') {
				i++
			}
			start := i
			for i < len(v) && v[i] != '=' && v[i] != ';' && v[i] != ',' {
				i++
			}
			name := strings.ToLower(strings.TrimSpace(v[start:i]))
			val := ""
			if i < len(v) && v[i] == '=' {
				i++
				for i < len(v) && (v[i] == ' ' || v[i] == '\t') {
					i++
				}
				if i < len(v) && v[i] == '"' {
					i++
					var b strings.Builder
					for i < len(v) && v[i] != '"' {
						if v[i] == '\\' && i+1 < len(v) {
							i++
						}
						b.WriteByte(v[i])
						i++
					}
					i++ // the closing quote
					val = b.String()
				} else {
					start := i
					for i < len(v) && v[i] != ';' && v[i] != ',' {
						i++
					}
					val = strings.TrimSpace(v[start:i])
				}
			}
			if _, ok := params[name]; !ok && name != "" {
				params[name] = val
			}
		}
		if href := resolve(target, base); href != "" {
			out = append(out, relLink{rels: strings.Fields(strings.ToLower(params["rel"])), typ: mediaType(params["type"]), href: href})
		}
	}
	return out
}

// JSONLDTypes are the @type values of a page's JSON-LD blocks (their @graph's included), in order;
// a block that doesn't parse gives none. For the crawl's page kinds.
func JSONLDTypes(page string) []string {
	var out []string
	for _, b := range jsonLDBlocks(page) {
		var v any
		if json.Unmarshal([]byte(b.text), &v) == nil {
			out = append(out, ldTypes(v)...)
		}
	}
	return out
}

// jsonLDBlock is one <script type="application/ld+json"> block's text.
type jsonLDBlock struct{ text string }

// jsonLDBlocks are a page's JSON-LD blocks, comments dropped first; a block with a src and no
// text is no block. A block never closed (a page cut off at the read cap) isn't one either.
func jsonLDBlocks(page string) []jsonLDBlock {
	var out []jsonLDBlock
	for _, m := range scriptRE.FindAllStringSubmatch(commentRE.ReplaceAllString(page, " "), -1) {
		a := attrs("<script " + m[1] + ">")
		if mediaType(a["type"]) != "application/ld+json" {
			continue
		}
		if strings.TrimSpace(m[2]) == "" {
			continue
		}
		out = append(out, jsonLDBlock{text: m[2]})
	}
	return out
}
