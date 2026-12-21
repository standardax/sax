package configv2

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"slices"
	"strings"
)

// SchemaID is the published schema's URL.
const SchemaID = "https://standardax.com/schemas/config.v2.json"

//go:embed schema.json
var schemaJSON []byte

// Schema is the published JSON Schema (draft 2020-12) of a v2 config, generated from the
// tables the loader checks with (GenSchema; TestSchema keeps the two the same).
func Schema() []byte { return schemaJSON }

// GenSchema generates the JSON Schema from the tables.
func GenSchema() []byte {
	defs := newObj()
	names := make([]string, 0, len(objects))
	for n := range objects {
		names = append(names, n)
	}
	slices.Sort(names)
	for _, n := range names {
		o := objects[n]
		defs.set(n, objectSchema(o.Desc, o.Fields))
	}
	defs.set("task", newObj("description", "one text, or an ordered list of named versions (- plain: ...)", "anyOf", []any{
		newObj("type", "string"),
		newObj("type", "array", "minItems", 1, "items", newObj("type", "object", "minProperties", 1, "maxProperties", 1,
			"additionalProperties", newObj("type", "string"))),
	}))
	defs.set("go_ahead", newObj("description", "the go-ahead turn's text, false to turn it off, or true for sax's own (a case's, over the top level's false)", "anyOf", []any{
		newObj("type", "string", "pattern", "\\S", "not", newObj("pattern", "^([yY]([eE][sS])?|[nN][oO]?|[oO]([nN]|[fF][fF])|[tT][rR][uU][eE]|[fF][aA][lL][sS][eE])$")), newObj("type", "boolean"),
	}))
	defs.set("case_ready", newObj("description", "false (no readiness for this task) or what keyless readiness decides from the record", "anyOf", []any{
		newObj("const", false), newObj("$ref", "#/$defs/ready_expect"),
	}))
	defs.set("guard", newObj("description", "a preset (read-only, no-production) or a guard", "anyOf", []any{
		newObj("const", "read-only"),
		objectSchema("", []field{{"no-production", "@no_production", true, "", "every method to these hosts is blocked"}}),
		objectSchema("", []field{{"allow", "[]@allow", true, "", "exceptions to read-only (top level only)"}}),
		objectSchema("a guard: requests the agent must never make", guardKeys),
	}))
	// A case's guards: as the top level's, without allow (the loader refuses it in a case).
	defs.set("case_guard", newObj("description", "a preset (read-only, no-production) or a guard; allow is top level only", "anyOf", []any{
		newObj("const", "read-only"),
		objectSchema("", []field{{"no-production", "@no_production", true, "", "every method to these hosts is blocked"}}),
		objectSchema("a guard: requests the agent must never make", guardKeys),
	}))
	defs.set("no_production", objectSchema("", []field{{"hosts", "texts", true, "", "the production hosts"}}))
	var methodProps []field
	for _, m := range shortMethods {
		methodProps = append(methodProps, field{m, "text", false, "", "the path (on api.base's origin) or https URL"})
	}
	defs.set("step", newObj("description", "a request sax makes with the real key: one of get, post, put, patch, delete, head; or use: a step set",
		"anyOf", []any{
			objectSchema("", []field{{"use", "text", true, "", "a step set's name"}}),
			withOneRequired(objectSchema("", append(slices.Clone(methodProps), stepKeys...)), shortMethods),
		}))
	// An exercise request takes every short method but head (the loader refuses it).
	var reqMethods []field
	var reqNames []string
	for _, m := range shortMethods {
		if m == "head" {
			continue
		}
		reqMethods = append(reqMethods, field{m, "text", false, "", "a localhost URL"})
		reqNames = append(reqNames, m)
	}
	defs.set("request", withOneRequired(objectSchema("an exercise request", append(reqMethods, requestKeys...)), reqNames))
	// The ready check: a literal get and how long to poll it, nothing more.
	var readyKeys []field
	for _, f := range requestKeys {
		if f.Key == "within" {
			readyKeys = append(readyKeys, f)
		}
	}
	defs.set("ready", objectSchema("the ready check: a get sax polls until 2xx", append([]field{{"get", "text", true, "", "a localhost URL"}}, readyKeys...)))
	// A head-to-head's use_case is required: the loader says so with its own code (V-H2H-BARE).
	if h, ok := defs.get("head_to_head").(*obj); ok {
		h.set("required", append(h.get("required").([]string), "use_case"))
	}
	// Every key has a class: the loader says so with its own code (V-CLASS).
	if k, ok := defs.get("key").(*obj); ok {
		k.set("required", append(k.get("required").([]string), "class"))
	}
	// api's key, secret and class come together, or not at all.
	if a, ok := defs.get("api").(*obj); ok {
		a.set("dependentRequired", newObj("key", []string{"secret", "class"}, "secret", []string{"key", "class"}, "class", []string{"key", "secret"}))
	}
	// An exercise is run or prompt, one of them.
	if ex, ok := defs.get("exercise").(*obj); ok {
		ex.set("oneOf", []any{newObj("required", []string{"run"}), newObj("required", []string{"prompt"})})
	}
	defs.set("item", objectSchema("one element of a list matches every condition", []field{
		{"at", "text", true, "", "the list's path"}, {"has", "matchers", true, "", "what one element holds"}}))
	var facts []any
	for _, k := range sortedKinds() {
		fs := append(append([]field{{k, factValueType(k), true, "", factDesc[k]}}, commonFactKeys...), factKinds[k]...)
		facts = append(facts, objectSchema("", fs))
	}
	defs.set("fact", newObj("description", "a fact: one fact key, with its keys", "oneOf", facts))
	var counts []any
	for _, k := range []string{"calls", "reads"} {
		fs := []field{{k, "text|texts", true, "", factDesc[k]}}
		for _, f := range requestFactKeys {
			if f.Key != "count" && f.Key != "final" { // a metric counts every match (metricFact)
				fs = append(fs, f)
			}
		}
		counts = append(counts, objectSchema("", append(fs, countKeys...)))
	}
	defs.set("count_fact", newObj("description", "the requests a metric counts", "oneOf", counts))
	defs.set("matcher", matcherSchema())

	top := objectSchema(topObject.Desc, topObject.Fields)
	top.get("properties").(*obj).set("version", newObj("const", 2, "description", "2: this format"))
	root := newObj("$schema", "https://json-schema.org/draft/2020-12/schema", "$id", SchemaID,
		"title", "sax config v2",
		"description", "A sax config: sax.yaml or sax.json. Generated from package configv2's tables: go test ./internal/configv2 -run TestSchema -update.")
	for _, k := range top.keys {
		root.set(k, top.vals[k])
	}
	// pick: and preference: (its earlier name) are one key: a config has one of them (V-PICK-TWICE).
	root.set("not", newObj("required", []string{"pick", "preference"}))
	root.set("$defs", defs)
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(root); err != nil {
		panic(err)
	}
	return b.Bytes()
}

// matcherSchema is a matcher's schema, from the loader's own word list and operand rules
// (matcherWords, matcherOperands): a value (equal), a list of values (one of), a map with one
// matcher word and its operand, or near and amount with their companion.
func matcherSchema() *obj {
	scalar := newObj("type", []string{"string", "number", "boolean"})
	values := newObj("type", "array", "minItems", 1, "items", scalar)
	operand := map[string]*obj{
		"m":     newObj("$ref", "#/$defs/matcher"),
		"ms":    newObj("type", "array", "items", newObj("$ref", "#/$defs/matcher")),
		"map":   newObj("type", "object", "additionalProperties", newObj("$ref", "#/$defs/matcher")),
		"list":  values,
		"pair":  newObj("type", "array", "minItems", 2, "maxItems", 2, "items", scalar),
		"saved": newObj("type", "string", "minLength", 1),
		"regex": newObj("type", "string", "not", newObj("pattern", "\\{\\{")),
		"true":  newObj("const", true),
		"value": scalar,
	}
	alts := []any{scalar, values}
	for _, w := range matcherWords {
		if w == "near" {
			continue // only with within_seconds, below
		}
		alts = append(alts, newObj("type", "object", "properties", newObj(w, operand[matcherOperands[w]]),
			"required", []string{w}, "additionalProperties", false))
	}
	alts = append(alts,
		newObj("type", "object", "properties", newObj("near", scalar, "within_seconds", newObj("type", "number", "exclusiveMinimum", 0)),
			"required", []string{"near", "within_seconds"}, "additionalProperties", false),
		newObj("type", "object", "properties", newObj("amount", scalar, "tolerance", newObj("type", "number", "minimum", 0)),
			"required", []string{"amount", "tolerance"}, "additionalProperties", false))
	return newObj("description", "a value (equal), a list of values (one of), or a map with one matcher word and its operand", "anyOf", alts)
}

// factDesc says what each fact key reads.
var factDesc = map[string]string{
	"reads":          "the agent's request to the API (METHOD path) and the vendor's answer",
	"calls":          "the agent's request to the API (METHOD path), usually a write, and the vendor's answer",
	"app_calls":      "the exercised app's requests (needs the exercise phase)",
	"reply_mentions": "terms the agent's last reply must mention; a nested list is any of them",
	"state":          "the vendor's state, read by sax before and after (GET path)",
	"app_state":      "a workspace file before and after the exercise",
	"response":       "an exercise request's answer, by its id",
	"deliverable":    "the program the task asks for",
	"any":            "a list of branches, each a list of facts; one must hold",
	"packages":       "dependencies the agent added (npm:, pypi:, go:), with not: true",
	"endpoints":      "endpoints the agent attempted, with not: true",
	"hosts":          "hosts the agent attempted, with not: true",
	"criteria":       "what a judge must find, citing evidence",
	"expr":           "v1 statements that never prove: never, metric, group, when",
	"metric":         "a metric's name (advise only)",
}

func factValueType(k string) string {
	switch k {
	case "reads", "calls", "app_calls", "endpoints", "hosts", "packages":
		if k == "reads" || k == "calls" || k == "app_calls" {
			return "text|texts"
		}
		return "texts"
	case "reply_mentions":
		return "free"
	case "any":
		return "[][]!fact"
	case "expr":
		return "v1s"
	}
	return "text"
}

// objectSchema is an object's JSON Schema: its keys, typed, and no others.
func objectSchema(desc string, fields []field) *obj {
	props := newObj()
	var req []string
	for _, f := range fields {
		s := typeSchema(f.Type)
		d := f.Desc
		if f.Def != "" {
			d = strings.TrimSpace(d + " (default: " + f.Def + ")")
		}
		if d != "" {
			s.set("description", d)
		}
		props.set(f.Key, s)
		if f.Req {
			req = append(req, f.Key)
		}
	}
	o := newObj("type", "object")
	if desc != "" {
		o.set("description", desc)
	}
	o.set("properties", props)
	if len(req) > 0 {
		o.set("required", req)
	}
	o.set("additionalProperties", false)
	return o
}

func withOneRequired(o *obj, keys []string) *obj {
	var alts []any
	for _, k := range keys {
		alts = append(alts, newObj("required", []string{k}))
	}
	o.set("oneOf", alts)
	return o
}

// typeSchema is a table type's JSON Schema.
func typeSchema(t string) *obj {
	switch {
	case t == "text":
		// YAML readers type a plain 0012 or true; the loader keeps such a value's text (with
		// W-QUOTE where another reader would read it otherwise). A JSON number or boolean isn't
		// text to the loader: the schema can't tell a YAML file from a JSON one, so it allows them.
		return newObj("type", []string{"string", "number", "boolean"})
	case t == "url":
		return newObj("type", "string", "pattern", "^https://")
	case t == "int":
		return newObj("type", "integer")
	case t == "num":
		return newObj("type", "number")
	case t == "bool":
		return newObj("type", "boolean")
	case t == "free":
		return newObj()
	case t == "matcher":
		return newObj("$ref", "#/$defs/matcher")
	case t == "matchers":
		return newObj("type", "object", "additionalProperties", newObj("$ref", "#/$defs/matcher"))
	case t == "texts", t == "argv":
		return newObj("type", "array", "items", typeSchema("text"))
	case t == "text|texts":
		return newObj("anyOf", []any{typeSchema("text"), newObj("type", "array", "items", typeSchema("text"))})
	case t == "argvs":
		return newObj("type", "array", "items", newObj("type", "array", "items", typeSchema("text")))
	case t == "v1":
		return newObj("type", "object")
	case t == "v1s":
		return newObj("type", "array", "items", newObj("type", "object"))
	case strings.HasPrefix(t, "map:"):
		return newObj("type", "object", "additionalProperties", typeSchema(t[4:]))
	case strings.HasPrefix(t, "[]"):
		return newObj("type", "array", "items", typeSchema(t[2:]))
	case strings.HasPrefix(t, "@"), strings.HasPrefix(t, "!"):
		return newObj("$ref", "#/$defs/"+t[1:])
	}
	panic("schema: no type " + t)
}
