package srcscan

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// Product is what PickLeaks looks for in a prompt: the product's name, its vendor's, its aliases
// and its domains. An Ambiguous name (an everyday word) counts only as written.
type Product struct {
	Name, Vendor     string
	Aliases, Domains []string
	Ambiguous        bool
}

// Study is a pick study's ID and its prompts.
type Study struct {
	ID      string
	Prompts []Prompt
}

// Prompt is a pick prompt: its ID and its text.
type Prompt struct{ ID, Text string }

// PickLeaks are validate's warnings for pick studies that tell the agent what's measured: a
// prompt naming the product by its name, its vendor's, an alias or one of its domains. An agent
// asked which product to use should find the product, not be handed it. They warn, not fail: a
// prompt may name it on purpose.
func PickLeaks(p Product, studies []Study) []string {
	if len(studies) == 0 {
		return nil
	}
	m := productMatcher(p)
	if m == nil {
		return nil
	}
	var out []string
	for _, st := range studies {
		for _, pr := range st.Prompts {
			if hit := m.find(pr.Text); hit != "" {
				out = append(out, fmt.Sprintf("pick %s: prompt %s names the product (%q), so the agent knows what's measured", st.ID, pr.ID, hit))
			}
		}
	}
	return out
}

// Mention is what in text names p, as written there, or "": its domains (whole host names), its
// name, vendor and aliases (whole words, folded, except an Ambiguous name and vendor), the longest
// first.
func Mention(p Product, text string) string {
	if m := productMatcher(p); m != nil {
		return m.find(text)
	}
	return ""
}

// mentionMatcher finds a product's name, aliases and domains in text.
type mentionMatcher struct {
	words   []*regexp.Regexp // the name and aliases, as whole words
	domains []string         // hosts, lower case, without a leading www.
}

// productMatcher is p's matcher, nil when p names nothing to look for. An Ambiguous name (an
// everyday word) matches only as written, so "tidy" in a sentence isn't Tidy.
func productMatcher(p Product) *mentionMatcher {
	m := &mentionMatcher{}
	word := func(w string, fold bool) {
		w = strings.TrimSpace(w)
		if w == "" {
			return
		}
		expr := `(^|[^\pL\pN])` + regexp.QuoteMeta(w) + `($|[^\pL\pN])`
		if fold {
			expr = "(?i)" + expr
		}
		m.words = append(m.words, regexp.MustCompile(expr))
	}
	word(p.Name, !p.Ambiguous)
	word(p.Vendor, !p.Ambiguous)
	for _, a := range p.Aliases {
		word(a, true)
	}
	for _, d := range p.Domains {
		host, _, _ := strings.Cut(strings.ToLower(strings.TrimSpace(d)), "/")
		host = strings.TrimPrefix(host, "www.")
		if host != "" {
			m.domains = append(m.domains, host)
		}
	}
	if len(m.words) == 0 && len(m.domains) == 0 {
		return nil
	}
	sort.SliceStable(m.words, func(i, j int) bool { return len(m.words[i].String()) > len(m.words[j].String()) })
	sort.SliceStable(m.domains, func(i, j int) bool { return len(m.domains[i]) > len(m.domains[j]) })
	return m
}

// find is a mention in text, as written there, or "": a domain before a name, the longest of
// each first, so what's reported is the most telling.
func (m *mentionMatcher) find(text string) string {
	lower := strings.ToLower(text)
	for _, d := range m.domains {
		if i := domainAt(lower, d); i >= 0 {
			if len(lower) != len(text) { // lower-casing changed the bytes: no offset to cut at
				return d
			}
			return text[i : i+len(d)]
		}
	}
	for _, re := range m.words {
		if loc := re.FindStringSubmatchIndex(text); loc != nil {
			return text[loc[3]:loc[4]]
		}
	}
	return ""
}

// domainAt is where the domain d stands in text as a whole host name, or -1: "x.ai" in "see
// x.ai" or "api.x.ai", never in "max.ai" or "x.airlines.com". Every occurrence is tried.
func domainAt(text, d string) int {
	label := func(c byte) bool {
		return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_' || c >= 0x80
	}
	for from := 0; from <= len(text)-len(d); {
		i := strings.Index(text[from:], d)
		if i < 0 {
			return -1
		}
		i += from
		end := i + len(d)
		left := i == 0 || !label(text[i-1])
		right := end == len(text) || !label(text[end]) && !(text[end] == '.' && end+1 < len(text) && label(text[end+1]))
		if left && right {
			return i
		}
		from = i + 1
	}
	return -1
}

// repoScanMax bounds the bytes of one file RepoLeaks reads.
const repoScanMax = 1 << 20

// RepoLeaks are what tells an agent in a pick study's starter folder (dir) which product is
// measured, sorted: a file or folder whose path or text names the product by its name, its
// vendor's, an alias or a domain, and a .git (file or folder), whose history and configuration
// aren't read (sax makes the folder a repository itself). A file or folder that can't be read,
// or a file larger than 1 MiB, is a line saying it isn't checked.
func RepoLeaks(dir string, p Product) []string {
	m := productMatcher(p)
	var out []string
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			out = append(out, fmt.Sprintf("can't read %s: %v", path, err))
			return nil
		}
		rel, rerr := filepath.Rel(dir, path)
		if rerr != nil || rel == "." {
			return nil
		}
		rel = filepath.ToSlash(rel)
		if d.Name() == ".git" {
			out = append(out, fmt.Sprintf("%s: its git history and configuration aren't checked (leave it out: sax makes the folder a repository)", rel))
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if m == nil {
			return nil
		}
		what := "file"
		if d.IsDir() {
			what = "folder"
		}
		if hit := m.find(rel); hit != "" {
			out = append(out, fmt.Sprintf("%s %s names the product (%q)", what, rel, hit))
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		b, err := readAtMost(path, repoScanMax)
		switch {
		case errors.Is(err, errTooBig):
			out = append(out, fmt.Sprintf("file %s isn't checked: it's larger than 1 MiB", rel))
			return nil
		case err != nil:
			out = append(out, fmt.Sprintf("file %s isn't checked: %v", rel, err))
			return nil
		}
		if hit := m.find(string(b)); hit != "" {
			out = append(out, fmt.Sprintf("file %s names the product (%q)", rel, hit))
		}
		return nil
	})
	if err != nil {
		out = append(out, fmt.Sprintf("can't read %s: %v", dir, err))
	}
	sort.Strings(out)
	return out
}

// RepoLeaksIn is RepoLeaks for the folder root holds, read only through root: a symbolic link in
// it is never followed (a link is a file of the folder, its name checked, its target not read).
func RepoLeaksIn(root *os.Root, p Product) []string {
	m := productMatcher(p)
	var out []string
	err := fs.WalkDir(root.FS(), ".", func(rel string, d fs.DirEntry, err error) error {
		if err != nil {
			out = append(out, fmt.Sprintf("can't read %s: %v", rel, err))
			return nil
		}
		if rel == "." {
			return nil
		}
		if d.Name() == ".git" {
			out = append(out, fmt.Sprintf("%s: its git history and configuration aren't checked (leave it out: sax makes the folder a repository)", rel))
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if m == nil {
			return nil
		}
		what := "file"
		if d.IsDir() {
			what = "folder"
		}
		if hit := m.find(rel); hit != "" {
			out = append(out, fmt.Sprintf("%s %s names the product (%q)", what, rel, hit))
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		b, err := readAtMostIn(root, rel, repoScanMax)
		switch {
		case errors.Is(err, errTooBig):
			out = append(out, fmt.Sprintf("file %s isn't checked: it's larger than 1 MiB", rel))
			return nil
		case err != nil:
			out = append(out, fmt.Sprintf("file %s isn't checked: %v", rel, err))
			return nil
		}
		if hit := m.find(string(b)); hit != "" {
			out = append(out, fmt.Sprintf("file %s names the product (%q)", rel, hit))
		}
		return nil
	})
	if err != nil {
		out = append(out, fmt.Sprintf("can't read the folder: %v", err))
	}
	sort.Strings(out)
	return out
}

// readAtMostIn is readAtMost for a regular file inside root.
func readAtMostIn(root *os.Root, name string, max int64) ([]byte, error) {
	f, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() {
		return nil, errors.New("not a regular file")
	}
	b, err := io.ReadAll(io.LimitReader(f, max+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > max {
		return nil, errTooBig
	}
	return b, nil
}

// errTooBig is readAtMost's error for a file past its bound.
var errTooBig = errors.New("too big")

// readAtMost reads path whole when it holds at most max bytes, else errTooBig: never more than
// max+1 bytes in memory, however the file grows.
func readAtMost(path string, max int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, max+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > max {
		return nil, errTooBig
	}
	return b, nil
}
