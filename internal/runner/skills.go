package runner

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/standardax/sax/internal/detect"
	"github.com/standardax/sax/internal/netguard"
)

// Skill is an agent skill installed before the first turn (sax's World.Skills): a directory in
// the suite holding a SKILL.md (Dir), or a page fetched on the host (Page).
type Skill struct {
	Name, Dir, Page string
}

var skillName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)

// CheckSkill checks a Skill's fields.
func CheckSkill(s Skill) error {
	if !skillName.MatchString(s.Name) {
		return fmt.Errorf("skill %q: a name is lowercase letters, digits and -", s.Name)
	}
	if (s.Dir == "") == (s.Page == "") {
		return fmt.Errorf("skill %q: set exactly one of Dir and Page", s.Name)
	}
	if s.Page != "" {
		u, err := url.Parse(s.Page)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return fmt.Errorf("skill %q: Page must be an http or https URL", s.Name)
		}
	}
	return nil
}

// installSkills puts each skill in home/.claude/skills/<Name>/: a Dir skill copied from the
// suite (suiteDir), a Page skill fetched on the host and wrapped in a SKILL.md, refused when the
// page holds a value shaped like a key or of one of the suite's registered secret formats (as -files'
// candidates are).
func installSkills(ctx context.Context, skills []Skill, suiteDir, home string, client *http.Client, formats detect.Config) error {
	for _, s := range skills {
		if err := CheckSkill(s); err != nil {
			return err
		}
		dst := filepath.Join(home, ".claude", "skills", s.Name)
		if _, err := os.Stat(dst); err == nil {
			return fmt.Errorf("skill %q: %s already exists", s.Name, dst)
		}
		if s.Dir != "" {
			src := filepath.Join(suiteDir, s.Dir)
			if st, err := os.Stat(filepath.Join(src, "SKILL.md")); err != nil || !st.Mode().IsRegular() {
				return fmt.Errorf("skill %q: %s has no SKILL.md", s.Name, src)
			}
			if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
				return err
			}
			// The suite's own folder: anything copyDir skips isn't a skill's file.
			if _, err := copyDir(src, dst); err != nil {
				return fmt.Errorf("skill %q: %w", s.Name, err)
			}
			continue
		}
		md, err := pageSkill(ctx, s, client)
		if err != nil {
			return fmt.Errorf("skill %q: %w", s.Name, err)
		}
		if newScanner(formats, nil).scan(placedFile{dest: "SKILL.md", data: []byte(md)}) != nil {
			return fmt.Errorf("skill %q: its page (%s) holds a value shaped like a key: a skill can't carry secrets", s.Name, s.Page)
		}
		if err := os.MkdirAll(dst, 0o700); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dst, "SKILL.md"), []byte(md), 0o600); err != nil {
			return err
		}
	}
	return nil
}

const skillPageMax = 2 << 20

// pageSkill fetches a Page skill's text and wraps it in a SKILL.md. A page that offers a markdown
// variant (a <link rel="alternate" type="text/markdown">, or the same URL with .md) is read as
// markdown; otherwise HTML is reduced to its text.
func pageSkill(ctx context.Context, s Skill, client *http.Client) (string, error) {
	if client == nil {
		client = publicClient()
	}
	body, ctype, final, err := fetchPage(ctx, client, s.Page)
	if err != nil {
		return "", err
	}
	text := ""
	title := ""
	if isMarkdown(ctype, final) {
		text = body
	} else if isHTML(ctype, body) {
		title = htmlTitle(body)
		if alt := markdownAlternate(body, final); alt != "" {
			if b, ct, f, err := fetchPage(ctx, client, alt); err == nil && !isHTML(ct, b) {
				text, final = b, f
			}
		}
		if text == "" {
			if b, ct, f, err := fetchPage(ctx, client, mdVariant(final)); err == nil && !isHTML(ct, b) && strings.TrimSpace(b) != "" {
				text, final = b, f
			}
		}
		if text == "" {
			text = htmlText(body)
		}
	} else {
		text = body
	}
	text = stripFrontmatter(text)
	if title == "" {
		title = markdownTitle(text)
	}
	desc := "Documentation from " + s.Page
	if title != "" {
		desc = title + " (" + s.Page + ")"
	}
	return "---\nname: " + yamlString(s.Name) + "\ndescription: " + yamlString(desc) + "\n---\n\n" + strings.TrimSpace(text) + "\n", nil
}

// yamlString quotes s as a YAML double-quoted scalar (JSON's string syntax is valid there).
func yamlString(s string) string {
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s)
	return strings.TrimSpace(b.String())
}

func fetchPage(ctx context.Context, client *http.Client, u string) (body, ctype, final string, err error) {
	req, err := http.NewRequestWithContext(ctx, "GET", u, nil)
	if err != nil {
		return "", "", "", err
	}
	req.Header.Set("Accept", "text/markdown, text/plain;q=0.9, text/html;q=0.8, */*;q=0.1")
	resp, err := client.Do(req)
	if err != nil {
		return "", "", "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return "", "", "", fmt.Errorf("GET %s: %s", u, resp.Status)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, skillPageMax+1))
	if err != nil {
		return "", "", "", err
	}
	if len(b) > skillPageMax {
		return "", "", "", fmt.Errorf("GET %s: the page is over %d MiB: a skill cut short would read as whole", u, skillPageMax>>20)
	}
	return string(b), resp.Header.Get("Content-Type"), resp.Request.URL.String(), nil
}

func mediaType(ct string) string {
	mt, _, _ := mime.ParseMediaType(ct)
	return strings.ToLower(mt)
}

func isMarkdown(ct, u string) bool {
	mt := mediaType(ct)
	if mt == "text/markdown" || mt == "text/x-markdown" {
		return true
	}
	p := u
	if pu, err := url.Parse(u); err == nil {
		p = pu.Path
	}
	return (mt == "text/plain" || mt == "") && (strings.HasSuffix(p, ".md") || strings.HasSuffix(p, ".mdx"))
}

func isHTML(ct, body string) bool {
	mt := mediaType(ct)
	if mt == "text/html" || mt == "application/xhtml+xml" {
		return true
	}
	if mt == "" {
		h := strings.ToLower(strings.TrimSpace(body))
		return strings.HasPrefix(h, "<!doctype html") || strings.HasPrefix(h, "<html")
	}
	return false
}

// mdVariant is the page's URL with .md: /docs/x -> /docs/x.md, /docs/x/ -> /docs/x.md.
func mdVariant(u string) string {
	pu, err := url.Parse(u)
	if err != nil {
		return u + ".md"
	}
	p := strings.TrimSuffix(pu.Path, "/")
	if p == "" {
		p = "/index"
	}
	pu.Path = p + ".md"
	pu.RawPath = ""
	pu.RawQuery, pu.Fragment = "", ""
	return pu.String()
}

var (
	linkTag   = regexp.MustCompile(`(?is)<link\b[^>]*>`)
	attrRE    = regexp.MustCompile(`(?is)([a-z-]+)\s*=\s*("[^"]*"|'[^']*'|[^\s>]+)`)
	titleRE   = regexp.MustCompile(`(?is)<title[^>]*>(.*?)</title>`)
	blockRE   = regexp.MustCompile(`(?i)</?(p|div|section|article|li|ul|ol|h[1-6]|br|tr|pre|table|blockquote)\b[^>]*>`)
	tagRE     = regexp.MustCompile(`(?s)<[^>]*>`)
	spacesRE  = regexp.MustCompile(`[ \t\r\f\v]+`)
	newlineRE = regexp.MustCompile(`\n\s*\n\s*(\n\s*)+`)
)

// markdownAlternate finds <link rel="alternate" type="text/markdown" href="…">, resolved
// against the page's URL.
func markdownAlternate(body, base string) string {
	for _, tag := range linkTag.FindAllString(body, -1) {
		attrs := map[string]string{}
		for _, m := range attrRE.FindAllStringSubmatch(tag, -1) {
			attrs[strings.ToLower(m[1])] = strings.Trim(m[2], `"'`)
		}
		rel := strings.Fields(strings.ToLower(attrs["rel"]))
		isAlt := false
		for _, r := range rel {
			isAlt = isAlt || r == "alternate"
		}
		mt := strings.ToLower(attrs["type"])
		if isAlt && (mt == "text/markdown" || mt == "text/x-markdown") && attrs["href"] != "" {
			b, err := url.Parse(base)
			h, err2 := url.Parse(html.UnescapeString(attrs["href"]))
			if err != nil || err2 != nil {
				continue
			}
			alt := b.ResolveReference(h)
			if alt.Scheme != b.Scheme || !strings.EqualFold(alt.Host, b.Host) {
				continue // another origin's page isn't this one's markdown
			}
			return alt.String()
		}
	}
	return ""
}

func htmlTitle(body string) string {
	if m := titleRE.FindStringSubmatch(body); m != nil {
		return strings.TrimSpace(spacesRE.ReplaceAllString(html.UnescapeString(tagRE.ReplaceAllString(m[1], "")), " "))
	}
	return ""
}

// htmlText reduces HTML to its text, roughly: scripts, styles and navigation dropped, blocks on
// their own lines.
func htmlText(body string) string {
	s := dropElements(body)
	s = blockRE.ReplaceAllString(s, "\n")
	s = tagRE.ReplaceAllString(s, "")
	s = html.UnescapeString(s)
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		lines[i] = strings.TrimSpace(spacesRE.ReplaceAllString(l, " "))
	}
	s = strings.Join(lines, "\n")
	return strings.TrimSpace(newlineRE.ReplaceAllString(s, "\n\n"))
}

func markdownTitle(text string) string {
	for _, l := range strings.Split(text, "\n") {
		l = strings.TrimSpace(l)
		if strings.HasPrefix(l, "# ") {
			return strings.TrimSpace(l[2:])
		}
	}
	return ""
}

// stripFrontmatter drops a markdown page's own frontmatter, so the SKILL.md has one.
func stripFrontmatter(text string) string {
	t := strings.TrimLeft(text, "\ufeff")
	if !strings.HasPrefix(t, "---\n") && !strings.HasPrefix(t, "---\r\n") {
		return text
	}
	rest := t[strings.Index(t, "\n")+1:]
	for _, end := range []string{"\n---\n", "\n---\r\n"} {
		if i := strings.Index(rest, end); i >= 0 {
			return rest[i+len(end):]
		}
	}
	if strings.HasPrefix(rest, "---\n") {
		return rest[4:]
	}
	return text
}

// publicClient fetches Page skills on the host, one for the process (its idle connections shared,
// not left behind by each skill): it connects only to public addresses (netguard.Public, checked
// on the address dialed, redirects included), so a docs page's link or redirect can't aim the
// operator's machine at its own network or a metadata service. (fakeoauth's publicFetch is the
// same client; sharing it would move the fake-oauth image's inputs.)
var publicClient = sync.OnceValue(func() *http.Client {
	d := &net.Dialer{Timeout: 15 * time.Second, Control: func(network, address string, _ syscall.RawConn) error {
		host, _, err := net.SplitHostPort(address)
		if err != nil {
			return err
		}
		ip, err := netip.ParseAddr(host)
		if err != nil {
			return fmt.Errorf("%s isn't an address", host)
		}
		if !netguard.Public(ip) {
			return fmt.Errorf("%s is not a public address: refused", ip)
		}
		return nil
	}}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.Proxy = nil
	tr.DialContext = d.DialContext
	return &http.Client{Timeout: time.Minute, Transport: tr}
})

// dropTags are the elements htmlText drops (scripts, styles, navigation), each with its opening
// tag and its own closing tag: RE2 has no backreferences, so one pattern per tag, and an element
// ends at its own closing tag, never another's.
var dropTags = func() []struct{ open, close *regexp.Regexp } {
	var out []struct{ open, close *regexp.Regexp }
	for _, t := range []string{"script", "style", "noscript", "svg", "template", "head", "nav", "footer"} {
		out = append(out, struct{ open, close *regexp.Regexp }{
			regexp.MustCompile(`(?is)<` + t + `\b[^>]*>`), regexp.MustCompile(`(?is)</` + t + `\s*>`)})
	}
	return out
}()

// dropElements removes each dropTags element: from its opening tag to the next closing tag of the
// same name. A self-closing tag has no content to drop; an element never closed runs to the end.
func dropElements(page string) string {
	for _, t := range dropTags {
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

// rescanPageSkills reads the page skills installed in the agent's home again once the run's real
// values are known (installSkills ran before they were loaded, so it could look for key shapes
// only): a page that echoes one (a docs page showing the operator's own key) refuses the run before
// the agent starts. The error names the skill, never the value.
func (r *run) rescanPageSkills() error {
	skills := r.spec.Skills
	if r.spec.Replay != nil {
		skills = append(append([]Skill(nil), skills...), r.spec.Replay.Skills...)
	}
	var sc *scanner
	for _, s := range skills {
		if s.Page == "" {
			continue
		}
		if sc == nil {
			v := newRunScanner(r.spec.Formats, r.secrets(), r.redactor())
			sc = &v
		}
		b, err := os.ReadFile(filepath.Join(r.runDir, "home", ".claude", "skills", s.Name, "SKILL.md"))
		if err != nil {
			continue // not installed (a harness without skills)
		}
		if sc.scan(placedFile{dest: "SKILL.md", data: b}) != nil {
			return fmt.Errorf("skill %q: its page (%s) holds one of the run's real values or a value shaped like a key: a skill can't carry secrets", s.Name, s.Page)
		}
	}
	return nil
}
