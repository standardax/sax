package checkconfig

import (
	"cmp"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/standardax/sax/internal/harness"
	patterns "github.com/standardax/sax/internal/pattern"
)

// Precheck is what sax-check's precheck finds in vendor.json without the network, for the
// harnesses that will run and the day now: guards that block reading the docs or home page
// (BlockedPages), what a harness refuses (HarnessRefusals), and as warnings the entries expired
// by now (Expired), a key of unknown shape (KeyShapeWarnings, on credential), a ready declaration
// never read (ReadyWarnings) and notes on the tasks' wordings (PromptWarnings). It leaves out
// what sax-check's flags and sax.lock decide (-keyed, -allow-live, the models' prices). It reads
// a Config Validate accepted.
func (c *Config) Precheck(harnesses []string, now time.Time) []Problem {
	out := append(c.BlockedPages(), c.HarnessRefusals(harnesses)...)
	out = append(out, c.Expired(now)...)
	for _, w := range append(c.KeyShapeWarnings(), c.StandInShapeWarnings()...) {
		out = append(out, Problem{Field: "credential", Code: CodeKeyShape, Message: w, Warning: true})
	}
	out = append(out, c.ReadyWarnings()...)
	return append(out, c.PromptWarnings()...)
}

// BlockedPages are the guards that block reading a docs root or the home page, one problem for each
// of a guard's URLs that covers one, on the guard ("guards[0]"): agent runs can't start (sax-check's
// precheck fails).
func (c *Config) BlockedPages() []Problem {
	var out []Problem
	for i, g := range c.Guards {
		if !g.BlocksPages() {
			continue
		}
		for _, u := range g.URLs {
			for _, d := range append(append([]string(nil), c.Docs...), c.Home) {
				if GuardCovers(u, d) {
					out = append(out, Problem{Field: fmt.Sprintf("guards[%d]", i), Code: CodeGuardBlocksPages,
						Message: fmt.Sprintf("guard %q blocks %s %s, a docs host", g.Name, g.Method, u)})
					break
				}
			}
		}
	}
	return out
}

// HarnessRefusals are the harnesses sax doesn't run, and, when vendor.json has a pick study whose
// pick.modes lists search, each harness without a web search of its own that the study runs on
// (with pick.runners, those its pairs name; the default's search runs plain there instead), in
// harnesses' order.
func (c *Config) HarnessRefusals(harnesses []string) []Problem {
	var out []Problem
	for _, h := range harnesses {
		if _, ok := harness.CLI(h); !ok {
			out = append(out, Problem{Code: CodeHarnessUnknown, Message: fmt.Sprintf("%q isn't an agent harness sax runs", h)})
			continue
		}
		pickOn := c.Pick != nil && (c.Pick.Runners == nil || slices.ContainsFunc(c.Pick.Runners, func(r PickRunner) bool { return r.Harness == h }))
		if pickOn && slices.Contains(c.Pick.Modes, "search") && harness.WebSearch(h, false) == "off" {
			out = append(out, Problem{Field: "pick.modes", Code: CodeHarnessRefuses,
				Message: fmt.Sprintf("pick.modes has search, which needs the agent's own web search: %s has none", h)})
		}
	}
	return out
}

// BlocksPages reports whether g can block reading a page on its URLs: a GET, HEAD or any method,
// without mcp_methods (which never blocks a request without a body).
func (g GuardConf) BlocksPages() bool {
	return g.MCPMethods == nil && (g.Method == "GET" || g.Method == "*" || g.Method == "HEAD")
}

// GuardCovers reports whether a guard's host/path pattern matches the page raw as the proxy's
// patterns read it (internal/pattern: the host without case, "*.host" a subdomain, a guard's port
// against the page's or its scheme's default; "/*" the path and below, "{name}" one segment). A
// guard with no path, or "*", covers the whole host; one on a docs host's subpath doesn't block
// its root.
func GuardCovers(hostPath, raw string) bool {
	h, p, _ := strings.Cut(hostPath, "/")
	u, err := url.Parse(raw)
	if err != nil || !patterns.HostMatchOn(h, u.Host, u.Scheme) {
		return false
	}
	if p == "" || p == "*" {
		return true
	}
	_, ok := patterns.PathMatch("/"+p, cmp.Or(u.Path, "/"))
	return ok
}
