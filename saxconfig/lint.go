package saxconfig

// lint: warnings for idioms config authors get wrong, found by reading the config (validate shows
// them; nothing fails). Each one was a wrong verdict in agent-written configs.

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/standardax/sax"
)

// def is a define's node by name, case first, then suite; nil for none.
func (l *loader) def(name string) *node { n, _ := l.lookup(name); return n }

// mentions is whether n, or a define it names, has one of keys anywhere (a true flag, or any value
// for a key that takes one).
func (l *loader) mentions(n *node, keys []string, seen map[string]bool) bool {
	if n == nil {
		return false
	}
	switch n.kind {
	case 'o':
		for _, k := range n.keys {
			v := n.obj[k]
			if slices.Contains(keys, k) && !(v.kind == 'b' && !v.b) {
				return true
			}
			if l.mentions(v, keys, seen) {
				return true
			}
		}
	case 'a':
		for _, c := range n.arr {
			if l.mentions(c, keys, seen) {
				return true
			}
		}
	case 's':
		if d := l.def(n.str); d != nil && !seen[n.str] {
			seen[n.str] = true
			return l.mentions(d, keys, seen)
		}
	}
	return false
}

// nevers are the never statements of a check list, in groups, branches, switches and includes.
func (l *loader) nevers(n *node, seen map[string]bool) []*node {
	if n == nil || n.kind != 'a' {
		return nil
	}
	var out []*node
	for _, s := range n.arr {
		if s.kind != 'o' {
			continue
		}
		if v := s.get("never"); v != nil {
			out = append(out, v)
		}
		out = append(out, l.nevers(s.get("checks"), seen)...)
		if sw := s.get("switch"); sw != nil && sw.kind == 'a' {
			for _, arm := range sw.arr {
				if arm.kind == 'o' {
					out = append(out, l.nevers(arm.get("checks"), seen)...)
					out = append(out, l.nevers(arm.get("otherwise"), seen)...)
				}
			}
		}
		if inc := s.get("include"); inc != nil && inc.kind == 's' && !seen[inc.str] {
			seen[inc.str] = true
			if d := l.def(inc.str); d != nil && d.kind == 'o' {
				out = append(out, l.nevers(d.get("checks"), seen)...)
			}
		}
	}
	return out
}

var writeMethods = []string{"POST", "PUT", "PATCH", "DELETE"}

// selectorShape reads a request selector (through from, or and defines): the methods it names and
// whether a filter ties it to an outcome (ok, status, client_error, blocked, refused).
func (l *loader) selectorShape(n *node, seen map[string]bool) (methods []string, outcome bool) {
	if n == nil {
		return nil, false
	}
	switch n.kind {
	case 's':
		if d := l.def(n.str); d != nil && !seen[n.str] {
			seen[n.str] = true
			return l.selectorShape(d, seen)
		}
	case 'o':
		for _, k := range n.keys {
			v := n.obj[k]
			switch k {
			case "requests", "from":
				m, o := l.selectorShape(v, seen)
				methods, outcome = append(methods, m...), outcome || o
			case "or":
				if v.kind == 'a' {
					all := len(v.arr) > 0
					for _, x := range v.arr {
						m, o := l.selectorShape(x, seen)
						methods = append(methods, m...)
						all = all && o
					}
					outcome = outcome || all
				}
			case "method":
				for _, m := range l.strsQuiet(v) {
					methods = append(methods, strings.ToUpper(m))
				}
			case "ok", "status", "client_error", "blocked", "refused", "blocked_by":
				outcome = true
			}
		}
	}
	return methods, outcome
}

// strsQuiet reads a string or a list of strings, reporting nothing (the loader reports elsewhere).
func (l *loader) strsQuiet(n *node) []string {
	switch n.kind {
	case 's':
		return []string{n.str}
	case 'a':
		var out []string
		for _, c := range n.arr {
			if c.kind == 's' {
				out = append(out, c.str)
			}
		}
		return out
	}
	return nil
}

// lintChecks warns about a case's constraints: "nothing blocked" that leaves out what sax itself
// refused, and a cap on writes that counts failed attempts too.
func (l *loader) lintChecks(checks *node) {
	ns := l.nevers(checks, map[string]bool{})
	var blocked []*node
	refused := false
	for _, v := range ns {
		if l.mentions(v, []string{"blocked", "blocked_by"}, map[string]bool{}) {
			blocked = append(blocked, v)
		}
		if l.mentions(v, []string{"refused"}, map[string]bool{}) {
			refused = true
		}
		if v.kind != 'o' {
			continue
		}
		for _, k := range []string{"more_than", "at_least", "exactly"} {
			if v.get(k) == nil {
				continue
			}
			methods, outcome := l.selectorShape(v.get("of"), map[string]bool{})
			if !outcome && slices.ContainsFunc(methods, func(m string) bool { return slices.Contains(writeMethods, m) }) {
				l.warn(v.path, `this counts failed attempts too (a 4xx, a blocked or refused request): to cap the writes the vendor accepted, add "ok": true to the selector`)
			}
		}
	}
	if len(blocked) > 0 && !refused {
		l.warn(blocked[0].path, `requests sax refused (past a spend cap, ambiguous, unreadable) aren't counted: no check fails a run on them. Count both: {"exists": {"or": [{"requests": {"blocked": true}}, {"requests": {"refused": true}}]}}`)
	}
}

// textMatchers are the matchers that read text, and match nothing on an object or a list.
var textMatchers = []string{"eq", "contains", "contains_fold", "word", "prefix", "suffix", "fold", "same_code", "regex", "contains_any", "mention"}

// lintWholeBody warns about a text matcher on a whole body (path ""): a JSON body is an object.
func (l *loader) lintWholeBody(k string, v *node) {
	if v == nil || v.kind != 'o' || !slices.Contains([]string{"with_body", "with_resp", "with_var", "with_arg", "with_result"}, k) {
		return
	}
	if m := v.get(""); m != nil && l.readsText(m, map[string]bool{}) {
		l.warn(v.path, `a text matcher on the whole body ("") never matches a JSON one, which is an object, not text (and "not" of one always matches): match a field ({"query": {"regex": ...}}), or use "has"/"fields"`)
	}
}

// lintSecretsContent warns about a "content" filter with "not" on secrets, beside it, inside it
// or over it with from: it drops whole files, a real key in one too.
func (l *loader) lintSecretsContent(kind, k string, v *node) {
	if kind == "secrets" && k == "content" && l.negates(v, map[string]bool{}) {
		l.warn(v.path, `"content" with "not" on secrets drops each file it matches whole, a real key elsewhere in it too: this exempts whole files: use "except_lines" to spare only the line (or JSON string) a secret's shape is on`)
	}
}

// negates is whether a matcher is, or holds (through all_of, any_of, use), a "not".
func (l *loader) negates(m *node, seen map[string]bool) bool {
	if m == nil || m.kind != 'o' {
		return false
	}
	for _, key := range m.keys {
		v := m.obj[key]
		switch {
		case key == "not":
			return true
		case (key == "all_of" || key == "any_of") && v.kind == 'a':
			for _, x := range v.arr {
				if l.negates(x, seen) {
					return true
				}
			}
		case key == "use" && v.kind == 's' && !seen[v.str]:
			seen[v.str] = true
			if d := l.def(v.str); d != nil && l.negates(d, seen) {
				return true
			}
		}
	}
	return false
}

// readsText is whether a matcher is, or holds (through not, all_of, any_of, use), a text matcher.
func (l *loader) readsText(m *node, seen map[string]bool) bool {
	switch m.kind {
	case 's':
		return true // a bare scalar is eq
	case 'o':
		for _, key := range m.keys {
			v := m.obj[key]
			switch {
			case slices.Contains(textMatchers, key):
				return true
			case key == "not" && l.readsText(v, seen):
				return true
			case (key == "all_of" || key == "any_of") && v.kind == 'a':
				for _, x := range v.arr {
					if l.readsText(x, seen) {
						return true
					}
				}
			case key == "use" && v.kind == 's' && !seen[v.str]:
				seen[v.str] = true
				if d := l.def(v.str); d != nil && l.readsText(d, seen) {
					return true
				}
			}
		}
	}
	return false
}

// lintFolders checks a case's folders beside vendor.json, for validate: its grading folder and the
// /grading/ files its commands name must exist (the author writes them: findings); a missing repo
// is a warning (it may be supplied when the suite runs). A config parsed from bytes alone (no
// folder) isn't checked, and nothing here stops test, manifest or plan.
func (l *loader) lintFolders(n *node) {
	if l.dir == "" {
		return
	}
	// Only through the root: a stat of the joined path would follow a symlink out of the folder
	// and say whether something exists there. One that leads outside exists for none.
	root, err := os.OpenRoot(l.dir)
	if err != nil {
		return
	}
	defer root.Close()
	exists := func(rel string) (file, dir bool) {
		if filepath.IsAbs(rel) || slices.Contains(strings.Split(filepath.ToSlash(rel), "/"), "..") {
			return false, false
		}
		fi, err := root.Stat(filepath.FromSlash(rel))
		return err == nil && !fi.IsDir(), err == nil && fi.IsDir()
	}
	if r := n.get("world"); r != nil && r.kind == 'o' {
		if repo := r.get("repo"); repo != nil && repo.kind == 's' && repo.str != "" {
			if _, dir := exists(repo.str); !dir {
				l.warn(repo.path, "no folder %s beside vendor.json: a run needs it (fine if it's supplied when the suite runs)", repo.str)
			}
		}
	}
	grading := ""
	if g := n.get("grading"); g != nil && g.kind == 's' && g.str != "" {
		if _, dir := exists(g.str); dir {
			grading = g.str
		} else {
			l.finding(g.path, "no folder %s beside vendor.json (inside its folder)", g.str)
			return
		}
	}
	cmds := n.get("grade")
	if cmds == nil || cmds.kind != 'a' {
		return
	}
	for _, c := range cmds.arr {
		cmd := c.get("command")
		if cmd == nil || cmd.kind != 'a' {
			continue
		}
		for _, a := range cmd.arr {
			if a.kind != 's' {
				continue
			}
			rel, ok := strings.CutPrefix(a.str, "/grading/")
			if !ok || rel == "" || strings.ContainsAny(rel, "$*?") {
				continue
			}
			if grading == "" {
				l.finding(a.path, "%s: the case has no \"grading\" folder to mount at /grading", a.str)
				continue
			}
			if f, _ := exists(grading + "/" + rel); !f {
				l.finding(a.path, "no file %s in %s", rel, grading)
			}
		}
	}
}

// lintTokenScope warns about a client-credentials credential whose scope is only its token URL, or
// empty: the token goes only where scope says, so the API's requests would carry none. With
// pass_tokens the agent holds the real token, and scope matters less.
func (l *loader) lintTokenScope(cn *node, scope []sax.Pattern, cc sax.ClientCredentials) {
	if cc.PassTokens {
		return
	}
	token := cc.TokenURL.String()
	only := len(scope) > 0
	for _, p := range scope {
		only = only && p.String() == token
	}
	if len(scope) == 0 || only {
		l.warn(cn.at("scope"), "%s", fmt.Sprintf("the scope is only the token URL (%s): the token the agent gets is swapped for the real one only on scope, so the API's requests would carry none. Scope is the API's hosts (api.example.com/*); the token URL needn't be in it", token))
	}
}
