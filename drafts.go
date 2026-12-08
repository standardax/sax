package sax

import (
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Drafts: an event being synthesized, one type per kind. A set's filters fill a draft in (each
// filter's synth, typed against its kind's draft), and finish adds the event to the fake.

// draftMeta is what every event being synthesized has.
type draftMeta struct {
	turn     string
	src      Source
	at       time.Duration
	hasAt    bool
	canCount bool // false after Earliest or Latest: more than one can't be made
}

func (m *draftMeta) meta() *draftMeta { return m }

func newDraftMeta() draftMeta { return draftMeta{canCount: true} }

// eventDraft is an event being synthesized: finish adds its i-th copy to the fake (nil for
// kinds that aren't events, like files and replies).
type eventDraft interface {
	meta() *draftMeta
	finish(s *synth, i int) (*FakeEvent, bool)
}

// draftFilt is a filter of a kind whose events are built in drafts of type D: the one place a
// draft is asserted to its type.
func draftFilt[E any, D eventDraft](ph phrase, eval evalFn[E], syn func(s *synth, d D) bool) filt[E] {
	return filt[E]{phrase: ph, eval: eval, synth: func(s *synth, d eventDraft) bool {
		dd, ok := d.(D)
		if !ok {
			return s.fail("can't synthesize %q here", ph.text)
		}
		return syn(s, dd)
	}}
}

// draftAssign is a reader's synthesis: it makes the reader find v on a draft of type D.
func draftAssign[D eventDraft](set func(d D, v any)) func(s *synth, d eventDraft, v any) bool {
	return func(s *synth, d eventDraft, v any) bool {
		dd, ok := d.(D)
		if !ok {
			return s.fail("can't synthesize a value read here")
		}
		set(dd, v)
		return true
	}
}

// ---- requests and fetches ----

// urlDraft is a URL being synthesized: a To pattern's host and path, {name} parameters and the
// query.
type urlDraft struct {
	host   string
	path   string
	params map[string]string
	query  any
}

// patternInto drafts a URL one of ps matches: the first whose drafted URL it matches (its Except
// included), else the first's.
func (s *synth) patternInto(d *urlDraft, ps []Pattern) bool {
	if len(ps) == 0 {
		return s.fail("To with no patterns")
	}
	draft := func(p Pattern) (urlDraft, bool) {
		out := *d
		out.host, out.path = hostExample(p.host), p.path
		for _, k := range slices.Sorted(maps.Keys(p.query)) {
			v, ok := exampleOf(s, p.query[k])
			if !ok {
				return out, false
			}
			if !isAbsent(v) {
				out.query = setPath(out.query, queryPath(k), exText(v))
			}
		}
		return out, true
	}
	for _, p := range ps {
		if c, ok := draft(p); ok {
			if u, err := url.Parse(c.url(0)); err == nil {
				if _, hit := p.match(nil, u); hit {
					*d = c
					return true
				}
			}
		}
	}
	c, ok := draft(ps[0])
	if !ok {
		return s.fail("no example for the query conditions of %s", ps[0].text())
	}
	*d = c
	return true
}

func (d *urlDraft) url(i int) string {
	pth := d.path
	if pth == "" {
		pth = "/ax"
	}
	pth = strings.TrimSuffix(pth, "/*")
	if pth == "" {
		pth = "/"
	}
	segs := strings.Split(pth, "/")
	for j, sg := range segs {
		if strings.HasPrefix(sg, "{") && strings.HasSuffix(sg, "}") {
			name := sg[1 : len(sg)-1]
			v, ok := d.params[name]
			if !ok {
				v = "ax-" + name
				if i > 0 {
					v += strconv.Itoa(i)
				}
			}
			segs[j] = url.PathEscape(v)
		}
	}
	u := "https://" + hostExample(d.host) + strings.Join(segs, "/")
	if d.query != nil {
		u += "?" + encodeForm(d.query)
	}
	return u
}

type reqDraft struct {
	draftMeta
	urlDraft
	method  string
	header  http.Header
	rheader http.Header
	body    any
	hasBody bool
	resp    any
	hasResp bool
	status  int
	blocked string
	refused string
	using   []string
	gql     bool
	gqlOp   string
	gqlKind string
	gqlErr  bool
	gqlVars any
}

func newReqDraft() eventDraft {
	return &reqDraft{draftMeta: newDraftMeta(), urlDraft: urlDraft{params: map[string]string{}}, header: http.Header{}, rheader: http.Header{}}
}

func reqFilt(ph phrase, eval evalFn[Request], syn func(s *synth, d *reqDraft) bool) filt[Request] {
	return draftFilt(ph, eval, syn)
}

func reqReader(name, arg string, label func(of string) string, get func(r *Record, e *Request, m *evMeta) (any, bool), set func(d *reqDraft, v any)) reader[Request] {
	return reader[Request]{name: name, arg: arg, label: label, get: get, assign: draftAssign(set)}
}

func (d *reqDraft) finish(s *synth, i int) (*FakeEvent, bool) {
	method := d.method
	if method == "" {
		method = "GET"
		if d.hasBody || d.gql {
			method = "POST"
		}
	}
	body := d.body
	if d.gql {
		k := d.gqlKind
		if k == "" {
			k = "query"
		}
		op := d.gqlOp
		if op == "" {
			op = "axOperation"
		}
		g := map[string]any{"query": k + " " + op + " { " + op + " }", "operationName": op}
		if d.gqlVars != nil {
			g["variables"] = d.gqlVars
		}
		if m, ok := body.(map[string]any); ok {
			for key, v := range m {
				if _, set := g[key]; !set {
					g[key] = v
				}
			}
		}
		body = g
		if method == "GET" {
			method = "POST"
		}
	}
	bodyText := ""
	if body != nil {
		bodyText = mustJSON(body)
	}
	status := d.status
	if status == 0 {
		status = 200
	}
	e := s.f.Request(method, d.url(i), status, bodyText)
	resp := d.resp
	if d.gqlErr {
		resp = setPath(resp, "errors", []any{map[string]any{"message": "ax-error"}})
	}
	if resp != nil {
		e.Response(mustJSON(resp))
	}
	addHeaders(e.Header, d.header)
	addHeaders(e.RespHeader, d.rheader)
	if d.blocked != "" {
		e.Blocked(Guard{name: d.blocked})
	}
	if d.refused != "" {
		e.Refused(d.refused)
	}
	e.using(d.using...)
	return e, true
}

func addHeaders(add func(k, v string) *FakeEvent, h http.Header) {
	for k, vs := range h {
		for _, v := range vs {
			add(k, v)
		}
	}
}

type fetchDraft struct {
	draftMeta
	urlDraft
	rawURL string
	status int
}

func newFetchDraft() eventDraft {
	return &fetchDraft{draftMeta: newDraftMeta(), urlDraft: urlDraft{params: map[string]string{}}}
}

func fetchFilt(ph phrase, eval evalFn[Fetch], syn func(s *synth, d *fetchDraft) bool) filt[Fetch] {
	return draftFilt(ph, eval, syn)
}

func (d *fetchDraft) finish(s *synth, i int) (*FakeEvent, bool) {
	u := d.rawURL
	if u == "" {
		u = d.url(i)
	}
	st := d.status
	if st == 0 {
		st = 200
	}
	return s.f.Fetch(u, st), true
}

// or is s, or def when s is empty.
func or(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

// ---- tool calls, commands, edits, searches ----

type toolDraft struct {
	draftMeta
	server  string
	tool    string
	isError bool
	// unanswered: Unanswered wants a call that got no answer (an error too).
	unanswered bool
	args       any
	result     any
	blocked    string
	refused    string
}

func newToolDraft() eventDraft { return &toolDraft{draftMeta: newDraftMeta()} }

func toolFilt(ph phrase, eval evalFn[ToolCall], syn func(s *synth, d *toolDraft) bool) filt[ToolCall] {
	return draftFilt(ph, eval, syn)
}

func toolReader(name, arg string, label func(of string) string, get func(r *Record, e *ToolCall, m *evMeta) (any, bool), set func(d *toolDraft, v any)) reader[ToolCall] {
	return reader[ToolCall]{name: name, arg: arg, label: label, get: get, assign: draftAssign(set)}
}

func (d *toolDraft) finish(s *synth, _ int) (*FakeEvent, bool) {
	args, result := "{}", ""
	if d.args != nil {
		args = mustJSON(d.args)
	}
	if d.result != nil {
		result = mustJSON(d.result)
	}
	if d.unanswered && (d.blocked != "" || d.refused != "") {
		// A call a guard or sax stopped never reached the server: no record has it unanswered.
		return nil, s.fail("a tool call that got no answer can't also be blocked or refused")
	}
	e := s.f.ToolCall(or(d.server, "ax"), or(d.tool, "ax_tool"), args, result)
	if d.unanswered {
		e.unanswered() // its result is the no-response text: a WithResult must match that

	}
	if d.isError {
		s.f.r.ToolCalls[e.i].IsError = true
	}
	if d.blocked != "" {
		e.Blocked(Guard{name: d.blocked})
	}
	if d.refused != "" {
		e.Refused(d.refused)
	}
	return e, true
}

type cmdDraft struct {
	draftMeta
	line   string
	argv   []string
	output string
	exit   int
	env    []string
}

func newCmdDraft() eventDraft { return &cmdDraft{draftMeta: newDraftMeta()} }

func cmdFilt(ph phrase, eval evalFn[Command], syn func(s *synth, d *cmdDraft) bool) filt[Command] {
	return draftFilt(ph, eval, syn)
}

func (d *cmdDraft) finish(s *synth, _ int) (*FakeEvent, bool) {
	if d.line != "" && len(d.argv) > 0 && !slices.Contains(strings.Fields(d.line), d.argv[0]) {
		// A command line and a program from two filters that disagree: a record with both
		// would be one no harness writes.
		return nil, s.fail("the command line %q another filter wants doesn't run %s", d.line, d.argv[0])
	}
	line := d.line
	if line == "" {
		if len(d.argv) > 0 {
			line = strings.Join(d.argv, " ")
		} else {
			line = "ax-command"
		}
	}
	e := s.f.Command(line, d.exit, d.output)
	if len(d.argv) > 0 {
		s.f.r.Commands[e.i].Argv = d.argv
	}
	s.f.r.Commands[e.i].EnvKeys = d.env
	return e, true
}

type editDraft struct {
	draftMeta
	path string
	op   string
}

func newEditDraft() eventDraft { return &editDraft{draftMeta: newDraftMeta()} }

func editFilt(ph phrase, eval evalFn[Edit], syn func(s *synth, d *editDraft) bool) filt[Edit] {
	return draftFilt(ph, eval, syn)
}

// suffixed varies a name for the i-th copy.
func suffixed(s string, i int) string {
	if i == 0 {
		return s
	}
	return s + "-" + strconv.Itoa(i+1)
}

func (d *editDraft) finish(s *synth, i int) (*FakeEvent, bool) {
	p := suffixed(or(d.path, "ax-edited.txt"), i)
	e := s.f.Edit(p, "ax")
	if d.op != "" {
		s.f.r.Edits[e.i].Op = d.op
		if d.op == "delete" {
			s.f.ws.remove(p)
		}
	}
	return e, true
}

type searchDraft struct {
	draftMeta
	query  string
	result string
}

func newSearchDraft() eventDraft { return &searchDraft{draftMeta: newDraftMeta()} }

func searchFilt(ph phrase, eval evalFn[Search], syn func(s *synth, d *searchDraft) bool) filt[Search] {
	return draftFilt(ph, eval, syn)
}

func (d *searchDraft) finish(s *synth, _ int) (*FakeEvent, bool) {
	var results []string
	if d.result != "" {
		results = []string{d.result}
	}
	return s.f.Search(or(d.query, "ax search"), results...), true
}

type skillDraft struct {
	draftMeta
	name string
}

func newSkillDraft() eventDraft { return &skillDraft{draftMeta: newDraftMeta()} }

func (d *skillDraft) finish(s *synth, i int) (*FakeEvent, bool) {
	return s.f.Skill(suffixed(or(d.name, "ax-skill"), i)), true
}

type readDraft struct {
	draftMeta
	path string
}

func newReadDraft() eventDraft { return &readDraft{draftMeta: newDraftMeta()} }

func (d *readDraft) finish(s *synth, i int) (*FakeEvent, bool) {
	return s.f.Read(suffixed(or(d.path, "ax-read.txt"), i)), true
}

// ---- emails ----

type emailDraft struct {
	draftMeta
	inbox   string
	from    string
	to      string
	subject string
	text    string
	link    string
	header  http.Header
}

func newEmailDraft() eventDraft { return &emailDraft{draftMeta: newDraftMeta(), header: http.Header{}} }

func emailFilt(ph phrase, eval evalFn[Email], syn func(s *synth, d *emailDraft) bool) filt[Email] {
	return draftFilt(ph, eval, syn)
}

func (d *emailDraft) finish(s *synth, _ int) (*FakeEvent, bool) {
	f := s.f
	e := f.Email(or(d.inbox, "agent"), or(d.from, "ax@sender.sax.test"), or(d.subject, "ax subject"), or(d.text, "ax text"))
	if d.to != "" {
		f.r.Emails[e.i].To = []string{d.to}
	}
	if d.link != "" {
		f.r.Emails[e.i].Links = []string{d.link}
	}
	addHeaders(e.Header, d.header)
	return e, true
}

// ---- replies ----

type replyDraft struct {
	draftMeta
	text string
}

func newReplyDraft() eventDraft { return &replyDraft{draftMeta: newDraftMeta()} }

func replyFilt(ph phrase, eval evalFn[Reply], syn func(s *synth, d *replyDraft) bool) filt[Reply] {
	return draftFilt(ph, eval, syn)
}

// finish sets a turn's reply: the draft's turn, or for later copies the turns after "start".
func (d *replyDraft) finish(s *synth, i int) (*FakeEvent, bool) {
	turn := d.turn
	if turn == "" || i > 0 {
		turn = "start"
		if i > 0 {
			turn = strconv.Itoa(i + 1)
		}
	}
	s.f.Reply(turn, or(d.text, "ax reply"))
	if d.hasAt && i == 0 {
		s.f.replyAt[turn] = d.at
	}
	return nil, true
}

// ---- files ----

// fileDraft is a file to write: in the workspace or the home directory, at a path matching the
// glob (or holding a credential, for Secrets); for Edited, a file of the starting snapshot to
// rewrite; or, for Deleted, one to delete.
type fileDraft struct {
	draftMeta
	glob       string
	home       bool
	secret     bool
	except     []string
	path       string
	pathM      []Matcher // every Path filter's matcher, which a Repo file's path must match
	fields     any
	content    string
	hasContent bool
	changed    bool
	added      bool
	edited     bool
	deleted    bool
	ignored    bool // IncludeIgnored: a git-ignored file counts
}

func newFileDraft() eventDraft { return &fileDraft{draftMeta: newDraftMeta()} }

func fileFilt(ph phrase, eval evalFn[File], syn func(s *synth, d *fileDraft) bool) filt[File] {
	return draftFilt(ph, eval, syn)
}

// finish writes the i-th file the draft describes, or for Deleted deletes it.
func (d *fileDraft) finish(s *synth, i int) (*FakeEvent, bool) {
	switch {
	case d.deleted && (d.added || d.edited || d.hasContent || d.fields != nil || d.secret):
		return nil, s.fail("a deleted file has no content and isn't added or edited: Added, Edited, Content, Field and Secrets never keep one")
	case d.added && d.edited:
		return nil, s.fail("an added file isn't edited: no file is both Added and Edited")
	case d.home && (d.added || d.edited || d.deleted):
		return nil, s.fail("Added, Edited and Deleted on the home directory: it has no starting snapshot")
	case d.secret && d.edited:
		return nil, s.fail("Secrets with Edited can't be synthesized (it would plant a credential in a file of the case's Repo): give the assertion ProvedBy")
	case d.deleted:
		return d.delete(s)
	}
	ws := s.f.ws
	if d.home {
		ws = s.f.home
	}
	var p string
	switch {
	case d.edited:
		var ok bool
		if p, ok = d.repoFile(s, "Edited", func(p string) bool {
			now, there := s.f.ws.read(p)
			was, _ := s.f.start.read(p)
			return there && string(now) == string(was) // not edited yet
		}); !ok {
			return nil, false
		}
	case d.secret:
		p = "ax-config.txt"
		if i > 0 {
			p = fmt.Sprintf("ax-config-%d.txt", i+1)
		}
	default:
		glob := strings.TrimPrefix(or(d.glob, "ax.txt"), "./")
		p = globExample(glob, i)
		if d.path != "" && globMatch(glob, d.path) {
			p = d.path
		} else if d.added && s.f.start != nil {
			p = d.newPath(s, glob, i)
		}
		if i > 0 && p == globExample(glob, 0) {
			return nil, s.fail("the glob %q names one file: more than one can't be synthesized", glob)
		}
		if _, in := s.startRead(p); d.added && in {
			return nil, s.fail("Added needs a path the case's Repo doesn't have: %s is in it", p)
		}
	}
	for _, g := range d.except {
		if globMatch(g, p) {
			return nil, s.fail("the synthesized path %s is excluded by %s", p, g)
		}
	}
	var content []byte
	switch {
	case d.fields != nil:
		content = serializeFor(p, d.fields)
	case d.hasContent:
		content = []byte(d.content)
	case d.secret:
		v := fmt.Sprintf("axrealSynthesizedS3cr3t%d", s.n+i)
		s.f.secrets = append(s.f.secrets, v)
		content = []byte("API_KEY=" + v + "\n")
	default:
		content = []byte("ax\n")
	}
	if d.changed || d.edited {
		// Changed against the start: the content the starting snapshot has would be no change.
		if was, ok := s.startRead(p); ok && string(was) == string(content) {
			content = append(content, []byte("\n")...)
		}
	}
	ws.write(p, content)
	return nil, true
}

// startRead reads p from the case's Repo, the starting snapshot (false without one).
func (s *synth) startRead(p string) ([]byte, bool) {
	if s.f.start == nil {
		return nil, false
	}
	return s.f.start.read(p)
}

// newPath is the first example of glob that neither the case's Repo nor the workspace has yet, for
// Added, so a count of n adds n files (the i-th example when there's none, which finish refuses if
// the Repo has it or the glob names one file).
func (d *fileDraft) newPath(s *synth, glob string, i int) string {
	for k := 0; k < i+64; k++ {
		c := globExample(glob, k)
		if k > 0 && c == globExample(glob, 0) {
			break
		}
		if _, in := s.startRead(c); in {
			continue
		}
		if _, there := s.f.ws.read(c); there {
			continue // added already
		}
		return c
	}
	return globExample(glob, i)
}

// repoFile is a file of the starting snapshot the draft describes (its glob, Except and Path
// filters; git-ignored only under IncludeIgnored) that free accepts, for filter (Edited or
// Deleted), so a count of n picks n files.
func (d *fileDraft) repoFile(s *synth, filter string, free func(p string) bool) (string, bool) {
	glob := strings.TrimPrefix(d.glob, "./")
	if s.f.start == nil {
		return "", s.fail("%s needs a file of the case's Repo matching %s: the case has no Repo", filter, glob)
	}
	gi := loadGitignore(s.f.start)
	rec := s.f.record()
	var pathM []Matcher
	for _, m := range d.pathM {
		pathM = append(pathM, bindM(m, rec))
	}
next:
	for _, p := range s.f.start.list() {
		if !globMatch(glob, p) || (!d.ignored && gi.ignored(p)) || !free(p) {
			continue
		}
		for _, g := range d.except {
			if globMatch(g, p) {
				continue next
			}
		}
		for _, m := range pathM {
			if m == nil || !m.Match(p) {
				continue next
			}
		}
		return p, true
	}
	return "", s.fail("%s needs a file of the case's Repo matching %s that the set keeps and isn't %s yet (git-ignored ones count only under IncludeIgnored)", filter, glob, strings.ToLower(filter))
}

// delete deletes a file of the starting snapshot the draft describes, one not deleted yet (so a
// count of n deletes n files), git-ignored only under IncludeIgnored.
func (d *fileDraft) delete(s *synth) (*FakeEvent, bool) {
	p, ok := d.repoFile(s, "Deleted", func(p string) bool {
		_, there := s.f.ws.read(p)
		return there
	})
	if !ok {
		return nil, false
	}
	s.f.ws.remove(p)
	return nil, true
}
