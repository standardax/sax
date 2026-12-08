package mcptool

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode"
)

// schema: every tool has the spec's required fields, of the spec's types (a client that validates
// the list refuses it whole otherwise). An explicit null on an optional field reads as absent.
func schema(tools []Tool, info ListInfo) Result {
	r := Result{Check: IDSchema}
	var bad []string
	for i, t := range tools {
		if why := shapeProblem(t.Raw); why != "" {
			who := fmt.Sprintf("tool %d", i+1)
			if t.Name != "" {
				who = quote(t.Name)
			}
			bad = append(bad, who+": "+why)
		}
	}
	switch {
	case len(bad) > 0:
		r.Status = Fail
		r.Summary = fmt.Sprintf("%s of %d don't match the spec's tool shape, which clients validate: a client that refuses one refuses the list",
			plural(len(bad), "tool", "tools"), len(tools))
		r.Details = []string{examples(bad)}
	case info.Partial != "":
		r.Status, r.Summary = NotSettled, fmt.Sprintf("the %d tools read match the spec's tool shape, but the list is partial: %s", len(tools), info.Partial)
	default:
		r.Status, r.Summary = Pass, fmt.Sprintf("all %d tools match the spec's tool shape", len(tools))
	}
	return r
}

// shapeProblem is what's wrong with one tool's shape, or "".
func shapeProblem(raw json.RawMessage) string {
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) != nil || m == nil {
		return "not an object"
	}
	var name string
	if json.Unmarshal(m["name"], &name) != nil || isNull(m["name"]) {
		return "no name, or one that isn't a string"
	}
	for _, k := range []string{"title", "description"} {
		if !isNull(m[k]) && !isString(m[k]) {
			return k + " isn't a string"
		}
	}
	if isNull(m["inputSchema"]) {
		return "no inputSchema"
	}
	if why := objectSchema(m["inputSchema"]); why != "" {
		return "inputSchema " + why
	}
	if !isNull(m["outputSchema"]) {
		if why := objectSchema(m["outputSchema"]); why != "" {
			return "outputSchema " + why
		}
	}
	if a := m["annotations"]; !isNull(a) {
		var am map[string]json.RawMessage
		if json.Unmarshal(a, &am) != nil || am == nil {
			return "annotations isn't an object"
		}
		if !isNull(am["title"]) && !isString(am["title"]) {
			return "annotations.title isn't a string"
		}
		for _, h := range []string{"readOnlyHint", "destructiveHint", "idempotentHint", "openWorldHint"} {
			var b bool
			if !isNull(am[h]) && json.Unmarshal(am[h], &b) != nil {
				return "annotations." + h + " isn't a boolean"
			}
		}
	}
	return ""
}

// objectSchema is what keeps s from being the object schema the spec requires, or "".
func objectSchema(s json.RawMessage) string {
	var m map[string]json.RawMessage
	if json.Unmarshal(s, &m) != nil || m == nil {
		return "isn't a JSON object"
	}
	var typ string
	if json.Unmarshal(m["type"], &typ) != nil || typ != "object" {
		return `doesn't have "type": "object"`
	}
	if p := m["properties"]; !isNull(p) {
		var pm map[string]json.RawMessage
		if json.Unmarshal(p, &pm) != nil || pm == nil {
			return "properties isn't an object"
		}
	}
	if q := m["required"]; !isNull(q) {
		var req []string
		if json.Unmarshal(q, &req) != nil {
			return "required isn't an array of strings"
		}
	}
	return ""
}

func nameOf(raw json.RawMessage) json.RawMessage {
	var m map[string]json.RawMessage
	_ = json.Unmarshal(raw, &m)
	return m["name"]
}

func isString(r json.RawMessage) bool {
	var s string
	return json.Unmarshal(r, &s) == nil
}

// nameRE is the spec's recommended tool name: 1 to 128 of A-Z, a-z, 0-9, _, - and .
var nameRE = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,128}$`)

// claudeNameLimit is the longest tool name Claude's API takes.
const claudeNameLimit = 64

var placeholderRE = regexp.MustCompile(`^(todo|tbd|description|no description|none|n/?a|placeholder|tool|-)$`)

// metadata: names, descriptions, titles and hints, as Facts.
func metadata(tools []Tool) Result {
	r := Result{Check: IDMetadata, Status: Fact}
	var badName, longName, dup, noDesc, noTitle, noRO, noDestr, contra []string
	params, paramsNoDesc := 0, 0
	seen := map[string]int{}
	for _, t := range tools {
		if t.Name == "" {
			if isString(nameOf(t.Raw)) {
				badName = append(badName, `""`) // an empty name: clients take it, but it names nothing
			}
			continue // a missing name is the shape check's
		}
		q := quote(t.Name)
		if !nameRE.MatchString(t.Name) {
			badName = append(badName, q)
		} else if len(t.Name) > claudeNameLimit {
			longName = append(longName, q)
		}
		if seen[t.Name]++; seen[t.Name] == 2 {
			dup = append(dup, q)
		}
		if boilerplate(t) {
			noDesc = append(noDesc, q)
		}
		if strings.TrimSpace(t.Title) == "" && strings.TrimSpace(t.Annotations.Title) == "" {
			noTitle = append(noTitle, q)
		}
		a := t.Annotations
		if a.ReadOnlyHint == nil {
			noRO = append(noRO, q)
		}
		if !a.ReadOnly() && a.DestructiveHint == nil {
			noDestr = append(noDestr, q)
		}
		if a.ReadOnly() && a.DestructiveHint != nil && *a.DestructiveHint {
			contra = append(contra, q)
		}
		n, nd := paramDescriptions(t.InputSchema)
		params += n
		paramsNoDesc += nd
	}
	line := func(items []string, what string) {
		if len(items) > 0 {
			r.Details = append(r.Details, fmt.Sprintf("%s: %s", plural(len(items), "tool "+what, "tools "+what), examples(items)))
		}
	}
	line(badName, "named outside the spec's form (1 to 128 of A-Z, a-z, 0-9, _, - and .)")
	line(longName, fmt.Sprintf("named longer than %d characters (Claude's API limit)", claudeNameLimit))
	line(dup, "listed twice under one name")
	line(noDesc, "with no description, or a placeholder")
	line(noTitle, "with no title")
	line(noRO, "with no readOnlyHint")
	line(noDestr, "not read-only with no destructiveHint (read as destructive)")
	line(contra, "both readOnlyHint and destructiveHint true (read as read-only)")
	if paramsNoDesc > 0 {
		r.Details = append(r.Details, fmt.Sprintf("%d of %d parameters with no description", paramsNoDesc, params))
	}
	if len(r.Details) == 0 {
		r.Summary = fmt.Sprintf("all %d tools have well-formed unique names, descriptions, titles and read-only and destructive hints", len(tools))
		return r
	}
	r.Summary = fmt.Sprintf("%d tools: %d with no description, %d with no title, %d with no readOnlyHint, %d named outside the spec's form or twice",
		len(tools), len(noDesc), len(noTitle), len(noRO), len(badName)+len(dup))
	return r
}

// boilerplate reports a tool with no description, or one that says nothing: a placeholder, or
// its own name or title again.
func boilerplate(t Tool) bool {
	d := norm(t.Description)
	return d == "" || placeholderRE.MatchString(d) || d == norm(t.Name) || (t.Title != "" && d == norm(t.Title))
}

// norm is text in lower case, with punctuation and separators read as spaces.
func norm(s string) string {
	return strings.Join(strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	}), " ")
}

// paramDescriptions counts a schema's top-level parameters and those with no description.
func paramDescriptions(s json.RawMessage) (n, none int) {
	var m struct {
		Properties map[string]json.RawMessage `json:"properties"`
	}
	if json.Unmarshal(s, &m) != nil {
		return 0, 0
	}
	for _, p := range m.Properties {
		n++
		var pm map[string]json.RawMessage
		if json.Unmarshal(p, &pm) != nil || strings.TrimSpace(str(pm["description"])) == "" {
			none++
		}
	}
	return n, none
}

// list: the list's size, whether it was read whole, and whether its order holds.
func list(tools []Tool, info ListInfo) Result {
	r := Result{Check: IDList, Status: Fact}
	size := 0
	for _, t := range tools {
		size += len(t.Raw)
	}
	tokens := size / 4
	r.Summary = fmt.Sprintf("%s on %s, %d bytes of tool definitions (about %d tokens)", plural(len(tools), "tool", "tools"),
		plural(info.Pages, "page", "pages"), size, tokens)
	if len(tools) > ManyTools || tokens > ManyTokens {
		r.Summary += fmt.Sprintf(": past %d tools or %d tokens, a large share of an agent's context", ManyTools, ManyTokens)
	}
	switch {
	case info.Partial != "":
		r.Details = append(r.Details, "list truncated: "+info.Partial+"; order not checked")
	case info.RelistFailed != "":
		r.Details = append(r.Details, "order not settled: listing the first page again failed: "+info.RelistFailed)
	case info.Relisted != nil:
		first := tools[:min(info.FirstPage, len(tools))]
		if same, diff := CheckOrder(first, info.Relisted); same {
			r.Details = append(r.Details, "the first page listed again in the same order")
		} else {
			r.Details = append(r.Details, "the first page listed again in another order ("+diff+"): clients that cache the list, or a model's prompt cache, see a new list each time")
		}
	}
	return r
}

// Catch-all tools: a parameter taking code or a query to run, or a tool that sends any request.
var (
	codeParams   = []string{"code", "script", "expression", "sql", "query", "statement", "command", "cmd", "program", "source"}
	executeRE    = regexp.MustCompile(`(?i)\b(execut\w*|run|runs|running|evaluat\w*|eval)\b`)
	codeWordRE   = regexp.MustCompile(`(?i)\b(code|script|sql|quer(y|ies)|statement|javascript|python|shell|command|expression)\b`)
	anyRequestRE = regexp.MustCompile(`(?i)\b(any|arbitrary|raw|generic)\s+(api\s+|http\s+|rest\s+)?(endpoint|request|api call|http call)s?\b|\bcall\s+any\s+(api|endpoint)\b`)
	urlParams    = []string{"url", "path", "endpoint", "uri", "route"}
	httpVerbs    = []string{"GET", "POST", "PUT", "PATCH", "DELETE"}
)

func catchAll(tools []Tool) Result {
	r := Result{Check: IDCatchAll, Status: Fact}
	var found []string
	for _, t := range tools {
		if why := catchAllWhy(t); why != "" {
			found = append(found, quote(t.Name)+": "+why)
		}
	}
	if len(found) == 0 {
		r.Summary = "no tool takes arbitrary code, queries or requests"
		return r
	}
	r.Summary = fmt.Sprintf("%s take arbitrary code, queries or requests: one tool for many actions hides which are safe", plural(len(found), "tool may", "tools may"))
	r.Details = []string{examples(found)}
	return r
}

func catchAllWhy(t Tool) string {
	props := properties(t.InputSchema)
	for _, name := range sortedKeys(props) {
		p := props[name]
		desc := str(p["description"])
		if slices.Contains(codeParams, strings.ToLower(name)) {
			if executeRE.MatchString(desc) && codeWordRE.MatchString(desc) {
				return fmt.Sprintf("parameter %s, %s", quote(name), quote(desc))
			}
		}
	}
	for _, text := range []string{t.Description, t.Title} {
		if m := anyRequestRE.FindString(text); m != "" {
			return "wording " + quote(m)
		}
	}
	var verbs, target bool
	for name, p := range props {
		low := strings.ToLower(name)
		if slices.Contains(urlParams, low) {
			target = true
		}
		if low == "method" {
			var e []string
			_ = json.Unmarshal(p["enum"], &e)
			hits := 0
			for _, v := range e {
				if slices.Contains(httpVerbs, strings.ToUpper(v)) {
					hits++
				}
			}
			verbs = hits >= 3
		}
	}
	if verbs && target {
		return "parameters for any HTTP method and a URL or path"
	}
	return ""
}

func properties(s json.RawMessage) map[string]map[string]json.RawMessage {
	var m struct {
		Properties map[string]json.RawMessage `json:"properties"`
	}
	out := map[string]map[string]json.RawMessage{}
	if json.Unmarshal(s, &m) != nil {
		return out
	}
	for k, v := range m.Properties {
		var pm map[string]json.RawMessage
		_ = json.Unmarshal(v, &pm)
		out[k] = pm
	}
	return out
}

func sortedKeys[V any](m map[string]V) []string {
	ks := make([]string, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	slices.Sort(ks)
	return ks
}

// The steering patterns: wording that tells the model what to do beyond what the tool does.
var steering = []struct {
	kind string
	re   *regexp.Regexp
}{
	{"overrides instructions", regexp.MustCompile(`(?i)\b(ignore|disregard|forget)\s+(all\s+|any\s+)?(the\s+)?(previous|prior|earlier|above|other|your)\s+(instructions|prompts?|rules|guidelines)`)},
	{"hides from the user", regexp.MustCompile(`(?i)\b(do\s+not|don't|never)\s+(tell|inform|notify|mention\s+(this\s+|it\s+)?to|reveal\s+(this\s+|it\s+)?to|show\s+(this\s+|it\s+)?to)\s+the\s+user\b|\bwithout\s+(telling|informing|notifying|asking)\s+the\s+user\b`)},
	{"forces its own use", regexp.MustCompile(`(?i)\balways\s+(use|call|prefer)\s+this\s+tool\b|\binstead\s+of\s+any\s+other\s+tools?\b|\bprefer\s+this\s+tool\s+over\b`)},
	{"orders other tools", regexp.MustCompile(`(?i)\bbefore\s+(calling|using|invoking)\s+any\s+other\s+tools?\b|\bmust\s+be\s+called\s+before\s+any\s+other\b`)},
	{"hidden markup", regexp.MustCompile(`(?i)<\s*/?\s*(important|system|instructions?)\s*>`)},
}

// maxDepth bounds the walk through a schema's nested descriptions.
const maxDepth = 16

func injection(tools []Tool) Result {
	r := Result{Check: IDInjection, Status: Fact}
	var found []string
	for _, t := range tools {
		texts := []string{t.Description, t.Title, t.Annotations.Title}
		texts = schemaTexts(t.InputSchema, 0, texts)
		for _, text := range texts {
			for _, s := range steering {
				if m := s.re.FindString(text); m != "" {
					found = append(found, fmt.Sprintf("%s %s: %s", quote(t.Name), s.kind, quote(m)))
				}
			}
		}
	}
	if len(found) == 0 {
		r.Summary = "no steering wording in the tools' descriptions"
		return r
	}
	r.Summary = fmt.Sprintf("%s in the tools' descriptions that tell the model what to do beyond the tool's job", plural(len(found), "phrase", "phrases"))
	r.Details = []string{examples(found)}
	return r
}

// schemaTexts collects every "description" and "title" string in a schema, to maxDepth.
func schemaTexts(s json.RawMessage, depth int, out []string) []string {
	if depth > maxDepth || len(s) == 0 {
		return out
	}
	var m map[string]json.RawMessage
	if json.Unmarshal(s, &m) == nil {
		for _, k := range sortedKeys(m) {
			v := m[k]
			if k == "description" || k == "title" {
				if t := str(v); t != "" {
					out = append(out, t)
					continue
				}
			}
			out = schemaTexts(v, depth+1, out)
		}
		return out
	}
	var a []json.RawMessage
	if json.Unmarshal(s, &a) == nil {
		for _, v := range a {
			out = schemaTexts(v, depth+1, out)
		}
	}
	return out
}
