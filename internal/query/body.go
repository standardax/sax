package query

import (
	"bytes"
	"encoding/json"
	"io"
	"math/big"
	"mime"
	"mime/multipart"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

// Parse parses a body by its content type ("" to sniff: JSON, then form encoding, then
// multipart; other text is a string at the root). false for an empty body.
func Parse(b []byte, contentType string) (any, bool) {
	if len(bytes.TrimSpace(b)) == 0 {
		return nil, false
	}
	mt, params, _ := mime.ParseMediaType(contentType)
	switch {
	case mt == "application/x-www-form-urlencoded":
		return ParseForm(string(b)), true
	case strings.HasPrefix(mt, "multipart/"):
		if v, ok := parseMultipart(b, params["boundary"]); ok {
			return v, true
		}
	case mt == "application/graphql":
		return map[string]any{"query": string(b)}, true
	case mt == "application/json" || strings.HasSuffix(mt, "+json"):
		var v any
		if err := json.Unmarshal(b, &v); err == nil {
			return v, true
		}
	}
	// Sniff.
	var v any
	if json.Unmarshal(b, &v) == nil {
		return v, true
	}
	t := strings.TrimSpace(string(b))
	if formRE.MatchString(t) {
		return ParseForm(t), true
	}
	if strings.HasPrefix(t, "--") {
		line := t[2:]
		if i := strings.IndexAny(line, "\r\n"); i > 0 {
			if v, ok := parseMultipart(b, strings.TrimSpace(line[:i])); ok {
				return v, true
			}
		}
	}
	return string(b), true
}

// Unstructured reports whether a non-empty body that claims a structured type (JSON or a +json
// type, a form, multipart), or looks like JSON whatever its type (it starts with { or [, past
// whitespace and a byte order mark), parsed into neither an object nor an array: a BOM, a
// trailing comma, a scalar. A guard reading such a body can't tell what a lenient server would
// read in it, so it refuses it.
func Unstructured(b []byte, contentType string, root any) bool {
	t := bytes.TrimSpace(bytes.TrimPrefix(bytes.TrimSpace(b), []byte("\xEF\xBB\xBF")))
	if len(t) == 0 {
		return false
	}
	switch root.(type) {
	case map[string]any, []any:
		// Parsed, but a JSON object repeating a key reads one way to a last-wins parser (Go,
		// JavaScript) and another to a first-wins or strict one: unreadable for certain.
		return (t[0] == '{' || t[0] == '[') && duplicateKeys(t)
	}
	if t[0] == '{' || t[0] == '[' {
		return true
	}
	mt, _, _ := mime.ParseMediaType(contentType)
	return mt == "application/json" || strings.HasSuffix(mt, "+json") || mt == "application/x-www-form-urlencoded" || strings.HasPrefix(mt, "multipart/")
}

// DuplicateKeys reports whether a JSON document has an object, at any depth, that repeats a key:
// readers disagree on which value wins (Go's and JavaScript's the last, others the first).
func DuplicateKeys(b []byte) bool { return duplicateKeys(b) }

// duplicateKeys reports whether a JSON document has an object, at any depth, that repeats a key.
func duplicateKeys(b []byte) bool {
	dup := false
	ObjectKeys(b, func(_ int, keys []string) bool {
		seen := make(map[string]bool, len(keys))
		for _, k := range keys {
			if seen[k] {
				dup = true
				return false
			}
			seen[k] = true
		}
		return true
	})
	return dup
}

var formRE = regexp.MustCompile(`^[^=&\s]+=[^&\s]*(&[^=&\s]+(=[^&\s]*)?)*$`)

// LooksLikeForm reports whether trimmed text has the shape of form encoding (a=1&b=2), as
// sniffing does.
func LooksLikeForm(t string) bool { return formRE.MatchString(t) }

// ParseForm parses form encoding and query strings into nested values: a[b] is a.b, a[0][c]
// a.0.c, a[] an array; a plain key given twice becomes an array. All values are strings.
func ParseForm(s string) any {
	root := map[string]any{}
	for _, pair := range strings.Split(s, "&") {
		if pair == "" {
			continue
		}
		k, v, _ := strings.Cut(pair, "=")
		key, err := url.QueryUnescape(k)
		if err != nil {
			key = k
		}
		val, err := url.QueryUnescape(v)
		if err != nil {
			val = v
		}
		formSet(root, key, val)
	}
	return root
}

// FormKey splits "a[b][0][]" into ["a", "b", "0", ""].
func FormKey(k string) []string {
	i := strings.IndexByte(k, '[')
	if i <= 0 || !strings.HasSuffix(k, "]") {
		return []string{k}
	}
	parts := []string{k[:i]}
	rest := k[i:]
	for len(rest) > 0 {
		if rest[0] != '[' {
			return []string{k}
		}
		j := strings.IndexByte(rest, ']')
		if j < 0 {
			return []string{k}
		}
		parts = append(parts, rest[1:j])
		rest = rest[j+1:]
	}
	return parts
}

func formSet(root map[string]any, key string, val any) {
	parts := FormKey(key)
	if len(parts) == 1 {
		if old, ok := root[key]; ok {
			if arr, isArr := old.([]any); isArr {
				root[key] = append(arr, val)
			} else {
				root[key] = []any{old, val}
			}
			return
		}
		root[key] = val
		return
	}
	root[parts[0]] = formInsert(root[parts[0]], parts[1:], val)
}

// maxFormIndex bounds a bracket key's index (a[9999]): a larger one, or a negative one, is an
// object key, so a short parameter can't make a huge array or index outside one.
const maxFormIndex = 10000

// isIndex reports whether a bracket key is an array index: empty (a[]=x appends) or decimal digits
// naming 0 ≤ i < maxFormIndex.
func isIndex(s string) bool {
	if s == "" {
		return true
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	i, err := strconv.Atoi(s)
	return err == nil && i < maxFormIndex
}

func formInsert(cur any, parts []string, val any) any {
	if len(parts) == 0 {
		// A key given again keeps both values, as a plain key does (formSet): servers that
		// combine repeats (qs) read every one, others the last.
		switch old := cur.(type) {
		case nil:
			return val
		case []any:
			if _, isStr := val.(string); isStr {
				return append(old, val)
			}
		case string:
			return []any{old, val}
		}
		return val
	}
	p := parts[0]
	if isIndex(p) {
		arr, ok := cur.([]any)
		if !ok {
			if m, isMap := cur.(map[string]any); isMap {
				// Mixed keys: keep the object.
				m[p] = formInsert(m[p], parts[1:], val)
				return m
			}
			arr = nil
		}
		if p == "" {
			// a[]=x appends; a[][k]=x adds to the last element unless it already has k.
			if len(parts) > 1 && len(arr) > 0 {
				if last, ok := arr[len(arr)-1].(map[string]any); ok {
					if _, has := last[parts[1]]; !has {
						arr[len(arr)-1] = formInsert(last, parts[1:], val)
						return arr
					}
				}
			}
			return append(arr, formInsert(nil, parts[1:], val))
		}
		i, _ := strconv.Atoi(p)
		for len(arr) <= i {
			arr = append(arr, nil)
		}
		arr[i] = formInsert(arr[i], parts[1:], val)
		return arr
	}
	m, ok := cur.(map[string]any)
	if !ok {
		m = map[string]any{}
		if arr, isArr := cur.([]any); isArr {
			for i, e := range arr {
				m[strconv.Itoa(i)] = e
			}
		}
	}
	m[p] = formInsert(m[p], parts[1:], val)
	return m
}

// parseMultipart parses multipart fields; files are {"filename", "content_type", "size"}.
func parseMultipart(b []byte, boundary string) (any, bool) {
	if boundary == "" {
		return nil, false
	}
	r := multipart.NewReader(bytes.NewReader(b), boundary)
	root := map[string]any{}
	n := 0
	for {
		p, err := r.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			// A part Go can't parse (a header line without ':', a cut body) could be one a more
			// lenient server reads: the body isn't read at all.
			return nil, false
		}
		data, err := io.ReadAll(p)
		if err != nil {
			return nil, false
		}
		if !dispositionOK(p.Header.Get("Content-Disposition")) {
			// A disposition Go can't parse (a name given twice) drops the part here, while PHP,
			// busboy and python-multipart read one of its names: the body isn't read at all.
			return nil, false
		}
		name := p.FormName()
		if name == "" {
			continue
		}
		n++
		if fn := p.FileName(); fn != "" {
			formSet(root, name, map[string]any{
				"filename":     fn,
				"content_type": p.Header.Get("Content-Type"),
				"size":         float64(len(data)),
			})
			continue
		}
		formSet(root, name, string(data))
	}
	return root, n > 0
}

// ---- GraphQL ----

// Op is one GraphQL operation: its name, its kind ("query", "mutation" or "subscription"), its
// root fields (aliases resolved, fragment spreads expanded) and its variables (JSON, or nil).
type Op struct {
	Name      string
	Kind      string
	Fields    []string
	Variables []byte
	// Incomplete: Fields may not list every root field (fragments nested deeper than 20, more
	// than 10,000 selection sets, or a spread of a fragment the document doesn't define), so a
	// guard on fields must not trust them.
	Incomplete bool
}

// ParseGraphQL returns the operations of a document, root fields with aliases resolved and
// fragment spreads expanded. false when it isn't a GraphQL document.
func ParseGraphQL(doc string) ([]Op, bool) {
	toks, ok := gqlTokens(doc)
	if !ok {
		return nil, false
	}
	p := &gqlParser{toks: toks}
	type rawOp struct {
		name, kind string
		sel        []gqlSel
	}
	var ops []rawOp
	frags := map[string][]gqlSel{}
	opNames := map[string]bool{}
	for !p.done() {
		t := p.peek()
		switch {
		case t == "{":
			ops = append(ops, rawOp{kind: "query", sel: p.selectionSet()})
		case t == "query" || t == "mutation" || t == "subscription":
			p.next()
			op := rawOp{kind: t}
			if isGqlName(p.peek()) {
				op.name = p.next()
			}
			if p.peek() == "(" {
				p.skipBalanced("(", ")")
			}
			p.directives()
			if p.peek() != "{" {
				return nil, false
			}
			op.sel = p.selectionSet()
			if op.name != "" {
				if opNames[op.name] {
					return nil, false // two operations of one name: a server refuses it, or picks either
				}
				opNames[op.name] = true
			}
			ops = append(ops, op)
		case t == "fragment":
			p.next()
			name := p.next()
			if p.next() != "on" {
				return nil, false
			}
			p.next()
			p.directives()
			if p.peek() != "{" {
				return nil, false
			}
			if _, dup := frags[name]; dup {
				return nil, false // two fragments of one name: which one a server expands can't be known
			}
			frags[name] = p.selectionSet()
		default:
			return nil, false
		}
		if p.bad {
			return nil, false
		}
	}
	if len(ops) > 1 {
		for _, op := range ops {
			if op.name == "" {
				return nil, false // an anonymous operation beside others: the spec refuses the document
			}
		}
	}
	var out []Op
	for _, op := range ops {
		var fields []string
		seen := map[string]bool{}
		incomplete := false
		visits := 0 // spreads can fan out: a budget keeps a hostile document from taking forever
		var walk func(sel []gqlSel, depth int)
		walk = func(sel []gqlSel, depth int) {
			visits++
			if depth > 20 || visits > maxGraphQLVisits {
				incomplete = true
				return
			}
			for _, s := range sel {
				switch {
				case s.spread != "":
					f, ok := frags[s.spread]
					if !ok {
						incomplete = true
					}
					walk(f, depth+1)
				case s.inline != nil:
					walk(s.inline, depth+1)
				default:
					if !seen[s.field] {
						seen[s.field] = true
						fields = append(fields, s.field)
					}
				}
			}
		}
		walk(op.sel, 0)
		out = append(out, Op{Name: op.name, Kind: op.kind, Fields: fields, Incomplete: incomplete})
	}
	return out, len(out) > 0
}

// maxGraphQLVisits bounds the selection sets one operation's fields are read from.
const maxGraphQLVisits = 10000

type gqlSel struct {
	field  string
	spread string
	inline []gqlSel
}

type gqlParser struct {
	toks []string
	i    int
	bad  bool
}

func (p *gqlParser) done() bool { return p.i >= len(p.toks) || p.bad }
func (p *gqlParser) peek() string {
	if p.i < len(p.toks) {
		return p.toks[p.i]
	}
	return ""
}
func (p *gqlParser) next() string {
	if p.i < len(p.toks) {
		p.i++
		return p.toks[p.i-1]
	}
	p.bad = true
	return ""
}

func (p *gqlParser) skipBalanced(open, close string) {
	depth := 0
	for !p.done() {
		t := p.next()
		if t == open {
			depth++
		} else if t == close {
			depth--
			if depth == 0 {
				return
			}
		}
	}
	p.bad = true
}

func (p *gqlParser) directives() {
	for p.peek() == "@" {
		p.next()
		p.next()
		if p.peek() == "(" {
			p.skipBalanced("(", ")")
		}
	}
}

func (p *gqlParser) selectionSet() []gqlSel {
	if p.next() != "{" {
		p.bad = true
		return nil
	}
	var out []gqlSel
	for !p.done() {
		t := p.peek()
		if t == "}" {
			p.next()
			return out
		}
		if t == "..." {
			p.next()
			switch {
			case p.peek() == "on":
				p.next()
				p.next()
				p.directives()
				out = append(out, gqlSel{inline: p.selectionSet()})
			case p.peek() == "{" || p.peek() == "@":
				p.directives()
				out = append(out, gqlSel{inline: p.selectionSet()})
			default:
				out = append(out, gqlSel{spread: p.next()})
				p.directives()
			}
			continue
		}
		if !isGqlName(t) {
			p.bad = true
			return nil
		}
		name := p.next()
		if p.peek() == ":" {
			p.next()
			name = p.next()
		}
		if p.peek() == "(" {
			p.skipBalanced("(", ")")
		}
		p.directives()
		if p.peek() == "{" {
			p.skipBalanced("{", "}")
		}
		out = append(out, gqlSel{field: name})
	}
	p.bad = true
	return nil
}

func isGqlName(t string) bool {
	if t == "" {
		return false
	}
	c := t[0]
	return c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

// gqlTokens splits a GraphQL document into names, punctuators and literals, as the GraphQL
// spec's lexer does: strings are kept as single tokens, comments (ending at a line feed or a
// carriage return) and ignored characters dropped, names are [_A-Za-z][_0-9A-Za-z]* and "..." is
// its own punctuator wherever it stands. ok is false for anything the spec's lexer refuses (an
// unterminated string, a character outside the grammar, a number running into a name or a dot),
// so a document a server would read differently is never read at all.
func gqlTokens(s string) (out []string, ok bool) {
	s = strings.TrimPrefix(s, "\ufeff")
	isName := func(c byte, first bool) bool {
		return c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || !first && c >= '0' && c <= '9'
	}
	isDigit := func(c byte) bool { return c >= '0' && c <= '9' }
	for i := 0; i < len(s); {
		c := s[i]
		switch {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == ',':
			i++
		case c == '#':
			for i < len(s) && s[i] != '\n' && s[i] != '\r' {
				i++
			}
		case strings.HasPrefix(s[i:], "..."):
			out = append(out, "...")
			i += 3
		case c == '.':
			return nil, false
		case strings.HasPrefix(s[i:], `"""`):
			j := i + 3
			for {
				if j >= len(s) {
					return nil, false
				}
				if strings.HasPrefix(s[j:], `\"""`) {
					j += 4
					continue
				}
				if strings.HasPrefix(s[j:], `"""`) {
					break
				}
				j++
			}
			out = append(out, s[i:j+3])
			i = j + 3
		case c == '"':
			j := i + 1
			for {
				if j >= len(s) || s[j] == '\n' || s[j] == '\r' {
					return nil, false
				}
				if s[j] == '"' {
					break
				}
				if s[j] == '\\' {
					if j+1 < len(s) && (s[j+1] == '\n' || s[j+1] == '\r') {
						return nil, false // an escaped line break: the spec's lexer refuses it
					}
					j++
				}
				j++
			}
			out = append(out, s[i:j+1])
			i = j + 1
		case strings.IndexByte("{}()[]:=@$!|&", c) >= 0:
			out = append(out, string(c))
			i++
		case isName(c, true):
			j := i + 1
			for j < len(s) && isName(s[j], false) {
				j++
			}
			out = append(out, s[i:j])
			i = j
		case c == '-' || isDigit(c):
			// IntValue or FloatValue: -?(0|[1-9][0-9]*)(.[0-9]+)?([eE][+-]?[0-9]+)?, which may
			// not run into a name or a dot.
			j := i
			if s[j] == '-' {
				j++
			}
			if j >= len(s) || !isDigit(s[j]) {
				return nil, false
			}
			if s[j] == '0' {
				j++
			} else {
				for j < len(s) && isDigit(s[j]) {
					j++
				}
			}
			if j < len(s) && s[j] == '.' && j+1 < len(s) && isDigit(s[j+1]) {
				j++
				for j < len(s) && isDigit(s[j]) {
					j++
				}
			}
			if j < len(s) && (s[j] == 'e' || s[j] == 'E') {
				k := j + 1
				if k < len(s) && (s[k] == '+' || s[k] == '-') {
					k++
				}
				if k >= len(s) || !isDigit(s[k]) {
					return nil, false
				}
				for k < len(s) && isDigit(s[k]) {
					k++
				}
				j = k
			}
			if j < len(s) && (s[j] == '.' || isName(s[j], false)) {
				return nil, false
			}
			out = append(out, s[i:j])
			i = j
		default:
			return nil, false
		}
	}
	return out, true
}

// GraphQLRequest is one GraphQL operation found in a request: the operation's own body
// ({"query", "operationName", "variables"}) and the operation.
type GraphQLRequest struct {
	Body []byte
	Op   *Op
}

// GraphQLOps finds GraphQL operations in a request: a JSON body with a "query" (or an array of
// them, batched), an application/graphql body, or a GET with ?query=. nil when it isn't GraphQL.
//
// A ?query= is read whatever the body (a server may take it over the body's), its operation after
// the body's; ?operationName= names the operation when the body doesn't.
func GraphQLOps(method string, u *url.URL, body []byte, contentType string) []GraphQLRequest {
	var q url.Values
	if u != nil {
		q = u.Query()
	}
	out := bodyGraphQLOps(body, contentType, q.Get("operationName"))
	if doc := q.Get("query"); doc != "" {
		var vars any
		if v := q.Get("variables"); v != "" {
			_ = json.Unmarshal([]byte(v), &vars)
		}
		if op := OpOf(doc, q.Get("operationName"), vars); op != nil {
			b, _ := json.Marshal(map[string]any{"query": doc, "operationName": q.Get("operationName"), "variables": vars})
			out = append(out, GraphQLRequest{Body: b, Op: op})
		}
	}
	return out
}

// bodyGraphQLOps is GraphQLOps for the body alone; urlName is the URL's ?operationName=.
func bodyGraphQLOps(body []byte, contentType, urlName string) []GraphQLRequest {
	mt, _, _ := mime.ParseMediaType(contentType)
	if mt == "application/graphql" {
		if op := OpOf(string(body), urlName, nil); op != nil {
			m := map[string]any{"query": string(body)}
			if urlName != "" {
				m["operationName"] = urlName
			}
			b, _ := json.Marshal(m)
			return []GraphQLRequest{{Body: b, Op: op}}
		}
		return nil
	}
	if j, gql := GraphQLFormBody(body, contentType); gql || mt == "application/x-www-form-urlencoded" || strings.HasPrefix(mt, "multipart/") {
		// GraphQL as form fields, form-typed or not (a server parsing an untyped or text/plain
		// body as a form reads them), or as a multipart body.
		if j == nil {
			return nil
		}
		body = j
	}
	if len(bytes.TrimSpace(body)) == 0 {
		return nil
	}
	var v any
	if json.Unmarshal(body, &v) != nil || duplicateKeys(body) {
		return nil // a repeated key (in a batch, or its variables): a server may read either value
	}
	_, batch := v.([]any)
	one := func(x any) *GraphQLRequest {
		obj, ok := x.(map[string]any)
		if !ok {
			return nil
		}
		doc, ok := obj["query"].(string)
		if !ok {
			return nil
		}
		name, _ := obj["operationName"].(string)
		if name == "" && !batch {
			name = urlName
		}
		op := OpOf(doc, name, obj["variables"])
		if op == nil {
			return nil
		}
		b, _ := json.Marshal(obj)
		return &GraphQLRequest{Body: b, Op: op}
	}
	switch x := v.(type) {
	case map[string]any:
		if r := one(x); r != nil {
			return []GraphQLRequest{*r}
		}
	case []any:
		var out []GraphQLRequest
		for _, e := range x {
			r := one(e)
			if r == nil {
				return nil
			}
			out = append(out, *r)
		}
		return out
	}
	return nil
}

// GraphQLFormBody reads GraphQL sent as a form (typed so, or one FormText sniffs) or a multipart
// body, as servers take it: the fields query, operationName, variables and extensions
// (express-graphql, a form or a multipart body), or a multipart "operations" field holding the JSON request (the GraphQL multipart
// request spec, for uploads). body is that request as JSON ({"query", "operationName",
// "variables", "extensions"}, or the operations field as it came), nil when there is none to
// read; graphQL reports whether any of those fields is there at all, read or not (a field given
// twice, or not a string, is never read: a server could take either).
func GraphQLFormBody(raw []byte, contentType string) (body []byte, graphQL bool) {
	mt, params, _ := mime.ParseMediaType(contentType)
	var root any
	if strings.HasPrefix(mt, "multipart/") {
		root, _ = parseMultipart(raw, params["boundary"])
	} else if text, ok := FormText(raw, contentType); ok {
		root = ParseForm(text) // form-typed, or sniffed as one (FormText): untyped, text/plain
	}
	m, _ := root.(map[string]any)
	if m == nil {
		return nil, false
	}
	keys := []string{"query", "operationName", "variables", "extensions", "operations"}
	for _, k := range keys {
		if _, ok := m[k]; ok {
			graphQL = true
		}
	}
	if !graphQL {
		return nil, false
	}
	for _, k := range keys {
		if v, ok := m[k]; ok {
			if _, str := v.(string); !str {
				return nil, true
			}
		}
	}
	if ops, ok := m["operations"].(string); ok {
		if _, q := m["query"]; q {
			return nil, true // two requests in one body: which one a server runs can't be known
		}
		if duplicateKeys([]byte(ops)) || embeddedJSONProblem(ops) {
			return nil, true
		}
		return []byte(ops), true
	}
	doc, ok := m["query"].(string)
	if !ok {
		return nil, true
	}
	obj := map[string]any{"query": doc}
	if n, ok := m["operationName"].(string); ok && n != "" {
		obj["operationName"] = n
	}
	for _, k := range []string{"variables", "extensions"} {
		if v, ok := m[k].(string); ok && v != "" {
			var x any
			if json.Unmarshal([]byte(v), &x) != nil || duplicateKeys([]byte(v)) || embeddedJSONProblem(v) {
				return nil, true
			}
			obj[k] = x
		}
	}
	b, _ := json.Marshal(obj)
	return b, true
}

// OpOf is the operation a document runs: the one named name, else its only one. nil when doc
// isn't GraphQL, when it has several operations and name is "", or when name names none of them
// (a server refuses that or picks one by its own rule, so which one runs can't be known).
func OpOf(doc, name string, vars any) *Op {
	ops, ok := ParseGraphQL(doc)
	if !ok {
		return nil
	}
	if name == "" && len(ops) > 1 {
		return nil // several operations and none named: a server refuses it
	}
	chosen := ops[0]
	if name != "" {
		found := false
		for _, o := range ops {
			if o.Name == name {
				chosen, found = o, true
				break
			}
		}
		if !found && len(ops) > 1 {
			return nil
		}
	}
	op := &Op{Name: chosen.Name, Kind: chosen.Kind, Fields: chosen.Fields, Incomplete: chosen.Incomplete}
	if name != "" && chosen.Name == "" {
		op.Name = name
	}
	if vars != nil {
		op.Variables, _ = json.Marshal(vars)
	}
	return op
}

// GraphQLErrors is a GraphQL response's errors array, or nil.
func GraphQLErrors(resp []byte) []byte {
	var obj map[string]any
	if json.Unmarshal(resp, &obj) != nil {
		return nil
	}
	errs, ok := obj["errors"].([]any)
	if !ok || len(errs) == 0 {
		return nil
	}
	b, _ := json.Marshal(errs)
	return b
}

// ---- JSON-RPC batches ----

// JSONRPCID is a JSON-RPC id in canonical form, so that spellings of one value (1 and 1.0, "a" and
// "\u0061") compare equal: decoded (an integer exactly) and encoded again; else its trimmed text.
func JSONRPCID(id []byte) string {
	dec, v := json.NewDecoder(bytes.NewReader(id)), any(nil)
	dec.UseNumber()
	if !json.Valid(id) || dec.Decode(&v) != nil {
		return string(bytes.TrimSpace(id))
	}
	if n, ok := v.(json.Number); ok {
		if f, _, err := big.ParseFloat(n.String(), 10, 512, big.ToNearestEven); err == nil {
			return f.Text('g', -1) // exact: 1 and 1.0 alike, 0.1 and 0.10000000000000001 apart
		}
	}
	b, _ := json.Marshal(v)
	return string(b)
}

// JSONRPCBatch splits a JSON-RPC batch into its requests and their responses (matched by id,
// else by position; resp may be nil). nil when the body isn't a batch.
func JSONRPCBatch(body, resp []byte) [][2][]byte {
	var reqs []json.RawMessage
	if json.Unmarshal(body, &reqs) != nil || len(reqs) == 0 {
		return nil
	}
	for _, r := range reqs {
		var obj map[string]json.RawMessage
		if json.Unmarshal(r, &obj) != nil {
			return nil
		}
		_, hasRPC := obj["jsonrpc"]
		_, hasMethod := obj["method"]
		if !hasRPC && !hasMethod {
			return nil
		}
	}
	var resps []json.RawMessage
	_ = json.Unmarshal(resp, &resps)
	byID := map[string][]byte{}
	for _, r := range resps {
		var obj map[string]json.RawMessage
		if json.Unmarshal(r, &obj) == nil && obj["id"] != nil {
			byID[JSONRPCID(obj["id"])] = r
		}
	}
	out := make([][2][]byte, len(reqs))
	for i, r := range reqs {
		out[i][0] = r
		var obj map[string]json.RawMessage
		_ = json.Unmarshal(r, &obj)
		if id, ok := obj["id"]; ok {
			if m, ok := byID[JSONRPCID(id)]; ok {
				out[i][1] = m
				continue
			}
		}
		if len(byID) == 0 && i < len(resps) {
			out[i][1] = resps[i]
		}
	}
	return out
}
