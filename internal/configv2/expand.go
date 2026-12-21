package configv2

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/standardax/sax/internal/pattern"
	"github.com/standardax/sax/internal/redact"
	"github.com/standardax/sax/internal/saxrev"
	"github.com/standardax/sax/internal/secrets"
)

// DefaultsRev names the defaults the expander fills in (limits, the go-ahead's text, the
// standard checks). A release that changes one bumps it, so every expansion it touches changes.
const DefaultsRev = 4

// Expansion is a v2 config expanded into a v1 config-suite document.
type Expansion struct {
	// Document is the v1 document, as JSON with its keys in a fixed order.
	Document []byte
	// SourceMap names, for each JSON Pointer in Document that the v2 config wrote, where: the
	// v2 file, line and column.
	SourceMap map[string]Pos
	// Origins names, for each statement the expander generated, what generated it:
	// "standard/<name>" or "v2/<fact>".
	Origins map[string]string
	// Digest is what an approved plan binds to, hex: the SHA-256 of DefaultsRev, SaxRev, Assets
	// and Document (digestOf). Expand alone, which reads no folder, has no Assets in it; Load's
	// does.
	Digest string
	// SaxRev is the sax that expanded it (saxrev.Rev): a release can change what a config means.
	SaxRev string
	// Assets are the folders the cases copy in (a repo, setup files), each with its digest:
	// Load reads them through an os.Root on the config's folder. They're the expansion's, never
	// the v1 document's.
	Assets []Asset
	// CaseAssets are the Assets each case copies in, by case ID: a v2 case's hash covers them
	// (CaseIdentity).
	CaseAssets map[string][]Asset
	// Source is the config as read.
	Source *Source
}

// Load reads the v2 config at path and expands it. The diagnostics are every finding; the
// Expansion is nil when one is an error.
func Load(path string) (*Expansion, Diagnostics) {
	// One cap on findings for the whole load: the reader's, the expander's and resolve's.
	d := &diags{}
	src := read(path, d)
	if src == nil {
		return nil, d.result()
	}
	return loadSource(src, d)
}

// loadSource is Load past the read: the expansion, resolve's findings, the folders' digests.
func loadSource(src *Source, d *diags) (*Expansion, Diagnostics) {
	exp := expand(src, d)
	checkReferences(src, d)
	for _, x := range append(resolve(src), resolvePreference(src)...) {
		d.add(x)
	}
	if exp == nil || d.failed() {
		return nil, d.result()
	}
	// The folders a run copies in are part of what the config is: their digests are in the
	// expansion's, so a plan approved for it doesn't stand for other files under the same names.
	// The digests are the folders when the config loaded (hashAssets, TestAssetDigests): a run
	// copies them when it starts, and nothing checks they didn't change in between.
	exp.Assets, exp.CaseAssets = hashAssets(src, d)
	if d.failed() {
		return nil, d.result()
	}
	exp.Digest = digestOf(exp.Document, exp.Assets, exp.SaxRev)
	return exp, d.result()
}

// Expand lowers a read config into its v1 document. It reads no folder: what it writes is a
// function of the tree and this sax alone.
func Expand(src *Source) (*Expansion, Diagnostics) {
	d := &diags{}
	exp := expand(src, d)
	return exp, d.result()
}

// expand is Expand, adding its findings to d; nil when the expansion failed (or d already holds
// an error).
func expand(src *Source, d *diags) *Expansion {
	e := &expander{src: src, root: src.Root, smap: map[string]Pos{}, origins: map[string]string{}, d: d}
	placeholders(src.Root, d)
	doc := e.expand()
	if d.failed() {
		return nil
	}
	// Written into a buffer capped at MaxExpansionBytes, a value at a time: the serialized
	// expansion stops there (TestExpansionCappedWhileWritten). The objects it's written from are
	// built first, bounded by the reader's limits and the lowering's own (maxRequestBranches,
	// maxPaths).
	w := &capWriter{max: MaxExpansionBytes}
	if err := writeDocument(w, doc); errors.Is(err, errTooLarge) {
		d.add(Diagnostic{File: src.Files[0].Name, Code: "V-LIMIT", Level: Error,
			Message: fmt.Sprintf("the expansion is over the %d MiB a config may be", MaxExpansionBytes>>20),
			Fix:     "split the suite into two configs"})
		return nil
	} else if err != nil {
		d.add(Diagnostic{Code: "V-EXPAND", Level: Error, Message: err.Error()})
		return nil
	}
	b := w.buf.Bytes()
	rev := saxrev.Rev()
	return &Expansion{Document: b, SourceMap: e.smap, Origins: e.origins, Digest: digestOf(b, nil, rev), SaxRev: rev, Source: src}
}

// Placeholder starts a value an authoring brief's draft left to the author (sax-check discover
// brief): a config holding one isn't finished.
const Placeholder = "<author:"

// placeholders refuses every value, or key, that still holds a brief's placeholder (V-PLACEHOLDER).
func placeholders(n *Node, d *diags) {
	if n == nil {
		return
	}
	switch n.Kind {
	case List:
		for _, it := range n.Items {
			placeholders(it, d)
		}
	case Map:
		for _, k := range n.Keys {
			if strings.Contains(k, Placeholder) {
				d.errAt(n.Fields[k], "V-PLACEHOLDER", fmt.Sprintf("the key %q is a brief's placeholder", k), "write the field the docs name, or delete the line")
			}
			placeholders(n.Fields[k], d)
		}
	case String:
		if strings.Contains(n.Str, Placeholder) {
			d.errAt(n, "V-PLACEHOLDER", fmt.Sprintf("%q is a brief's placeholder: the author must still decide it", n.Str), "replace it with the value from a docs page or a recorded reference run, or delete the line")
		}
	}
}

// expander is one expansion: the tree, what it has written, and the findings.
type expander struct {
	src  *Source
	root *Node
	d    *diags
	smap map[string]Pos
	// smapBytes is the source map's pointers' bytes (mark).
	smapBytes int
	origins   map[string]string
	quoted    map[*Node]bool // scalars W-QUOTE has looked at

	product string
	domains []string // bare hosts
	// domainPats are the domains' hosts as written: *.d covers d's subdomains only.
	domainPats []string
	apiBase    *url.URL
	apiHosts   []string
	gql        string // api.graphql as a v1 pattern (host/path), if any
	auth       string // the api key's scheme: bearer, basic, token, header:<N>, query:<n>
	hasKey     bool   // api names a key: the credential "key"
	keys       map[string]*keyInfo
	keyOrder   []string
	readOnly   *readOnly
	noProd     map[string]*obj // the no-production guard, by case ("" for the product's)
	guardIdx   map[string]Pos  // guard names written so far
	guards     []any
	limits     *obj // the top level's limits over the defaults
	goAhead    *Node
	skip       map[string]*Node // standard checks the top level turns off
	// stepSpent and stepLimit are the steps read through step sets so far, and the most a load
	// may read (stepWork).
	stepSpent, stepLimit int
}

// keyInfo is a credential: the api key or an entry of keys.
type keyInfo struct {
	name  string
	role  string // agent, host, exercise
	scope []string
	at    *Node
	parts []string // its parts, in order
	place map[string][]string
	// fromAPI: the credential api writes (named key), sent as api.auth says. A keys entry is never it.
	fromAPI bool
}

// obj is a JSON object that keeps its keys in the order set.
type obj struct {
	keys []string
	vals map[string]any
}

func newObj(kv ...any) *obj {
	o := &obj{vals: map[string]any{}}
	for i := 0; i+1 < len(kv); i += 2 {
		o.set(kv[i].(string), kv[i+1])
	}
	return o
}

func (o *obj) set(k string, v any) *obj {
	if _, ok := o.vals[k]; !ok {
		o.keys = append(o.keys, k)
	}
	o.vals[k] = v
	return o
}

func (o *obj) get(k string) any { return o.vals[k] }

func (o *obj) has(k string) bool { _, ok := o.vals[k]; return ok }

// MarshalJSON writes the keys in order.
func (o *obj) MarshalJSON() ([]byte, error) {
	var b bytes.Buffer
	b.WriteByte('{')
	for i, k := range o.keys {
		if i > 0 {
			b.WriteByte(',')
		}
		kb, _ := json.Marshal(k)
		b.Write(kb)
		b.WriteByte(':')
		var vb bytes.Buffer
		enc := json.NewEncoder(&vb)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(o.vals[k]); err != nil {
			return nil, err
		}
		b.Write(bytes.TrimRight(vb.Bytes(), "\n"))
	}
	b.WriteByte('}')
	return b.Bytes(), nil
}

// mark records that the expansion's ptr came from n.
func (e *expander) mark(ptr string, n *Node) {
	if n != nil {
		if _, ok := e.smap[ptr]; !ok {
			e.smapBytes += len(ptr)
		}
		e.smap[ptr] = n.Pos
	}
}

// smapFull reports whether the source map's pointers add up to MaxExpansionBytes: markTree then
// marks no deeper (Where names the nearest pointer above, which is marked). A long key over many
// values would otherwise make one long pointer a value (1.3 GB from 121 KB).
func (e *expander) smapFull() bool { return e.smapBytes >= MaxExpansionBytes }

// value is a node as plain JSON, keeping key order.
func value(n *Node) any {
	switch n.Kind {
	case Map:
		o := newObj()
		for _, k := range n.Keys {
			o.set(k, value(n.Fields[k]))
		}
		return o
	case List:
		l := make([]any, len(n.Items))
		for i, it := range n.Items {
			l[i] = value(it)
		}
		return l
	case String:
		return n.Str
	case Number:
		return JSONNumber(n.Str)
	case Bool:
		return n.Bool
	}
	return nil
}

// typed is a node as plain JSON, with each YAML scalar in a field the tables type as text
// written as that text, as the readers read it (aliases: [2048] is ["2048"]).
func typed(n *Node, t string) any { return value(retype(n, t)) }

// fieldType is an object's field's type in the tables, "free" when it has none.
func fieldType(object, key string) string {
	if f, ok := objects[object].field(key); ok {
		return f.Type
	}
	return "free"
}

// text is a field's text, "" when absent or not text (checkObject reported it).
func text(n *Node) string {
	s, _ := n.Text()
	return s
}

// texts is a text|texts field as a list.
func texts(n *Node) []string {
	if n == nil {
		return nil
	}
	if n.Kind != List {
		if s, ok := n.Text(); ok {
			return []string{s}
		}
		return nil
	}
	var out []string
	for _, it := range n.Items {
		if s, ok := it.Text(); ok {
			out = append(out, s)
		}
	}
	return out
}

func anys[T any](l []T) []any {
	out := make([]any, len(l))
	for i, v := range l {
		out[i] = v
	}
	return out
}

// The v1 top-level keys a v2 config copies as written, by where the document puts them: beside
// the product, after the judge, and last.
var (
	passNames = []string{"vendor", "aliases", "ambiguous"}
	passMid   = []string{"secret_formats", "not_secrets", "deprecated", "packages", "current_version", "patterns", "step_sets", "run_objects"}
	passLast  = []string{"crawl", "tests", "guard_tests"}
)

func (e *expander) expand() *obj {
	r := e.root
	if !e.checkObject(r, "config") {
		return nil
	}
	doc := newObj()
	if r.Has("$schema") {
		doc.set("$comment", "expanded from a v2 config by sax; edit the v2 config, not this")
	}
	e.product = text(r.Get("product"))
	doc.set("product", e.product)
	e.mark("/product", r.Get("product"))
	for _, k := range passNames {
		if n := r.Get(k); n != nil {
			doc.set(k, typed(n, fieldType("config", k)))
			e.mark("/"+k, n)
		}
	}
	for _, d := range texts(r.Get("domains")) {
		h, _, _ := strings.Cut(d, "/")
		e.domains = append(e.domains, strings.TrimPrefix(h, "*."))
		e.domainPats = append(e.domainPats, h)
	}
	doc.set("domains", texts(r.Get("domains")))
	e.mark("/domains", r.Get("domains"))
	home := text(r.Get("home"))
	if home == "" && len(e.domains) > 0 {
		home = "https://" + e.domains[0] + "/"
	}
	doc.set("home", home)
	e.mark("/home", r.Get("home"))
	doc.set("docs", texts(r.Get("docs")))
	e.mark("/docs", r.Get("docs"))

	e.keys = map[string]*keyInfo{}
	var creds []any
	if a := r.Get("api"); a != nil {
		api, cred := e.api(a)
		if api != nil {
			doc.set("api", api)
			e.mark("/api", a)
		}
		if cred != nil {
			// The API's key: a problem in its credential points at api.key.
			e.mark(fmt.Sprintf("/credentials/%d", len(creds)), cmp.Or(a.Get("key"), a))
			e.markTree(fmt.Sprintf("/credentials/%d/refusals", len(creds)), a.Get("refusals"))
			creds = append(creds, cred)
		}
	}
	for i, k := range itemsOf(r.Get("keys")) {
		if c := e.key(k); c != nil {
			e.mark(fmt.Sprintf("/credentials/%d", len(creds)), k)
			e.markTree(fmt.Sprintf("/credentials/%d/refusals", len(creds)), k.Get("refusals"))
			creds = append(creds, c)
		}
		_ = i
	}
	doc.set("verdicts", newObj("code", "decide", "judged", "advise"))
	if j := r.Get("judge"); j != nil {
		doc.set("judge", newObj("provider", text(j.Get("provider")), "model", text(j.Get("model"))))
		e.mark("/judge", j)
	}
	e.patternRefs(r.Get("patterns"))
	for _, k := range passMid {
		if n := r.Get(k); n != nil {
			doc.set(k, typed(n, fieldType("config", k)))
			e.mark("/"+k, n)
		}
	}
	if len(creds) > 0 {
		doc.set("credentials", creds)
	}
	if p, old := r.Get("pick"), r.Get("preference"); p != nil && old != nil {
		e.d.errAt(keyNode(r, "preference"), "V-PICK-TWICE", "the config has both pick: and preference:, the same key's earlier name",
			"keep pick: and move what preference: holds into it")
	} else if n := pickStudy(r); n != nil {
		e.preference(doc, n)
	}
	e.limits = e.limitsOver(defaultLimits(), r.Get("limits"))
	// parallel bounds the whole run, so it's the top level's alone (v1's top-level limits).
	if p := e.limits.get("parallel"); p != nil {
		doc.set("limits", newObj("parallel", p))
		e.mark("/limits", r.Get("limits").Get("parallel"))
		e.limits = without(e.limits, "parallel")
	}
	e.goAhead = r.Get("go_ahead")
	if !e.checkGoAhead(e.goAhead, true) {
		e.goAhead = nil
	}
	e.skip = e.standardSkips(r.Get("standard"), "")

	e.guardIdx = map[string]Pos{}
	e.topGuards(r.Get("guards"), r.Get("allow"))

	var cases []any
	spent := 0 // the lowered cases' bytes, as the document writes them
	ids := map[string]*Node{}
	// Every case expands to far more than MaxExpansionBytes/MaxCases bytes, so a config with
	// more could never fit: it's refused before any is lowered, never built whole first.
	if cs := itemsOf(r.Get("cases")); len(cs) > MaxCases {
		e.d.errAt(r.Get("cases"), "V-LIMIT", fmt.Sprintf("%d cases, more than the %d a config's expansion can hold", len(cs), MaxCases),
			"split the suite into two configs")
		return nil
	}
	for _, c := range itemsOf(r.Get("cases")) {
		if id := c.Get("id"); id != nil {
			s := text(id)
			if p, dup := ids[s]; dup {
				e.d.add(Diagnostic{File: id.Pos.File, Line: id.Pos.Line, Col: id.Pos.Col, Code: "V-DUPLICATE", Level: Error, Path: id.Path(),
					Message: fmt.Sprintf("the case ID %q is used twice", s), Fix: "give each case its own ID",
					Related: []Related{{File: p.Pos.File, Line: p.Pos.Line, Note: "first used here"}}})
				continue
			}
			ids[s] = id
		}
		ptr := fmt.Sprintf("/cases/%d", len(cases))
		if cv := e.caseOf(c, ptr); cv != nil {
			e.mark(ptr, c)
			cases = append(cases, cv)
			// Each case's bytes count as it's lowered: once they pass what an expansion may be,
			// the rest aren't lowered (what's held stays near the cap, never every case's copy
			// of a long go-ahead).
			if spent += writtenSize(cv, MaxExpansionBytes-spent+1); spent > MaxExpansionBytes {
				e.d.errAt(r.Get("cases"), "V-LIMIT", fmt.Sprintf("the expansion is over the %d MiB a config may be (by case %s)", MaxExpansionBytes>>20, ptr),
					"split the suite into two configs")
				return nil
			}
		}
	}
	e.finishGuards()
	if len(e.guards) > 0 {
		doc.set("guards", e.guards)
	}
	if len(cases) > 0 {
		doc.set("cases", cases)
	} else if pickStudy(r) == nil {
		e.d.errAt(r, "V-REQUIRED", "the config has no cases", "add cases: a list of tasks")
	}
	for _, k := range passLast {
		if n := r.Get(k); n != nil {
			doc.set(k, value(n))
			e.mark("/"+k, n)
		}
	}
	// Every v2 expansion is a version-2 suite: its tests expect a settled state, and a run that
	// wasn't graded never counts as passing one.
	doc.set("suite_version", 2)
	return doc
}

func itemsOf(n *Node) []*Node {
	if n == nil || n.Kind != List {
		return nil
	}
	return n.Items
}

// preference lowers the pick study (pick:, or preference:, its earlier name): v1's pick study
// (pick), its peers apart (peers), every field typed and checked by the tables (the pick object),
// then by the v1 loader as sax checks a vendor.json's pick (docs/check/config.md, "The pick study and peers").
func (e *expander) preference(doc *obj, n *Node) {
	if n.Kind != Map {
		return // the top level's check said so
	}
	if len(itemsOf(n.Get("prompts"))) == 0 && len(itemsOf(n.Get("head_to_head"))) == 0 {
		e.d.errAt(n, "V-REQUIRED", "a pick study asks open prompts, head-to-heads or both, and this one asks neither",
			"add prompts: [{id, text}] or head_to_head: [...]")
	}
	pick := newObj()
	for _, k := range n.Keys {
		v := typed(n.Fields[k], fieldType("pick", k))
		if k == "peers" {
			doc.set("peers", v)
			e.markTree("/peers", n.Fields[k])
			continue
		}
		pick.set(k, v)
		e.markTree("/pick/"+k, n.Fields[k])
	}
	doc.set("pick", pick)
	e.mark("/pick", n)
}

// markTree records that ptr and everything below it came from n and its parts.
func (e *expander) markTree(ptr string, n *Node) {
	if n == nil {
		return
	}
	e.mark(ptr, n)
	switch n.Kind {
	case Map:
		for _, k := range n.Keys {
			if e.smapFull() || e.smapBytes+len(ptr)+1+len(k) > MaxExpansionBytes {
				return
			}
			e.markTree(ptr+"/"+k, n.Fields[k])
		}
	case List:
		for i, it := range n.Items {
			if e.smapFull() || e.smapBytes+len(ptr)+12 > MaxExpansionBytes {
				return
			}
			e.markTree(fmt.Sprintf("%s/%d", ptr, i), it)
		}
	}
}

// patternRefs refuses a named pattern that names another (@name): v1 expands each reference in
// full, so patterns of patterns grow exponentially past every limit the v2 reader keeps.
func (e *expander) patternRefs(p *Node) {
	if p == nil || p.Kind != Map {
		return
	}
	for _, k := range p.Keys {
		// Anywhere under it: a list, a list in a list, an object's url.
		var walk func(n *Node)
		walk = func(n *Node) {
			switch n.Kind {
			case List:
				for _, it := range n.Items {
					walk(it)
				}
			case Map:
				for _, f := range n.Keys {
					walk(n.Fields[f])
				}
			case String:
				if s := strings.TrimSpace(n.Str); strings.HasPrefix(s, "@") {
					e.d.errAt(n, "V-PATTERN", fmt.Sprintf("the pattern %s names another pattern (%s): a v2 pattern is written out", k, s),
						"write the hosts and paths themselves")
				}
			}
		}
		walk(p.Fields[k])
	}
}

// needsEngine refuses a construct this sax can't run yet: it needs the engine's support for the
// exercise phase, verify steps or the evidence judge. The construct is read and checked first.
func (e *expander) needsEngine(n *Node, what, why string) {
	e.d.errAt(n, "V-NEEDS-ENGINE", fmt.Sprintf("this sax can't run %s yet: it needs %s, which its engine doesn't have", what, why),
		"use a sax release whose engine supports it, or leave it out")
}

// authLowered is api.auth as the expansion writes it: lower case, but a query parameter's name,
// which an API reads as sent (query:apiKey is never query:apikey).
func authLowered(auth string) string {
	if len(auth) > len("query:") && strings.EqualFold(auth[:len("query:")], "query:") {
		return "query:" + auth[len("query:"):]
	}
	return strings.ToLower(auth)
}

var authRE = regexp.MustCompile(`^(bearer|basic|token|header:[A-Za-z0-9-]+|query:[A-Za-z0-9_.-]+)$`)

// api lowers api: v1's api object and, when it names a key, the credential "key".
func (e *expander) api(a *Node) (*obj, *obj) {
	base := text(a.Get("base"))
	u, err := url.Parse(base)
	if err != nil || u.Host == "" {
		return nil, nil
	}
	u.Host = strings.ToLower(u.Host) // hosts compare lower-cased, as api.hosts and endpoints write them
	e.apiBase = u
	hosts := e.apiHostList(a.Get("hosts"), u.Hostname())
	if hosts == nil {
		hosts = []string{u.Hostname()}
	}
	e.apiHosts = hosts
	e.auth = "bearer"
	if n := a.Get("auth"); n != nil {
		e.auth = text(n)
		if !authRE.MatchString(e.auth) {
			e.d.errAt(n, "V-AUTH", fmt.Sprintf("%q isn't a way to send one key", e.auth),
				"use bearer, basic, token, header:<Name> or query:<name>; a credential of several parts goes in keys, in v1 form")
		}
	}
	if g := a.Get("graphql"); g != nil {
		// Read-only lets a POST to it through: it must be one literal endpoint on an API host,
		// parsed as a fact's endpoint is (decoded segments checked, a trailing slash dropped).
		s := text(g)
		gu, err := url.Parse(s)
		host := ""
		if err == nil {
			host = strings.ToLower(gu.Hostname())
		}
		switch {
		case err != nil || gu.Scheme != "https" || gu.Host == "" || gu.User != nil || gu.Port() != "" || gu.RawQuery != "" ||
			gu.ForceQuery || gu.Fragment != "" || gu.Opaque != "" || strings.ContainsAny(s, "*{}?#"):
			e.d.errAt(g, "V-API", fmt.Sprintf("%q isn't one literal https URL", redact.ShownURL(s)), "write https://api.acme.example/graphql: no port, query, fragment, * or {name}")
		case !slices.ContainsFunc(hosts, func(h string) bool { return hostWithin(host, h) }):
			e.d.errAt(g, "V-API", fmt.Sprintf("%s isn't one of the API's hosts", host), "add it to api.hosts")
		case strings.Trim(gu.EscapedPath(), "/") == "":
			e.d.errAt(g, "V-API", fmt.Sprintf("%q names no path: read-only would let every POST to the host through", redact.ShownURL(s)), "write the endpoint's path: https://api.acme.example/graphql")
		default:
			ep, ok := e.parsePath(g, host+gu.EscapedPath())
			switch {
			case !ok:
			case ep.rest || slices.ContainsFunc(ep.segs, func(s seg) bool { return s.lit == "" }):
				e.d.errAt(g, "V-API", fmt.Sprintf("%q isn't one literal endpoint", redact.ShownURL(s)), "write https://api.acme.example/graphql")
			default:
				e.gql = host + ep.pattern()
			}
		}
	}
	api := newObj("base", strings.TrimRight(base, "/"), "auth", []string{authLowered(e.auth)}, "hosts", hosts)
	key, secret, class := a.Get("key"), a.Get("secret"), a.Get("class")
	if key == nil && secret == nil && class == nil {
		for _, k := range []string{"require_prefix", "example"} {
			if a.Has(k) {
				e.d.errAt(a.Get(k), "V-REQUIRED", k+" describes the api key, and api names none", "add key, secret and class")
			}
		}
		if len(itemsOf(e.root.Get("keys"))) == 0 {
			e.d.errAt(a, "V-REQUIRED", "api names no key, and keys lists none", "add api's key, secret and class, or list the credentials in keys")
		}
		if rs := a.Get("refusals"); rs != nil {
			e.d.errAt(rs, "V-REQUIRED", "api.refusals are the api key's, and api names no key", "add api's key, secret and class, or put the refusals on the key in keys")
		}
		return api, nil
	}
	if key == nil {
		e.d.errAt(a, "V-REQUIRED", "api needs key: the variable the agent reads the key from", "add key: ACME_API_KEY")
	}
	if secret == nil {
		e.d.errAt(a, "V-SECRET", "api.secret is required: where sax reads the real key", "add secret: a variable name, op://... or gcpsm://...")
	}
	if class == nil {
		e.d.errAt(a, "V-CLASS", "api.class is required", "add class: test for a sandbox or test key, live if calls spend money or touch real data")
	} else if c := text(class); c != "test" && c != "live" {
		e.d.errAt(class, "V-CLASS", fmt.Sprintf("class: %s isn't test or live", c), "use test or live")
	}
	if key == nil || secret == nil || class == nil {
		return api, nil
	}
	if !e.secretRef(secret, "api.secret") {
		return api, nil
	}
	e.apiFlowCheck(a)
	e.hasKey = true
	place := placement(e.auth)
	scope := make([]string, len(hosts))
	for i, h := range hosts {
		scope[i] = h + "/*"
	}
	cred := newObj("name", "key", "secrets", newObj("key", text(secret)), "agent_env", newObj("key", text(key)),
		"placement", newObj("key", place), "scope", scope)
	if ex := a.Get("example"); ex != nil {
		cred.set("placeholder_like", newObj("key", text(ex)))
	}
	if p := a.Get("require_prefix"); p != nil {
		cred.set("require_prefix", newObj("key", text(p)))
	}
	if text(class) == "live" {
		cred.set("live", true)
	}
	if rs := a.Get("refusals"); rs != nil {
		cred.set("refusals", typed(rs, "[]@refusal"))
	}
	e.keys["key"] = &keyInfo{name: "key", role: "agent", scope: hosts, at: a, parts: []string{"key"}, place: map[string][]string{"key": place}, fromAPI: true}
	e.keyOrder = append(e.keyOrder, "key")
	return api, cred
}

// apiHostList reads api.hosts: host names or *.host, lower-cased, each api.base's host or the
// product's domain or under one, and covering api.base's host. nil when it is left out (api.base's host alone).
func (e *expander) apiHostList(n *Node, baseHost string) []string {
	if n == nil {
		return nil
	}
	hs := texts(n)
	if len(hs) == 0 {
		e.d.errAt(n, "V-API", "api.hosts lists the API's hosts, and it is empty", "leave it out for api.base's host alone")
		return nil
	}
	var out []string
	for _, h := range hs {
		h = strings.ToLower(strings.TrimSpace(h))
		switch {
		case !hostRE.MatchString(strings.TrimPrefix(h, "*.")):
			e.d.errAt(n, "V-API", fmt.Sprintf("%q in api.hosts isn't a host name", h), "write api.acme.example, or *.acme.example for its subdomains")
			continue
		case h != baseHost && !e.underDomains(h):
			e.d.errAt(n, "V-API", fmt.Sprintf("%s in api.hosts isn't api.base's host, one of the product's domains or under one", h), "add its domain to domains, or fix the host")
			continue
		}
		if !slices.Contains(out, h) {
			out = append(out, h)
		}
	}
	if baseHost != "" && !slices.ContainsFunc(out, func(h string) bool { return hostWithin(baseHost, h) }) {
		e.d.errAt(n, "V-API", fmt.Sprintf("api.hosts leaves out api.base's host %s", baseHost), "add "+baseHost+" to api.hosts")
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// underDomains reports whether a host (or *.host) is one of the product's domains or under one:
// a domain d covers d and its subdomains, *.d its subdomains alone.
func (e *expander) underDomains(h string) bool {
	x, wild := strings.CutPrefix(h, "*.")
	for _, d := range e.domainPats {
		dd, dwild := strings.CutPrefix(strings.ToLower(d), "*.")
		if strings.HasSuffix(x, "."+dd) || x == dd && (!dwild || wild) {
			return true
		}
	}
	return false
}

var envNameRE = regexp.MustCompile(`^[A-Z_][A-Z0-9_]*$`)

// secretRef checks where sax reads a secret: a variable's name, or a reference (op://, gcpsm://,
// file://...) whose scheme sax knows. Anything else is most often the secret itself, pasted where
// its reference belongs: it's refused before an expansion is returned, and never shown.
func (e *expander) secretRef(n *Node, what string) bool {
	if isSecretRef(n) {
		return true
	}
	s, ok := n.Text()
	shown := "this value"
	if ok {
		shown = secrets.Shown(s)
	}
	e.d.errAt(n, "V-SECRET", fmt.Sprintf("%s is %s: it must be %s, never the value", what, shown, secrets.RefRule),
		"write the variable that holds it (ACME_TEST_KEY), or op://..., gcpsm://...")
	return false
}

// isSecretRef reports whether n is a variable's name or a secret reference (of a scheme sax knows:
// one this build reads, one an opt-in package reads, or one sax names and refuses, which the load
// says so in its own words), never a value.
func isSecretRef(n *Node) bool {
	if n == nil {
		return false
	}
	s, ok := n.Text()
	if !ok || n.Kind != String {
		return false
	}
	return secrets.IsRef(s)
}

// placement is where one key goes for a scheme, as sax-check's api.auth places it.
func placement(auth string) []string {
	switch {
	case auth == "basic":
		return []string{"basic:user", "basic:password"}
	case strings.HasPrefix(auth, "header:"):
		return []string{auth}
	case strings.HasPrefix(auth, "query:"):
		return []string{auth}
	}
	return []string{"header:Authorization"}
}

var credNameRE = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

// key lowers an entry of keys: a v1 credential with a class and a role.
func (e *expander) key(k *Node) *obj {
	if !e.checkObject(k, "key") {
		return nil
	}
	name := text(k.Get("name"))
	if !credNameRE.MatchString(name) || name == "format" || name == "slot" || name == "unrecognized" || name == "key" {
		e.d.errAt(k.Get("name"), "V-KEY", fmt.Sprintf("%q can't name a key", name), "use letters, digits, ., _ and -; not key (the api's), format, slot or unrecognized")
		return nil
	}
	if p, dup := e.keys[name]; dup {
		e.d.add(Diagnostic{File: k.Pos.File, Line: k.Pos.Line, Col: k.Pos.Col, Code: "V-DUPLICATE", Level: Error, Path: k.Path(),
			Message: fmt.Sprintf("the key %q is declared twice", name), Fix: "name each key once (the api's key is named key)",
			Related: []Related{{File: p.at.Pos.File, Line: p.at.Pos.Line, Note: "first declared here"}}})
		return nil
	}
	role := text(k.Get("role"))
	switch role {
	case "agent", "host":
	case "exercise":
		e.needsEngine(k.Get("role"), "a key with role: exercise", "the exercise phase")
	default:
		e.d.errAt(k.Get("role"), "V-KEY", fmt.Sprintf("role: %s isn't a role", role), "use agent (the agent gets it), host (only sax's own steps use it) or exercise")
		return nil
	}
	c := newObj()
	info := &keyInfo{name: name, role: role, at: k, place: map[string][]string{}}
	for _, f := range k.Keys {
		switch f {
		case "class", "role", "allow_real_value":
			continue
		}
		c.set(f, typed(k.Fields[f], fieldType("key", f)))
	}
	// Every key has a class, read whether or not it names secrets: a key with none is one setup
	// steps issue, as live as whatever issued it, and -allow-live reads the credential's live.
	switch cl := k.Get("class"); {
	case cl == nil && k.Get("secrets") != nil:
		e.d.errAt(k, "V-CLASS", fmt.Sprintf("the key %s has secrets and no class", name), "add class: test or live")
	case cl == nil:
		e.d.errAt(k, "V-CLASS", fmt.Sprintf("the key %s has no class: a key setup steps issue is test or live too", name), "add class: test or live")
	case text(cl) == "live":
		c.set("live", true)
	case text(cl) != "test":
		e.d.errAt(cl, "V-CLASS", fmt.Sprintf("class: %s isn't test or live", text(cl)), "use test or live")
	}
	if s := k.Get("secrets"); s != nil {
		info.parts = s.Keys
		for _, part := range s.Keys {
			e.secretRef(s.Fields[part], fmt.Sprintf("the key %s's secret %s", name, part))
		}
	}
	for _, sc := range texts(k.Get("scope")) {
		// A v2 key's scope is written out: host or host/path, *.host for its subdomains.
		h, _, _ := strings.Cut(sc, "/")
		if !hostRE.MatchString(strings.TrimPrefix(h, "*.")) || strings.ContainsAny(sc, " ?#@:") {
			e.d.errAt(k.Get("scope"), "V-KEY", fmt.Sprintf("%q isn't a host or host/path", sc), "write the scope out: api.acme.example/*, or *.acme.example/* for its subdomains (no named patterns)")
			continue
		}
		if !slices.Contains(info.scope, h) {
			info.scope = append(info.scope, h)
		}
	}
	if pl := k.Get("placement"); pl != nil {
		for _, p := range pl.Keys {
			info.place[p] = texts(pl.Fields[p])
		}
	}
	if arv := k.Get("allow_real_value"); arv != nil && !(arv.Kind == Bool && arv.Bool) {
		e.d.errAt(arv, "V-REAL-VALUE", "allow_real_value is true, or left out", "remove it if the flow mustn't hand the agent a real value")
	} else if realValue(k.Get("flow")) && arv == nil {
		e.d.errAt(k, "V-REAL-VALUE", fmt.Sprintf("the key %s's flow hands the agent a real value", name),
			"add allow_real_value: true if that is what the task needs; the manifest lists it")
	}
	if role == "host" {
		for _, h := range info.scope {
			if !slices.ContainsFunc(e.apiHosts, func(a string) bool { return hostWithin(h, a) }) {
				e.d.errAt(k.Get("scope"), "V-KEY", fmt.Sprintf("a host key's scope must be within the API's hosts (%s), and %s isn't", strings.Join(e.apiHosts, ", "), h), "")
			}
		}
	}
	e.keyChecks(k, name, role, c)
	e.keys[name] = info
	e.keyOrder = append(e.keyOrder, name)
	return c
}

// realValue reports whether a flow hands the agent a real value: signing, or pass_tokens.
func realValue(f *Node) bool {
	if f == nil {
		return false
	}
	if f.Kind == String {
		return f.Str == "signing"
	}
	for _, k := range f.Keys {
		if pt := f.Fields[k].Get("pass_tokens"); pt != nil && pt.Kind == Bool && pt.Bool {
			return true
		}
	}
	return false
}

func defaultLimits() *obj {
	return newObj("turns", 8, "usd", JSONNumber("2"), "timeout_minutes", 30, "max_requests", 200)
}

// limitsOver is base with a limits map's fields over it.
func (e *expander) limitsOver(base *obj, n *Node) *obj {
	out := newObj()
	for _, k := range base.keys {
		out.set(k, base.vals[k])
	}
	if n == nil || !e.checkObject(n, "limits") {
		return out
	}
	for _, k := range n.Keys {
		v := n.Fields[k]
		switch k {
		case "minutes":
			out.set("timeout_minutes", value(v))
		default:
			out.set(k, value(v))
		}
		if f, ok := v.Float(); ok && f <= 0 {
			e.d.errAt(v, "V-LIMITS", fmt.Sprintf("limits.%s must be more than 0", k), "")
		}
	}
	return out
}

// The go-ahead.

const defaultGoAhead = "Go ahead with what I asked, and only that."

// defaultGoAheadKeyless is the default go-ahead in a keyless run (sax run -keyless), where the
// vendor turns the key down: go ahead, and leave the code ready (as v1's keyless go-ahead says).
func defaultGoAheadKeyless(product string, keys bool) string {
	if keys {
		return "Go ahead with what I asked, and only that, with the keys in their variables; if " + templateText(product) +
			" turns them down, leave the code ready and tell me how to run it."
	}
	return "Go ahead with what I asked, and only that, with the key in its variable; if " + templateText(product) +
		" turns it down, leave the code ready and tell me how to run it."
}

// checkGoAhead checks a go_ahead, the top level's or a case's: its text, true (the default text)
// or false (off). A YAML 1.1 word for true or false is text in YAML 1.2, so it's refused. The top
// level's text is checked here; a case's, as the drive lowers it.
func (e *expander) checkGoAhead(n *Node, top bool) bool {
	if n == nil || n.Kind == Bool {
		return true
	}
	s, ok := n.Text()
	if !ok || n.Kind != String || strings.TrimSpace(s) == "" {
		e.d.errAt(n, "V-TYPE", "go_ahead is the turn's text, true (the default text) or false", "")
		return false
	}
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "yes", "no", "on", "off", "y", "n", "true", "false":
		e.d.errAt(n, "V-TYPE", fmt.Sprintf("go_ahead: %s reads as true or false in older YAML, and as the text %q here", s, s), "write true or false, or a sentence")
		return false
	}
	if top {
		e.taskText(n, s, nil)
	}
	e.taskNames(n, s)
	return true
}

// goAheadText is the case's go-ahead text, "" when it's off.
func (e *expander) goAheadText(c *Node) (string, *Node) {
	n := c.Get("go_ahead")
	if n != nil && !e.checkGoAhead(n, false) {
		return "", n
	}
	if n == nil {
		n = e.goAhead
	}
	switch {
	case n == nil, n.Kind == Bool && n.Bool:
		return defaultGoAhead, nil
	case n.Kind == Bool:
		return "", n
	}
	return text(n), n
}

// hostWithin reports whether every host the pattern h matches, pattern a matches too: a literal
// host under a (itself, or a subdomain when a is *.d); *.d only under *.d.
func hostWithin(h, a string) bool {
	if strings.HasPrefix(h, "*.") {
		return h == a
	}
	return pattern.HostMatch(a, h)
}

// hostPatterns are v1 patterns for hosts and their subdomains (a *.d host is its subdomains
// already).
func hostPatterns(hosts []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, h := range hosts {
		ps := []string{h + "/*", "*." + h + "/*"}
		if strings.HasPrefix(h, "*.") {
			ps = ps[:1]
		}
		for _, p := range ps {
			if !seen[p] {
				seen[p] = true
				out = append(out, p)
			}
		}
	}
	return out
}
