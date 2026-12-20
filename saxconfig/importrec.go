package saxconfig

// importrec: a recorded run's record.json as a test record (record_file), for `samples import`.
// Recording is the person's step: validate -live runs each case's reference scripts against the
// vendor and writes a record.json; importing it is offline. The import keeps what checks read
// (methods, URLs, statuses, bodies, responses, replies, grading results, which credential a request
// carried) and drops what could leak or bloats: headers but Content-Type, Accept and User-Agent;
// tokens in responses; a credential's parts placed in a body, a query or a URL's user info; setup
// traffic and package registries; bodies that aren't text.

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/standardax/sax"
	"github.com/standardax/sax/internal/detect"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/runfiles"
	"github.com/standardax/sax/internal/saxhook"
	"github.com/standardax/sax/internal/saxrev"
	"github.com/standardax/sax/internal/verdict"
)

// keptHeaders are the request headers an import keeps: none of them carries a credential.
var keptHeaders = []string{"Content-Type", "Accept", "User-Agent"}

// keptRespHeaders are the answer's headers a format-2 import keeps: what grading reads of them (a
// redirect's Location, a CDN's or WAF's marks that its edge answered, not the API).
var keptRespHeaders = []string{"Content-Type", "Location", "Cf-Mitigated", "X-Vercel-Mitigated", "X-Amzn-Waf-Action"}

// respHeadersOf are h's kept answer headers (keptRespHeaders), each value through text; a
// Location is scrubbed as a URL is (sc.url), its fragment dropped (an OAuth redirect's code,
// state or token).
// Another answer header is kept when it carries the run's token, never a credential's, a cookie's
// or the connection's (several values joined as HTTP joins them, a URL scrubbed).
func (sc importScrub) respHeadersOf(h map[string][]string, text func(string) string) map[string]string {
	var out map[string]string
	for _, k := range keptRespHeaders {
		if v := headerOf(h, k); v != "" {
			if out == nil {
				out = map[string]string{}
			}
			if k == "Location" {
				v = sc.url(v)
				if u, err := url.Parse(v); err == nil {
					u.Fragment, u.RawFragment = "", ""
					v = u.String()
				}
			}
			out[k] = text(v)
		}
	}
	for k, vs := range h {
		name := http.CanonicalHeaderKey(k)
		if len(vs) == 0 || slices.Contains(keptRespHeaders, name) || sc.secretHeader(name) || !sc.carriesToken(vs) {
			continue
		}
		if out == nil {
			out = map[string]string{}
		}
		out[name] = text(sc.headerValue(strings.Join(vs, ", ")))
	}
	return out
}

// importSecretWords are parts of a key's name (lower-cased, _ and - removed) that say its value is a
// credential: a body, response or query value under such a key is replaced in an import. Matched
// as substrings, so accessToken, private_key, X-Amz-Signature and session_token all go.
var importSecretWords = []string{"token", "secret", "password", "passwd", "apikey", "privatekey", "secretkey", "accesskey",
	"credential", "signature", "auth", "session", "cookie", "jwt"}

// secretExact are query parameters that are credentials only as the whole name (?key=, ?sig=,
// ?code=); in a JSON body the same names are ordinary fields (a workflow's "key").
var secretExact = []string{"key", "sig", "code", "devicecode", "hapikey", "subscriptionkey"}

// schemes are the Authorization schemes an import keeps the name of.
var schemes = []string{"Bearer", "Basic", "Digest", "Token", "Bot", "AWS4-HMAC-SHA256", "OAuth"}

// registries are package registries' hosts: an agent's installs, not the vendor's API.
var registries = []string{"registry.npmjs.org", "pypi.org", "files.pythonhosted.org", "proxy.golang.org", "sum.golang.org",
	"registry.yarnpkg.com", "repo.maven.apache.org", "rubygems.org", "index.crates.io", "static.crates.io"}

// maxImportedBody caps each imported body: large enough for a page a vendor returns as JSON (a
// scrape's Markdown), within the record file's own cap (maxRecordFile).
const maxImportedBody = 1 << 20

// maxImportedFile and maxImportedFiles cap the workspace's files an import keeps: each, and all.
const (
	maxImportedFile  = 256 << 10
	maxImportedFiles = 1 << 20
)

// skippedDirs are workspace folders an import never reads: dependencies, builds and git.
var skippedDirs = []string{".git", "node_modules", ".next", "dist", "build", "vendor", "__pycache__", ".venv", "venv", "target", ".cache"}

type importedReq struct {
	Method    string            `json:"method"`
	URL       string            `json:"url"`
	Status    int               `json:"status"`
	Body      string            `json:"body,omitempty"`
	Response  string            `json:"response,omitempty"`
	Headers   map[string]string `json:"headers,omitempty"`
	Turn      string            `json:"turn,omitempty"`
	BlockedBy string            `json:"blocked_by,omitempty"`
	Refused   string            `json:"refused,omitempty"`
	Graded    string            `json:"graded,omitempty"`
	Using     []string          `json:"using,omitempty"`
	// Format 2 only (empty in format 1): where it came from and when, the answer's headers that
	// grading reads (an edge's marks among them), and whether sax fix replayed it.
	Source      string            `json:"source,omitempty"`
	At          *float64          `json:"at,omitempty"` // set (0 too) in format 2
	RespHeaders map[string]string `json:"resp_headers,omitempty"`
	Replay      string            `json:"replay,omitempty"`
	// Lookup is why the proxy couldn't look the host up (rec.Request.Lookup; format 2).
	Lookup string `json:"lookup,omitempty"`
}

type importedReply struct {
	Turn string `json:"turn"`
	Text string `json:"text"`
	// Kind is "ask" for an Ask turn's reply (format 2 only), which grading leaves out.
	Kind string `json:"kind,omitempty"`
}

type importedGraded struct {
	Name   string          `json:"name"`
	Exit   int             `json:"exit"`
	Checks map[string]bool `json:"checks"`
}

type importedFile struct {
	Path    string `json:"path"`
	Content string `json:"content"`
	Turn    string `json:"turn,omitempty"`
}

type importedCommand struct {
	Line   string `json:"line"`
	Exit   int    `json:"exit"`
	Output string `json:"output,omitempty"`
	Turn   string `json:"turn,omitempty"`
}

type importedFetch struct {
	URL    string `json:"url"`
	Status int    `json:"status"`
	Turn   string `json:"turn,omitempty"`
}

type importedSearch struct {
	Query   string   `json:"query"`
	Results []string `json:"results,omitempty"`
	Turn    string   `json:"turn,omitempty"`
}

type importedToolCall struct {
	Server string `json:"server"`
	Tool   string `json:"tool"`
	Args   string `json:"args,omitempty"`
	Result string `json:"result,omitempty"`
	Turn   string `json:"turn,omitempty"`
}

type importedEmail struct {
	Inbox   string `json:"inbox"`
	From    string `json:"from"`
	Subject string `json:"subject"`
	Text    string `json:"text"`
	Turn    string `json:"turn,omitempty"`
}

type imported struct {
	Comment    string             `json:"$comment"`
	RunID      string             `json:"run_id"`
	RunDate    string             `json:"run_date,omitempty"`
	State      map[string]string  `json:"state,omitempty"`
	Vars       map[string]any     `json:"vars,omitempty"`
	Requests   []importedReq      `json:"requests,omitempty"`
	Replies    []importedReply    `json:"replies,omitempty"`
	Commands   []importedCommand  `json:"commands,omitempty"`
	Fetches    []importedFetch    `json:"fetches,omitempty"`
	Searches   []importedSearch   `json:"searches,omitempty"`
	ToolCalls  []importedToolCall `json:"tool_calls,omitempty"`
	Emails     []importedEmail    `json:"emails,omitempty"`
	StartFiles []importedFile     `json:"start_files,omitempty"`
	Edits      []importedFile     `json:"edits,omitempty"`
	Files      []importedFile     `json:"files,omitempty"`
	Graded     []importedGraded   `json:"graded,omitempty"`
}

// ImportOptions are an import's choices.
type ImportOptions struct {
	// Rename maps the record's credential names to the config's.
	Rename map[string]string
	// RunDir is the recorded run's folder, holding its workspace snapshots: its files are kept
	// (text, small, no dependencies or builds). "" keeps none.
	RunDir string
	// Redact are regular expressions whose matches are replaced everywhere in the import: values
	// that are public by design but shaped like keys (a publishable key).
	Redact []string
	// Reference marks the import a run of the case's reference (experience record): format 2 records it
	// ("recorded"), with the case, its task version and this sax.
	Reference bool
}

// ImportRecord turns a recorded run (a record.json) into a test record for record_file. A record
// sax couldn't fully observe, or listing unregistered secret-looking values, is refused.
func ImportRecord(b []byte, c *Config, o ImportOptions) ([]byte, error) {
	var redact []*regexp.Regexp
	for _, x := range o.Redact {
		re, err := regexp.Compile(x)
		if err != nil {
			return nil, fmt.Errorf("-redact %q: %v", x, err)
		}
		redact = append(redact, re)
	}
	rename := o.Rename
	var r rec.Record
	dec := json.NewDecoder(bytes.NewReader(b))
	if err := dec.Decode(&r); err != nil {
		return nil, fmt.Errorf("not a sax record.json: %v", err)
	}
	if r.Incomplete != "" {
		return nil, fmt.Errorf("the run is incomplete (%s): record a complete one", r.Incomplete)
	}
	if len(r.UnrecognizedSecrets) > 0 {
		// A sample is committed beside vendor.json: an echo of such a value outside its slot would go with it.
		return nil, errors.New("the record lists unregistered secret-looking values (its run's warnings): register each in secret_formats, or mark it in not_secrets if it isn't a secret, then record the run again")
	}
	sc := importScrub{c: c, rename: rename, v2: c != nil && c.version >= suiteV2}
	expect := `{"passed": true}` // a version-2 suite's test expects the settled state
	if c != nil && c.version >= suiteV2 {
		expect = `{"state": "pass"}`
	}
	out := imported{RunID: r.RunID, RunDate: r.RunDay(),
		Comment: fmt.Sprintf("Recorded run %s of case %s (wording %q), imported by sax-check samples import. Use it as a test: {\"case\": %q, \"wording\": ..., \"record_file\": ..., \"expect\": %s}.", r.RunID, r.Case, r.Wording, r.Case, expect)}
	text := textScrub(&r, c)
	sc.text, sc.token = text, r.RunToken
	scrubReq := func(iq importedReq) importedReq {
		iq.URL, iq.Body, iq.Response = text(iq.URL), text(iq.Body), text(iq.Response)
		return iq
	}
	v2 := c != nil && c.version >= suiteV2
	// reqAt and cmdAt are where each of the run's requests and commands is in the import, for the
	// evidence judge's cites (req:<i>, cmd:<i> by the run's own positions).
	reqAt, cmdAt := map[int]int{}, map[int]int{}
	for i, q := range r.Requests {
		if iq, ok := sc.request(q, ""); ok {
			if v2 {
				iq.Source, iq.At, iq.RespHeaders, iq.Replay = q.Source, ptrTo(q.At.Seconds()), sc.respHeadersOf(q.RespHeader, text), q.Replay
			}
			reqAt[i] = len(out.Requests)
			out.Requests = append(out.Requests, scrubReq(iq))
		}
	}
	for _, t := range r.Turns {
		if t.Reply != "" {
			ir := importedReply{Turn: t.Name, Text: text(t.Reply)}
			if v2 && t.Kind == "ask" {
				ir.Kind = "ask"
			}
			out.Replies = append(out.Replies, ir)
		}
	}
	importEvents(&out, &r, sc, cmdAt)
	if o.RunDir != "" {
		if err := importFiles(&out, &r, o.RunDir); err != nil {
			return nil, err
		}
		for _, fs := range [][]importedFile{out.StartFiles, out.Edits, out.Files} {
			for i := range fs {
				fs[i].Content = text(fs[i].Content)
			}
		}
	}
	names := make([]string, 0, len(r.Graded))
	for n := range r.Graded {
		names = append(names, n)
	}
	slices.Sort(names)
	for _, n := range names {
		g := r.Graded[n]
		ig := importedGraded{Name: n, Exit: g.ExitCode, Checks: map[string]bool{}}
		for _, ch := range g.Checks {
			ig.Checks[ch.Name] = ch.OK
		}
		out.Graded = append(out.Graded, ig)
		for _, q := range g.Requests {
			if iq, ok := sc.request(q, n); ok {
				out.Requests = append(out.Requests, scrubReq(iq))
			}
		}
	}
	var doc any = out
	var judged []importedJudged
	if v2 {
		// Format 2: what a version-2 case grades, and the live run's settled state.
		out.Comment = fmt.Sprintf("Recorded run %s of case %s (wording %q), imported by sax-check samples import. Use it as a test: {\"case\": %q, \"wording\": ..., \"record_file\": ..., \"expect\": {\"state\": %q}}.", r.RunID, r.Case, r.Wording, r.Case, verdict.StatePass)
		x, err := importV2(&r, o.RunDir, sc, text, citeMap{req: reqAt, cmd: cmdAt})
		if err != nil {
			return nil, err
		}
		if o.Reference {
			x.Recorded = &Recorded{Provenance: ProvenanceReference, Case: r.Case, TaskVersion: r.Wording, By: saxrev.Rev()}
			out.Comment = fmt.Sprintf("Run %s of case %s's reference (wording %q), recorded by sax-check experience record; samples/recorded.yaml holds its test.", r.RunID, r.Case, r.Wording)
		}
		judged = x.Judged
		doc = struct {
			imported
			importedV2
		}{out, x}
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	if err := enc.Encode(doc); err != nil {
		return nil, err
	}
	res := buf.Bytes()
	for _, re := range redact {
		if !re.Match(res) {
			return nil, fmt.Errorf("-redact %q matched nothing: check the pattern (it matches the import's JSON text)", re.String())
		}
		res = re.ReplaceAll(res, []byte("<redacted>"))
	}
	if !json.Valid(res) {
		return nil, errors.New("a -redact pattern broke the import's JSON: match values, not quotes or escapes")
	}
	if v2 {
		// Every text was scrubbed as it was added; this pass catches what only the whole shows.
		if s := text(string(res)); s != string(res) {
			if !json.Valid([]byte(s)) {
				return nil, errors.New("the import couldn't be scrubbed whole without breaking its JSON")
			}
			res = []byte(s)
		}
		var err error
		if res, err = c.bindPacks(res, r.Case, r.Wording, judged); err != nil {
			return nil, err
		}
		// What the import drops or scrubs must not change what the run settled: graded offline, as
		// its test will be, the sample settles as the live run did, or it isn't written.
		if _, failures, err := c.SampleParity(res, r.Case, r.Wording); err != nil || len(failures) > 0 {
			if err != nil {
				failures = append(failures, err.Error())
			}
			return nil, fmt.Errorf("the import doesn't grade as the live run did (what it keeps of the run isn't enough): %s", strings.Join(failures, "; "))
		}
	}
	if len(res) > maxRecordFile {
		return nil, fmt.Errorf("the import is %d KiB, over a record file's %d MiB: record a smaller run", len(res)>>10, maxRecordFile>>20)
	}
	return res, nil
}

// bindPacks binds each criteria's recorded samples in the import res to the evidence pack the
// import itself makes for case caseID (graded offline as its test will be): the pack's hash
// replaces its placeholder, and every cite of a decided sample that names an item must name one
// of that pack's, or the import is refused (the item was dropped or cut).
//
// The judged checks that aren't criteria answer with their recorded samples meanwhile, so a Check
// that branches on one reaches its criteria as it did live; the run's wording is the test's (the
// import's comment asks the test to name it). ImportRecord isn't safe to call on one Config at once.
func (c *Config) bindPacks(res []byte, caseID, wording string, judged []importedJudged) ([]byte, error) {
	need := false
	for _, j := range judged {
		need = need || j.Criteria != ""
	}
	if !need {
		return res, nil
	}
	cs, ok := c.cases[caseID]
	if !ok || c.recordProof == nil {
		return nil, fmt.Errorf("the run's case %q isn't in this config: its criteria can't be bound to their evidence", caseID)
	}
	proof, err := c.recordProof(res, caseID)
	if err != nil {
		return nil, err
	}
	packs, asked := map[string]string{}, map[string]string{}
	var mu sync.Mutex
	rubrics := map[string]importedJudged{}
	next := map[string]int{}
	for _, j := range judged {
		if j.Rubric != "" && len(j.Samples) > 0 {
			rubrics[j.Rubric] = j
		}
	}
	stub := func(rubric, evidence string) verdict.Sample {
		mu.Lock()
		defer mu.Unlock()
		if crit, ok := runfiles.EvidenceCriteria(rubric); ok {
			packs[crit], asked[crit] = evidence, saxhook.EvidenceRubricSHA256(rubric)
		} else if j, ok := rubrics[rubric]; ok {
			s := j.Samples[next[rubric]%len(j.Samples)]
			next[rubric]++
			return s.sample()
		}
		return verdict.Sample{Undecided: true, Reason: "binding"}
	}
	withWording := func(f *sax.Fake) {
		if wording != "" {
			f.Wording(wording)
		}
		proof(f)
	}
	saxhook.Case(cs, c.Suite).Judge(sax.Proof(withWording), stub)
	for i, j := range judged {
		if j.Criteria == "" {
			continue
		}
		pack, judgedNow := packs[j.Criteria]
		if !judgedNow {
			return nil, fmt.Errorf("criteria %s aren't judged on the import (the case changed, or the import lacks what they need): it can't be replayed", strconvQuote(j.Criteria))
		}
		if asked[j.Criteria] != j.RubricSHA256 {
			return nil, fmt.Errorf("criteria %s are asked of the import under instructions or a rubric the live run's judge wasn't given (its wording or exercise differs): it can't be replayed", strconvQuote(j.Criteria))
		}
		ids := map[string]bool{}
		for _, id := range packIDs(pack) {
			ids[id] = true
		}
		for _, s := range j.Samples {
			for _, cite := range s.Evidence {
				id := strings.TrimSpace(cite)
				if len(id) >= 2 && id[0] == '[' && id[len(id)-1] == ']' {
					id = id[1 : len(id)-1]
				}
				if !s.Undecided && citeShapeRE.MatchString(id) && !ids[id] {
					return nil, fmt.Errorf("the evidence judge's sample of %s cites %s, which the import's evidence pack doesn't hold (dropped or cut): it can't be replayed", strconvQuote(j.Criteria), strconvQuote(cite))
				}
			}
		}
		sum := sha256.Sum256([]byte(pack))
		ph := []byte(`"` + pendingPack(i) + `"`)
		if bytes.Count(res, ph) != 1 {
			return nil, errors.New("the import's pack placeholder was changed (a -redact pattern?)")
		}
		res = bytes.Replace(res, ph, []byte(`"`+hex.EncodeToString(sum[:])+`"`), 1)
	}
	return res, nil
}

func ptrTo[T any](v T) *T { return &v }

// turnOf is an event's turn as a test record says it: none for the first.
func turnOf(t string) string {
	if t == "start" {
		return ""
	}
	return t
}

// importEvents keeps the run's other events: the agent's top-level commands, its fetches,
// searches and tool calls (arguments and results scrubbed as bodies are), the emails its inboxes
// got, and the run's state and vars.
func importEvents(out *imported, r *rec.Record, sc importScrub, cmdAt map[int]int) {
	text := sc.text
	if text == nil {
		text = textScrub(r, sc.c)
	}
	if len(r.State) > 0 {
		out.State = map[string]string{}
		for k, v := range r.State {
			if isSecretKey(k) {
				v = "<redacted>"
			}
			out.State[k] = text(v)
		}
	}
	if len(r.Vars) > 0 {
		out.Vars = map[string]any{}
		for k, v := range r.Vars {
			if isSecretKey(k) {
				out.Vars[k] = "<redacted>"
				continue
			}
			out.Vars[k] = scrubVar(v, text)
		}
	}
	for i, cm := range r.Commands {
		if !cm.TopLevel {
			continue
		}
		cmdAt[i] = len(out.Commands)
		outp := cm.Output
		if len(outp) > maxImportedFile || !utf8.ValidString(outp) {
			outp = ""
		}
		out.Commands = append(out.Commands, importedCommand{Line: text(cm.Line), Exit: cm.ExitCode, Output: text(outp), Turn: turnOf(cm.Turn)})
	}
	for _, f := range r.Fetches {
		out.Fetches = append(out.Fetches, importedFetch{URL: text(sc.url(f.URL)), Status: f.Status, Turn: turnOf(f.Turn)})
	}
	for _, q := range r.Searches {
		var results []string
		for _, x := range q.Results {
			results = append(results, text(x))
		}
		out.Searches = append(out.Searches, importedSearch{Query: text(q.Query), Results: results, Turn: turnOf(q.Turn)})
	}
	for _, tc := range r.ToolCalls {
		out.ToolCalls = append(out.ToolCalls, importedToolCall{Server: tc.Server, Tool: tc.Tool,
			Args: text(sc.body(tc.Args, "application/json")), Result: text(sc.body(tc.Result, "application/json")), Turn: turnOf(tc.Turn)})
	}
	for _, e := range r.Emails {
		out.Emails = append(out.Emails, importedEmail{Inbox: e.Inbox, From: e.From, Subject: text(e.Subject), Text: text(e.Text), Turn: turnOf(e.Turn)})
	}
}

// detectors are several detectors as one: every span each finds.
type detectors []detect.Detector

func (ds detectors) Detect(text string, at detect.Position) []detect.Span {
	var out []detect.Span
	for _, d := range ds {
		out = append(out, d.Detect(text, at)...)
	}
	return out
}

// scrubVar is a var's value as an import keeps it, copied: its strings through text at any depth,
// and a member whose name says it's a credential redacted.
func scrubVar(v any, text func(string) string) any {
	switch x := v.(type) {
	case string:
		return text(x)
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, c := range x {
			if isSecretKey(k) && c != nil {
				out[k] = "<redacted>"
				continue
			}
			out[k] = scrubVar(c, text)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, c := range x {
			out[i] = scrubVar(c, text)
		}
		return out
	}
	return v
}

// textScrub replaces, in a text an import keeps, the run's placeholders (shaped like real keys, so
// a scanner would flag them) and any value of a built-in secret format or one the config declares
// (secret_formats). A credential's real values never reach a record: sax redacts them in the run.
func textScrub(r *rec.Record, c *Config) func(string) string {
	var phs []string
	for _, v := range r.Placeholders {
		if len(v) >= 8 {
			phs = append(phs, v)
		}
	}
	set := &detect.Set{Builtin: detect.Builtin()}
	if c != nil && c.Vendor != nil {
		// Each format on its own, everywhere in a sample's text: one that compiles only in its
		// slot (no fixed prefix) is left out, never the others with it.
		var regs []detect.Detector
		for _, f := range c.Vendor.SecretFormats {
			f.In, f.Host = nil, ""
			if d, err := detect.Compile([]detect.Format{f}); err == nil {
				regs = append(regs, d)
			}
		}
		if len(regs) > 0 {
			set.Registered = detectors(regs)
		}
		set.NotSecrets = detect.CompileNotSecrets(c.Vendor.NotSecrets)
	}
	return func(s string) string {
		for _, p := range phs {
			s = strings.ReplaceAll(s, p, "<placeholder>")
		}
		// Spans sorted and merged (detect.Set): spans of several formats may overlap or come in
		// any order, and splicing them one by one could leave a secret whole.
		spans, _ := set.Spans(s, detect.Position{Where: detect.Text})
		for i := len(spans) - 1; i >= 0; i-- {
			sp := spans[i]
			if sp.Start >= 0 && sp.End <= len(s) && sp.Start < sp.End {
				s = s[:sp.Start] + "<redacted>" + s[sp.End:]
			}
		}
		return s
	}
}

// url is a URL with credentials taken out as a request's are: no user info, and no query
// parameter a placement names or whose name says it's a credential.
func (s importScrub) url(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	u.User = nil
	if u.RawQuery != "" {
		qs := u.Query()
		for k := range qs {
			if s.placed("query:"+k) || isSecretParam(k) {
				qs.Del(k)
			}
		}
		u.RawQuery = qs.Encode()
	}
	return u.String()
}

// importFiles keeps the workspace's text files from the run folder's snapshots: the starting
// workspace's as start_files, the files the agent edited as edits (their content at the end), and
// any other file that ended different from the start (one a command wrote) as files. Folders of
// dependencies and builds are skipped, as are files over maxImportedFile, binary ones, and all of
// them past maxImportedFiles. Snapshots are read inside the run folder only.
func importFiles(out *imported, r *rec.Record, runDir string) error {
	budget := maxImportedFiles
	start, err := snapshotFiles(runDir, r.StartWorkspace, &budget)
	if err != nil {
		return err
	}
	end, err := snapshotFiles(runDir, r.Workspace, &budget)
	if err != nil {
		return err
	}
	for _, p := range slices.Sorted(maps.Keys(start)) {
		out.StartFiles = append(out.StartFiles, importedFile{Path: p, Content: start[p]})
	}
	edited := map[string]bool{}
	for _, e := range r.Edits {
		if e.Op == "delete" || edited[e.Path] {
			continue
		}
		if content, ok := end[e.Path]; ok {
			edited[e.Path] = true
			out.Edits = append(out.Edits, importedFile{Path: e.Path, Content: content, Turn: turnOf(e.Turn)})
		}
	}
	for _, p := range slices.Sorted(maps.Keys(end)) {
		if was, ok := start[p]; !edited[p] && (!ok || was != end[p]) {
			out.Files = append(out.Files, importedFile{Path: p, Content: end[p]})
		}
	}
	return nil
}

// snapshotFiles reads a snapshot folder's text files (rel, relative to runDir; "" for none), by
// path, within budget bytes in all.
func snapshotFiles(runDir, rel string, budget *int) (map[string]string, error) {
	files := map[string]string{}
	if rel == "" {
		return files, nil
	}
	clean := filepath.Clean(filepath.FromSlash(rel))
	if filepath.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return nil, fmt.Errorf("the record's snapshot %q isn't inside the run folder", rel)
	}
	root, err := os.OpenRoot(runDir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	sub, err := root.OpenRoot(clean)
	if err != nil {
		return files, nil // no snapshot kept: nothing to read
	}
	defer sub.Close()
	err = fs.WalkDir(sub.FS(), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if p != "." && slices.Contains(skippedDirs, d.Name()) {
				return fs.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() || credentialFile(d.Name()) {
			return nil
		}
		info, err := d.Info()
		if err != nil || info.Size() > maxImportedFile || int(info.Size()) > *budget {
			return nil
		}
		b, err := fs.ReadFile(sub.FS(), p)
		if err != nil || !utf8.Valid(b) || bytes.IndexByte(b, 0) >= 0 {
			return nil
		}
		*budget -= len(b)
		files[p] = string(b)
		return nil
	})
	return files, err
}

type importScrub struct {
	c      *Config
	rename map[string]string
	// v2: format 2, which keeps every header and text body grading may read (headersOf, body),
	// each scrubbed (text, which the import sets).
	v2   bool
	text func(string) string
	// token is the run's token: format 2 keeps a header or a text body beyond the usual ones only
	// when it carries it (the exercise's correlation), so what it keeps is what ties to the run.
	token string
}

func (s importScrub) request(q rec.Request, graded string) (importedReq, bool) {
	if q.Source == "prepare" || q.Source == "person" || q.Harness {
		return importedReq{}, false
	}
	u, err := url.Parse(q.URL)
	if err != nil || slices.Contains(registries, strings.ToLower(u.Hostname())) {
		return importedReq{}, false
	}
	u.User = nil
	if u.RawQuery != "" {
		qs := u.Query()
		for k := range qs {
			if s.placed("query:"+k) || isSecretParam(k) {
				qs.Del(k)
			}
		}
		u.RawQuery = qs.Encode()
	}
	iq := importedReq{Method: q.Method, URL: u.String(), Status: q.Status, Turn: q.Turn, BlockedBy: q.Blocked, Refused: q.Refused, Graded: graded}
	if iq.Turn == "start" || graded != "" {
		iq.Turn = ""
	}
	iq.Headers = s.headersOf(q.Header)
	ct := ""
	if iq.Headers != nil {
		ct = iq.Headers["Content-Type"]
	}
	iq.Body = s.body(q.Body, ct)
	iq.Response = s.body(q.RespBody, headerOf(q.RespHeader, "Content-Type"))
	if s.v2 {
		iq.Lookup = q.Lookup
	}
	for _, n := range q.Using {
		if to, ok := s.rename[n]; ok {
			n = to
		}
		iq.Using = append(iq.Using, n)
	}
	return iq, true
}

// headersOf are a request's headers as an import keeps them. Authorization keeps its scheme, so a
// check that the agent sent a Bearer token still reads. Format 1 keeps only Content-Type, Accept and
// User-Agent besides; format 2 also keeps one that carries the run's token (the exercise's
// correlation), through text and with a URL in it scrubbed as a request's is, but never one whose
// name says it's a credential or a cookie, one a credential's placement names, or the connection's
// own; several values are joined as HTTP joins them. Anything else a check reads of a header that
// isn't kept, the import's own replay finds (it doesn't settle as the live run did) and refuses.
func (s importScrub) headersOf(h map[string][]string) map[string]string {
	var out map[string]string
	set := func(k, v string) {
		if out == nil {
			out = map[string]string{}
		}
		out[k] = v
	}
	for k, vs := range h {
		if !strings.EqualFold(k, "Authorization") || len(vs) == 0 {
			continue
		}
		scheme, _, _ := strings.Cut(vs[0], " ")
		set("Authorization", "<redacted>")
		for _, sc := range schemes {
			if strings.EqualFold(scheme, sc) && scheme != vs[0] {
				set("Authorization", sc+" <redacted>")
			}
		}
	}
	for k, vs := range h {
		name := http.CanonicalHeaderKey(k)
		if len(vs) == 0 || name == "Authorization" {
			continue
		}
		switch {
		case slices.Contains(keptHeaders, name):
			v := vs[0]
			if s.v2 {
				v = s.scrub(strings.Join(vs, ", "))
			}
			set(name, v)
		case s.v2 && !s.secretHeader(name) && s.carriesToken(vs):
			set(name, s.headerValue(strings.Join(vs, ", ")))
		}
	}
	return out
}

// connHeaders are the connection's own headers, never a request's evidence.
var connHeaders = []string{"Connection", "Content-Length", "Host", "Keep-Alive", "Proxy-Connection", "Te", "Trailer", "Transfer-Encoding",
	"Upgrade", "Accept-Encoding", "Content-Encoding"}

// secretHeader is whether an import drops header name (canonical) whatever its value: its name
// says it's a credential or a cookie, a credential's placement names it, or it's the connection's.
func (s importScrub) secretHeader(name string) bool {
	return isSecretKey(name) || s.placed("header:"+name) || s.placedHeader(name) || slices.Contains(connHeaders, name) ||
		strings.HasPrefix(name, "Proxy-")
}

// placedHeader is whether a credential's placement names header name in any case.
func (s importScrub) placedHeader(name string) bool {
	if s.c == nil {
		return false
	}
	for _, cr := range s.c.creds {
		for _, pls := range cr.Placement {
			for _, p := range pls {
				if h, ok := strings.CutPrefix(p, "header:"); ok && strings.EqualFold(h, name) {
					return true
				}
			}
		}
	}
	return false
}

// carriesToken is whether any of vs holds the run's token.
func (s importScrub) carriesToken(vs []string) bool {
	return s.token != "" && slices.ContainsFunc(vs, func(v string) bool { return strings.Contains(v, s.token) })
}

// headerValue is a kept header's value: an absolute URL scrubbed as a request's is (no user info,
// no credential-named query parameter, no fragment), then through text.
func (s importScrub) headerValue(v string) string {
	if u, err := url.Parse(v); err == nil && u.IsAbs() && u.Host != "" {
		v = s.url(v)
		if u2, err := url.Parse(v); err == nil {
			u2.Fragment, u2.RawFragment = "", ""
			v = u2.String()
		}
	}
	return s.scrub(v)
}

// scrub is v through the import's text scrub (text), as is.
func (s importScrub) scrub(v string) string {
	if s.text == nil {
		return v
	}
	return s.text(v)
}

// placed is whether a credential's placement names this place (body:client_secret, query:key).
func (s importScrub) placed(place string) bool {
	if s.c == nil {
		return false
	}
	for _, cr := range s.c.creds {
		for _, pls := range cr.Placement {
			if slices.Contains(pls, place) {
				return true
			}
		}
	}
	return false
}

// isSecretKey is whether a key's name says its value is a credential.
func isSecretKey(k string) bool { return importSecretName(k, false) }

// isSecretParam is whether a query parameter's name says its value is a credential.
func isSecretParam(k string) bool { return importSecretName(k, true) }

func importSecretName(k string, param bool) bool {
	n := strings.NewReplacer("_", "", "-", "", ".", "").Replace(strings.ToLower(k))
	if param && slices.Contains(secretExact, n) {
		return true
	}
	for _, w := range importSecretWords {
		if strings.Contains(n, w) {
			return true
		}
	}
	return false
}

// body is a body as text, with values under credential keys and placed credential parts
// replaced. It fails closed: a body that is neither JSON nor a form that parses cleanly (text,
// XML, multipart, a stream) is dropped, as is one that isn't UTF-8 or is too large to be worth
// keeping. Numbers keep their digits (JSON is read with UseNumber).
func (s importScrub) body(b []byte, contentType string) string {
	if len(b) == 0 || len(b) > maxImportedBody || !utf8.Valid(b) {
		return ""
	}
	var j any
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	if dec.Decode(&j) == nil && !dec.More() {
		j = s.scrubJSON(j)
		var buf bytes.Buffer
		enc := json.NewEncoder(&buf)
		enc.SetEscapeHTML(false)
		if enc.Encode(j) != nil {
			return ""
		}
		return strings.TrimSuffix(buf.String(), "\n")
	}
	text := strings.TrimSpace(string(b))
	if strings.Contains(contentType, "x-www-form-urlencoded") || looksLikeForm(text) {
		vs, err := url.ParseQuery(text)
		if err == nil {
			for k := range vs {
				if s.placed("body:"+k) || isSecretKey(k) {
					vs.Set(k, "<redacted>")
				}
			}
			return vs.Encode()
		}
	}
	// Format 2 keeps a plain text body that holds the run's token (a local app's answer), through
	// the import's text scrub; any other, a form-looking one that didn't parse, or one with a NUL, still goes.
	if s.v2 && s.token != "" && strings.Contains(string(b), s.token) && !looksLikeForm(text) && bytes.IndexByte(b, 0) < 0 &&
		(contentType == "" || strings.HasPrefix(strings.ToLower(contentType), "text/")) {
		return s.scrub(string(b))
	}
	return ""
}

func looksLikeForm(s string) bool {
	return strings.Contains(s, "=") && !strings.ContainsAny(s, " \n{}<>")
}

func (s importScrub) scrubJSON(v any) any {
	switch x := v.(type) {
	case map[string]any:
		for k, c := range x {
			if (s.placed("body:"+k) || isSecretKey(k)) && c != nil {
				x[k] = "<redacted>"
				continue
			}
			x[k] = s.scrubJSON(c)
		}
	case []any:
		for i := range x {
			x[i] = s.scrubJSON(x[i])
		}
	}
	return v
}

// credentialFile is whether a file's name says it holds credentials: never imported, whatever
// its content.
func credentialFile(name string) bool {
	n := strings.ToLower(name)
	if n == ".env" || strings.HasPrefix(n, ".env.") || strings.HasSuffix(n, ".env") {
		return true
	}
	for _, x := range []string{".npmrc", ".netrc", ".pypirc", ".git-credentials", ".dockercfg", "credentials", "credentials.json", "id_rsa", "id_ed25519"} {
		if n == x {
			return true
		}
	}
	for _, ext := range []string{".pem", ".key", ".p12", ".pfx", ".jks", ".keystore"} {
		if strings.HasSuffix(n, ext) {
			return true
		}
	}
	return false
}
