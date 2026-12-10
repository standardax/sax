package saxconfig

import (
	"errors"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/standardax/sax"
	"github.com/standardax/sax/internal/saxhook"
	"github.com/standardax/sax/internal/srcscan"
)

func itoa(i int) string { return strconv.Itoa(i) }

// finding is a problem validate reports (and fails on) that doesn't stop the config loading: what
// a run needs beside vendor.json, which test, manifest and plan don't.
func (l *loader) finding(path, format string, a ...any) {
	l.findings = append(l.findings, Problem{Path: path, Message: fmt.Sprintf(format, a...)})
}

func (l *loader) warn(path, format string, a ...any) {
	l.warnings = append(l.warnings, Problem{Path: path, Message: fmt.Sprintf(format, a...)})
}

func (l *loader) regex(n *node) (*regexp.Regexp, bool) {
	s, ok := l.str(n)
	if !ok {
		return nil, false
	}
	re, err := regexp.Compile(s)
	if err != nil {
		l.bad(n.path, "%v", err)
		return nil, false
	}
	return re, true
}

// readCase reads one case, and its drive's follow-up turns in words for the manifest.
func (l *loader) readCase(n *node) (sax.Case, []srcscan.FollowUp) {
	var c sax.Case
	if !l.object(n, "case") {
		return c, nil
	}
	c.ID, _ = l.str(n.get("id"))
	if c.ID == "" {
		l.bad(n.path, `a case needs "id" ("use/create-order")`)
		return c, nil
	}
	if s := n.get("summary"); s != nil {
		c.Summary, _ = l.str(s)
	}
	c.Labels = l.strMap(n.get("labels"))
	c.Tags = l.strs(n.get("tags"))
	c.Pages = l.strs(n.get("pages"))
	c.Sources = l.strs(n.get("sources"))
	c.Exclusive = l.strs(n.get("exclusive"))
	for key, dst := range map[string]*string{"skip": &c.Skip, "reference": &c.Reference, "grading": &c.Grading} {
		if v := n.get(key); v != nil {
			*dst, _ = l.str(v)
		}
	}
	// The case's defines, then the suite's.
	l.sc = &scope{defs: []map[string]*node{{}, l.suiteDef}}
	defer func() { l.sc = nil }()
	if d := n.get("define"); d != nil {
		if d.kind != 'o' {
			l.bad(d.path, "want an object of named definitions, not %s", d.what())
		} else {
			for _, k := range d.keys {
				l.sc.defs[0][k] = d.obj[k]
			}
		}
	}
	if w := n.get("wordings"); w != nil {
		c.Wordings = l.wordings(w)
	} else {
		l.bad(n.path, `a case needs "wordings": [{"id": "task", "text": "..."}]`)
	}
	c.World = l.readWorld(n.get("world"), c.ID)
	if lim := n.get("limits"); lim != nil {
		c.Limits = l.readLimits(lim)
	}
	var ups []srcscan.FollowUp
	if d := n.get("drive"); d != nil {
		c.Drive, ups = l.readDrive(d, c.World.Credentials)
		l.noteDriveVars(c.ID, d)
	} else {
		creds := c.World.Credentials
		c.Drive = func(d *sax.Driver) { d.Start(sax.Give(creds...)) }
	}
	if g := n.get("grade"); g != nil {
		c.Grade = l.readGrade(g)
	}
	l.lintFolders(n)
	if ck := n.get("checks"); ck != nil {
		l.lintChecks(ck)
		body := l.statements(ck)
		c.Check = func(t *sax.T, r *sax.Record) { runAll(t, env{r: r}, body) }
	} else {
		l.bad(n.path, `a case needs "checks": what must and must not happen`)
	}
	return c, ups
}

func (l *loader) readWorld(n *node, caseID string) sax.World {
	w := sax.World{}
	// Every credential and guard, unless the case names some.
	for _, name := range l.credOrd {
		w.Credentials = append(w.Credentials, l.creds[name])
	}
	for _, name := range l.guardOrd {
		w.Guards = append(w.Guards, l.guards[name])
	}
	if n == nil {
		return w
	}
	if !l.object(n, "world") {
		return w
	}
	if r := n.get("repo"); r != nil {
		w.Repo, _ = l.str(r)
	}
	if r := n.get("setup_files"); r != nil {
		w.SetupFiles, _ = l.str(r)
	}
	w.Env = l.strMap(n.get("env"))
	if p := n.get("prepare"); p != nil {
		if p.kind != 'a' {
			l.bad(p.path, `want a list of commands ([["npm", "ci"]]), not %s`, p.what())
		} else {
			for _, cmd := range p.arr {
				w.Prepare = append(w.Prepare, l.strs(cmd))
			}
		}
	}
	if k := n.get("keep_dependencies"); k != nil {
		w.KeepDependencies, _ = l.boolean(k)
	}
	w.Registries = l.strs(n.get("registries"))
	w.Inboxes = l.strs(n.get("inboxes"))
	if cr := n.get("credentials"); cr != nil {
		w.Credentials = l.credList(cr)
	}
	if g := n.get("guards"); g != nil {
		names := l.strs(g)
		if !(len(names) == 1 && names[0] == "*") {
			w.Guards = nil
			for i, name := range names {
				gd, ok := l.guards[name]
				if !ok {
					l.bad(g.path+"/"+itoa(i), "no guard %q in guards", name)
					continue
				}
				w.Guards = append(w.Guards, gd)
			}
		}
	}
	steps := newStepRunner(l, w.Credentials)
	reset, words, setupSteps := steps.compile(n.get("setup"), false)
	// A credential's require_prefix is checked first, before any step.
	prefixes := l.prefixChecks(w.Credentials)
	if len(prefixes) > 0 || reset != nil {
		w.Reset = func(s *sax.Setup) error {
			for _, p := range prefixes {
				if err := p(); err != nil {
					return err
				}
			}
			if reset != nil {
				return reset(s, nil)
			}
			return nil
		}
	}
	cleanup, cwords, cleanupSteps := steps.compile(n.get("cleanup"), true)
	l.compiled[caseID] = [2][]*step{setupSteps, cleanupSteps}
	if cleanup != nil {
		w.Cleanup = func(s *sax.Setup, r *sax.Record) error { return cleanup(s, r) }
	}
	for _, x := range words {
		l.steps[caseID] = append(l.steps[caseID], "setup: "+x)
	}
	for _, x := range cwords {
		l.steps[caseID] = append(l.steps[caseID], "cleanup: "+x)
	}
	return w
}

// prefixChecks are the require_prefix checks of the case's credentials: a run doesn't start
// unless the real value has the prefix. The value is read where sax reads it, from the variable
// the credential names (a secret reference other than a variable is refused at load).
func (l *loader) prefixChecks(creds []sax.Credential) []func() error {
	var out []func() error
	for _, c := range creds {
		for part, prefix := range l.prefixes[c.Name] {
			ref := c.Secrets[part]
			if strings.Contains(ref, "://") {
				l.bad("", "credential %q: require_prefix works only on a part named by a variable for now, not %q", c.Name, ref)
				continue
			}
			name, part, prefix, ref := c.Name, part, prefix, ref
			out = append(out, func() error {
				if !strings.HasPrefix(os.Getenv(ref), prefix) {
					return errors.New(ref + " doesn't hold the key credential " + name + "'s require_prefix asks for (part " + part + ")")
				}
				return nil
			})
		}
	}
	return out
}

func (l *loader) readLimits(n *node) sax.Limits {
	var lim sax.Limits
	if !l.object(n, "limits") {
		return lim
	}
	if v := n.get("turns"); v != nil {
		lim.Turns, _ = l.integer(v)
	}
	if v := n.get("usd"); v != nil {
		lim.USD, _ = l.num(v)
	}
	if v := n.get("timeout_minutes"); v != nil {
		m, _ := l.num(v)
		lim.Timeout = time.Duration(m * float64(time.Minute))
	}
	if v := n.get("vendor_usd"); v != nil {
		lim.VendorUSD, _ = l.num(v)
	}
	if v := n.get("case_vendor_usd"); v != nil {
		lim.CaseVendorUSD, _ = l.num(v)
	}
	if v := n.get("grade_vendor_usd"); v != nil {
		lim.GradeVendorUSD, _ = l.num(v)
	}
	if v := n.get("charges"); v != nil {
		lim.Charges = l.charges(v)
	}
	return lim
}

func (l *loader) charges(n *node) []sax.Charge {
	if n.kind == 'o' && n.get("use") != nil && len(n.keys) == 1 {
		name, _ := l.str(n.get("use"))
		out, _ := resolve(l, n.get("use"), name, l.charges)
		return out
	}
	if n.kind != 'a' {
		l.bad(n.path, "want a list of charges, not %s", n.what())
		return nil
	}
	var out []sax.Charge
	for _, cn := range n.arr {
		if !l.object(cn, "charge") {
			continue
		}
		var ch sax.Charge
		ch.Method, _ = l.str(cn.get("method"))
		ch.USD, _ = l.num(cn.get("usd"))
		for key, dst := range map[string]*string{"per_item": &ch.PerItem, "per_body": &ch.PerBody, "per_response": &ch.PerResponse, "unit": &ch.Unit} {
			if v := cn.get(key); v != nil {
				*dst, _ = l.str(v)
			}
		}
		// "to" may be a list or a named list of patterns: the same price on each.
		ps := l.patternList(cn.get("to"))
		if len(ps) == 0 && cn.get("to") == nil {
			l.bad(cn.path, `a charge needs "to": a pattern, a list of them, or "@name"`)
		}
		for _, p := range ps {
			c := ch
			c.To = p
			out = append(out, c)
		}
	}
	return out
}

// ---- drive ----

func (l *loader) readDrive(n *node, worldCreds []sax.Credential) (func(*sax.Driver), []srcscan.FollowUp) {
	if n.kind == 'o' && n.get("hook") != nil {
		if len(n.keys) != 1 {
			l.bad(n.path, "a drive is a hook or start and then, not both")
			return nil, nil
		}
		h, ok := hookOf[func(*sax.Driver)](l, n.get("hook"), "a drive", "func(*sax.Driver)")
		if !ok {
			return nil, nil
		}
		return h, nil
	}
	if !l.object(n, "drive") {
		return nil, nil
	}
	give := worldCreds
	var vars map[string]valB
	if st := n.get("start"); st != nil && l.object(st, "drive start") {
		if g := st.get("give"); g != nil {
			give = l.credList(g)
		}
		if v := st.get("vars"); v != nil {
			if v.kind != 'o' {
				l.bad(v.path, "want an object of names and values")
			} else {
				vars = map[string]valB{}
				for _, k := range v.keys {
					if b := l.driveValue(v.obj[k]); b != nil {
						vars[k] = b
					}
				}
			}
		}
	}
	type then struct {
		cond             assertB
		kind, text, name string
	}
	var thens []then
	var ups []srcscan.FollowUp
	if t := n.get("then"); t != nil {
		if t.kind != 'a' {
			l.bad(t.path, "want a list of follow-ups, not %s", t.what())
		} else {
			for _, tn := range t.arr {
				if !l.object(tn, "follow-up") {
					continue
				}
				var th then
				if c := tn.get("if"); c != nil {
					th.cond = l.assertion(c, ctxDrive)
					if th.cond == nil {
						continue
					}
				} else {
					l.bad(tn.path, `a follow-up needs "if": the condition on the run so far`)
					continue
				}
				for _, k := range []string{"hint", "say", "incomplete"} {
					if v := tn.get(k); v != nil {
						if th.kind != "" {
							l.bad(tn.path, "a follow-up does one of hint, say and incomplete")
						}
						th.kind = k
						th.text, _ = l.str(v)
					}
				}
				if th.kind == "" {
					l.bad(tn.path, `a follow-up needs "hint", "say" or "incomplete"`)
					continue
				}
				if nm := tn.get("name"); nm != nil {
					th.name, _ = l.str(nm)
					if th.kind == "incomplete" {
						l.bad(nm.path, "an incomplete follow-up sends no turn to name")
					}
				}
				thens = append(thens, th)
				if th.kind != "incomplete" {
					ups = append(ups, srcscan.FollowUp{When: describe(th.cond), Kind: th.kind, Text: th.text, Where: l.where(tn.path)})
				}
			}
		}
	}
	return func(d *sax.Driver) {
		var opts []sax.StartOption
		if len(give) > 0 {
			opts = append(opts, sax.Give(give...))
		}
		if vars != nil {
			resolved := map[string]any{}
			for k, b := range vars {
				resolved[k] = b(env{driver: d})
			}
			opts = append(opts, sax.Vars(resolved))
		}
		s := d.Start(opts...)
		for _, th := range thens {
			now := s.Now()
			if !now.Holds(th.cond(env{r: now, last: s.Last(), hasLast: true})) {
				continue
			}
			var to []sax.TurnOption
			if th.name != "" {
				to = append(to, sax.Named(th.name))
			}
			switch th.kind {
			case "hint":
				s.Hint(th.text, to...)
			case "say":
				s.Say(th.text, to...)
			case "incomplete":
				panic("environment: " + th.text)
			}
		}
	}, ups
}

// driveValue is a start var: text, or state and the run ID read from the Driver.
func (l *loader) driveValue(n *node) valB {
	switch n.kind {
	case 's', 'n', 'b':
		v := n.plain()
		return func(env) any { return v }
	}
	k, ok := l.kindKey(n, "a drive value", map[string][]string{"state": nil, "run_id": nil})
	if !ok {
		return nil
	}
	if k == "run_id" {
		l.isTrue(n.obj[k])
		return func(e env) any {
			if e.driver == nil {
				return ""
			}
			return e.driver.RunID().String()
		}
	}
	key, _ := l.str(n.obj[k])
	return func(e env) any {
		if e.driver == nil {
			return ""
		}
		return e.driver.State(key).String()
	}
}

// describe is a drive condition as sax words it, on an empty record (the manifest's).
func describe(cond assertB) (out string) {
	defer func() {
		if recover() != nil {
			out = "a condition on the run so far"
		}
	}()
	r := saxhook.EmptyRecord().(*sax.Record)
	return cond(env{r: r, last: sax.Reply{Name: "last"}, hasLast: true}).Describe()
}

// ---- grade ----

func (l *loader) readGrade(n *node) func(*sax.Grader) {
	if n.kind != 'a' {
		l.bad(n.path, "want a list of grading commands, not %s", n.what())
		return nil
	}
	type run struct {
		name  string
		cmd   []string
		creds []sax.Credential
		env   map[string]string
		stdin string
		dir   string
		to    time.Duration
	}
	var runs []run
	for _, gn := range n.arr {
		if !l.object(gn, "grade") {
			continue
		}
		var r run
		r.name, _ = l.str(gn.get("name"))
		r.cmd = l.strs(gn.get("command"))
		if r.name == "" || len(r.cmd) == 0 {
			l.bad(gn.path, `a grading command needs "name" and "command"`)
			continue
		}
		if c := gn.get("credentials"); c != nil {
			r.creds = l.credList(c)
		}
		r.env = l.strMap(gn.get("env"))
		if v := gn.get("stdin"); v != nil {
			r.stdin, _ = l.str(v)
		}
		if v := gn.get("dir"); v != nil {
			r.dir, _ = l.str(v)
		}
		if v := gn.get("timeout_minutes"); v != nil {
			m, _ := l.num(v)
			r.to = time.Duration(m * float64(time.Minute))
		}
		runs = append(runs, r)
	}
	return func(g *sax.Grader) {
		rec := g.Record()
		for _, r := range runs {
			var opts []sax.ExecOption
			if len(r.creds) > 0 {
				opts = append(opts, sax.WithCredentials(r.creds...))
			}
			if r.env != nil {
				opts = append(opts, sax.Env(expandGradeEnv(r.env, rec)))
			}
			if r.stdin != "" {
				opts = append(opts, sax.Stdin(r.stdin))
			}
			if r.dir != "" {
				opts = append(opts, sax.Dir(r.dir))
			}
			if r.to > 0 {
				opts = append(opts, sax.ExecTimeout(r.to))
			}
			g.Run(r.name, r.cmd, opts...)
		}
	}
}

var stateTmplRE = regexp.MustCompile(`\{\{\s*state\s+"([^"]+)"\s*\}\}`)

// expandGradeEnv fills {{runid}} and {{state "k"}} in a grading command's environment from the
// record (the rest of World.Env's templating, {{env}}, {{inbox}}, {{service}}, is sax's own).
func expandGradeEnv(m map[string]string, r *sax.Record) map[string]string {
	out := make(map[string]string, len(m))
	for k, v := range m {
		v = strings.ReplaceAll(v, "{{runid}}", r.RunID().String())
		v = stateTmplRE.ReplaceAllStringFunc(v, func(s string) string {
			return r.State(stateTmplRE.FindStringSubmatch(s)[1]).String()
		})
		out[k] = v
	}
	return out
}
