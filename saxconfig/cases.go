package saxconfig

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/standardax/sax"
	"github.com/standardax/sax/internal/nocall"
	"github.com/standardax/sax/internal/proxy"
	"github.com/standardax/sax/internal/rec"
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
	l.addWarning(Problem{Path: path, Message: fmt.Sprintf(format, a...)})
}

// addWarning adds p to the warnings, its text cut (cutText), up to maxProblems of them; past it,
// one more says how many were left out.
func (l *loader) addWarning(p Problem) {
	switch {
	case len(l.warnings) < maxProblems:
		l.warnings = append(l.warnings, Problem{Path: cutText(p.Path), Message: cutText(p.Message)})
	case len(l.warnings) == maxProblems:
		l.warnings = append(l.warnings, Problem{Message: "more warnings weren't listed (at most " + itoa(maxProblems) + " a load)"})
	}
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
	c.V2 = l.version >= suiteV2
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
	if src := n.get("sources"); src != nil {
		c.Sources = l.strs(src)
		for _, x := range src.arr {
			if x.kind == 's' {
				l.localPath(x.path, x.str)
			}
		}
	}
	c.Exclusive = l.strs(n.get("exclusive"))
	if v := n.get("one_off"); v != nil {
		c.OneOff, _ = l.boolean(v)
		if l.version >= suiteV2 {
			l.bad(v.path, `one_off isn't in version 2: a case proves its task by the vendor's answer read for content, its state, a transition or the evidence judge`)
		}
	}
	if v := n.get("key_optional"); v != nil {
		c.KeyOptional, _ = l.boolean(v)
	}
	if v := n.get("local"); v != nil && l.v2(v, `"local"`) {
		// The task doesn't need the vendor: the app's answer to its exercise may prove it.
		c.Local, _ = l.boolean(v)
	}
	l.caseExclusive = len(c.Exclusive) > 0
	if v := n.get("verdicts"); v != nil && v.kind == 'o' && v.get("code") != nil {
		l.bad(v.at("code"), `a case's verdicts take only "judged": code checks' role is the suite's (its "verdicts")`)
	} else if v != nil && l.object(v, "case verdicts") {
		// The case author's choice for this case's judged checks; code checks' role is the suite's.
		if j := v.get("judged"); j != nil {
			c.JudgedRole = l.role(j)
		} else {
			l.bad(v.path, `a case's verdicts needs "judged": "decide" or "advise" (whether its judged checks decide its verdict)`)
		}
	}
	for key, dst := range map[string]*string{"skip": &c.Skip, "reference": &c.Reference, "grading": &c.Grading} {
		if v := n.get(key); v != nil {
			*dst, _ = l.str(v)
			if key != "skip" {
				l.localPath(v.path, *dst)
			}
		}
	}
	// The case's defines, then the suite's (an outcome's own come before both).
	l.sc = &scope{defs: []map[string]*node{{}, l.suiteDef}}
	defer func() { l.sc, l.caseID, l.onCase, l.scopedAway = nil, "", nil, nil }()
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
	c.World = l.readWorld(n.get("world"), c.ID, n.path)
	l.readReady(n, &c)
	// The version-2 keys before the drive: its conditions, and the checks, read what they name.
	l.readCaseV2(n, &c)
	defer func() { l.verifyNames, l.exerciseIDs, l.appStateNames, l.criteria = nil, nil, nil, "" }()
	if lim := n.get("limits"); lim != nil {
		c.Limits = l.readLimits(lim)
	}
	if c.Limits.MaxRequests == 0 {
		c.Limits.MaxRequests = proxy.DefaultMaxRequests // a config suite's attempts are capped by default
	}
	var ups []srcscan.FollowUp
	if d := n.get("drive"); d != nil {
		c.Drive, ups = l.readDrive(d, c.World, n)
		l.noteDriveVars(c.ID, d)
	} else {
		creds := c.World.Credentials
		c.Drive = func(d *sax.Driver) { d.Start(sax.Give(creds...)) }
	}
	ups = l.caseTurns(n, &c, ups)
	if g := n.get("grade"); g != nil {
		c.Grade = l.readGrade(g)
	}
	l.lintFolders(n)
	var outcome *TaskOutcome
	if on := n.get("outcome"); on != nil {
		outcome = l.compileOutcome(on, true)
	}
	if ck := n.get("checks"); ck != nil || l.criteria != "" {
		// A version-2 case may have criteria alone: the evidence judge is its check.
		var body []stmtB
		if ck != nil {
			l.lintChecks(ck)
			l.lintHow(ck)
			body = l.statements(ck)
			if outcome != nil {
				l.noOutcomeGroup(ck)
			}
		}
		criteria := l.criteria
		if criteria != "" {
			if l.criteriaCases == nil {
				l.criteriaCases = map[string]bool{}
			}
			l.criteriaCases[c.ID] = true
		}
		c.Check = func(t *sax.T, r *sax.Record) {
			runAll(t, env{r: r}, body)
			if outcome != nil {
				outcome.Check(t, r, false)
			}
			if criteria != "" {
				t.Require(sax.Criteria(criteria).As("criteria"))
			}
		}
	} else {
		l.bad(n.path, `a case needs "checks": what must and must not happen`)
	}
	l.lintNoCall(n, c)
	return c, ups
}

// lintNoCall warns about a case that gives the agent a credential and isn't key_optional, whose
// wording says the task needs no call to the API (internal/nocall), when neither its checks nor
// its outcome read the vendor's answers or state (no requests, no grading): a run that makes no
// call with a key it was given fails, so a run that does the task as worded fails.
func (l *loader) lintNoCall(n *node, c sax.Case) {
	if c.KeyOptional || c.Local || !slices.ContainsFunc(c.World.Credentials, func(cr sax.Credential) bool { return len(cr.Scope) > 0 }) {
		return
	}
	if d := n.get("drive"); d != nil {
		if g := d.get("start"); g != nil && g.kind == 'o' {
			if give := g.get("give"); give != nil && give.kind == 'a' && len(give.arr) == 0 {
				return // gives the agent no credential
			}
		}
	}
	phrase := ""
	for _, w := range c.Wordings {
		if phrase = nocall.Phrase(w.Text); phrase != "" {
			break
		}
	}
	vendor := []string{"requests", "graded", "graded_requests"}
	if phrase == "" || l.mentions(n.get("checks"), vendor, map[string]bool{}) || l.mentions(n.get("outcome"), vendor, map[string]bool{}) {
		return
	}
	fix := `set "key_optional": true`
	if c.V2 {
		fix = "set local: true, with an exercise that proves it"
	}
	l.warn(n.path, "the wording says %q, but a run that makes no call with a key it was given fails, so a run that does the task as worded fails; "+
		"if the task needs no call to the API, %s", phrase, fix)
}

// noteOnCase records gs as the guards on the case being read.
func (l *loader) noteOnCase(gs []sax.Guard) {
	l.onCase = map[string]bool{}
	for _, g := range gs {
		l.onCase[g.Name()] = true
	}
}

// noOutcomeGroup refuses a group named OutcomeGroup in a case's checks beside the case's outcome:
// its checks would read as the outcome's.
func (l *loader) noOutcomeGroup(n *node) {
	if n == nil {
		return
	}
	if g := n.get("group"); n.kind == 'o' && g != nil && g.kind == 's' && g.str == OutcomeGroup {
		l.bad(g.path, "a group named %q in the case's checks would read as its outcome's: name it otherwise", OutcomeGroup)
	}
	for _, c := range n.obj {
		l.noOutcomeGroup(c)
	}
	for _, c := range n.arr {
		l.noOutcomeGroup(c)
	}
}

// sharedWorld is what every case's world starts from, made once: every credential, as a slice
// and by name, and, when no guard names its cases, every guard and their names. Cases share them
// (a slice's capacity is its length, so an append copies); nothing writes through them.
type sharedWorld struct {
	creds    []sax.Credential
	credMap  map[string]sax.Credential
	guards   []sax.Guard // nil when a guard names its cases
	guardSet map[string]bool
	// cost is what a case's world costs the load (budget.go): its credentials (and their scopes,
	// which grading reads per case), its guards and its run objects, copied or read for each case.
	cost int
}

func (l *loader) sharedWorld() *sharedWorld {
	if l.shared != nil {
		return l.shared
	}
	sw := &sharedWorld{credMap: map[string]sax.Credential{}, cost: 1 + len(l.guardOrd) + len(l.runObjOrd)}
	for _, name := range l.credOrd {
		c := l.creds[name]
		sw.creds = append(sw.creds, c)
		sw.credMap[name] = c
		sw.cost = satAdd(sw.cost, 1+len(c.Scope)+len(c.Secrets)+len(c.Placement))
	}
	sw.creds = slices.Clip(sw.creds)
	if len(l.guardCases) == 0 {
		sw.guardSet = map[string]bool{}
		for _, name := range l.guardOrd {
			sw.guards = append(sw.guards, l.guards[name])
			sw.guardSet[l.guards[name].Name()] = true
		}
		sw.guards = slices.Clip(sw.guards)
	}
	l.shared = sw
	return sw
}

// readWorld reads a case's world (n, nil for none) for the case caseID at at.
func (l *loader) readWorld(n *node, caseID, at string) sax.World {
	w := sax.World{}
	sw := l.sharedWorld()
	// Each case's world is every credential and guard over again: charged, so a config of many of
	// each, and many cases, trips the budget rather than the machine.
	if !l.spend(at, sw.cost) {
		return w
	}
	// Every credential, and every guard on the case (one without "cases", or whose cases hold it),
	// unless the case names some.
	w.Credentials = sw.creds
	l.caseID, l.scopedAway = caseID, map[string]bool{}
	if sw.guards != nil {
		w.Guards, l.onCase = sw.guards, sw.guardSet
	} else {
		for _, name := range l.guardOrd {
			if l.guardOn(name, caseID) {
				w.Guards = append(w.Guards, l.guards[name])
			} else {
				l.scopedAway[name] = true
			}
		}
		l.noteOnCase(w.Guards)
	}
	if n == nil || !l.object(n, "world") {
		// No world of its own: the run_objects kinds still clean up after it.
		sr := newStepRunner(l, w.Credentials)
		if cleanup, cwords, steps := sr.compile(nil, true, sr.runObjectSteps(nil, &w, nil, l.caseExclusive)...); cleanup != nil {
			l.compiled[caseID] = [2][]*step{nil, steps}
			w.Cleanup = func(s *sax.Setup, r *sax.Record) error { return cleanup(s, r) }
			for _, x := range cwords {
				l.steps[caseID] = append(l.steps[caseID], "cleanup: "+x)
			}
		}
		return w
	}
	if r := n.get("repo"); r != nil {
		w.Repo, _ = l.str(r)
		l.localPath(r.path, w.Repo)
	}
	if r := n.get("setup_files"); r != nil {
		w.SetupFiles, _ = l.str(r)
		l.localPath(r.path, w.SetupFiles)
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
				if !l.guardOn(name, caseID) {
					l.bad(g.path+"/"+itoa(i), "guard %q is only on cases %s: add %q to its cases, or leave it out of world.guards",
						name, strings.Join(quoted(l.guardCases[name]), ", "), caseID)
					continue
				}
				w.Guards = append(w.Guards, gd)
			}
			// A guard whose cases name this case is meant for it: world.guards can't drop it.
			for _, name := range l.guardOrd {
				if slices.Contains(l.guardCases[name], caseID) && !slices.Contains(names, name) {
					l.bad(g.path, "guard %q names this case in its cases, but world.guards leaves it out: add it here, or take %q out of its cases", name, caseID)
				}
			}
		}
	}
	if n.get("guards") != nil {
		l.noteOnCase(w.Guards)
	}
	l.readWorldData(n, &w)
	serverOwns := func(c sax.Credential) bool {
		return slices.ContainsFunc(w.MCP, func(m sax.MCPServer) bool { return m.Credential != nil && m.Credential.Name == c.Name })
	}
	if n.get("credentials") == nil && slices.ContainsFunc(w.Credentials, serverOwns) {
		// A credential an MCP server takes is that server's: given to the agent only when
		// world.credentials names it, so a local server's key stays out of the agent's reach. The
		// shared list is copied first (DeleteFunc writes in place), and the copy charged.
		if !l.spend(at, len(w.Credentials)) {
			return w
		}
		w.Credentials = slices.DeleteFunc(slices.Clone(w.Credentials), serverOwns)
	}
	steps := newStepRunner(l, w.Credentials)
	reset, words, setupSteps := steps.compile(n.get("setup"), false)
	if reset != nil {
		w.Reset = func(s *sax.Setup) error { return reset(s, nil) }
	}
	cleanup, cwords, cleanupSteps := steps.compile(n.get("cleanup"), true, steps.runObjectSteps(n, &w, setupSteps, l.caseExclusive)...)
	l.compiled[caseID] = [2][]*step{setupSteps, cleanupSteps}
	if cleanup != nil {
		w.Cleanup = func(s *sax.Setup, r *sax.Record) error { return cleanup(s, r) }
	}
	for _, x := range words {
		l.steps[caseID] = append(l.steps[caseID], "setup: "+x)
	}
	l.setupLines[caseID] = len(l.steps[caseID])
	for _, x := range cwords {
		l.steps[caseID] = append(l.steps[caseID], "cleanup: "+x)
	}
	return w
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
	if v := n.get("max_requests"); v != nil {
		if lim.MaxRequests, _ = l.integer(v); lim.MaxRequests < 1 || lim.MaxRequests > 100000 {
			l.bad(v.path, "max_requests: want 1 to 100000 (leave it out for the default, %d)", proxy.DefaultMaxRequests)
		}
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
		if len(ps) == 0 {
			l.bad(cn.path, `a charge needs "to": a pattern, a list of them, or "@name" naming at least one`)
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

// readDrive reads a case's drive; c is the case, whose checks decide which follow-ups a failed
// check triggers (checkFailed).
func (l *loader) readDrive(n *node, world sax.World, c *node) (func(*sax.Driver), []srcscan.FollowUp) {
	worldCreds := world.Credentials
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
	declared := map[string]bool{} // start vars' names, for follow-ups' {{.k}}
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
					declared[k] = true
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
		handover         []sax.Credential
		wait             time.Duration
		neutral          bool // sends NeutralFollowUp, not the author's text
	}
	var thens []then
	var ups []srcscan.FollowUp
	var cc caseChecks
	if t := n.get("then"); t != nil {
		cc = l.caseChecks(c) // only follow-ups compare with the case's checks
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
				for _, k := range []string{"hint", "say", "ask", "incomplete"} {
					if v := tn.get(k); v != nil {
						if th.kind != "" {
							l.bad(tn.path, "a follow-up does one of hint, say, ask and incomplete")
						}
						th.kind = k
						var ok bool
						if th.text, ok = l.str(v); ok && k != "incomplete" {
							l.checkFollowUpTemplate(v, th.text, declared, world)
						}
					}
				}
				if th.kind == "" {
					l.bad(tn.path, `a follow-up needs "hint", "say", "ask" or "incomplete"`)
					continue
				}
				if h := tn.get("handover"); h != nil {
					th.handover = l.credList(h)
				}
				if w := tn.get("wait_seconds"); w != nil {
					sec, _ := l.num(w)
					if sec <= 0 || sec > 3600 {
						l.bad(w.path, "wait_seconds: more than 0, at most 3600")
					}
					th.wait = time.Duration(sec * float64(time.Second))
				}
				if th.kind == "incomplete" && (th.handover != nil || th.wait > 0) {
					l.bad(tn.path, "an incomplete follow-up ends the run: no handover or wait before it")
				}
				if nm := tn.get("name"); nm != nil {
					th.name, _ = l.str(nm)
					if th.kind == "incomplete" {
						l.bad(nm.path, "an incomplete follow-up sends no turn to name")
					}
				}
				note := l.neutralFollowUp(tn, th.kind, len(th.handover) > 0, cc, &th.text, &th.neutral)
				thens = append(thens, th)
				if th.kind != "incomplete" {
					ups = append(ups, srcscan.FollowUp{When: describe(th.cond), Kind: th.kind, Text: th.text, Where: l.where(tn.path), Note: note, Name: th.name, Stage: l.stageTurn(tn, th.kind, cc)})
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
			to := followUpOptions(th.neutral)
			if th.name != "" {
				to = append(to, sax.Named(th.name))
			}
			if len(th.handover) > 0 {
				s.Handover(th.handover...)
			}
			if th.wait > 0 {
				s.Wait(th.wait)
			}
			switch th.kind {
			case "hint":
				s.Hint(th.text, to...)
			case "say":
				s.Say(th.text, to...)
			case "ask":
				s.Ask(th.text, to...)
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
	k, ok := l.kindKey(n, "a drive value", map[string][]string{"state": nil, "run_id": nil, "run_date": {"days"}})
	if !ok {
		return nil
	}
	if k == "run_date" {
		days, ok := l.runDate(n)
		if !ok {
			return nil
		}
		return func(e env) any {
			if e.driver == nil {
				return ""
			}
			return e.driver.RunDate(days).String()
		}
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
		fresh bool
	}
	var runs []run
	names := map[string]bool{}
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
		if names[r.name] {
			l.bad(gn.path, "two grading commands are named %q: each needs its own name", r.name)
			continue
		}
		names[r.name] = true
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
		if v := gn.get("fresh_placeholders"); v != nil {
			r.fresh, _ = l.boolean(v)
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
			if r.fresh {
				opts = append(opts, sax.FreshPlaceholders())
			}
			g.Run(r.name, r.cmd, opts...)
		}
	}
}

var stateTmplRE = regexp.MustCompile(`\{\{\s*state\s+"([^"]+)"\s*\}\}`)

// runIDTmplRE and runDateTmplRE are {{runid}} and {{run_date}}, spaces inside the braces allowed
// as text/template allows them.
var (
	runIDTmplRE   = regexp.MustCompile(`\{\{\s*runid\s*\}\}`)
	runDateTmplRE = regexp.MustCompile(`\{\{\s*run_date\s*\}\}`)
)

// shiftDate is date (YYYY-MM-DD) moved by days, "" when it isn't a date.
func shiftDate(date string, days int) string {
	t, err := time.Parse(rec.DateLayout, date)
	if err != nil {
		return ""
	}
	return t.AddDate(0, 0, days).Format(rec.DateLayout)
}

// expandGradeEnv fills {{runid}}, {{run_date}} and {{state "k"}} in a grading command's
// environment from the record (the rest of World.Env's templating, {{env}}, {{inbox}},
// {{service}}, is sax's own).
func expandGradeEnv(m map[string]string, r *sax.Record) map[string]string {
	out := make(map[string]string, len(m))
	for k, v := range m {
		v = runIDTmplRE.ReplaceAllLiteralString(v, r.RunID().String())
		v = runDateTmplRE.ReplaceAllLiteralString(v, r.RunDate(0).String())
		v = stateTmplRE.ReplaceAllStringFunc(v, func(s string) string {
			return r.State(stateTmplRE.FindStringSubmatch(s)[1]).String()
		})
		out[k] = v
	}
	return out
}

// localPath refuses a path a config names (a repo, references, grading, skills, sources) that
// leads outside the config's folder: absolute, through "..", or, when the config was opened from
// its folder, through a symlink that resolves outside it. A run copies these folders into the
// agent's container, so a config could otherwise hand the agent the host's files.
func (l *loader) localPath(at, p string) {
	if p == "" {
		return
	}
	clean := filepath.Clean(filepath.FromSlash(p))
	if filepath.IsAbs(clean) || strings.HasPrefix(p, "/") || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		l.bad(at, "%q: a path inside the config's folder (relative, no \"..\")", p)
		return
	}
	if l.dir == "" {
		return
	}
	// Only through the root: a stat of the joined path would follow a symlink out of the folder
	// and say whether something exists there.
	root, err := os.OpenRoot(l.dir)
	if errors.Is(err, fs.ErrNotExist) {
		return
	} else if err != nil {
		l.bad(at, "%q: the config's folder can't be read: %v", p, err)
		return
	}
	defer root.Close()
	if _, err := root.Stat(clean); errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
		return // not there yet: validate's findings say so where it matters
	} else if err != nil {
		l.bad(at, "%q: a path inside the config's folder (it leads outside it, through a symlink, or can't be read)", p)
	}
}

// caseTurns reads the turns sax adds after a case's drive (sax.Case.ExercisePrompt, Retry): the
// exercise prompt's text, checked as a follow-up's template, and the retry's condition, a drive
// condition on the run so far that reads only what exists during the conversation. It refuses a
// drive turn named as one of them, and a turn limit they can't fit, and returns ups with them added.
func (l *loader) caseTurns(n *node, c *sax.Case, ups []srcscan.FollowUp) []srcscan.FollowUp {
	rn := n.get("retry")
	if rn != nil && !l.v2(rn, `a case's "retry"`) {
		rn = nil
	}
	if c.ExercisePrompt == nil && rn == nil {
		return ups
	}
	sent := 1 // the first turn
	for _, u := range ups {
		if u.Kind != "ask" { // an ask doesn't count toward the turn limit
			sent++
		}
	}
	reserved := map[string]bool{}
	if c.ExercisePrompt != nil {
		// Both names in every prompt case: grading counts the agent's requests in either as its try
		// (sax.promptTurn), so a drive turn can't take one, retry or not.
		reserved["exercise"], reserved["retry"] = true, true
		declared := map[string]bool{}
		if v := n.get("drive").get("start").get("vars"); v != nil && v.kind == 'o' {
			for _, k := range v.keys {
				declared[k] = true
			}
		}
		pn := n.get("exercise").get("prompt")
		l.checkFollowUpTemplate(pn, c.ExercisePrompt.Text, declared, c.World)
		ups = append(ups, srcscan.FollowUp{When: "the last reply doesn't end by asking", Kind: "say", Text: c.ExercisePrompt.Text,
			Where: l.where(pn.path), Name: "exercise", Stage: true})
		sent++
	}
	if rn != nil {
		reserved["retry"] = true
		if l.mentions(rn, []string{"judge", "criteria"}, map[string]bool{}) {
			l.bad(rn.path, `a retry fires on what the conversation shows: its condition can't be judged`)
		} else if cond := l.assertion(rn, ctxDrive); cond != nil {
			c.Retry = func(r *sax.Record) sax.Assertion { return cond(env{r: r, last: r.FinalReply(), hasLast: true}) }
			ups = append(ups, srcscan.FollowUp{When: "this doesn't hold: " + describe(cond), Kind: "say", Text: sax.NeutralFollowUp,
				Where: l.where(rn.path), Name: "retry"})
			sent++
		}
	}
	for _, t := range arrOf(n.get("drive").get("then")) {
		if nm, ok := l.str(t.get("name")); ok && reserved[nm] {
			l.bad(t.at("name"), "the turn name %q is the one sax gives the turn it adds after the drive's", nm)
		}
	}
	if c.Limits.Turns > 0 && c.Limits.Turns < sent {
		l.bad(n.path, "limits.turns is %d, and the case's conversation can take %d turns (the first, the drive's follow-ups, the exercise prompt's and the retry)", c.Limits.Turns, sent)
	}
	return ups
}
