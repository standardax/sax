package sax

import (
	"cmp"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/runfiles"
	"github.com/standardax/sax/internal/saxhook"
)

// What proves a case's task (Case.OneOff, verdict.Assertion.Proves): validate warns about a case
// none of whose paths through its Check has a deciding requirement that proves it. Such a case's
// runs are never graded pass.

// proofState is the case's Check judged on the empty record with the suite's Verdicts, as
// validate judges it; nil for a skipped case or one with no Check.
func proofState(c Case, s *Suite) *judgeState {
	if c.Skip != "" || c.Check == nil {
		return nil
	}
	codeRole, judgeRole := s.roles()
	rec := newFake(s.repoDir(c.World.Repo)).record()
	if s != nil {
		rec.withProduct(&s.product)
	}
	return judge(rec, c, nil, codeRole, judgeRole)
}

// proofGap says why the case's Check can't prove its task was done on some path, "" when every
// path can: judged on the empty record with the suite's Verdicts, as validate judges it. A case
// that can't decide (its Check makes no deciding assertion, a measurement) and a skipped case have
// no gap. strongest is the strongest class its deciding checks read, for the message.
func proofGap(c Case, s *Suite) (gap, strongest string) { return proofGapOf(proofState(c, s)) }

func proofGapOf(st *judgeState) (gap, strongest string) {
	if st == nil {
		return "", ""
	}
	decides := false
	for _, r := range st.results {
		if r.baseline || st.roleOf(r.a, false) == Advise {
			continue
		}
		decides = true
		strongest = stronger(strongest, cmp.Or(r.reads, r.a.reads, runfiles.ReadsOther))
	}
	if !decides {
		return "", ""
	}
	if st.provenBy(st.provingDecides) {
		return "", ""
	}
	if slices.ContainsFunc(st.results, func(r aRes) bool { return !r.baseline && st.provingDecides(r) }) {
		return "no check proves the task was done on every path: a proving requirement sits under a Branch, or a Switch arm without one, so a run that takes the other path is never graded", strongest
	}
	return "no check proves the task was done", strongest
}

// provingDecides reports whether r is a deciding requirement that proves the case's task.
func (st *judgeState) provingDecides(r aRes) bool {
	return st.provesCase(r) && st.roleOf(r.a, r.baseline) != Advise
}

// provenBy reports whether every run meets a requirement proves takes, or fails: on every path
// through the Check (provenUnderBy), or through its outcome check (outcomeProvenBy).
func (st *judgeState) provenBy(proves func(aRes) bool) bool {
	return st.provenUnderBy(nil, proves) || st.outcomeProvenBy(proves)
}

func init() {
	saxhook.OutcomeApplied = func(label string, applied bool) any { return outcomeAppliedA(label, applied) }
}

// outcomeAppliedA is the requirement sax adds to an outcome check, named label: it holds when any
// of the outcome's deciding assertions applied (saxhook.OutcomeApplied).
func outcomeAppliedA(label string, applied bool) Assertion {
	a := customA(label, func(*Record) bool { return applied }).As(label).Decides()
	a.outcomeApplied = true
	return a
}

// outcomeProvenBy reports whether every run on which a deciding assertion of the outcome check
// applies meets a requirement proves takes. That covers every path: a run on which none applies
// fails the requirement the outcome adds (Assertion.outcomeApplied), so it's never left ungraded.
func (st *judgeState) outcomeProvenBy(proves func(aRes) bool) bool {
	i := slices.IndexFunc(st.results, func(r aRes) bool { return r.a.outcomeApplied && !r.baseline && len(r.arms) == 0 })
	if i < 0 {
		return false
	}
	group, found := st.results[i].group, false
	for _, r := range st.results {
		if r.baseline || r.a.outcomeApplied || len(r.group) < len(group) || !slices.Equal(r.group[:len(group)], group) || st.roleOf(r.a, false) == Advise {
			continue
		}
		found = true
		covered := false
		for n := 0; n <= len(r.arms) && !covered; n++ {
			covered = st.provenUnderBy(r.arms[:n:n], proves)
		}
		if !covered {
			return false
		}
	}
	return found
}

// provenUnderBy reports whether every run reaching the arms path (nil: the Check's top) meets a
// requirement proves takes: one directly there, or a Switch there with Otherwise whose every arm is
// proven in turn. A Branch never covers the path where it isn't taken.
func (st *judgeState) provenUnderBy(path []int, proves func(aRes) bool) bool {
	for _, r := range st.results {
		if !r.baseline && slices.Equal(r.arms, path) && proves(r) {
			return true
		}
	}
	for _, sw := range st.switches {
		if sw.baseline || !sw.hasOtherwise || len(sw.arms) == 0 || !slices.Equal(st.arms[sw.arms[0]].parents, path) {
			continue
		}
		all := true
		for _, id := range sw.arms {
			if !st.provenUnderBy(append(append([]int(nil), path...), id), proves) {
				all = false
				break
			}
		}
		if all {
			return true
		}
	}
	return false
}

// proofHint is the warning's advice, naming what can prove a task.
func proofHint(c Case, strongest string) string {
	resp := ""
	if c.OneOff {
		resp = "; in this one-off case, any answer to the agent's calls read for content does too"
	}
	h := "add a deciding requirement that reads the vendor's state (Grade, a config's \"graded\"), the deliverable (its output, " +
		"the output file a task outcome's run shows it wrote, or a judge of it), or the vendor's 2xx answer to the agent's request " +
		"to its API (requests kept with To and OK, a config's \"to\" and \"ok\", read with WithResp or \"with_resp\", " +
		"to a host a credential's scope covers)" + resp + "; the agent's reply alone or a workspace file the agent may have written never proves it. " +
		"Checks that only find nothing wrong (Never, \"no real key left\", \"every call ended as expected\") can't pass a case on their own"
	if c.Exercise != nil {
		h = "with an exercise, only its evidence proves the task: add a deciding requirement that reads the exercised app's " +
			"answered requests to the vendor's API in a request's phase (a config's {\"graded_requests\": \"exercise\", \"phase\": " +
			"\"request:<id>\"}, kept with \"to\" and \"ok\", read with \"with_resp\"), or a transition across the exercise"
	}
	if c.ExercisePrompt != nil && c.Exercise == nil {
		h = "with an exercise prompt, the agent's own calls while it tries the work can't be told from a test it scripted, so only " +
			"criteria (the evidence judge) proves the task, and without them its runs aren't graded: add Criteria (a config's \"criteria\"), " +
			"or try the app with an Exercise (a config's exercise run)"
	}
	return fmt.Sprintf("%s (its strongest deciding check reads %s)", h, cmp.Or(strongest, runfiles.ReadsOther))
}

// ProofWarning is validate's warning for a case whose task nothing proves, or whose proof the
// agent's own test calls can satisfy (stageWarning); "" for none.
func proofWarning(c Case, s *Suite) string {
	st := proofState(c, s)
	gap, strongest := proofGapOf(st)
	if gap == "" {
		return stageWarning(st, c, s)
	}
	return gap + ": " + proofHint(c, strongest)
}

// stageWarning warns about a case with a stage follow-up (a config's try-it turn: srcscan.FollowUp
// Stage) that some path proves only by the API's answer to requests any turn could have made: the
// agent's own test calls in its first turn satisfy it as well as the app's in the try-it turn.
// Limiting those requests to the try-it turn, or a named follow-up after it (a retry), with In
// ("in_turn") is enough. A OneOff case,
// and a Go suite (it passes no follow-ups), aren't checked.
func stageWarning(st *judgeState, c Case, s *Suite) string {
	if st == nil || c.OneOff || s == nil {
		return ""
	}
	var stages, unnamed int
	named := map[string]bool{}
	var names []string
	for _, f := range s.followUps[c.ID] {
		if f.Stage || stages > 0 {
			// The try-it turn, and those after it (a retry tries the app again); never a turn
			// before it (a go-ahead), where the agent is still building.
			if f.Name != "" {
				named[f.Name] = true
			}
		}
		if f.Stage {
			stages++
			if f.Name == "" {
				unnamed++
			} else {
				names = append(names, strconv.Quote(f.Name))
			}
		}
	}
	if stages == 0 {
		return ""
	}
	stage := func(turn string) bool { return named[turn] }
	if st.provenBy(func(r aRes) bool { return st.provingDecides(r) && st.scopedResult(r, stage) }) {
		return ""
	}
	how := "keep the requests it reads to the follow-up turn the app is tried in (\"in_turn\": " + strings.Join(names, " or ") + "; Go: In(r.Turn(name)))"
	if len(names) == 0 {
		how = "name the follow-up turn the app is tried in (\"name\") and keep the requests it reads to it (\"in_turn\")"
	}
	return "this check can be satisfied by the agent's own test calls; limit it to the app's turn: the case has a turn that tries " +
		"the app, and on some path only the API's answer to a request any turn could have made proves the task; " + how +
		", or prove it by the vendor's state (Grade, \"graded\") or the deliverable"
}

// scopedResult reports whether r proves the case's task without an answer from requests no stage
// turn limits: a task outcome's own proving class, or scopedProof of its assertion.
func (st *judgeState) scopedResult(r aRes, stage func(string) bool) bool {
	if r.reads != "" && r.reads != runfiles.ReadsAnswer && runfiles.ProvingReads(r.reads, st.oneOff) {
		return true
	}
	return st.scopedProof(r.a, stage)
}

// scopedProof reports whether a, holding, proves the task without relying on an answer from
// requests no stage turn limits (stage: a follow-up turn's name): an answered count only when each
// side of its Or is kept to such a turn (In), Both when any part does, Either when every branch
// does, any other proving assertion always.
func (st *judgeState) scopedProof(a Assertion, stage func(string) bool) bool {
	if a.scoped != nil {
		return a.scoped(st, stage)
	}
	return a.proves != runfiles.ReadsAnswer && runfiles.ProvingReads(a.proves, st.oneOff)
}

// answerScope is where an answer that proves a task may come from (runfiles.ReadsAnswer): the
// scope of every credential the case's world names, a local MCP server's included, a remote
// server's inferred as the run infers it (serverScope). An MCP OAuth token's scope is its server,
// whose answers are tool results, never the API's.
func answerScope(w World) []Pattern {
	var out []Pattern
	for _, c := range worldCredentials(w) {
		if _, ok := c.Flow.(MCPOAuth); ok {
			continue
		}
		scope := c.Scope
		if len(scope) == 0 && !credNamed(w.Credentials, c.Name) {
			scope = serverScope(w, c.Name)
		}
		out = append(out, scope...)
	}
	return out
}

// answerOf reports whether q is an answer from the vendor's API that proves a task: the agent's
// own request (its processes', its MCP servers' or its browser's: never World.Prepare's, a
// grading command's or the harness's fetch tool's), which the proxy recorded with a 2xx answer
// from a host in the case's answerScope, no guard stopped and sax neither refused nor served from
// a fix recording or shim, and no CDN's or WAF's edge marked as its own (an edge's block is
// otherwise never a 2xx: checks.EdgeBlockOf).
func (r *Record) answerOf(q Request) bool { return r.answerOfStatus(q, false) }

// answerOfStatus is answerOf, with a 4xx answer the case expects (Record.expectedError) standing
// for a 2xx one when expected is set; never a 401, 403, 407 or 429 (a refusal or a limit, which
// no task's answer is, whatever the case declares).
func (r *Record) answerOfStatus(q Request, expected bool) bool {
	ok2xx := q.Status >= 200 && q.Status < 300
	declared := expected && q.Status >= 400 && q.Status < 500 && !refusalStatus(q.Status) && r.expectedError(q)
	if r == nil || q.URL == nil || (q.URL.Scheme != "https" && q.URL.Scheme != "http") || !ok2xx && !declared || q.Blocked != "" || q.Refused != "" || q.replayed ||
		q.Method == "CONNECT" || q.Lookup != "" || ok2xx && q.GraphQL != nil && q.GraphQL.Errors != nil {
		// A CONNECT row is the proxy's tunnel, never the API's answer; a GraphQL answer carrying
		// errors isn't the answer OK() keeps either.
		return false
	}
	switch q.Source {
	case FromPrepare, FromGrade, FromHarness, FromVerify, personSource:
		return false
	}
	// With an exercise, only the exercised app's requests, made while one of the requests sax
	// sent was the latest or after the last, prove (exercisePhase), and only tied to the
	// exercise's input (witnessOf): the agent's own may come from a script it ran while it built.
	// Without one, the agent's do.
	if r.exerciseCase != (q.Source == FromExercise) || q.Source == FromExercise && !r.exercisePhase(q) {
		return false
	}
	if edgeMarked(q) {
		return false
	}
	for _, p := range r.answerScope {
		if _, ok := p.match(r, q.URL); ok {
			return true
		}
	}
	return false
}

// refusalStatus reports whether status is a refusal or a limit (401, 403, 407, 429): never an
// answer that proves a task, declared or not.
func refusalStatus(status int) bool {
	return status == 401 || status == 403 || status == 407 || status == 429
}

// vendorAnswered reports whether q got the vendor's own answer: the proxy sent it (no guard's
// block, no refusal of sax's, a host it could look up, not its own 502), and no recording, shim
// or CDN's edge answered in the vendor's place. A status alone never says so.
func vendorAnswered(q Request) bool {
	return q.Status != 0 && q.Method != "CONNECT" && q.Blocked == "" && q.Refused == "" && q.Lookup == "" && !q.replayed && !edgeMarked(q) &&
		!(q.Status == 502 && string(q.RespBody) == rec.BadGatewayBody)
}

// keyedCall reports whether q, a request with a given credential, shows the key reached the
// vendor for the work: the agent's own call (never World.Prepare's, a grading command's, the
// harness's fetch tool's, a verify read's or a person's) the vendor answered (vendorAnswered),
// whatever its status; with an exercise, the exercised app's call in a request's phase or after
// the last (exercisePhase), never at its start or stop.
func (r *Record) keyedCall(q Request, exercised bool) bool {
	switch q.Source {
	case FromPrepare, FromGrade, FromHarness, FromVerify, personSource:
		return false
	}
	if !vendorAnswered(q) {
		return false
	}
	return !exercised || q.Source == FromExercise && r.exercisePhase(q)
}

// edgeMarked reports whether a CDN's or WAF's edge marked q's answer as its own (a challenge).
func edgeMarked(q Request) bool {
	h := q.RespHeader
	return strings.Contains(strings.ToLower(h.Get("Cf-Mitigated")), "challenge") || h.Get("X-Vercel-Mitigated") != "" || h.Get("X-Amzn-Waf-Action") != ""
}

// ---- correlation: an exercise request tied to the exercise's input ----

// witnessOf reports whether q, kept by a set whose spec is correlated or not
// (setSpec.correlated), witnesses the task: an answer from the vendor's API (answerOf) and, for an
// exercised app's request, tied to the exercise's input: by its set's spec, or by carrying the
// run's token in what it sent. A timer or a startup job of the app's, sending in a request's
// phase, is otherwise indistinguishable from the work.
//
// expected says the set keeps the errors the case expects (ExpectedError): a 4xx answer that is
// one then stands as a 2xx answer does.
func (r *Record) witnessOf(q Request, correlated, expected bool) bool {
	if !r.answerOfStatus(q, expected) {
		return false
	}
	return q.Source != FromExercise || correlated || r.sentToken(q)
}

// sentToken reports whether q carried the run's token in what it sent: its URL's path or query,
// its body, or a header's value. An empty token never matches.
func (r *Record) sentToken(q Request) bool {
	if r == nil || r.r == nil {
		return false
	}
	return carriesToken(r.r.RunToken, q.URL, q.Body, q.Header)
}

// recSentToken is sentToken for a recorded request (the evidence pack's has_run_token): its URL
// read as the record's requests are (convRequest).
func recSentToken(tok string, q rec.Request) bool {
	return carriesToken(tok, parseURL(q.URL), q.Body, q.Header)
}

// carriesToken is the one test of whether what a request sent carries the run's token tok: its
// URL's path (raw or escaped) or query, its body, or a header's value. An empty token never matches.
func carriesToken(tok string, u *url.URL, body []byte, header map[string][]string) bool {
	if tok == "" {
		return false
	}
	if u != nil && (strings.Contains(u.Path, tok) || strings.Contains(u.EscapedPath(), tok) || strings.Contains(u.RawQuery, tok)) {
		return true
	}
	if strings.Contains(string(body), tok) {
		return true
	}
	for _, vs := range header {
		for _, v := range vs {
			if strings.Contains(v, tok) {
				return true
			}
		}
	}
	return false
}

// exercisePhase reports whether q, an exercised app's request, was made where it may witness the
// task: the exercise ran, and q was made while one of the requests sax sent was the latest
// ("request:<id>", id among the exercise's answers) or after the last (settle). The proxy stamps
// the phase when the request arrives, so its time isn't compared with the host's.
func (r *Record) exercisePhase(q Request) bool {
	e := r.exerciseTimeline()
	if e == nil {
		return false
	}
	n := r.declaredAnswers()
	if q.Phase == PhaseSettle {
		return n > 0
	}
	id, ok := strings.CutPrefix(q.Phase, rec.PhaseRequestPrefix)
	return ok && id != "" && slices.ContainsFunc(e.Answers[:n], func(a rec.ExerciseAnswer) bool { return a.ID == id })
}

// declaredAnswers is how many of the record's exercise answers, from the first, are the case's
// declared requests in order: each the declared request at its place (its ID, its method, and its
// URL with the run's token in place, its query aside). An answer past them isn't the exercise's,
// so neither it nor the app's requests in its phase witness anything. All of them when the record
// is judged outside a case (no declaration to check).
func (r *Record) declaredAnswers() int {
	if r == nil || r.r == nil || r.r.Exercise == nil {
		return 0
	}
	as := r.r.Exercise.Answers
	if r.exerciseDecl == nil {
		return len(as)
	}
	decl := r.exerciseDecl.Requests
	for i, a := range as {
		if i >= len(decl) || a.ID != decl[i].ID || !strings.EqualFold(a.Method, cmp.Or(decl[i].Method, "GET")) ||
			urlBase(a.URL) != urlBase(runTokenTmpl.ReplaceAllLiteralString(decl[i].URL, r.r.RunToken)) {
			return i
		}
	}
	return len(as)
}

// runTokenTmpl is {{run.token}} in a declared request, as the runner fills it.
var runTokenTmpl = regexp.MustCompile(`\{\{\s*run\.token\s*\}\}`)

// urlBase is a URL's scheme, host and path, its query and fragment aside ("" when it doesn't parse).
func urlBase(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	u.RawQuery, u.Fragment, u.RawFragment, u.User = "", "", "", nil
	return u.String()
}

// genericHeaders are request headers that never tie a request to the exercise's input: any client
// sends them.
var genericHeaders = []string{"content-type", "accept", "user-agent", "authorization", "content-length"}

// sentHeaderTie is ph keeping requests by their header name with m: a tie to the exercise's input
// unless the header is one any client sends.
func sentHeaderTie(ph phrase, name string, m Matcher) phrase {
	n := strings.ToLower(name)
	if base, _, ok := strings.Cut(n, "."); ok {
		n = base // authorization.token and the like
	}
	if slices.Contains(genericHeaders, n) {
		return ph
	}
	return ph.sending(m)
}

// sentTie reports whether m keeps only values tied to an input: a positive match (Eq, a text
// matcher, OneOf) of a non-empty literal, a value read from the record, a Ref, or the run's token,
// or a combination whose every alternative is one (AnyOf) or that holds one (AllOf, Fields, Has,
// Includes, Address). Present, Not, Absent, lengths, ranges, regular expressions and code never
// tie: a timer's request can meet them.
func sentTie(m Matcher) bool {
	switch x := m.(type) {
	case eqM:
		return opTies(x.o)
	case textM:
		return opTies(x.o)
	case oneOfM:
		for _, o := range x.os {
			if !opTies(o) {
				return false
			}
		}
		return len(x.os) > 0
	case allM:
		if inner, ok := pairedAddrs(x.ms); ok && sentTie(inner) {
			return true
		}
		return slices.ContainsFunc(x.ms, sentTie)
	case anyM:
		for _, p := range x.ms {
			if !sentTie(p) {
				return false
			}
		}
		return len(x.ms) > 0
	case Fields:
		for _, p := range x {
			if sentTie(p) {
				return true
			}
		}
		return false
	case hasM:
		return x.kind != "each" && sentTie(x.m)
	case addrM:
		return sentTie(x.m)
	}
	return false
}

// pairedAddrs is the inner matcher of an OnlyAddresses that sits beside HasAddresses in ms: the
// pair holds only on at least one address, every one matching it.
func pairedAddrs(ms []Matcher) (Matcher, bool) {
	var inner Matcher
	has := false
	for _, m := range ms {
		switch x := m.(type) {
		case hasAddrsM:
			has = true
		case onlyAddrM:
			inner = x.m
		}
	}
	return inner, has && inner != nil
}

// tiesToken reports whether m positively matches the run's token ({"run_token": true}): Eq or a
// text matcher of it, OneOf values that each hold it, Address of one, or a combination that holds
// one on every alternative.
func tiesToken(m Matcher) bool {
	switch x := m.(type) {
	case eqM:
		return isRunToken(x.o)
	case oneOfM:
		for _, o := range x.os {
			if !isRunToken(o) {
				return false
			}
		}
		return len(x.os) > 0
	case textM:
		return isRunToken(x.o)
	case allM:
		if inner, ok := pairedAddrs(x.ms); ok && tiesToken(inner) {
			return true
		}
		return slices.ContainsFunc(x.ms, tiesToken)
	case anyM:
		for _, p := range x.ms {
			if !tiesToken(p) {
				return false
			}
		}
		return len(x.ms) > 0
	case Fields:
		for _, p := range x {
			if tiesToken(p) {
				return true
			}
		}
		return false
	case hasM:
		return x.kind != "each" && tiesToken(x.m)
	case addrM:
		// The bare address inside a value that may carry a name: as sentTie reads it.
		return tiesToken(x.m)
	}
	return false
}

// isRunToken reports whether o is the run's token (Record.RunToken), present or not, or a Join or
// Format of it with other parts (its text holds the token).
func isRunToken(o operand) bool {
	v, ok := o.x.(Val)
	return ok && v.org.holdsToken()
}

// holdsToken reports whether a value from o is, or holds, the run's token.
func (o *origin) holdsToken() bool {
	if o == nil {
		return false
	}
	if o.kind == "runtoken" {
		return true
	}
	if o.kind != "join" && o.kind != "format" {
		return false
	}
	// A Join writes every part whole; a Format only the args a plain %s or %v writes (formatKeeps):
	// a precision, a width or precision read from an arg, or an arg no verb uses may drop the token.
	var keeps map[int]bool
	if o.kind == "format" {
		keeps = formatKeeps(o.format)
	}
	for i, p := range o.parts {
		if v, ok := p.(Val); ok && (o.kind == "join" || keeps[i]) && v.org.holdsToken() {
			return true
		}
	}
	return false
}

// fmtNoteRE is a note fmt writes in place of a verb it can't apply, or for an arg no verb used.
var fmtNoteRE = regexp.MustCompile(`%!.?\([^)]*\)`)

// formatKeeps is the args (by index) a fmt format writes whole: formatted by fmt itself, with a
// marker for the arg and empty text for the others, the output holds the marker. A precision, an
// arg no verb uses, a quoting or a numeric verb (%q, %x, %d) drops or changes it.
func formatKeeps(format string) map[int]bool {
	const marker = "sax\x1fformat\x1fmarker"
	n := strings.Count(format, "%")
	keeps := map[int]bool{}
	for i := 0; i < n; i++ {
		args := make([]any, n)
		for j := range args {
			args[j] = ""
		}
		args[i] = marker
		// fmt's own notes on a bad verb or an extra arg (%!d(string=…), %!(EXTRA …)) quote the
		// arg: they aren't the value's text.
		if strings.Contains(fmtNoteRE.ReplaceAllString(fmt.Sprintf(format, args...), ""), marker) {
			keeps[i] = true
		}
	}
	return keeps
}

// opTies reports whether o is a value tied to an input: the run's token, a Ref, a value read from
// the record (on the empty record validate judges, where it isn't there yet: recordValue), or a
// non-empty string or a number. A value that's there must be non-blank, whatever it was read from.
func opTies(o operand) bool {
	switch x := o.x.(type) {
	case Val:
		if isRunToken(o) {
			return true
		}
		if !x.ok {
			return x.org.recordValue()
		}
		if x.org == nil && x.reads != "" {
			return false // an aggregate of what the record holds (a count, a sum): no input's value
		}
		s, isStr := x.v.(string)
		return !isStr || strings.TrimSpace(s) != ""
	case Ref:
		return true
	case string:
		return strings.TrimSpace(x) != ""
	case int, int64, float64, float32, int32, uint, uint64:
		return true
	}
	return false
}

// recordValue reports whether a value from o is one of the record's own (a setup's state, a var,
// an inbox's address, the run's id or token, a set's, a reply's or a file's value), or a Join or a
// Format that writes one whole (origin.holdsToken's rule): what the exercise's input was built
// from. An aggregate (a count, a sum) or a literal never is.
func (o *origin) recordValue() bool {
	if o == nil {
		return false
	}
	switch o.kind {
	case "state", "var", "inbox", "runid", "runtoken", "set", "reply", "file":
		return true
	case "join", "format":
		var keeps map[int]bool
		if o.kind == "format" {
			keeps = formatKeeps(o.format)
		}
		for i, p := range o.parts {
			if v, ok := p.(Val); ok && (o.kind == "join" || keeps[i]) && v.org.recordValue() {
				return true
			}
		}
	}
	return false
}

// needsOfOp is the evidence the operand o was read from that only some records hold: its
// origin's, and an aggregate's (Val.needs).
func needsOfOp(o operand) []string {
	if v, ok := o.x.(Val); ok {
		return appendNew(v.org.needs(), v.needs...)
	}
	return o.org().needs()
}

// needs is the evidence a value from o reads that only some records hold: its set's, or its
// parts' for a Join or a Format.
func (o *origin) needs() []string {
	if o == nil {
		return nil
	}
	var out []string
	switch o.kind {
	case "set":
		out = appendNew(out, o.set.needsOf()...)
	case "runtoken":
		out = append(out, "exercise") // made only when the exercise runs
	}
	for _, p := range o.parts {
		if v, ok := p.(Val); ok {
			out = appendNew(out, needsOfOp(operand{x: v})...)
		}
	}
	return out
}

// needsOfM is the evidence m's values were read from that only some records hold.
func needsOfM(m Matcher) []string {
	var out []string
	switch x := m.(type) {
	case eqM:
		out = needsOfOp(x.o)
	case textM:
		out = needsOfOp(x.o)
	case regexM:
		out = needsOfOp(x.o)
	case cmpM:
		out = appendNew(needsOfOp(x.lo), needsOfOp(x.hi)...)
	case timeM:
		out = needsOfOp(x.o)
	case amountM:
		out = needsOfOp(x.o)
	case inM:
		out = x.vals.org.needs()
	case oneOfM:
		for _, o := range x.os {
			out = appendNew(out, needsOfOp(o)...)
		}
	case allM:
		for _, p := range x.ms {
			out = appendNew(out, needsOfM(p)...)
		}
	case anyM:
		for _, p := range x.ms {
			out = appendNew(out, needsOfM(p)...)
		}
	case Fields:
		for _, p := range x {
			out = appendNew(out, needsOfM(p)...)
		}
	case hasM:
		out = needsOfM(x.m)
	case addrM:
		out = needsOfM(x.m)
	case onlyAddrM:
		out = needsOfM(x.m)
	case lenM:
		out = needsOfM(x.m)
	case notM:
		out = needsOfM(x.m)
	}
	return out
}

func init() {
	saxhook.ExerciseTies = func(s any, tokenSteps map[string][]string) map[string]string {
		return suiteExerciseTies(hookArg[*Suite](s, "ExerciseTies"), tokenSteps)
	}
}

// suiteExerciseTies is exerciseTies for each case of su, by case ID (only those with a reason).
func suiteExerciseTies(su *Suite, tokenSteps map[string][]string) map[string]string {
	out := map[string]string{}
	for _, c := range su.cases {
		if why := exerciseTies(c, su, tokenSteps[c.ID]); why != "" {
			out[c.ID] = why
		}
	}
	return out
}

// exerciseTies says why a deciding requirement of case c, which has an exercise, could prove its
// task untied to the exercise's input, "" when none can: judged on the empty record, as validate
// judges it. An answered count of the exercise's requests must keep a concrete request's phase and
// a positive condition on what they sent, or match the run's token in what they sent; a
// transition's after conditions must match the run's token, unless its verify step's URL names the
// token in its path (tokenSteps). A config refuses such a case at load.
func exerciseTies(c Case, s *Suite, tokenSteps []string) string {
	if c.Exercise == nil {
		return ""
	}
	st := proofState(c, s)
	if st == nil {
		return ""
	}
	for _, r := range st.results {
		if r.kind != "require" || r.baseline || !st.provingDecides(r) {
			continue
		}
		if r.a.untied.answer {
			return fmt.Sprintf("V-UNCORRELATED: %q proves the task by the exercised app's answered requests, but nothing ties them to the exercise's input: "+
				"keep them to a request's phase (\"phase\": \"request:<id>\") with a condition on what they sent (\"with_body\", \"with_query\", \"with_param\", "+
				"or a header the app sets), or match the run's token in what they sent ({\"run_token\": true})", r.a.desc)
		}
		for _, step := range r.a.untied.steps {
			if !slices.Contains(tokenSteps, step) {
				return fmt.Sprintf("V-UNCORRELATED: %q proves the task by a transition the verify step %q read, but nothing ties the change to the exercise: "+
					"a change the agent's build set off may land while the app runs. Match the run's token in the state after ({\"run_token\": true}), "+
					"or read the object the exercise made ({{run.token}} in the step's URL path)", r.a.desc, step)
			}
		}
	}
	return ""
}
