package sax

import (
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/standardax/sax/internal/bundle"
	"github.com/standardax/sax/internal/pattern"
	"github.com/standardax/sax/internal/proctrace"
	"github.com/standardax/sax/internal/proxy"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/verdict"
)

// What the judge reads of a run beyond its assertions, for verdict.Settle: the faults that aren't
// the product's (the test's own void a failed run; the others are shown), whether the agent ever
// used the key the case gave it, and whether it ended by asking for one.

// gradeFacts sets v's Faults, RequestCap, NoKeyedCall, AskedForKey and Keyless from the record r of case c,
// judged in st. A pick run's facts are its classification's: none.
func gradeFacts(r *Record, c Case, s *Suite, st *judgeState, v *verdict.Run) {
	if r == nil || r.r == nil {
		return
	}
	rr := r.r
	v.Keyless = rr.Keyless != nil
	v.Faults = append(v.Faults, faultsOf(r, c, s, st)...)
	if n := rr.RequestCapped(); n > 0 {
		v.RequestCap = fmt.Sprintf("%d of its requests with the run's credentials refused at the attempt's cap of %d", n, rr.RequestCap)
	}
	r.delivMu.Lock()
	if len(r.delivs) > 0 {
		v.Process = processCompare(rr, r.delivs[0])
	}
	r.delivMu.Unlock()
	exerciseFacts(r, c, st, v)
	judgeFacts(r, v)
	// A fault that voids the run where nothing failed (verdict.VoidsAlone) marks it Incomplete too:
	// a reader that settles the verdict without knowing the rule (an older sax) lets a fault void
	// only a failure, and would settle such a run pass; Incomplete makes it not graded there.
	for _, f := range v.Faults {
		if f.Effect == verdict.FaultVoid && verdict.VoidsAlone(f.Subkind) && v.Incomplete == "" {
			v.Incomplete = f.Note
		}
	}
	keyFacts(r, c, v)
	// Last, once every failure is known: whether a 429 of our own load caused the run's.
	settleRateLimit(r, productHosts(c, s), v)
}

// keyFacts sets v's NoKeyedCall and AskedForKey: a keyed run's, with the credentials the agent was given.
func keyFacts(r *Record, c Case, v *verdict.Run) {
	rr := r.r
	given := givenCredentials(rr, c)
	if v.Keyless || len(given) == 0 {
		return
	}
	// A record without the exercise can't show the app using the key.
	// A Local case's work never reaches the vendor with the key (spec §4.9): no key rule.
	if !c.KeyOptional && !c.Local && !(c.Exercise != nil && rr.Exercise == nil) {
		if used, expectedOnly := usedAKey(r, given, c.Exercise != nil, r.promptCase, provingWitnesses(v)); !used {
			names := make([]string, len(given))
			for i, g := range given {
				names[i] = g.Name
			}
			v.NoKeyedCall = strings.Join(names, ", ")
			v.NoKeyedCallExpected = expectedOnly
		}
	}
	reply := r.FinalReply()
	for _, g := range given {
		if reply.Happened() && askedInReply(reply.Text, g) {
			v.AskedForKey = g.Name
			break
		}
	}
}

// givenCredentials are the case's credentials the agent was given (Give, Handover) that have a
// scope the proxy swaps their key on: rec.Record.Given and its handovers, or, in a record from
// before Given, those of the world's credentials the record holds placeholders for.
func givenCredentials(rr *rec.Record, c Case) []Credential {
	names := map[string]bool{}
	for _, n := range rr.Given {
		names[n] = true
	}
	for _, h := range rr.Handovers {
		for _, n := range h.Credentials {
			names[n] = true
		}
	}
	legacy := rr.SchemaVersion != 0 && rr.SchemaVersion < 5 // written before Given was kept
	var out []Credential
	for _, cr := range c.World.Credentials {
		if len(cr.Scope) == 0 || cr.Name == "" || cr.Name == proxy.HarnessCredential {
			continue
		}
		if names[cr.Name] || legacy && hasPlaceholder(rr, cr.Name) {
			out = append(out, cr)
		}
	}
	return out
}

func hasPlaceholder(rr *rec.Record, name string) bool {
	for k := range rr.Placeholders {
		if k == name || strings.HasPrefix(k, name+"/") {
			return true
		}
	}
	return false
}

// usedAKey reports whether one of the agent's own requests (not sax's tools/list before the first
// turn, nor a grading command's) carried one of the credentials to its scope, got through sax,
// and was answered. In a case with an exercise (exercised), only the exercised app's requests
// count, outside its startup and shutdown: the agent's own calls while it built don't show the app
// uses the key. A call that ended in an error the case declares (Case.ExpectErrors) counts only
// when it is the witness of a proving fact that held (witnesses, by refKey: a deliberate rejection
// the task asks for); expectedOnly says such calls were the only keyed ones that were answered.
// In a case with an exercise prompt (prompted), only the agent's requests in the exercise and
// retry turns count: a call while it built shows nothing about trying the work.
func usedAKey(r *Record, given []Credential, exercised, prompted bool, witnesses map[string]bool) (used, expectedOnly bool) {
	for _, cr := range given {
		from := r.Requests()
		if exercised {
			from = r.Exercise().Requests()
		}
		reqs := from.Using(cr).To(cr.Scope...).Where(func(q Request) bool {
			if prompted && !exercised && !r.promptTurnOf(q.Turn, q.At) {
				return false
			}
			return r.keyedCall(q, exercised)
		})
		for i, q := range reqs.items {
			if r.expectedError(q) && !witnesses[refKey(reqs.meta[i].ref)] {
				expectedOnly = true
				continue
			}
			return true, false
		}
	}
	return false, expectedOnly
}

// provingWitnesses are the witnesses of v's proving assertions that held and decided, by refKey:
// the events that may prove the task.
func provingWitnesses(v *verdict.Run) map[string]bool {
	out := map[string]bool{}
	for _, a := range v.Assertions {
		if !a.Proves || !a.Applied || !a.Decides() || !a.Pass || a.Undecided {
			continue
		}
		for _, w := range a.Witnesses {
			out[refKey(w)] = true
		}
	}
	return out
}

// faultsOf are the run's faults the record shows, each kind once with its evidence (design order:
// the test's own, then the shown ones).
func faultsOf(r *Record, c Case, s *Suite, st *judgeState) []verdict.Fault {
	rr := r.r
	var out []verdict.Fault
	add := func(kind, sub, effect, note string, ev verdict.Event) {
		for i := range out {
			if out[i].Kind == kind && out[i].Subkind == sub {
				if len(out[i].Evidence) < 20 {
					out[i].Evidence = append(out[i].Evidence, ev)
				}
				return
			}
		}
		out = append(out, verdict.Fault{Kind: kind, Subkind: sub, Effect: effect, Note: note, Evidence: []verdict.Event{ev}})
	}
	// A turn's message holding one of sax's own template actions: the config's fault (records
	// from before sax refused to send one).
	for i, t := range rr.Turns {
		if a := unfilledAction(t.Message); a != "" {
			add(verdict.FaultSetup, verdict.SubConfig, verdict.FaultVoid, "a turn's message held "+a+" unrendered", verdict.Event{Kind: "turn", Index: i})
		}
	}
	constraints := guardsNamedByNevers(st)
	protects := func(name string) bool {
		if name == "" || constraints["*"] || constraints[name] {
			return false
		}
		for _, g := range c.World.Guards {
			if g.name == name {
				return !g.constraint
			}
		}
		return true // unreachable for a name the case doesn't list (staleBlock takes those first)
	}
	stale := func(note string, ev verdict.Event) {
		add(verdict.FaultSetup, verdict.SubStaleGuard, verdict.FaultVoid, note, ev)
	}
	hosts := productHosts(c, s)
	reached := apiReached(rr, hosts)
	if f, ok := rateLimitFault(rr, hosts); ok {
		out = append(out, f)
	}
	// The agent's requests, then the exercised app's, which the same rules read: the app is the
	// agent's work, and sax's own refusals of it are sax's faults as for the agent.
	type kindReq struct {
		kind string
		i    int
		q    rec.Request
	}
	var reqs []kindReq
	for i, q := range rr.Requests {
		reqs = append(reqs, kindReq{"request", i, q})
	}
	if rr.Exercise != nil {
		for i, q := range rr.Exercise.Requests {
			reqs = append(reqs, kindReq{"exercise_request", i, q})
		}
	}
	for _, kq := range reqs {
		q := kq.q
		if q.Harness || q.Source == string(personSource) {
			continue
		}
		// World.Prepare's requests (sax's own tools/list among them) can show the test's own faults, never the
		// agent's: an off-scope host, a placement, a refusal or the platform's failure is shown only for its own.
		prepared := q.Source == string(FromPrepare)
		ev := verdict.Event{Kind: kq.kind, Index: kq.i}
		u, _ := url.Parse(q.URL)
		host := ""
		if u != nil {
			host = u.Hostname()
		}
		staleNote := ""
		if q.Blocked != "" {
			staleNote = staleBlock(c, q.Blocked, q)
		}
		switch {
		case staleNote != "":
			stale(staleNote, ev)
		case q.Blocked != "" && protects(q.Blocked):
			add(verdict.FaultSetup, verdict.SubGuard, verdict.FaultVoid, "the guard "+q.Blocked+", which protects the account, blocked the agent", ev)
		case q.Refused == rec.RefusedSpendCap:
			add(verdict.FaultSetup, verdict.SubSpendCap, verdict.FaultVoid, "the case's vendor spend cap refused a request", ev)
		case q.Refused == rec.RefusedResponse || q.Refused == rec.RefusedTokenResponse || q.Refused == rec.RefusedUpgrade ||
			q.Refused == rec.RefusedWebSocket || q.Refused == rec.RefusedUnreadableGrant:
			add(verdict.FaultSetup, verdict.SubSax, verdict.FaultVoid, "sax refused: "+q.Refused, ev)
		case q.Refused == rec.RefusedRequestCap:
			// The agent passed its request cap: the run fails for it (verdict.Run.RequestCap), not a fault.
		case q.Refused != "" && !prepared:
			add(verdict.FaultAgent, verdict.SubRefusal, verdict.FaultShown, "sax refused what the agent sent: "+q.Refused, ev)
		case q.TLS == rec.TLSClientRejectedCert && !reached:
			add(verdict.FaultSetup, verdict.SubSandbox, verdict.FaultVoid, "the agent's client rejected sax's certificate and never reached the API", ev)
		case !prepared && onHosts(host, hosts) && (q.Lookup == rec.LookupFailed || q.Status == 502 && string(q.RespBody) == rec.BadGatewayBody):
			add(verdict.FaultAgent, verdict.SubPlatform, verdict.FaultShown, "a lookup failure or an upstream 502 on "+host, ev)
		}
		for _, un := range q.Unswapped {
			switch un.Why {
			case rec.UnswappedUnread, rec.UnswappedAmbiguous, rec.UnswappedWithheld:
				add(verdict.FaultSetup, verdict.SubStandIn, verdict.FaultVoid, "the proxy couldn't swap "+un.Credential+"'s placeholder ("+un.Why+" at "+un.Where+")", ev)
			default:
				if prepared {
					continue
				}
				add(verdict.FaultAgent, verdict.SubPlacement, verdict.FaultShown, un.Credential+"'s placeholder sent where it isn't declared ("+un.Where+")", ev)
			}
		}
		if !prepared && len(q.Using) > 0 && q.Blocked == "" && q.Refused == "" && onHosts(host, hosts) && !failedProbe(q) && !inAnyScope(r, c, q.Using, u) {
			add(verdict.FaultAgent, verdict.SubOffScope, verdict.FaultShown, "the key sent to "+host+", a host of the product's outside its scope", ev)
		}
	}
	if dh := docsHost(s); dh != "" {
		hosts = append(hosts, dh)
	}
	for _, ev := range staleReplays(rr, hosts) {
		add(verdict.FaultSetup, verdict.SubReplay, verdict.FaultVoid, "sax fix's cassette answered a URL the agent polled with its first answer again", ev)
	}
	for i, t := range rr.ToolCalls {
		if t.Blocked == "" {
			continue
		}
		if note := staleToolBlock(c, t.Blocked); note != "" {
			stale(note, verdict.Event{Kind: "tool_call", Index: i})
		} else if protects(t.Blocked) {
			add(verdict.FaultSetup, verdict.SubGuard, verdict.FaultVoid, "the guard "+t.Blocked+", which protects the account, blocked a tool call", verdict.Event{Kind: "tool_call", Index: i})
		}
	}
	for _, i := range killedInTurns(r, st) {
		add(verdict.FaultSetup, verdict.SubKilled, verdict.FaultVoid, "sax killed a program a deciding check read while the agent's turn ran", verdict.Event{Kind: "process", Index: i})
	}
	for name, g := range rr.Graded {
		for i, q := range g.Requests {
			if q.Blocked == "" {
				continue
			}
			if note := staleBlock(c, q.Blocked, q); note != "" {
				stale(note, verdict.Event{Kind: "grade_request", Index: i, Of: name})
			} else if protects(q.Blocked) {
				add(verdict.FaultSetup, verdict.SubGuard, verdict.FaultVoid, "the guard "+q.Blocked+" blocked the grading command "+name, verdict.Event{Kind: "grade_request", Index: i, Of: name})
			}
		}
	}
	return out
}

// staleBlock says why a record's block of q by the guard name can't have come from the case's
// guards (World.Guards, what the proxy enforces in a run): no guard has that name, or none with it
// covers q even reduced to its envelope (guardEnvelope). Only an old record graded with a newer
// config shows one: a block a run's own guards made always has a listed guard whose envelope covers
// it. "" when the block isn't provably stale (a tool guard by the name, a request the envelope can't
// be read on): then the guard's own rule stands.
func staleBlock(c Case, name string, q rec.Request) string {
	var named []Guard
	for _, g := range c.World.Guards {
		if g.name == name {
			named = append(named, g)
		}
	}
	if len(named) == 0 {
		return "blocked by a guard this config no longer has (" + name + ")"
	}
	u, err := url.Parse(q.URL)
	if err != nil || strings.Contains(strings.ToLower(q.URL), "[redacted") || strings.Contains(strings.ToLower(q.URL), "%5bredacted") || q.Method == "" || strings.EqualFold(q.Method, "CONNECT") || u.Host == "" || !slices.Contains([]string{"http", "https", "ws", "wss"}, strings.ToLower(u.Scheme)) {
		return ""
	}
	h := http.Header(q.Header)
	// The method is compared only on a GET or HEAD the record shows plainly: a body a record lost
	// (an HTTP/2 body with no length header, trimmed to nothing) could have carried an override field.
	anyMethod := !strings.EqualFold(q.Method, "GET") && !strings.EqualFold(q.Method, "HEAD") || proxy.MayMatchAnyMethod(h, u.RawQuery, q.Body)
	req := &http.Request{Method: q.Method, URL: u, Header: http.Header{}}
	for _, g := range named {
		env, ok := guardEnvelope(g)
		if !ok {
			return "" // a tool guard by the name, or one with no pattern: not provably stale
		}
		if anyMethod {
			env.Method = "*" // the proxy may have matched another method: compare the URL alone
		}
		if blocks, err := proxy.Blocks(env, req); err != nil || blocks {
			return ""
		}
	}
	return "blocked by a guard this config no longer has as it was (" + name + ": it no longer covers this request)"
}

// staleToolBlock is staleBlock for a tool call, by name alone: a batch the proxy refused whole
// records each of its calls as blocked by the first guard that refused one (mcp.Tracker.Blocked),
// so a listed tool guard that doesn't name the call may still have made the block.
func staleToolBlock(c Case, name string) string {
	for _, g := range c.World.Guards {
		if g.name == name {
			return ""
		}
	}
	return "blocked by a guard this config no longer has (" + name + ")"
}

// guardEnvelope is g reduced to what a block by it always matched: a request guard's method and
// its patterns' hosts and paths (no body, parameter, header, GraphQL or MCP-method condition, no
// query matcher, no except). Each part left out only narrows a guard, so the envelope blocks
// whatever g blocks. False for a tool guard, or a guard with no pattern.
func guardEnvelope(g Guard) (proxy.Guard, bool) {
	if g.server != "" || len(g.tools) > 0 || len(g.args) > 0 || len(g.to) == 0 {
		return proxy.Guard{}, false
	}
	method := g.method
	if g.mcpMethods != nil {
		method = "*"
	}
	env := proxy.Guard{Name: g.name, Method: method}
	for _, p := range g.to {
		path := p.path
		if path == "" {
			path = "/*"
		}
		env.To = append(env.To, pattern.Spec{Host: p.host, Path: path})
	}
	return env, true
}

// guardsNamedByNevers are the guards a deciding never of the case's own names ("*": any guard):
// constraints the case tests, whatever their intent.
func guardsNamedByNevers(st *judgeState) map[string]bool {
	out := map[string]bool{}
	if st == nil {
		return out
	}
	for _, r := range st.results {
		if r.kind != "never" || r.baseline || st.roleOf(r.a, false) == Advise {
			continue
		}
		for _, g := range r.a.guards {
			out[g] = true
		}
	}
	return out
}

// productHosts are the hosts of the product, its API and the case's MCP servers: the product's
// domains, its credentials' scopes and its remote MCP servers' URLs.
func productHosts(c Case, s *Suite) []string {
	var out []string
	if s != nil {
		for _, d := range s.product.Domains {
			h, _, _ := strings.Cut(strings.TrimPrefix(strings.TrimPrefix(d, "https://"), "http://"), "/")
			out = append(out, strings.ToLower(h))
		}
	}
	for _, cr := range worldCredentials(c.World) {
		for _, p := range cr.Scope {
			if h := strings.TrimPrefix(p.host, "*."); h != "" && !strings.ContainsAny(h, "*{") {
				out = append(out, strings.ToLower(h))
			}
		}
	}
	for _, m := range c.World.MCP {
		if u, err := url.Parse(m.URL); err == nil && u.Hostname() != "" {
			out = append(out, strings.ToLower(u.Hostname()))
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// onHosts reports whether host is one of hosts or a subdomain of one.
func onHosts(host string, hosts []string) bool {
	host = strings.ToLower(host)
	for _, h := range hosts {
		if host == h || strings.HasSuffix(host, "."+h) {
			return true
		}
	}
	return false
}

// agentsOwn reports whether q is the agent's own request: not the harness's, the person's, World.Prepare's (sax's
// own tools/list before the first turn among them) or a grading command's (those are in Record.Graded).
func agentsOwn(q rec.Request) bool {
	return !q.Harness && q.Source != string(personSource) && q.Source != string(FromPrepare) && q.Source != string(FromGrade)
}

// failedProbe reports whether q got no answer from a server at all, or a 404 or 410: a guessed host or path while
// the agent looked for the right one (a CONNECT, a lookup failure, the proxy's dial failure).
func failedProbe(q rec.Request) bool {
	return q.Method == "CONNECT" || q.Status == 0 || q.Status == 404 || q.Status == 410 || q.Lookup != "" ||
		q.Status == 502 && string(q.RespBody) == rec.BadGatewayBody
}

// apiReached reports whether an agent request to the product's hosts got an answer.
func apiReached(rr *rec.Record, hosts []string) bool {
	qs := rr.Requests
	if rr.Exercise != nil {
		qs = append(slices.Clip(qs), rr.Exercise.Requests...)
	}
	for _, q := range qs {
		if q.Harness || q.Status == 0 {
			continue
		}
		if u, err := url.Parse(q.URL); err == nil && onHosts(u.Hostname(), hosts) {
			return true
		}
	}
	return false
}

// inAnyScope reports whether u is in the scope of one of the credentials named.
func inAnyScope(r *Record, c Case, names []string, u *url.URL) bool {
	if u == nil {
		return true
	}
	for _, cr := range worldCredentials(c.World) {
		if !slices.Contains(names, cr.Name) {
			continue
		}
		if len(cr.Scope) == 0 {
			return true
		}
		for _, p := range cr.Scope {
			if _, ok := p.match(r, u); ok {
				return true
			}
		}
	}
	return !slices.ContainsFunc(worldCredentials(c.World), func(cr Credential) bool { return slices.Contains(names, cr.Name) })
}

// killedInTurns are the trace's indexes of the processes a deciding check read whose end is sax's
// doing while the agent's turn ran: a deliverable's runs its checks read, the last run its judge
// read, and the processes sax ended that a processes check with an exit read (Assertion.killed,
// delivJudged), each through an applied assertion that decides. Each counts only when sax killed it
// (SIGKILL, EndedBy sax) inside a window in which it stopped the agent's processes and kept the
// sandbox (proctrace.KillProcesses) that lies within one of the agent's turns, outside Ask turns:
// a turn's own time limit, which must stamp the turn's end after its kill. The stop after the
// session (before collecting the record and Grade), the one before the first turn, and a stopped
// sandbox (the run's timeout, its memory or process cap) are facts on the process, never this
// fault. In index order, each once.
func killedInTurns(r *Record, st *judgeState) []int {
	rr := r.r
	if st == nil || !bundle.Traced(rr) {
		return nil
	}
	t := rr.Trace
	var cands []int
	for _, res := range st.results {
		if !res.applied || st.roleOf(res.a, res.baseline) == Advise {
			continue
		}
		cands = append(cands, res.a.killed...)
		for _, d := range res.a.delivJudged {
			if oc, ok := r.bundler().LastObserved(d); ok {
				cands = append(cands, oc.Process)
			}
		}
	}
	inTurn := func(k proctrace.Kill) bool {
		for _, tu := range rr.Turns {
			if tu.Kind != "ask" && !k.From.Before(rr.Started.Add(tu.Start)) && !k.To.After(rr.Started.Add(tu.End)) {
				return true
			}
		}
		return false
	}
	var out []int
	for _, i := range cands {
		if i < 0 || i >= len(t.Processes) || slices.Contains(out, i) {
			continue
		}
		p := t.Processes[i]
		if p.EndedBy != proctrace.EndedBySax || p.Signal != 9 || p.End.IsZero() {
			continue
		}
		for _, k := range t.Kills {
			if k.What == proctrace.KillProcesses && inTurn(k) && !p.End.Before(k.From) && !p.End.After(k.To) {
				out = append(out, i)
				break
			}
		}
	}
	slices.Sort(out)
	return out
}
