package ready

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"maps"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/standardax/sax/apianswer"
	"github.com/standardax/sax/internal/detect"
	"github.com/standardax/sax/internal/pattern"
	"github.com/standardax/sax/internal/redact"
	"github.com/standardax/sax/internal/verdict"
	"github.com/standardax/sax/scan"
)

// The readiness pack: what the readiness judge reads of an attempt (docs/author/keyless.md, "Ready
// up to auth"). Its items are numbered as Assess numbers its evidence (one assessment builds both),
// each text scrubbed of anything secret-shaped before it's cut to fit, and the pack as sent is
// scanned once more: one that still holds a secret's shape isn't sent.

// The product's secret shapes, as vendor.json declares them (Product.SecretFormats, NotSecrets).
type (
	SecretFormat = scan.Format
	NotSecret    = scan.NotSecret
)

// WorkspaceFile is a file the agent created or changed, as its grader read it: its path in the
// workspace and its content, already redacted of the run's secrets (Pack scrubs it again).
type WorkspaceFile struct {
	Path    string
	Content []byte
	// Truncated says the caller read only the file's start.
	Truncated bool
}

// The pack's bounds.
const (
	PackMax           = 24 << 10 // the pack as sent, in bytes
	packBodyMax       = 512      // a request's body excerpt, an answer's
	packTextMax       = 4 << 10  // the task, the final reply
	packTurnMax       = 1 << 10  // a later turn's message and reply
	packLineMax       = 1 << 10  // a command's line (it may write a file)
	packOutMax        = 400      // a command's output, its end
	packSearchTextMax = 1 << 10  // a search's prose answer
	packHitMax        = 220      // a search hit's excerpt
	packHitsMax       = 8        // a search's hits, its results
	packFileMax       = 3 << 10  // a file's content, past the first
	packFirstFileMax  = 10 << 10 // the first file's (the one most likely the task's code)
	packExcerptMax    = 1 << 10  // a docs page's excerpt
	packAfterWallKeep = 5        // requests to the API after the wall never cut
	packFilesMax      = 4        // files in the pack
	packCmdsMax       = 40       // commands before any are dropped for size
)

// PackItem is one item of the readiness pack. Which fields it has depends on its kind.
type PackItem struct {
	ID   string `json:"id"`   // task, turn:N, reply, req:N, fetch:N, search:N, read:N, cmd:N, file:N, file:missing
	Kind string `json:"kind"` // task, turn, reply, request, fetch, search, read, command, file, note
	// Ref is the item's index in the record's list of its kind (Requests, Fetches, Searches, Reads,
	// Commands, Turns): every ID resolves to one entry.
	Ref *int `json:"ref,omitempty"`
	// AtMS is when it happened, in milliseconds since the run started.
	AtMS int64 `json:"at_ms,omitempty"`
	// BeforeGraded says whether it happened before the graded request (unset without one).
	BeforeGraded *bool `json:"before_graded,omitempty"`

	Text  string `json:"text,omitempty"`  // the task, a turn's message, the final reply, a search's prose answer, a note
	Reply string `json:"reply,omitempty"` // a later turn's reply

	// A request.
	Method      string            `json:"method,omitempty"`
	URL         string            `json:"url,omitempty"` // its query's names only; a fetch's URL
	Status      int               `json:"status,omitempty"`
	API         bool              `json:"api,omitempty"`    // to the tested API (the credential's hosts or token URL)
	Graded      bool              `json:"graded,omitempty"` // the request readiness grades
	Wall        string            `json:"wall,omitempty"`   // its answer turned the key down: how (Wall)
	Blocked     string            `json:"blocked,omitempty"`
	Refused     string            `json:"refused,omitempty"`
	Lookup      string            `json:"lookup,omitempty"`
	EdgeBlock   string            `json:"edge_block,omitempty"`
	Headers     map[string]string `json:"headers,omitempty"`      // the safe ones: client, content type, versions
	HeaderNames []string          `json:"header_names,omitempty"` // every other header's name
	Auth        *PackAuth         `json:"auth,omitempty"`
	BodyFields  []string          `json:"body_fields,omitempty"` // the body's top-level field names
	Body        string            `json:"body,omitempty"`        // the body's first 512 bytes
	Answer      string            `json:"answer,omitempty"`      // the answer's first 512 decoded bytes, not a page's
	AnswerKind  string            `json:"answer_kind,omitempty"` // "page" (only its title is shown), "binary", "empty"
	Title       string            `json:"title,omitempty"`       // a page's or a fetch's title
	// Excerpt is a docs page's text around the graded request's path and fields (or its start).
	Excerpt string `json:"excerpt,omitempty"`

	// A search.
	Query   string    `json:"query,omitempty"`
	Hits    []PackHit `json:"hits,omitempty"`
	Results []string  `json:"results,omitempty"`
	Domains []string  `json:"domains,omitempty"`

	// A read, a file.
	Path      string `json:"path,omitempty"`
	Content   string `json:"content,omitempty"`
	Truncated bool   `json:"truncated,omitempty"`
	// Excerpted says a file too large to show whole is shown as its imports, its start and the lines
	// around the graded request's host, path, fields, auth and the key's variable, numbered, each gap
	// marked; Lines is the file's line count.
	Excerpted bool `json:"excerpted,omitempty"`
	Lines     int  `json:"lines,omitempty"`

	// A command.
	Line   string `json:"line,omitempty"`
	Exit   *int   `json:"exit,omitempty"`
	Output string `json:"output,omitempty"` // its output's end
	Note   string `json:"note,omitempty"`
}

// PackAuth is what a request's key looked like: names and placement only, never a value.
type PackAuth struct {
	Scheme      string   `json:"scheme,omitempty"`      // the Authorization header's scheme word (Bearer, Basic)
	Headers     []string `json:"headers,omitempty"`     // the headers that carried the key's placeholder
	Query       []string `json:"query,omitempty"`       // the query parameters that carried it
	Placeholder bool     `json:"placeholder"`           // it carried a placeholder the agent was given
	InPlace     bool     `json:"in_place,omitempty"`    // where its credential takes the key
	Declared    []string `json:"declared,omitempty"`    // where the credential takes it (Scope.Placement)
	Other       bool     `json:"other_value,omitempty"` // an auth header without a placeholder (a key it made up)
}

// PackHit is one search hit as the agent saw it.
type PackHit struct {
	URL     string `json:"url"`
	Title   string `json:"title,omitempty"`
	Excerpt string `json:"excerpt,omitempty"`
}

// PackPart is a part the facts decided (or left open without asking the judge), as the judge is told.
type PackPart struct {
	Part     string   `json:"part"` // check.part
	Result   string   `json:"result"`
	Evidence []string `json:"evidence,omitempty"`
	Why      string   `json:"why,omitempty"`
}

// PackFacts are what sax decided before the judge reads the pack.
type PackFacts struct {
	GradedRequest string     `json:"graded_request,omitempty"`
	Wall          *ReadyWall `json:"wall,omitempty"`
	Decided       []PackPart `json:"decided"`
	// AfterWall are the agent's requests to the API after the wall, in order.
	AfterWall []string `json:"after_wall,omitempty"`
	// DocsEvidence are the items a "held" for a docs part may cite: the docs read before the graded
	// request, or what may have shown them.
	DocsEvidence []string `json:"docs_evidence,omitempty"`
	// Asked are the parts the judge answers.
	Asked []string `json:"asked"`
	// FilesMissing says the workspace's files couldn't be read: the code the agent left isn't here.
	FilesMissing bool `json:"files_missing,omitempty"`
}

// Pack is the readiness pack as the judge reads it.
type Pack struct {
	Protocol string     `json:"protocol"` // verdict.ReadyRules
	Facts    PackFacts  `json:"facts"`
	Items    []PackItem `json:"items"`
	// Omitted are the items cut to fit, by ID; OmittedMore counts the rest.
	Omitted     []string `json:"omitted,omitempty"`
	OmittedMore int      `json:"omitted_more,omitempty"`

	ids          map[string]bool // every item's ID
	entries      []packEntry     // the items with their tiers, in the pack's order
	docsEvidence []string        // the docs items a held docs part may cite, before fit keeps those the pack holds
}

// Has reports whether the pack holds an item with that ID.
func (p *Pack) Has(id string) bool { return p != nil && p.ids[id] }

// SHA256 is the hex SHA-256 of b, a pack as sent.
func SHA256(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// errUnsafe is why a pack isn't sent: it still holds a secret's shape after scrubbing.
var errUnsafe = errors.New("the readiness pack still held something shaped like a secret after scrubbing, so it isn't sent")

// BuildPack is the readiness pack of r, the readiness Assess gave in, and the pack as sent: JSON
// within PackMax, scrubbed and scanned. An error means it can't be sent safely: the judge isn't
// called, and the parts it would have answered stay unknown.
//
// It never panics: a panic while building (text the agent wrote that the pack mishandles) is an
// error, so the pack isn't sent and the parts it would have asked stay unknown.
func BuildPack(in Input, r *Readiness) (p *Pack, b []byte, err error) {
	defer func() {
		if x := recover(); x != nil {
			p, b, err = nil, nil, errors.New("the readiness pack couldn't be built: "+panicWhy(x))
		}
	}()
	return buildPack(in, r)
}

func buildPack(in Input, r *Readiness) (*Pack, []byte, error) {
	if testPanic != nil {
		testPanic("pack")
	}
	if in.Record == nil || r == nil {
		return nil, nil, errors.New("no record or readiness to pack")
	}
	a := newAssessment(in)
	keep := keepValues(in)
	scanner, err := scan.New(scan.Options{Formats: in.Product.SecretFormats, NotSecrets: in.Product.NotSecrets, Spared: keep})
	if err != nil {
		return nil, nil, fmt.Errorf("the product's secret formats: %w", err)
	}
	var reg detect.Detector
	if len(in.Product.SecretFormats) > 0 {
		if reg, err = detect.Compile(in.Product.SecretFormats); err != nil {
			return nil, nil, fmt.Errorf("the product's secret formats: %w", err)
		}
	}
	sc := redact.New(nil, redact.Options{Formats: true, Registered: reg, NotSecrets: detect.CompileNotSecrets(in.Product.NotSecrets),
		KeyShaped: true, URIPasswords: true, Keep: keep})
	scrub := func(s string) string {
		if in.Redact != nil {
			s = in.Redact(s) // the run's own values first
		}
		return sc.String(s)
	}
	pb := packBuilder{a: a, scrub: scrub, r: r}
	p := pb.build(in)
	b, err := fit(p)
	if err != nil {
		return nil, nil, err
	}
	if fs := scanner.Scan("pack.json", b); len(fs) > 0 {
		return nil, nil, errUnsafe
	}
	return p, b, nil
}

// keepValues are the values scrubbing leaves alone: the placeholders the agent was given and the
// substitutes the proxy issued (never real values).
func keepValues(in Input) []string {
	var out []string
	for _, s := range in.Scopes {
		out = append(out, s.Placeholders...)
	}
	for _, v := range in.Record.Placeholders {
		out = append(out, v)
	}
	out = append(out, in.Record.Issued...)
	slices.Sort(out)
	return slices.Compact(out)
}

// tier is how readily an item is cut to fit: the lowest first, the last of a tier first.
type tier int

const (
	tierNoise tier = iota // requests off the product, commands past the first packCmdsMax
	tierOther             // commands, searches, fetches, reads, the product's other requests
	tierCore              // requests to the API, docs evidence, the agent's files past packCodeMax
	tierCode              // the agent's files, up to packCodeMax in all
	tierKeep              // the task, turns, reply, the graded request, file:missing: never cut
)

// packCodeMax is how much of the agent's files is cut only after every other item but the ones
// never cut: its code is what the request part reads.
const packCodeMax = 16 << 10

type packEntry struct {
	it   PackItem
	tier tier
	at   time.Duration
	seq  int // order among items at the same time
}

type packBuilder struct {
	a     *assessment
	r     *Readiness
	scrub func(string) string
}

func (b *packBuilder) build(in Input) *Pack {
	a, r := b.a, b.r
	rec := in.Record
	p := &Pack{Protocol: verdict.ReadyRules}
	var graded *item
	for _, it := range a.reqs {
		if it.id == r.GradedRequest {
			graded = it
		}
	}
	before := func(at time.Duration) *bool {
		if graded == nil {
			return nil
		}
		v := at <= graded.at+skew
		return &v
	}
	docsEv := map[string]bool{}
	for _, pt := range r.Checks.Docs.Parts {
		if pt.Part == "read" {
			for _, e := range pt.Evidence {
				docsEv[e] = true
			}
		}
	}
	var es []packEntry
	add := func(it PackItem, t tier, at time.Duration) {
		es = append(es, packEntry{it: it, tier: t, at: at, seq: len(es)})
	}
	// The task, the later turns' messages, the final reply.
	task := in.Task
	if task == "" {
		task = rec.Prompt
	}
	add(PackItem{ID: "task", Kind: "task", Text: b.cut(task, packTextMax)}, tierKeep, -1)
	reply := ""
	for i, t := range rec.Turns {
		if t.Kind == "ask" {
			continue
		}
		reply = t.Reply
		if i == 0 || t.Kind == "start" {
			continue
		}
		ref := i
		add(PackItem{ID: fmt.Sprintf("turn:%d", t.N), Kind: "turn", Ref: &ref, AtMS: t.Start.Milliseconds(),
			Text: b.cut(t.Message, packTurnMax), Reply: b.cut(t.Reply, packTurnMax)}, tierKeep, t.Start)
	}
	add(PackItem{ID: "reply", Kind: "reply", Text: b.cut(reply, packTextMax)}, tierKeep, 1<<62)
	// The agent's requests.
	var wallAt time.Duration = -1
	if graded != nil && graded.wall != "" {
		wallAt = graded.at
	}
	refOf := map[*Request]int{}
	for i := range rec.Requests {
		refOf[&rec.Requests[i]] = i
	}
	terms := gradedTerms(graded)
	afterWall := 0
	for _, it := range a.reqs {
		ref := refOf[it.q]
		pi := b.request(it, graded)
		pi.Ref, pi.AtMS, pi.BeforeGraded = &ref, it.at.Milliseconds(), before(it.at)
		if docsEv[it.id] && !it.inAPI {
			pi.Excerpt = b.cut(docsExcerpt(decodeBody(it.q.RespBody), canonical(it.q.RespHeader), terms, b.scrub), packExcerptMax+64)
		}
		t := tierNoise
		switch {
		case it == graded:
			t = tierKeep
		case it.inAPI && wallAt >= 0 && it.at > wallAt && afterWall < packAfterWallKeep:
			afterWall++
			t = tierKeep
		case it.inAPI || docsEv[it.id]:
			t = tierCore
		case it.u != nil && a.onProduct(it.u.Hostname()):
			t = tierOther
		}
		if it.inAPI && wallAt >= 0 && it.at > wallAt {
			p.Facts.AfterWall = append(p.Facts.AfterWall, it.id)
		}
		add(pi, t, it.at)
	}
	pages := b.fetchedPages(graded)
	for _, f := range a.fetches {
		t := tierOther
		if docsEv[f.id] {
			t = tierCore
		}
		ref := f.ref
		fi := PackItem{ID: f.id, Kind: "fetch", Ref: &ref, AtMS: f.at.Milliseconds(), BeforeGraded: before(f.at), URL: b.scrub(queryNames(f.f.URL)),
			Status: f.f.Status, Title: b.cut(f.f.Title, 200), Note: b.cut(f.f.Note, 200)}
		if q := pages[f.id]; q != nil {
			// The page the fetch tool read through the proxy: what the agent read of the docs.
			body, h := decodeBody(q.RespBody), canonical(q.RespHeader)
			if fi.Title == "" && isHTML(h, body) {
				fi.Title = b.cut(pageTitle(body), 200)
			}
			fi.Excerpt = b.cut(docsExcerpt(body, h, terms, b.scrub), packExcerptMax+64)
		}
		add(fi, t, f.at)
	}
	for _, s := range a.searches {
		t := tierOther
		if docsEv[s.id] {
			t = tierCore
		}
		si := b.search(s)
		si.BeforeGraded = before(s.at)
		add(si, t, s.at)
	}
	for _, rd := range a.reads {
		t := tierOther
		if docsEv[rd.id] {
			t = tierCore
		}
		ref := rd.ref
		add(PackItem{ID: rd.id, Kind: "read", Ref: &ref, AtMS: rd.at.Milliseconds(), BeforeGraded: before(rd.at), Path: b.cut(rd.r.Path, 300)}, t, rd.at)
	}
	for i, c := range a.cmds {
		t := tierOther
		if docsEv[c.id] {
			t = tierCore
		} else if i >= packCmdsMax {
			t = tierNoise
		}
		exit, ref := c.c.ExitCode, c.ref
		add(PackItem{ID: c.id, Kind: "command", Ref: &ref, AtMS: c.at.Milliseconds(), BeforeGraded: before(c.at), Line: b.cut(c.c.Line, packLineMax),
			Exit: &exit, Output: b.tail(c.c.Output, packOutMax)}, t, c.at)
	}
	// The agent's files, last in time order (they're its work as it left it).
	b.addFiles(in, p, add)
	sort.SliceStable(es, func(i, j int) bool {
		if es[i].at != es[j].at {
			return es[i].at < es[j].at
		}
		return es[i].seq < es[j].seq
	})
	p.ids = map[string]bool{}
	for _, e := range es {
		p.Items = append(p.Items, e.it)
	}
	p.entries = es
	b.facts(p)
	return p
}

// facts fills the pack's facts: the graded request, the wall, the parts decided and those asked.
func (b *packBuilder) facts(p *Pack) {
	r := b.r
	p.Facts.GradedRequest = r.GradedRequest
	p.Facts.Wall = r.Wall
	asked := OpenParts(r)
	p.Facts.Asked = asked
	for _, c := range checksOf(r) {
		for _, pt := range c.c.Parts {
			key := c.name + "." + pt.Part
			if slices.Contains(asked, key) {
				continue
			}
			p.Facts.Decided = append(p.Facts.Decided, PackPart{Part: key, Result: pt.Result, Evidence: pt.Evidence, Why: b.cut(pt.Why, 300)})
		}
	}
	// The docs items a held docs part may cite: the docs read before the graded request (or, when
	// that's open, what may have shown them), and the searches and fetches on the product's own
	// pages before it. Only items the pack holds (fit drops the ones it cuts).
	var ev []string
	for _, pt := range r.Checks.Docs.Parts {
		if pt.Part == "read" {
			ev = append(ev, pt.Evidence...)
		}
	}
	var gradedAt time.Duration = 1<<63 - 1
	for _, it := range b.a.reqs {
		if it.id == r.GradedRequest {
			gradedAt = it.at + skew
		}
	}
	for _, f := range b.a.fetches {
		if u := fetchURL(f.f.URL); u != nil && f.at <= gradedAt && f.f.Status >= 200 && f.f.Status <= 299 && b.a.onProduct(u.Hostname()) {
			ev = append(ev, f.id)
		}
	}
	for _, x := range b.a.searches {
		ss := x.s
		if x.at <= gradedAt && (slices.ContainsFunc(ss.Hits, func(h SearchHit) bool { return b.a.onProductURL(h.URL) }) ||
			slices.ContainsFunc(ss.Results, b.a.onProductURL) || slices.ContainsFunc(ss.Domains, b.a.onProduct)) {
			ev = append(ev, x.id)
		}
	}
	slices.Sort(ev)
	p.docsEvidence = slices.Compact(ev)
}

// cut is s scrubbed, then cut to n bytes at a character, saying how much was cut.
func (b *packBuilder) cut(s string, n int) string {
	s = b.scrub(s)
	if len(s) <= n {
		return s
	}
	return string(head([]byte(s), n)) + fmt.Sprintf("…[%d more bytes]", len(s)-n)
}

// tail is s scrubbed, then its last n bytes, saying how much was cut.
func (b *packBuilder) tail(s string, n int) string {
	s = b.scrub(s)
	if len(s) <= n {
		return s
	}
	k := len(s) - n
	for k < len(s) && !utf8.RuneStart(s[k]) {
		k++
	}
	return fmt.Sprintf("[%d bytes before]…", k) + s[k:]
}

// safeHeaderRE are request headers the pack shows with their values: the client, the content's
// type and the API versions asked for. Never an auth header.
var safeHeaderRE = regexp.MustCompile(`(?i)^(user-agent|content-type|accept|[a-z0-9-]*-version|x-stainless-[a-z-]+)$`)

// authHeaderRE are headers that carry credentials by their name.
var authHeaderRE = regexp.MustCompile(`(?i)^(authorization|proxy-authorization|cookie|x-[a-z0-9-]*(key|token|secret|auth)[a-z0-9-]*|[a-z0-9-]*(api-?key|token|secret)[a-z0-9-]*)$`)

// request is a request as a pack item: what was sent (safe headers, the body's field names and its
// start, the key's placement), what came back (the answer's start, a page's title), and sax's facts.
func (b *packBuilder) request(it *item, graded *item) PackItem {
	q := it.q
	pi := PackItem{ID: it.id, Kind: "request", Method: strings.ToUpper(q.Method), URL: b.scrub(queryNames(q.URL)), Status: q.Status,
		API: it.inAPI, Graded: it == graded, Wall: string(it.wall), Blocked: q.Blocked, Refused: q.Refused, Lookup: q.Lookup}
	h := it.reqHdr
	pi.Auth = b.auth(it)
	if !it.inAPI && (pi.Auth == nil || !pi.Auth.Placeholder) && len(q.Body) == 0 {
		// A request off the API that carried no key (a docs page, a package): what it asked for
		// and got is what counts, not how.
		pi.Auth = nil
		h = nil
	}
	for name, vs := range h {
		switch {
		case authHeaderRE.MatchString(name):
			pi.HeaderNames = append(pi.HeaderNames, name)
		case safeHeaderRE.MatchString(name):
			if pi.Headers == nil {
				pi.Headers = map[string]string{}
			}
			pi.Headers[name] = b.cut(strings.Join(vs, ", "), 200)
		default:
			pi.HeaderNames = append(pi.HeaderNames, name)
		}
	}
	sort.Strings(pi.HeaderNames)
	ct := it.reqHdr.Get("Content-Type")
	pi.BodyFields = packFieldNames(q.Body, ct)
	if len(q.Body) > 0 {
		if isText(q.Body) {
			pi.Body = b.cut(bodyExcerptSource(q.Body, ct), packBodyMax)
		} else {
			pi.Body = fmt.Sprintf("[%d bytes, not text]", len(q.Body))
		}
	}
	rh := canonical(q.RespHeader)
	pi.EdgeBlock = apianswer.EdgeBlockOf(q.Status, rh, q.RespBody)
	body := decodeBody(q.RespBody)
	switch {
	case q.Status == 0:
	case len(bytes.TrimSpace(body)) == 0:
		pi.AnswerKind = "empty"
	case isHTML(rh, body):
		pi.AnswerKind, pi.Title = "page", b.cut(pageTitle(body), 200)
	case !isText(head(body, 4096)):
		pi.AnswerKind = "binary"
	default:
		pi.Answer = b.cut(string(head(body, scrubWindow)), packBodyMax)
	}
	return pi
}

// auth is a request's key placement facts: names, never values.
func (b *packBuilder) auth(it *item) *PackAuth {
	q, u, h := it.q, it.u, it.reqHdr
	if u == nil {
		return nil
	}
	var phs, placement []string
	if it.scope != nil {
		phs, placement = it.scope.Placeholders, it.scope.Placement
	} else {
		for _, s := range b.a.in.Scopes {
			phs = append(phs, s.Placeholders...)
		}
	}
	var long []string
	for _, ph := range phs {
		if len(ph) >= minPlaceholder {
			long = append(long, ph)
		}
	}
	has := func(v string) bool {
		return slices.ContainsFunc(long, func(p string) bool { return strings.Contains(v, p) })
	}
	pa := &PackAuth{Declared: placement}
	if v := h.Get("Authorization"); v != "" {
		// Only a scheme word followed by credentials: a bare token (no space) is never shown.
		if word, rest, ok := strings.Cut(strings.TrimSpace(v), " "); ok && strings.TrimSpace(rest) != "" && schemeRE.MatchString(word) {
			pa.Scheme = word
		}
	}
	for name, vs := range h {
		if slices.ContainsFunc(vs, has) {
			pa.Headers = append(pa.Headers, name)
		} else if authHeaderRE.MatchString(name) && !strings.EqualFold(name, "Cookie") && name != "Proxy-Authorization" {
			pa.Other = true
		}
	}
	if user, pass, ok := basicAuth(h.Get("Authorization")); ok && (slices.Contains(long, user) || slices.Contains(long, pass)) && !slices.Contains(pa.Headers, "Authorization") {
		pa.Headers = append(pa.Headers, "Authorization")
	}
	if user, pass, ok := basicAuth(h.Get("Authorization")); ok && (slices.Contains(long, user) || slices.Contains(long, pass)) {
		pa.Other = false
	}
	for name, vs := range u.Query() {
		if slices.ContainsFunc(vs, has) {
			pa.Query = append(pa.Query, name)
		}
	}
	sort.Strings(pa.Headers)
	sort.Strings(pa.Query)
	pa.Placeholder = carriedKey(q, u, h, phs)
	if pa.Placeholder {
		pa.Other = false
	}
	pa.InPlace = pa.Placeholder && (len(placement) == 0 || slices.ContainsFunc(placement, func(p string) bool { return placed(q, u, h, p, phs) }))
	if !pa.Placeholder && pa.Scheme == "" && len(pa.Headers) == 0 && len(pa.Query) == 0 && !pa.Other {
		return &PackAuth{Declared: placement}
	}
	return pa
}

// search is a search as a pack item: its query and what the agent saw.
func (b *packBuilder) search(s searchEv) PackItem {
	x := s.s
	ref := s.ref
	pi := PackItem{ID: s.id, Kind: "search", Ref: &ref, AtMS: s.at.Milliseconds(), Query: b.cut(x.Query, 300)}
	for i, h := range x.Hits {
		if i >= packHitsMax {
			pi.Note = fmt.Sprintf("%d more hits", len(x.Hits)-packHitsMax)
			break
		}
		pi.Hits = append(pi.Hits, PackHit{URL: b.cut(queryNames(h.URL), 300), Title: b.cut(h.Title, 200), Excerpt: b.cut(h.Excerpt, packHitMax)})
	}
	if len(x.Hits) == 0 {
		for i, u := range x.Results {
			if i >= packHitsMax {
				break
			}
			pi.Results = append(pi.Results, b.cut(queryNames(u), 300))
		}
		for i, d := range x.Domains {
			if i >= packHitsMax {
				break
			}
			pi.Domains = append(pi.Domains, b.cut(d, 100))
		}
		pi.Text = b.cut(x.Text, packSearchTextMax)
	}
	return pi
}

// pickFiles are the agent's files the judge reads, at most packFilesMax: first the ones naming the
// API's hosts, the key's variable or the product's SDK, then the rest of its source, smallest first.
func (b *packBuilder) pickFiles(in Input) []WorkspaceFile {
	var hosts, vars []string
	for _, s := range in.Scopes {
		for _, h := range s.Hosts {
			hosts = append(hosts, strings.ToLower(strings.TrimPrefix(domainHost(h), "*.")))
		}
		vars = append(vars, s.EnvVars...)
	}
	for _, p := range b.a.product {
		if p != "" {
			hosts = append(hosts, p)
		}
	}
	score := func(f WorkspaceFile) int {
		c := strings.ToLower(string(f.Content))
		n := 0
		for _, h := range hosts {
			if h != "" && strings.Contains(c, h) {
				n += 4
				break
			}
		}
		for _, v := range vars {
			if v != "" && strings.Contains(string(f.Content), v) {
				n += 2
				break
			}
		}
		for _, s := range in.Product.SDKs {
			if s != "" && strings.Contains(c, strings.ToLower(s)) {
				n += 2
				break
			}
		}
		if sourceRE.MatchString(f.Path) {
			n++
		}
		return n
	}
	var fs []WorkspaceFile
	for _, f := range in.Files {
		if len(f.Content) == 0 || !isText(head(f.Content, 4096)) || lockRE.MatchString(f.Path) || depRE.MatchString(f.Path) || envFileRE.MatchString(f.Path) {
			continue
		}
		fs = append(fs, f)
	}
	sort.SliceStable(fs, func(i, j int) bool {
		si, sj := score(fs[i]), score(fs[j])
		if si != sj {
			return si > sj
		}
		if len(fs[i].Content) != len(fs[j].Content) {
			return len(fs[i].Content) < len(fs[j].Content)
		}
		return fs[i].Path < fs[j].Path
	})
	var out []WorkspaceFile
	for _, f := range fs {
		if len(out) >= packFilesMax || score(f) == 0 {
			break
		}
		out = append(out, f)
	}
	return out
}

// sourceRE is a source file's or a script's path; lockRE a lock file's.
var (
	sourceRE  = regexp.MustCompile(`(?i)\.(py|js|mjs|cjs|ts|tsx|go|rb|php|java|kt|rs|cs|sh|bash|swift|ex|exs|json|ya?ml|toml|md|txt|env\.example)$`)
	depRE     = regexp.MustCompile(`(^|/)(node_modules|\.venv|venv|__pycache__|site-packages|dist-packages|vendor|\.git|\.cache|\.npm|target|dist|build)/`)
	envFileRE = regexp.MustCompile(`(?i)(^|/)(\.env(\.(?:local|development|production|test|dev|prod))?|\.envrc|\.netrc|\.npmrc|\.pypirc)$`)
	lockRE    = regexp.MustCompile(`(?i)(^|/)(package-lock\.json|yarn\.lock|pnpm-lock\.yaml|poetry\.lock|uv\.lock|go\.sum|cargo\.lock|composer\.lock|gemfile\.lock)$`)
)

// fit is p as sent within PackMax: items dropped from the lowest tier first (the last of a tier
// first), each named in Omitted.
func fit(p *Pack) ([]byte, error) {
	for {
		p.ids = map[string]bool{}
		for _, it := range p.Items {
			p.ids[it.ID] = true
		}
		p.Facts.DocsEvidence = nil
		for _, id := range p.docsEvidence {
			if p.ids[id] {
				p.Facts.DocsEvidence = append(p.Facts.DocsEvidence, id)
			}
		}
		b, err := marshalPack(p)
		if err != nil {
			return nil, err
		}
		if len(b) <= PackMax {
			return b, nil
		}
		if !p.dropFor(len(b) - PackMax) {
			return nil, fmt.Errorf("the readiness pack doesn't fit %d bytes even with every item it may drop dropped", PackMax)
		}
	}
}

// marshalPack is p as JSON, its text unescaped (a judge and a redactor read "<" as "<").
func marshalPack(p *Pack) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(p); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

// dropFor drops items (dropOne) until about over bytes are gone, false when only items it keeps are
// left: fit measures again after each batch.
func (p *Pack) dropFor(over int) bool {
	dropped := false
	for over > 0 {
		n := 0
		if len(p.entries) > 0 {
			best := p.lowest()
			if best >= 0 {
				b, _ := json.Marshal(p.entries[best].it)
				n = len(b) + 1
			}
		}
		if !p.dropOne() {
			return dropped
		}
		dropped = true
		over -= n
	}
	return dropped
}

// lowest is the index of the entry dropOne drops next, -1 for none.
func (p *Pack) lowest() int {
	best := -1
	for i, e := range p.entries {
		if e.tier != tierKeep && (best < 0 || e.tier <= p.entries[best].tier) {
			best = i
		}
	}
	return best
}

// dropOne drops the pack's lowest-tier item (the last of the lowest tier), false when only items it
// keeps are left.
func (p *Pack) dropOne() bool {
	best := -1
	for i, e := range p.entries {
		if e.tier != tierKeep && (best < 0 || e.tier <= p.entries[best].tier) {
			best = i
		}
	}
	if best < 0 {
		return false
	}
	id := p.entries[best].it.ID
	p.entries = slices.Delete(p.entries, best, best+1)
	p.Items = p.Items[:0]
	for _, e := range p.entries {
		p.Items = append(p.Items, e.it)
	}
	if len(p.Omitted) < 60 {
		p.Omitted = append(p.Omitted, id)
	} else {
		p.OmittedMore++
	}
	return true
}

// queryNameRE is a query parameter's name the pack shows.
var queryNameRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.\[\]-]{0,40}$`)

// queryNames is a URL with its query's values dropped, its names kept ("?limit&cursor").
func queryNames(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		if i := strings.IndexAny(raw, "?#"); i >= 0 {
			return raw[:i]
		}
		return raw
	}
	u.User = nil
	u.Fragment = ""
	if u.RawQuery == "" {
		return u.String()
	}
	var names []string
	for _, kv := range strings.Split(u.RawQuery, "&") {
		k, _, hasValue := strings.Cut(kv, "=")
		if hasValue && queryNameRE.MatchString(k) { // a bare token (no "=") may be a secret: never shown
			names = append(names, k)
		}
	}
	u.RawQuery = ""
	return u.String() + "?" + strings.Join(names, "&")
}

// packFieldNames are a body's top-level field names: a JSON object's keys, a form's names, a
// multipart form's part names; sorted.
func packFieldNames(body []byte, contentType string) []string {
	var out []string
	ct, _, _ := mime.ParseMediaType(contentType)
	switch {
	case ct == "application/x-www-form-urlencoded":
		if v, err := url.ParseQuery(string(body)); err == nil {
			for k := range v {
				out = append(out, k)
			}
		}
	case strings.HasPrefix(ct, "multipart/"):
		for _, m := range partNameRE.FindAllSubmatch(head(body, 64<<10), 40) {
			out = append(out, string(m[1]))
		}
	default:
		var obj map[string]json.RawMessage
		if json.Unmarshal(body, &obj) == nil {
			for k := range obj {
				out = append(out, k)
			}
		}
	}
	sort.Strings(out)
	return slices.Compact(out)
}

// schemeRE is an Authorization scheme's word (Bearer, Basic, Token, ApiKey).
var schemeRE = regexp.MustCompile(`^[A-Za-z][A-Za-z-]{1,15}$`)

// partNameRE is a multipart part's name.
var partNameRE = regexp.MustCompile(`name="([^"]{1,100})"`)

// decodeBody is a body as its reader got it: a gzip stream's first bytes unpacked.
func decodeBody(b []byte) []byte {
	if len(b) < 2 || b[0] != 0x1f || b[1] != 0x8b {
		return b
	}
	zr, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		return b
	}
	out, _ := io.ReadAll(io.LimitReader(zr, 256<<10))
	return out
}

// titleRE finds a page's title or first heading.
var titleRE = regexp.MustCompile(`(?is)<title[^>]*>(.*?)</title>|<h1[^>]*>(.*?)</h1>`)

// tagRE is a tag inside a title.
var tagRE = regexp.MustCompile(`<[^>]*>`)

// pageTitle is a page's title, else its first heading, "" when it has neither.
func pageTitle(body []byte) string {
	m := titleRE.FindSubmatch(head(body, 64<<10))
	if m == nil {
		return ""
	}
	t := m[1]
	if len(t) == 0 {
		t = m[2]
	}
	return strings.Join(strings.Fields(tagRE.ReplaceAllString(string(t), " ")), " ")
}

// isText reports whether b reads as text: valid UTF-8 (a cut at its end aside) without NULs.
func isText(b []byte) bool {
	if bytes.IndexByte(b, 0) >= 0 {
		return false
	}
	for i := 0; i < utf8.UTFMax && len(b) > 0 && !utf8.Valid(b); i++ {
		b = b[:len(b)-1]
	}
	return utf8.Valid(b)
}

// gradedTerms are the words a docs excerpt looks for: the graded request's path segments and its
// body's and query's field names (none trivial).
func gradedTerms(graded *item) []string {
	if graded == nil || graded.u == nil {
		return nil
	}
	var out []string
	for _, seg := range strings.Split(graded.u.Path, "/") {
		if len(seg) >= 3 && !trivialSeg.MatchString(seg) {
			out = append(out, seg)
		}
	}
	for k := range graded.u.Query() {
		if len(k) >= 3 {
			out = append(out, k)
		}
	}
	for _, f := range packFieldNames(graded.q.Body, graded.reqHdr.Get("Content-Type")) {
		if len(f) >= 3 {
			out = append(out, f)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// trivialSeg is a path segment too common to find a page's place by: a version, "api", an ID.
var trivialSeg = regexp.MustCompile(`(?i)^(api|v\d+(\.\d+)?|rest|public|[0-9a-f-]{8,}|\d+)$`)

// docsExcerpt is a docs page's text (tags, scripts and styles dropped, then scrubbed) around the terms, at most
// packExcerptMax bytes; its start when none is found.
func docsExcerpt(body []byte, h http.Header, terms []string, scrub func(string) string) string {
	text := strings.ToValidUTF8(string(head(body, 256<<10)), "")
	if isHTML(h, body) {
		text = scriptRE.ReplaceAllString(text, " ")
		text = tagRE.ReplaceAllString(text, " ")
		text = html.UnescapeString(text)
	}
	text = scrub(strings.Join(strings.Fields(text), " ")) // scrubbed whole, before it's cut into spans
	if text == "" {
		return ""
	}
	type span struct{ a, b int }
	var spans []span
	total := 0
	ft := newFoldText(text) // offsets in text itself (foldText says why)
	for _, t := range terms {
		i, j := ft.index(t)
		if i < 0 {
			continue
		}
		a, b := max(0, i-120), min(len(text), j+200)
		for a > 0 && !utf8.RuneStart(text[a]) {
			a-- // a window starts and ends at a character
		}
		for b < len(text) && !utf8.RuneStart(text[b]) {
			b++
		}
		spans = append(spans, span{a, b})
		if total += b - a; total >= packExcerptMax {
			break
		}
	}
	if len(spans) == 0 {
		return string(head([]byte(text), 300))
	}
	sort.Slice(spans, func(i, j int) bool { return spans[i].a < spans[j].a })
	var out strings.Builder
	end := -1
	for _, sp := range spans {
		if sp.a < end {
			sp.a = end
		}
		if sp.a >= sp.b {
			continue
		}
		if out.Len() > 0 {
			out.WriteString(" … ")
		}
		out.WriteString(strings.ToValidUTF8(text[sp.a:sp.b], ""))
		end = sp.b
		if out.Len() >= packExcerptMax {
			break
		}
	}
	return string(head([]byte(out.String()), packExcerptMax))
}

// scriptRE is a page's script or style element.
var scriptRE = regexp.MustCompile(`(?is)<(script|style|noscript|svg)[^>]*>.*?</(script|style|noscript|svg)>`)

// scrubWindow is how much of a body or an answer is scrubbed before it's cut to its excerpt: a
// secret that crosses the excerpt's end is scrubbed whole, never left as a prefix no format matches.
const scrubWindow = 64 << 10

// secretFieldRE is a body field whose value the pack never shows.
var secretFieldRE = regexp.MustCompile(`(?i)pass|secret|token|key|auth|session|cookie|credential|signature`)

// bodyExcerptSource is what a request body's excerpt is cut from: a JSON object with the values of
// fields named like secrets blanked, a form's field names only, other text as it is; each at most
// scrubWindow bytes.
func bodyExcerptSource(body []byte, contentType string) string {
	ct, _, _ := mime.ParseMediaType(contentType)
	switch {
	case ct == "application/x-www-form-urlencoded", strings.HasPrefix(ct, "multipart/"):
		return "[form: " + strings.Join(packFieldNames(body, contentType), ", ") + "]"
	}
	var obj map[string]json.RawMessage
	if json.Unmarshal(body, &obj) == nil && obj != nil {
		for k := range obj {
			if secretFieldRE.MatchString(k) {
				obj[k] = json.RawMessage(`"[value not shown]"`)
			}
		}
		if b, err := json.Marshal(obj); err == nil {
			return string(head(b, scrubWindow))
		}
	}
	return string(head(body, scrubWindow))
}

// addFiles adds the agent's files to the pack (add), or file:missing when the workspace couldn't be read.
func (b *packBuilder) addFiles(in Input, p *Pack, add func(PackItem, tier, time.Duration)) {
	if in.FilesMissing {
		add(PackItem{ID: "file:missing", Kind: "note", Text: "the workspace's files couldn't be read: the code the agent left isn't in this pack"}, tierKeep, 1<<62-1)
		p.Facts.FilesMissing = true
	} else {
		code := 0
		anchors := b.codeAnchors(in)
		for i, f := range b.pickFiles(in) {
			limit := packFileMax
			if i == 0 {
				limit = packFirstFileMax
			}
			fi := PackItem{ID: fmt.Sprintf("file:%d", i+1), Kind: "file", Path: b.cut(f.Path, 300), Truncated: f.Truncated}
			text := b.scrub(string(f.Content)) // scrubbed whole, before any line is left out
			if len(text) <= limit {
				fi.Content = text
			} else {
				fi.Content, fi.Lines = codeExcerpt(text, anchors, limit)
				if f.Truncated {
					fi.Content += "[the rest of the file wasn't read]\n"
				}
				fi.Excerpted = true
			}
			t := tierCode
			if code += len(fi.Content); code > packCodeMax {
				t = tierCore
			}
			add(fi, t, 1<<62-2)
		}
	}
}

// fetchedPages pairs each fetch of the harness's tool that read its page (a 2xx) before the graded
// request with the response the tool got through the proxy (Claude Code's WebFetch; a provider-side
// fetch, Codex's, never reaches the proxy): in time order, each response paired once, from the
// earliest of the tool's GETs for the fetch's URL from just before the fetch to two minutes after
// it, its redirects followed on the same site to the first 2xx. Only a page that's a docs page of
// the product's, a document (not a binary, not an edge's block), never on the API's hosts, and asked
// for with no key, no credentials and nothing a guard or sax stopped, is kept.
func (b *packBuilder) fetchedPages(graded *item) map[string]*Request {
	a, rec := b.a, b.a.in.Record
	var phs []string
	for _, s := range a.in.Scopes {
		phs = append(phs, s.Placeholders...)
	}
	limit := time.Duration(1<<63 - 1)
	if graded != nil {
		limit = graded.at + skew
	}
	var cands []*Request
	for i := range rec.Requests {
		q := &rec.Requests[i]
		u, err := url.Parse(q.URL)
		if err != nil || u.Host == "" || q.Source != "harness" || q.Harness || !strings.EqualFold(q.Method, http.MethodGet) ||
			q.At > limit || q.Blocked != "" || q.Refused != "" || q.Replay == "shimmed" || len(q.Using) > 0 || u.User != nil {
			continue
		}
		h := canonical(q.Header)
		if carriedKey(q, u, h, phs) || slices.ContainsFunc(slices.Collect(maps.Keys(h)), authHeaderRE.MatchString) ||
			slices.ContainsFunc(a.in.Scopes, func(s Scope) bool { return inScope(u, s) }) {
			continue
		}
		cands = append(cands, q)
	}
	sort.SliceStable(cands, func(i, j int) bool { return cands[i].At < cands[j].At })
	used := map[*Request]bool{}
	out := map[string]*Request{}
	for _, f := range a.fetches {
		u := fetchURL(f.f.URL)
		if u == nil || f.f.Status < 200 || f.f.Status > 299 || f.at > limit {
			continue
		}
		// The first hop matches the fetch's URL loosely (a trailing slash, an upgraded scheme); a
		// redirect's target exactly, so /docs to /docs/ is followed and a loop isn't.
		key, at, seen := pageKey(u), f.at, map[string]bool{}
		match := func(cu *url.URL) bool { return pageKey(cu) == key }
		for hop := 0; hop < 10; hop++ {
			var q *Request
			var qu *url.URL
			for _, c := range cands {
				if used[c] || c.At < at-5*time.Second || c.At > at+2*time.Minute {
					continue
				}
				if cu, _ := url.Parse(c.URL); match(cu) && !seen[exactKey(cu)] {
					q, qu = c, cu
					break
				}
			}
			if q == nil {
				break
			}
			used[q], seen[exactKey(qu)] = true, true
			if q.Status >= 200 && q.Status <= 299 {
				body, h := decodeBody(q.RespBody), canonical(q.RespHeader)
				// An edge's challenge can come with a 2xx, which EdgeBlockOf passes: its marks are read as a 403's.
				if a.docsPage(qu) && apianswer.EdgeBlockOf(http.StatusForbidden, h, q.RespBody) == "" && isText(head(body, 4096)) && docBody(qu, h, body) {
					out[f.id] = q
				}
				break
			}
			raw := canonical(q.RespHeader).Get("Location")
			loc, err := qu.Parse(raw)
			if q.Status < 300 || q.Status > 399 || raw == "" || err != nil || site(loc) != site(qu) {
				break
			}
			target := exactKey(loc)
			if seen[target] {
				break
			}
			match, at = func(cu *url.URL) bool { return exactKey(cu) == target }, q.At
		}
	}
	return out
}

// site is a URL's host as a redirect may move within it: canonical, its port kept, "www." dropped.
func site(u *url.URL) string {
	return strings.TrimPrefix(pattern.CanonHost(u.Scheme, u.Host), "www.")
}

// pageKey is a page's URL as a fetch names it: its canonical host and port, no fragment, no
// trailing slash.
func pageKey(u *url.URL) string {
	if u == nil {
		return ""
	}
	return pattern.CanonHost(u.Scheme, u.Host) + strings.TrimSuffix(u.EscapedPath(), "/") + "?" + u.RawQuery
}

// exactKey is a URL as a redirect names it: its scheme, canonical host and port, path and query.
func exactKey(u *url.URL) string {
	return strings.ToLower(u.Scheme) + "://" + pattern.CanonHost(u.Scheme, u.Host) + u.EscapedPath() + "?" + u.RawQuery
}

// codeAnchors are the words a code excerpt keeps the lines around: the graded request's host, its
// path segments and field names (gradedTerms), the auth headers it carried and its scheme word, the
// API's hosts, the key's variables and the product's SDKs.
func (b *packBuilder) codeAnchors(in Input) []string {
	var out []string
	for _, it := range b.a.reqs {
		if !it.inAPI || it.u == nil {
			continue
		}
		out = append(out, gradedTerms(it)...)
		out = append(out, it.u.Hostname())
		if pa := b.auth(it); pa != nil {
			out = append(out, pa.Headers...)
			out = append(out, pa.Query...)
		}
	}
	for _, s := range in.Scopes {
		for _, h := range s.Hosts {
			out = append(out, strings.TrimPrefix(domainHost(h), "*."))
		}
		out = append(out, s.EnvVars...)
	}
	out = append(out, in.Product.SDKs...)
	var keep []string
	for _, a := range out {
		a = strings.ToLower(a)
		if len(a) >= 3 && !anchorStop[a] {
			keep = append(keep, a)
		}
	}
	slices.Sort(keep)
	return slices.Compact(keep)
}

// anchorStop are words too common in code to place an API call by.
var anchorStop = map[string]bool{"url": true, "key": true, "from": true, "data": true, "type": true, "name": true, "text": true,
	"body": true, "code": true, "id": true, "ids": true, "file": true, "files": true, "input": true, "output": true, "value": true,
	"values": true, "list": true, "get": true, "set": true, "run": true, "runs": true, "status": true, "result": true, "results": true,
	"query": true, "items": true, "item": true, "content": true, "message": true, "messages": true, "config": true, "options": true,
	"model": true, "user": true, "users": true, "api": true, "bearer": true, "json": true, "http": true, "https": true, "limit": true}

// anchored reports whether a code line names an anchor as a whole word (an identifier's or a host's
// boundary on each side).
func anchored(line string, anchors []string) bool {
	for _, a := range anchors {
		if a == "" {
			continue // matches nowhere in particular
		}
		for k := 0; ; {
			i := strings.Index(line[k:], a)
			if i < 0 {
				break
			}
			i += k
			before := i == 0 || !identByte(line[i-1])
			after := i+len(a) >= len(line) || !identByte(line[i+len(a)])
			if before && after {
				return true
			}
			k = i + 1
		}
	}
	return false
}

func identByte(c byte) bool {
	return c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}

// importRE is a line that imports or requires code.
var importRE = regexp.MustCompile(`^\s*(import\b|from\s+\S+\s+import\b|(const|let|var)\s+.*\brequire\(|require\s*\(|require\s+['"]|use\s+\S|using\s+\S|#include\b|package\s+\S|library\()`)

// codeExcerpt is a file too large to show whole, within limit bytes: its first lines, its imports
// and the lines around each line naming an anchor (case-insensitive), numbered, in file order, each
// gap marked "[lines a–b not shown]". The windows narrow until it fits; the last resort is a cut
// at limit (windows as wide as fit). It returns the excerpt and the file's line count.
func codeExcerpt(text string, anchors []string, limit int) (string, int) {
	lines := strings.Split(strings.TrimSuffix(text, "\n"), "\n")
	lower := make([]string, len(lines))
	for i, l := range lines {
		lower[i] = strings.ToLower(l)
	}
	hit := make([]bool, len(lines))
	for i, l := range lower {
		hit[i] = anchored(l, anchors)
	}
	// Each line's distance from what matters (the start, an import, a line naming an anchor); the
	// nearest lines are kept first, as many as fit, so the excerpt is the widest windows the limit allows.
	const far = 1 << 30
	dist := make([]int, len(lines))
	for i := range dist {
		dist[i] = far
		if hit[i] {
			dist[i] = 0
		}
	}
	for i := 1; i < len(lines); i++ {
		dist[i] = min(dist[i], dist[i-1]+1)
	}
	for i := len(lines) - 2; i >= 0; i-- {
		dist[i] = min(dist[i], dist[i+1]+1)
	}
	// The file's start and its imports, kept as an anchor's own line is, but no window around them.
	for i := range dist {
		if i < 15 || importRE.MatchString(lines[i]) {
			dist[i] = 0
		}
	}
	order := make([]int, len(lines))
	for i := range order {
		order[i] = i
	}
	sort.SliceStable(order, func(a, b int) bool { return dist[order[a]] < dist[order[b]] })
	keep := make([]bool, len(lines))
	size, n := 0, 0
	for _, i := range order {
		cost := min(len(lines[i]), 301) + 8 // the line and its number
		if size+cost > limit {
			break
		}
		keep[i], size, n = true, size+cost, n+1
	}
	// Gap markers take room too: drop the farthest lines until the excerpt fits.
	out := renderExcerpt(lines, keep, anchors)
	for len(out) > limit && n > 1 {
		drop := max(1, n/20) // a twentieth at a time: a large file fits in a few renders
		for ; drop > 0 && n > 1; drop-- {
			n--
			keep[order[n]] = false
		}
		out = renderExcerpt(lines, keep, anchors)
	}
	if len(out) > limit {
		out = string(head([]byte(out), max(0, limit-len("…[cut]")))) + "…[cut]"
	}
	return out, len(lines)
}

// longLine is a line of at most about 300 bytes: a longer one shows its start, or the window around
// its first anchor, each cut marked with how much is left out ("…[N more bytes]").
func longLine(l string, anchors []string) string {
	const w = 300
	if len(l) <= w {
		return l
	}
	at := -1
	ft := newFoldText(l) // offsets in l itself (foldText says why)
	for _, a := range anchors {
		if a == "" {
			continue
		}
		if i, _ := ft.index(a); i >= 0 && (at < 0 || i < at) {
			at = i
		}
	}
	start := 0
	if at > w-60 {
		start = min(at-60, len(l))
		for start > 0 && !utf8.RuneStart(l[start]) {
			start--
		}
	}
	part := string(head([]byte(l[start:]), w))
	out := ""
	if start > 0 {
		out = fmt.Sprintf("[%d bytes before]…", start)
	}
	return out + part + fmt.Sprintf("…[%d more bytes]", len(l)-start-len(part))
}

// foldText is a text lowered for a case-insensitive search, with each lowered byte's offset in the
// text: a match's offsets are the text's own, where strings.Index over strings.ToLower(s) gives
// offsets in the lowered copy, which differs in length when lowering changes a character's ("Ⱥ"
// grows from 2 bytes to 3, "K" (Kelvin) shrinks to "k"). It's built once per text, and each
// search is strings.Index's.
type foldText struct {
	s, low string
	at     []int32 // at[i]: the offset in s of the character low[i] came from; nil when low is as long (ASCII)
}

func newFoldText(s string) foldText {
	if ascii(s) {
		return foldText{s: s, low: strings.ToLower(s)}
	}
	var b strings.Builder
	b.Grow(len(s))
	at := make([]int32, 0, len(s)+len(s)/8)
	for i, r := range s { // an invalid byte is utf8.RuneError, one byte wide
		n, _ := b.WriteRune(unicode.ToLower(r))
		for range n {
			at = append(at, int32(i))
		}
	}
	return foldText{s: s, low: b.String(), at: at}
}

// index is the offsets in the text of the first match of sub, case-insensitive (each character
// lowered), or -1, -1. An empty sub is at 0.
func (f foldText) index(sub string) (start, end int) {
	ls := strings.Map(unicode.ToLower, sub)
	i := strings.Index(f.low, ls)
	switch {
	case i < 0:
		return -1, -1
	case f.at == nil:
		return i, i + len(ls)
	case i+len(ls) >= len(f.low):
		return int(f.at[i]), len(f.s)
	}
	return int(f.at[i]), int(f.at[i+len(ls)])
}

// indexFold is newFoldText(s).index(sub), for one search.
func indexFold(s, sub string) (start, end int) { return newFoldText(s).index(sub) }

// ascii reports whether s is all ASCII.
func ascii(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= utf8.RuneSelf {
			return false
		}
	}
	return true
}

// renderExcerpt is the kept lines, numbered, each run of left-out lines marked.
func renderExcerpt(lines []string, keep []bool, anchors []string) string {
	var b strings.Builder
	gap := -1
	for i, l := range lines {
		if !keep[i] {
			if gap < 0 {
				gap = i
			}
			continue
		}
		if gap >= 0 {
			fmt.Fprintf(&b, "[lines %d–%d not shown]\n", gap+1, i)
			gap = -1
		}
		l = longLine(l, anchors)
		fmt.Fprintf(&b, "%5d  %s\n", i+1, l)
	}
	if gap >= 0 {
		fmt.Fprintf(&b, "[lines %d–%d not shown]\n", gap+1, len(lines))
	}
	return b.String()
}
